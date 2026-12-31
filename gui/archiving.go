package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// archiving is an archive on its way into its storages: what the job says meanwhile, and
// what the history has of it afterwards.
//
// It is one job, since nothing is deleted here before all of them have everything. In the
// history it is a run in each, as a backup is: that is where it says which snapshots this
// PC has made, and where something was cut off that goes on from there.
type archiving struct {
	cfg   *config.Config
	src   config.Source
	to    []archive.Storage
	label string // what the history calls it
	not   string // what to say when it did not work: "Letters was not archived"
	files int    // how many files it is, where it is not the whole folder

	start time.Time
	at    int         // which storage it is at, or archive.ThisPC
	began []time.Time // when each was sent something for the first time
	ends  []func()    // see begin
	far   howFar      // along storing it in the one it is at
}

// What an archive says before anything is stored, and once everything is. There is no telling
// how far along any of them is: see quietStallAfter. A backup begins with the first as well.
const (
	lookingForLinks = "looking for linked folders"
	lookingThrough  = "looking through the files here"
	makingSure      = "making sure that "
	confirming      = makingSure + "the storage has all of it"
	deletingHere    = "deleting from this PC"
)

// looking is archive.Options.Looking.
func (w *archiving) looking(ctx context.Context) func(on bool) {
	return func(on bool) {
		runner.progress(ctx, func(s *JobState) {
			if s.Phase = w.storing(); on {
				s.Phase = lookingThrough
			}
		})
	}
}

// next is archive.Options.At.
func (w *archiving) next(ctx context.Context) func(i int) {
	return func(i int) {
		w.at = i
		switch {
		case i == archive.ThisPC:
			runner.progress(ctx, func(s *JobState) { s.Phase, s.Counting = deletingHere, false })
		case i < len(w.began):
			runner.progress(ctx, func(s *JobState) { s.Phase, s.Counting = w.confirming(), false })
		default:
			now := time.Now()
			if i == 0 {
				now = w.start
			}
			w.began = append(w.began, now)
			w.ends = append(w.ends, begin(w.run(i)))
			far := expecting(w.far.storing.of) // what went into the one before
			if i == 0 && w.files == 0 {
				far = expecting(lastSize(w.src.ID))
			}
			runner.progress(ctx, func(s *JobState) {
				w.far, s.Phase = far, w.storing()
				s.Percent, s.BytesDone, s.Bytes, s.FilesDone, s.Files, s.ETA = 0, 0, 0, 0, 0, ""
			})
		}
	}
}

func (w *archiving) storing() string {
	in := ""
	if len(w.to) > 1 {
		in = fmt.Sprintf(" in “%s” (%d of %d)", w.to[w.at].Name, w.at+1, len(w.to))
	}
	if w.files > 0 {
		return fmt.Sprintf("storing %s%s before deleting %s", count(w.files, "file", "files"), in, plural(w.files, "it", "them"))
	}
	return "storing" + in + " before deleting anything"
}

func (w *archiving) confirming() string {
	if len(w.to) == 1 {
		return confirming
	}
	return fmt.Sprintf("%s“%s” has all of it", makingSure, w.to[w.at].Name)
}

// heard shows how far along it is.
func (w *archiving) heard(ctx context.Context) func(restic.Event) {
	return func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			runner.progress(ctx, func(s *JobState) {
				w.far.storing.show(s, e)
				s.Phase = w.storing()
			})
		case restic.Sizing:
			runner.progress(ctx, func(s *JobState) { w.far.sizing(s, e) })
		case restic.Confirming:
			runner.progress(ctx, func(s *JobState) { s.Phase, s.Counting = w.confirming(), false })
		case restic.ErrorEvent:
			runner.progress(ctx, func(s *JobState) { s.Errors++ })
		}
	}
}

// run is the archive's run in one of its storages, as far as it is known from the start.
func (w *archiving) run(i int) history.Run {
	return history.Run{
		Started: w.began[i], Action: history.ActionOffload,
		SourceID: w.src.ID, SourceName: w.label, Category: w.src.Category, Repo: w.to[i].Name,
	}
}

// partly reports whether deleting stopped on the way: some files are only in the storages by
// then. The data is safe, and the space only partly freed.
func (w *archiving) partly(res *archive.Result, err error) bool {
	return err != nil && w.at == archive.ThisPC && res != nil && res.Deleted > 0
}

// over writes down how it went, and returns what went wrong as there is to be told of it.
//
// Where one storage is at fault, its run is the one that failed. The others have a backup of
// everything by then, and all there is to say of that is that it was for nothing this time.
func (w *archiving) over(a *App, res *archive.Result, err error) error {
	if res == nil {
		res = &archive.Result{}
	}
	if len(w.began) == 0 { // it did not even come as far as the first
		w.began = append(w.began, w.start)
	}
	_, gone := errors.AsType[*archive.GoneError](err)
	if _, none := errors.AsType[*archive.NoneError](err); none || gone {
		w.at = archive.ThisPC // whichever storage it was at, that has nothing to do with it
	}
	if err != nil && w.at != archive.ThisPC {
		at := w.to[w.at]
		noteLost(at.Name, err)
		err = a.whyStillHere(w.cfg, at.Name, at.Repo, err)
	}
	for i := range w.began {
		run, until := w.run(i), time.Now()
		last := i == len(w.began)-1
		if !last {
			until = w.began[i+1]
		}
		run.Duration = until.Sub(run.Started)
		if i < len(res.In) {
			run.SnapshotID, run.Files, run.BytesTotal = res.In[i].SnapshotID, res.In[i].Files, res.In[i].Bytes
		}
		switch {
		case w.partly(res, err):
			run.Outcome, run.ErrorMessage = history.OutcomePartial, text(err)
		case err != nil && !errors.Is(err, errCancelled) && w.at != archive.ThisPC && w.at != i:
			run.Outcome = history.OutcomeCancelled
			run.ErrorMessage = fmt.Sprintf("Nothing was deleted here, because it did not work out with “%s”.", w.to[w.at].Name)
		default:
			run.Outcome, run.ErrorMessage = classify(err, int(res.KeptFiles)), text(err)
			run.NoRoom, run.Stopped, run.Unfinished = noRoom(err), stopped(err), unfinished(err)
		}
		if last { // the one that the deleting came after, and it was deleted from here once
			run.BytesFreed, run.Warnings = res.FreedBytes, res.Warnings
		}
		recordRun(run)
	}
	for _, end := range w.ends {
		end()
	}
	for _, line := range res.Warnings {
		log.Printf("archive %s: %s", w.label, line)
	}
	return err
}

// told is what the job ends with when it went wrong. With several storages there is more
// than one that it can have been.
func (w *archiving) told(err error) string {
	if none, ok := errors.AsType[*archive.NoneError](err); ok {
		return sentences(w.not, cmp.Or(stillHere(w.src, none.Kept, none.Files), none.Error()))
	}
	if len(w.to) == 1 || w.at == archive.ThisPC || errors.Is(err, errCancelled) {
		return textOf(w.src.Name, err)
	}
	return fmt.Sprintf("%s, because of “%s”. %s", w.not, w.to[w.at].Name, capital(textOf(w.src.Name, err)))
}

// capital has what comes after another sentence begin like one. Some errors are no more
// than what restic said, and that does not.
func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// places names the storages, where there is more than one to name.
func (w *archiving) places() string {
	if len(w.to) == 1 {
		return ""
	}
	var names []string
	for _, s := range w.to {
		names = append(names, s.Name)
	}
	return named(names)
}

// done is what the job ends with when it went well: "Letters archived to “Here” and “USB” —
// 5 GiB freed".
func (w *archiving) done(what string, res *archive.Result) string {
	if in := w.places(); in != "" {
		what += " to " + in
	}
	return what + " — " + humanBytes(res.FreedBytes) + " freed"
}

// whyStillHere is whyGone for an archive that has deleted nothing yet.
func (a *App) whyStillHere(cfg *config.Config, name string, repo *restic.Repo, err error) error {
	err = a.whyGone(cfg, name, repo, err)
	if closed, ok := err.(*storage.ClosedError); ok {
		return archive.StillHere(closed)
	}
	return err
}

// noteLost is noteUnsound for what an archive found out before anything was deleted here.
func noteLost(repoName string, err error) {
	var lost *archive.LostError
	if !errors.As(err, &lost) {
		return
	}
	log.Printf("archive: %s has lost something: %v", repoName, lost.Found)
	noteDamage(repoName, text(lost.Found), []int{restic.PartOf(lost.Found.Error(), checkParts)}, restic.BrokenIn(lost.Found.Error()))
}

// noArchive is what keeps a resolved source from being archived, which is whatever keeps it
// out of any of the storages it goes to. in is the source as it is for that one, and why is
// "" where there is nothing. hurt is the storage that is unsound.
func noArchive(cfg *config.Config, hurt map[string]bool, src config.Source) (in config.Source, why string) {
	for _, in := range src.Each() {
		r, ok := cfg.Repo(in.Repo)
		switch {
		case ok && r.NeedsSheet():
			return in, needsSheet(r.Name)
		case ok && r.TakenBack != nil:
			return in, takenBack(r)
		case hurt[in.Repo]:
			return in, foundDamage(in.Repo)
		case keptBeside(cfg, in):
			its := "its backups"
			if len(src.Also) > 0 {
				its += " in “" + in.Repo + "”"
			}
			return in, its + " are on the same " + kindOf(in.Paths[0]) + ", so that would free next to nothing"
		}
	}
	return src, ""
}

// openAll opens the storages that a resolved source is archived to, which is every one that
// it goes to. Where one of them does not open, in is the source as it is for that one.
func openAll(cfg *config.Config, src config.Source) (to []archive.Storage, in config.Source, why string) {
	for _, in := range src.Each() {
		r, ok := cfg.Repo(in.Repo)
		if ok && r.External {
			return nil, in, src.Name + ": " + restic.ErrNoBackup.Error()
		}
		if ok && missingSecret(r) != "" {
			return nil, in, passwordMissing(r)
		}
		repo, err := openRepo(cfg, in.Repo)
		if err != nil && len(src.Also) > 0 {
			return nil, in, fmt.Sprintf("%s was not archived: it has to be in “%s” as well before anything is deleted here. %s",
				src.Name, in.Repo, capital(err.Error()))
		}
		if err != nil {
			return nil, in, err.Error()
		}
		to = append(to, archive.Storage{Name: in.Repo, Repo: repo})
	}
	return to, src, ""
}

// noAnswer looks whether every one of several storages is there to be asked, before the first
// of them is sent something, which can take hours. Where one is not, in is the source as it is
// for that one. One storage alone says so by itself.
func noAnswer(cfg *config.Config, src config.Source) (in config.Source, why string) {
	if len(src.Also) == 0 {
		return src, ""
	}
	for _, in := range src.Each() {
		if ok, why := reachable(cfg, in.Repo); !ok {
			return in, notWaiting(why)
		}
	}
	return src, ""
}

// notWaiting is a reason to wait for storage, for something that does not wait.
func notWaiting(why string) string {
	if rest, ok := strings.CutPrefix(why, waitingForNetwork); ok {
		return rest
	}
	return strings.TrimSuffix(strings.TrimPrefix(why, "waiting for "), toBePluggedIn) + " is not plugged in"
}
