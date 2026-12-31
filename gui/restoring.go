package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// An archived folder comes back, something chosen in Files is saved or put back, and so is a
// whole backup. What the window shows of a restore meanwhile, what it says in the end and what
// the history has of it is the same for all three, and so is what comes of storage that turns
// out to have lost something.

// What a restore is at while it reads files of this PC, of which it says little or nothing.
const (
	lookingHere = "looking at what is there already"
	comparing   = "comparing it with the backup"
)

// follow has the window show how far a restore is, which can take restic several runs. phase
// says what the next of them fetches, and that is what it is at whenever it does not read
// something here.
func follow(ctx context.Context) (phase func(string), emit func(restic.Event)) {
	fetching, now, lost := "", "", 0
	at := func(what string) {
		now = what
		runner.progress(ctx, func(s *JobState) { s.Phase = now })
	}
	phase = func(what string) {
		fetching = what
		at(what)
	}
	return phase, func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			if now == lookingHere && e.Writing {
				now = fetching
			}
			runner.progress(ctx, func(s *JobState) {
				s.Percent, s.BytesDone, s.Bytes = e.Percent, e.BytesDone, e.Bytes
				s.FilesDone, s.Files = e.FilesDone, e.Files
				s.Elapsed = e.Elapsed.Round(time.Second).String()
				s.Phase, s.Errors = now, lost
			})
		case restic.Fetching:
			if e.Again {
				at(lookingHere)
			} else {
				at(fetching)
			}
		case restic.ReadingBack:
			at(comparing)
		case restic.ErrorEvent:
			// Metadata failures leave every byte correct; counting them as errors would
			// report a good restore as damaged.
			if !restic.IsMetadataError(e.Message) {
				lost++
			}
		}
	}
}

// noteRestore writes down what came of restoring something from one storage. run says what and
// from where, and when it began.
func noteRestore(run history.Run, res *restore.Result, err error) {
	run.Action, run.Duration = history.ActionRestore, time.Since(run.Started)
	run.Outcome, run.ErrorMessage = classify(err, len(res.Lost)), text(err)
	run.Files, run.BytesTotal, run.Warnings = res.Files, res.Bytes, slices.Clone(res.Warnings)
	if res.Doubt != "" {
		run.Warnings = append(run.Warnings, res.Doubt)
	}
	if n := len(res.Lost); n > mostNamed {
		// The sentence below names the first few. Whoever looks for the rest looks here, and then
		// in the log, which the history sends them to when it has no room for all.
		const most = 1000
		for _, l := range res.Lost[:min(n, most)] {
			run.Warnings = append(run.Warnings, restic.LocalPath(l.Path)+" did not come back")
		}
		if n > most {
			run.Warnings = append(run.Warnings, fmt.Sprintf("nor did %d more", n-most))
		}
	}
	for _, w := range run.Warnings {
		log.Printf("restore %s: %s", run.SourceName, w)
	}
	if none, ok := errors.AsType[*restore.LostError](err); ok {
		run.ErrorMessage = "Nothing came back: " + lossOf(none.Lost, run.Repo) + "."
	} else if err == nil && len(res.Lost) > 0 {
		run.ErrorMessage = "Not everything came back: " + lossOf(res.Lost, run.Repo) + "."
	}
	recordRun(run)
	noteUnsound(run.Repo, run.SourceName, res.Unsound)
}

// noteUnsound writes down that storage turned out to have lost something, as the check of it
// would have. The next check begins with the part of the data that it was in.
func noteUnsound(repoName, of string, lost []restore.Lost) {
	if len(lost) == 0 {
		return
	}
	for _, l := range lost[:min(len(lost), maxLoggedDamage)] {
		log.Printf("restore %s: %s has lost something: %s: %s", of, repoName, l.Path, l.Why)
	}
	var broken []string
	for _, l := range lost {
		broken = append(broken, restic.BrokenIn(l.Why)...)
	}
	noteDamage(repoName, "Found by restoring "+of+": "+lossOf(lost, repoName)+".", restore.PartsOf(lost, checkParts), broken)
}

// noteDamage has storage count as one that failed its check, in these parts of its data. Home
// and Settings go by that, and such storage is not cleaned up, nor is anything deleted here
// because it is there. broken is the files of the storage that it is in, where that is known.
func noteDamage(repoName, found string, parts []int, broken []string) {
	recordRun(history.Run{
		Started: time.Now(), Action: history.ActionCheck,
		SourceID: "repo:" + repoName, SourceName: repoName, Repo: repoName, Part: parts[0], Also: parts[1:],
		Outcome: history.OutcomeFailed, ErrorMessage: found, Damaged: true, Broken: toNote(broken),
	})
}

// toNote is broken as the history keeps it, each file once. Of a drive that is going bad all over
// it keeps none: they are found again by reading, and the history is read many times a day.
func toNote(broken []string) []string {
	broken = slices.Clone(broken)
	slices.Sort(broken)
	if broken = slices.Compact(broken); len(broken) > 1000 {
		return nil
	}
	return broken
}

// sorted is the names of what was lost in storage, of what was not found in it just then, of
// what this PC did not take, and why it did not take the first of those.
func sorted(lost []restore.Lost) (damaged, missing, refused []string, why string) {
	for _, l := range lost {
		switch {
		case l.Moving:
			missing = append(missing, l.Name())
		case l.Unsound:
			damaged = append(damaged, l.Name())
		default:
			refused, why = append(refused, l.Name()), cmp.Or(why, l.Reason())
		}
	}
	return damaged, missing, refused, why
}

// lossOf says what did not come back, and why: "film 3.bin is damaged in “NAS”".
func lossOf(lost []restore.Lost, in ...string) string {
	damaged, missing, refused, why := sorted(lost)
	var parts []string
	if n := len(damaged); n > 0 {
		parts = append(parts, someOf(damaged)+plural(n, " is", " are")+" damaged in "+named(in))
	}
	if n := len(missing); n > 0 {
		parts = append(parts, someOf(missing)+plural(n, " was", " were")+" not found in "+named(in))
	}
	if len(refused) > 0 {
		parts = append(parts, someOf(refused)+" could not be written here: "+why)
	}
	return strings.Join(parts, ", and ")
}

// without is lossOf after what did come back: ", but not film 3.bin, which is damaged in “NAS”".
func without(lost []restore.Lost, in ...string) string {
	damaged, missing, refused, why := sorted(lost)
	var parts []string
	if n := len(damaged); n > 0 {
		parts = append(parts, someOf(damaged)+", which "+plural(n, "is", "are")+" damaged in "+named(in))
	}
	if n := len(missing); n > 0 {
		parts = append(parts, someOf(missing)+", which "+plural(n, "was", "were")+" not found in "+named(in))
	}
	if len(refused) > 0 {
		parts = append(parts, someOf(refused)+", which could not be written here: "+why)
	}
	if len(parts) == 0 {
		return ""
	}
	return ", but not " + strings.Join(parts, ", nor ")
}

// nothingFrom is text for a restore of name that brought nothing back from a storage.
func nothingFrom(name, repoName string, err error) string {
	none, ok := errors.AsType[*restore.LostError](err)
	switch {
	case !ok:
		return text(err)
	case none.Lost[0].Unsound && !none.Lost[0].Moving:
		return fmt.Sprintf("%s was not restored: what “%s” has of it is damaged", name, repoName)
	}
	return name + " was not restored: " + lossOf(none.Lost, repoName)
}

// elsewhere tells whoever did without something because storage has lost it which others have
// backups of the same, or is "" where none has. key is what that goes by in Files.
func elsewhere(cfg *config.Config, key string, lost []restore.Lost) string {
	if !slices.ContainsFunc(lost, func(l restore.Lost) bool { return l.Unsound }) {
		return ""
	}
	repoName, what, _ := strings.Cut(key, "/")
	hurt, in, name := unsound(cfg), []string(nil), ""
	for _, g := range files.snapshotGroups() {
		if g.Repo != repoName && g.Key == g.Repo+"/"+what && !hurt[g.Repo] {
			in, name = append(in, g.Repo), g.Name
		}
	}
	if len(in) == 0 {
		return ""
	}
	return fmt.Sprintf("%s %s backups of %s as well", named(in), plural(len(in), "has", "have"), name)
}

// sentences is what there is to say, in a row. A single one is left as it is.
func sentences(say ...string) string {
	say = slices.DeleteFunc(slices.Clone(say), func(s string) bool { return s == "" })
	if len(say) < 2 {
		return strings.Join(say, "")
	}
	for i := range say {
		say[i] = strings.TrimSuffix(say[i], ".")
	}
	return strings.Join(say, ". ") + "."
}

// bringing is an archived folder on its way back. What one storage turns out to have lost of it
// comes from the next one that it is archived in, as far as that can be opened now.
type bringing struct {
	a     *App
	src   config.Source   // resolved, and as it was when somebody asked for it
	first ArchiveCopyView // the backup that they were asked about
	opt   restore.FileOptions
	half  *underWay // what is written down of it meanwhile

	some  bool                // of it has come, or is known to be lost, and rest is
	rest  []string            // what is still to come then, as a backup calls it
	all   restore.FilesResult // what came of it altogether, with what is lost still
	asked []brought           // each storage that it was asked of, in turn
	shut  *ArchiveCopyView    // storage that may have the rest, and can't be opened now
	err   error               // why it was given up, whatever other storage there is

	// later is what had been archived after the folder, of which all was asked for. It is back if
	// nothing is lost in the end.
	later []laterBack
}

// laterBack is one of those, with what of it was lost in the storage that it came from, and did
// not come out of a later archive in another one either. The archive itself can have an older
// file of that name.
type laterBack struct {
	config.RestBack
	owed []string
}

// brought is what came of asking one storage.
type brought struct {
	repo    string
	files   int64
	damaged bool  // it has lost something of the folder
	err     error // why nothing at all came from there
	missing bool  // it did not find something of it, and may another time: see restore.Lost
	later   bool  // and it may do so another time
}

func (b *bringing) run(ctx context.Context) {
	phase, emit := follow(ctx)
	emit, b.opt.Fetching, b.opt.Wanted = b.half.heard(emit), b.half.fetching, b.half.wanted
	phase("from “" + b.first.Repo + "”")
	b.ask(ctx, b.first, emit)
	for b.err == nil && (!b.some || len(b.rest) > 0) {
		at, ok := b.next()
		if !ok {
			break
		}
		if b.came() {
			phase("the rest from “" + at.Repo + "”")
		} else {
			phase("from “" + at.Repo + "” instead")
		}
		b.ask(ctx, at, emit)
	}
	b.finish(ctx)
}

// came reports whether any storage gave back what was asked of it, or some of that.
func (b *bringing) came() bool {
	return slices.ContainsFunc(b.asked, func(got brought) bool { return got.err == nil })
}

// ask has one storage give back what is still to come.
func (b *bringing) ask(ctx context.Context, at ArchiveCopyView, emit func(restic.Event)) {
	run := history.Run{Started: time.Now(), Action: history.ActionRestore, SourceID: b.src.ID, SourceName: b.src.Name,
		Category: b.src.Category, Repo: at.Repo, SnapshotID: at.Snapshot}
	defer begin(run)()
	b.half.from(at.Repo)
	// Storage that stops answering is given up by itself, and the next one may have it.
	one, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	runner.ifStalled(ctx, stop)
	res, err := b.fetch(one, at, emit)
	runner.ifStalled(ctx, nil)
	noteRestore(run, &res.Result, err)
	b.take(at.Repo, res, err, ctx.Err() != nil)
}

// take has b go by what came of asking a storage, which somebody may have stopped.
func (b *bringing) take(repoName string, res *restore.FilesResult, err error, stopped bool) {
	was := b.all.Lost
	b.all.Add(res)
	got := brought{repo: repoName, files: res.Files, damaged: len(res.Unsound) > 0, err: err}
	none, nothing := errors.AsType[*restore.LostError](err)
	moving := func(l restore.Lost) bool { return l.Moving }
	got.missing = slices.ContainsFunc(res.Lost, moving) || nothing && slices.ContainsFunc(none.Lost, moving)
	_, refused := errors.AsType[restore.Refused](err)
	_, gaveUp := errors.AsType[restore.GaveUp](err)
	switch {
	case err != nil && stopped:
		b.err = err
	case gaveUp && !errors.Is(err, restore.ErrGone), refused && len(b.asked) == 0 && !got.damaged:
		b.err = err // this PC does not take it, wherever it comes from
	case err == nil, nothing, refused && len(res.Lost) > 0, len(was) > 0 && len(res.Absent) > 0:
		b.some = true
		b.all.Lost, b.rest = stillLost(was, res)
	default:
		b.all.Lost = was
		got.later = !restic.NoSuchBackup(err.Error())
	}
	b.asked = append(b.asked, got)
}

// stillLost is what is lost once another storage was asked for that, and what is to be asked of
// the next one. was is what the last one had lost.
func stillLost(was []restore.Lost, res *restore.FilesResult) (lost []restore.Lost, rest []string) {
	for _, l := range was {
		switch {
		case !l.Unsound: // this PC did not take it, so it was not asked for again
			lost = append(lost, l)
		case slices.Contains(res.Absent, l.Path):
			lost, rest = append(lost, l), append(rest, l.Path)
		}
	}
	for _, l := range res.Lost {
		if lost = append(lost, l); l.Unsound {
			rest = append(rest, l.Path)
		}
	}
	return lost, rest
}

func (b *bringing) fetch(ctx context.Context, at ArchiveCopyView, emit func(restic.Event)) (*restore.FilesResult, error) {
	none := &restore.FilesResult{}
	cfg, err := b.a.cfg()
	if err != nil {
		return none, err
	}
	repo, err := openRepo(cfg, at.Repo)
	if err != nil {
		return none, err
	}
	repo.Here = backTo(cfg, b.src)
	items := b.rest
	if !b.some {
		if items, err = b.folders(ctx, cfg, repo, at); err != nil {
			return none, b.a.whyGone(cfg, at.Repo, repo, err)
		}
	}
	res, err := b.withRest(ctx, cfg, repo, at, items, emit)
	return cmp.Or(res, none), b.a.whyGone(cfg, at.Repo, repo, err)
}

// withRest puts items back from the archive at, and what was archived after it of what had
// stayed here then; see restTag. That is newer than what the archive has by the same name, so
// it comes first, and nothing takes its place.
func (b *bringing) withRest(ctx context.Context, cfg *config.Config, repo *restic.Repo, at ArchiveCopyView, items []string,
	emit func(restic.Event)) (*restore.FilesResult, error) {
	rest, err := archivedSince(ctx, cfg, repo, at.Repo, b.src)
	if err != nil {
		return nil, err
	}
	all, had, opt := &restore.FilesResult{}, map[string]bool{}, b.opt // had is by where it belongs
	opt.Except = func(at string) bool { return had[strings.ToLower(at)] }
	for _, s := range rest {
		ask, in, names := items, map[string]bool{}, []string(nil)
		if !b.some {
			ask = rootsOf(cfg, s.Paths, b.src.Paths)
		}
		// Of a folder that has got other paths since, not all of this may be asked for.
		whole := !b.some && !slices.ContainsFunc(s.Paths, func(p string) bool { return !slices.Contains(ask, restic.TreePath(p)) })
		each := func(e restic.Entry) {
			if in[e.Path] {
				return
			}
			in[e.Path] = true
			if e.Type != "dir" && slices.ContainsFunc(ask, func(it string) bool { return config.Covers(restic.LocalPath(it), restic.LocalPath(e.Path)) }) {
				names = append(names, strings.ToLower(repo.Place(restic.LocalPath(e.Path))))
			}
		}
		if err := repo.WalkSnapshot(ctx, s.ID, each); err != nil {
			if ctx.Err() != nil || !restic.Damaged(err.Error()) && !restic.Unsound(err.Error()) {
				return all, err
			}
			// A folder of it can't be read. That is no reason to leave everything else where it is.
			log.Printf("restore: what was archived later in %s is damaged: %v", at.Repo, err)
			if err := withoutLost(ctx, repo, s.ID, ask, each); err != nil {
				return all, err
			}
			for _, it := range ask {
				in[it] = true // putting it back says which of it is lost
			}
		}
		if ask = slices.DeleteFunc(slices.Clone(ask), func(it string) bool { return !in[it] }); len(ask) == 0 {
			continue
		}
		res, err := restore.PutBack(ctx, repo, s.ID, ask, opt, emit)
		all.Add(res)
		_, lost := errors.AsType[*restore.LostError](err)
		_, refused := errors.AsType[restore.Refused](err)
		if err != nil && !lost && !refused {
			return all, err
		}
		gone := lostPaths(res)
		if b.some && !refused {
			for i := range b.later {
				b.later[i].owed = slices.DeleteFunc(b.later[i].owed, func(p string) bool {
					return in[p] && !slices.ContainsFunc(gone, func(l string) bool { return within(l, p) || within(p, l) })
				})
			}
		}
		if whole && !refused {
			is := laterBack{RestBack: config.RestBack{ID: s.ID, From: b.src.ArchivedAt}, owed: gone}
			// One that something was taken out of has the numbers of before that, which are those
			// of the whole one in other storage.
			if s.Summary != nil && !s.Partly() && !agreeable.cut(at.Repo)[s.Original] {
				is.Files, is.Bytes = s.Summary.TotalFiles, s.Summary.TotalBytes
			}
			b.later = append(b.later, is)
		}
		for _, name := range names {
			had[name] = true
		}
	}
	if len(rest) == 0 {
		return restore.PutBack(ctx, repo, at.Snapshot, items, b.opt, emit)
	}
	res, err := restore.PutBack(ctx, repo, at.Snapshot, items, opt, emit)
	if res != nil {
		res.Absent = slices.DeleteFunc(res.Absent, func(it string) bool { return opt.Except(repo.Place(restic.LocalPath(it))) })
	}
	all.Add(res)
	all.SnapshotID = at.Snapshot
	if _, lost := errors.AsType[*restore.LostError](err); lost && all.Created+all.Replaced+all.Renamed+all.Same+int64(all.Kept) > 0 {
		err = nil // the rest did come back, and what did not is in all.Lost
	}
	return all, err
}

// lostPaths is what a restore could not read, as a backup calls it.
func lostPaths(res *restore.FilesResult) (out []string) {
	if res != nil {
		for _, l := range res.Lost {
			out = append(out, l.Path)
		}
	}
	return out
}

// within reports whether a path in a backup is that of dir or of something in it.
func within(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// withoutLost calls each with what a backup has at and below items, folder by folder, and passes
// over a folder whose list is lost.
func withoutLost(ctx context.Context, repo *restic.Repo, snapshot string, items []string, each func(restic.Entry)) error {
	list := func(dir string) ([]restic.Entry, error) {
		in, err := repo.ListFolder(ctx, snapshot, dir)
		if err != nil && ctx.Err() == nil && (restic.Damaged(err.Error()) || restic.Unsound(err.Error())) {
			return nil, nil
		}
		return in, err
	}
	var visit func(e restic.Entry) error
	visit = func(e restic.Entry) error {
		each(e)
		if !e.IsDir() {
			return nil
		}
		in, err := list(e.Path)
		for _, e := range in {
			if err := visit(e); err != nil {
				return err
			}
		}
		return err
	}
	for _, it := range items {
		in, err := list(path.Dir(it))
		if err != nil {
			return err
		}
		for _, e := range in {
			if e.Path == it {
				if err := visit(e); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// folders is all of the folder, as the backup at calls it. Where nobody has seen that one on
// the list of what is stored, the storage is asked. That is only of use to a PC that has taken
// the place of another: any other has its folders where they were.
func (b *bringing) folders(ctx context.Context, cfg *config.Config, repo *restic.Repo, at ArchiveCopyView) ([]string, error) {
	if at.roots != nil {
		return at.roots, nil
	}
	var its []string
	if len(cfg.Moved) > 0 {
		snaps, err := ownSnapshots(ctx, cfg, repo, at.Repo, b.src.ID)
		if err != nil {
			return nil, err
		}
		for _, s := range snaps {
			if strings.HasPrefix(s.ID, at.Snapshot) {
				its = s.Paths
			}
		}
	}
	return rootsOf(cfg, its, b.src.Paths), nil
}

// next is the storage to go on with, and ok whether there is one: of those that were not asked
// yet, the one that bestCopy would take.
func (b *bringing) next() (at ArchiveCopyView, ok bool) {
	cfg, err := b.a.cfg()
	if err != nil {
		log.Printf("restore %s: where else it is archived: %v", b.src.Name, err)
		return at, false
	}
	src, ok := cfg.Source(b.src.ID)
	left := slices.DeleteFunc(src.ArchivedIn(), func(name string) bool {
		return slices.ContainsFunc(b.asked, func(got brought) bool { return got.repo == name })
	})
	if !ok || len(left) == 0 {
		return at, false
	}
	src.ArchiveSnapshot, src.Repo, src.Also = src.ArchiveIn(left[0]), left[0], left[1:]

	// What an older backup has may be older as well, and nobody has said that this will do.
	whole := func(c ArchiveCopyView) bool { return !c.Gone && !c.Fallback }
	at = bestCopy(cfg, src, nil)
	if at.Away != "" && whole(at) {
		shut := at
		b.shut = &shut
	}
	if at.Away != "" && at.Instead != nil {
		at = *at.Instead
	}
	return at, at.Away == "" && whole(at)
}

// finish ends the job. The folder counts as back on this PC if nothing more of it can come back.
func (b *bringing) finish(ctx context.Context) {
	more := b.shut != nil || slices.ContainsFunc(b.asked, func(got brought) bool { return got.later || got.missing })
	// Storage still has what this PC did not take. A virus scanner can be told to let a file be;
	// what is refused each time is refused as well when all the others are here already.
	refused := slices.ContainsFunc(b.all.Lost, func(l restore.Lost) bool { return !l.Unsound })
	kept := b.half.over(&b.all.Result, cmp.Or(b.err, b.asked[len(b.asked)-1].err))
	switch {
	case errors.Is(b.err, errCancelled):
		runner.cancelled(ctx, sentences(byThen("", &b.all), kept))
		return
	case b.err != nil:
		runner.finish(ctx, true, sentences(text(b.err), byThen("", &b.all), kept))
		return
	case !b.came():
		runner.finish(ctx, true, sentences(slices.Concat(b.nothing(), b.reasons(), []string{kept})...))
		return
	case len(b.rest) > 0 && more:
		again := "Restore it once more later"
		if b.shut != nil {
			again = "Restore it once more when “" + b.shut.Repo + "” can be opened"
		}
		runner.finish(ctx, true, sentences(slices.Concat(b.back(), b.reasons(), []string{kept, again, "Until then it stays archived"})...))
		return
	case b.all.Unreached: // a whole drive is no file that the folder can do without
		runner.finish(ctx, true, sentences(slices.Concat(b.back(), b.reasons(), []string{kept,
			b.src.Name + " stays archived for now, so it is not backed up", "Restore it once more when that drive can be written to"})...))
		return
	case refused && b.all.Created+b.all.Replaced+b.all.Renamed > 0:
		runner.finish(ctx, true, sentences(slices.Concat(b.back(), b.reasons(), []string{
			b.src.Name + " stays archived for now, so it is not backed up",
			"Restore it once more when that can be written. If it still can't be, the folder counts as back without it",
		})...))
		return
	}

	// The files are back either way; what can fail here is recording it. Discarding that error
	// left the source marked archived, so every backup of it was refused while the job bar said
	// "restored".
	err := b.a.updateCfg(func(c *config.Config) error {
		if _, ok := c.Source(b.src.ID); !ok {
			return nil // taken off the list meanwhile
		}
		return c.SetRestored(b.src.ID, b.restBack())
	})
	say := append(b.back(), b.notBrought())
	if len(b.all.Lost) == 0 || b.asked[0].damaged {
		say = append(say, b.others())
	}
	if len(b.all.Lost) > 0 {
		say = append(say, b.reasons()...)
	}
	if refused && err == nil {
		in := b.first.Repo
		if i := slices.IndexFunc(b.asked, func(got brought) bool { return !got.damaged && got.err == nil }); i >= 0 {
			in = b.asked[i].repo
		}
		say = append(say, b.src.Name+" is no longer archived all the same. What is missing is still in its backup of "+
			cmp.Or(b.first.When, humanTime(b.src.ArchivedAt))+" in “"+in+"”, and Files can save a copy of it somewhere else")
	}
	if err != nil {
		log.Printf("restore: %s is back but could not be recorded as restored: %v", b.src.Name, err)
		say = append(say, "Spareshelf could not save that it is no longer archived ("+err.Error()+
			"), so its backups stay off: check that Spareshelf's settings file can be written, then restore it again")
	}
	runner.finish(ctx, len(b.all.Lost) > 0, sentences(say...))
}

// restBack is what of the later archives is on this disk again. Where anything is lost, nobody
// knows which of them that was in.
func (b *bringing) restBack() []config.RestBack {
	if len(b.all.Lost) > 0 {
		return nil
	}
	var out []config.RestBack
	for _, l := range b.later {
		if len(l.owed) == 0 {
			l.To = time.Now()
			out = append(out, l.RestBack)
		}
	}
	return out
}

// notBrought says that other storage has something of the folder that was archived later, and that
// the one which it came back from does not have. Somebody can have deleted it there.
func (b *bringing) notBrought() string {
	is := config.Source{RestBack: b.restBack()}
	if len(is.RestBack) == 0 && len(b.all.Lost) > 0 {
		return "" // what is lost is said
	}
	var in []string
	for _, name := range b.src.ArchivedIn() {
		g := files.group(name + "/rest:" + b.src.ID)
		if g != nil && slices.ContainsFunc(g.Snaps, func(s groupSnap) bool {
			return !s.merged() && !s.Empty && s.Time.After(b.src.ArchivedAt) && !is.IsBack(s.ID, s.Original, s.Time, s.Files, s.Bytes)
		}) {
			in = append(in, name)
		}
	}
	if len(in) == 0 {
		return ""
	}
	return fmt.Sprintf("%s has more that was archived of it later, and that did not come back with this. Files shows it there as “%s — archived later”",
		capital(named(in)), b.src.Name)
}

// back says what came back and what did not.
func (b *bringing) back() []string {
	msg := cameBack(b.src.Name, "", &b.all)
	if b.first.Fallback {
		msg += ", from the backup of " + b.first.When + ", the last one there from before it was archived"
	}
	var in []string
	for _, got := range b.asked {
		if got.damaged || got.missing {
			in = append(in, got.repo)
		}
	}
	return []string{msg + without(b.all.Lost, in...), problems(&b.all)}
}

// others says what came from another storage than the one that it was asked of first, and why.
func (b *bringing) others() string {
	files, in := 0, []string(nil)
	for _, got := range b.asked[1:] {
		if got.files > 0 {
			files, in = files+int(got.files), append(in, got.repo)
		}
	}
	first := b.asked[0]
	switch {
	case files == 0:
		return ""
	case first.damaged:
		return fmt.Sprintf("%s came from %s, because %s damaged in “%s”",
			count(files, "file", "files"), named(in), plural(files, "it is", "they are"), first.repo)
	}
	return fmt.Sprintf("It came from %s, because “%s” did not give it back. Activity has the reason", named(in), first.repo)
}

// nothing says that none of it came back.
func (b *bringing) nothing() []string {
	if len(b.asked) == 1 {
		return []string{nothingFrom(b.src.Name, b.asked[0].repo, b.asked[0].err)}
	}
	say := []string{b.src.Name + " was not restored"}
	for _, got := range b.asked {
		if got.damaged {
			say = append(say, "What “"+got.repo+"” has of it is damaged")
		}
	}
	return say
}

// reasons is why storage gave nothing back although it is not known to be damaged.
func (b *bringing) reasons() []string {
	var say []string
	for _, got := range b.asked {
		if got.err != nil && !got.damaged && len(b.asked) > 1 {
			say = append(say, "From “"+got.repo+"” nothing came: "+text(got.err))
		}
	}
	if b.shut != nil {
		say = append(say, "“"+b.shut.Repo+"” has "+plural(max(len(b.all.Lost), 1), "it", "them")+
			" as well, but can't be opened right now: "+b.shut.Away)
	}
	return say
}
