package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/storage"
)

// StartArchiveSource stores a source remotely and frees the space it used.
//
// Available for any source, which is the point: a folder you want kept but
// not here is the ordinary case, not a special one.
//
// Like a backup, it reads the source again when the job starts. An archive
// deletes what it stored, so one run on paths or excludes changed while it
// waited would delete by rules nobody now holds.
//
// free is the skip patterns whose files are to go as well, which are in no
// backup: those that were named when that was asked. See archive.Options.Free.
func (a *App) StartArchiveSource(sourceID string, free []string) string {
	job := a.archiveJob(sourceID)
	if job.why != "" {
		return job.why
	}
	queuedAs := job.src
	return runner.enqueue("archive", queuedAs.Name, queuedAs.ID, func(ctx context.Context) {
		job := a.archiveJob(sourceID)
		if job.why == "" {
			if in, why := noAnswer(job.cfg, job.src); why != "" {
				job.src, job.why = in, fmt.Sprintf("%s was not archived: it has to be in “%s” as well before anything "+
					"is deleted here, and %s.", in.Name, in.Repo, why)
			}
		}
		switch {
		case job.skip != "":
			runner.finish(ctx, false, job.skip)
		case job.why != "":
			recordRun(history.Run{
				Started: time.Now(), Action: history.ActionOffload,
				SourceID: queuedAs.ID, SourceName: queuedAs.Name, Category: queuedAs.Category,
				Repo:    cmp.Or(job.src.Repo, queuedAs.Repo),
				Outcome: history.OutcomeFailed, ErrorMessage: job.why,
			})
			runner.finish(ctx, true, job.why)
		default:
			a.runArchive(ctx, job, free)
		}
	})
}

// archiveJob reads what archiving sourceID needs.
func (a *App) archiveJob(sourceID string) sourceJob {
	cfg, err := a.cfg()
	if err != nil {
		return sourceJob{why: err.Error()}
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		return sourceJob{why: config.ErrNoFolder.Error(),
			skip: "Not archived: the folder was taken off the list while its archive waited."}
	}
	if src.Archived {
		return sourceJob{src: src, why: src.Name + " is already archived",
			skip: src.Name + " was archived while this waited, so nothing more was done."}
	}
	if len(src.Paths) == 0 {
		return sourceJob{src: src, why: src.Name + " has no folder set, so there is nothing to archive",
			skip: src.Name + " was not archived: it no longer has a folder set."}
	}
	// restic.Repo refuses some of this too; saying so here means the refusal
	// arrives as an answer to the click rather than as a failed job.
	if in, why := noArchive(cfg, unsound(cfg), src); why != "" {
		return sourceJob{src: in, why: src.Name + " was not archived: " + why + "."}
	}
	if in := inside(cfg, src); len(in) > 0 {
		return sourceJob{src: src, why: fmt.Sprintf("%s was not archived, because everything in it goes, and %s in it is on the list by itself. "+
			"Free the space of that first, or stop backing it up by itself.", src.Name, named(in))}
	}
	to, in, why := openAll(cfg, src)
	if why != "" {
		return sourceJob{src: in, why: why}
	}
	return sourceJob{cfg: cfg, src: src, to: to}
}

// inside is the other folders on the list that lie in this one, by name. Archived with it they
// would be gone from here, and shown as missing ever after; and one that is to be in more
// storages than this one would not be in all of them.
//
// One that is archived itself has nothing here that could go.
func inside(cfg *config.Config, src config.Source) (names []string) {
	for _, other := range cfg.Sources {
		if other.ID == src.ID || other.Archived {
			continue
		}
		if slices.ContainsFunc(cfg.Resolve(other).Paths, func(p string) bool {
			return slices.ContainsFunc(src.Paths, func(root string) bool { return config.Covers(root, p) })
		}) {
			names = append(names, other.Name)
		}
	}
	return names
}

// runArchive is the archive itself.
func (a *App) runArchive(ctx context.Context, job sourceJob, free []string) {
	src := job.src
	w := &archiving{cfg: job.cfg, src: src, to: job.to, label: src.Name, not: src.Name + " was not archived", start: time.Now()}

	// In the job, not before it: the walk covers the whole source, and
	// the Archive button waited on it.
	runner.progress(ctx, func(s *JobState) { s.Phase = lookingForLinks })
	paths, followed, err := handed(ctx, job.cfg, src)
	// Cancelled while looking: nothing is stored or deleted yet.
	if err != nil {
		runner.finish(ctx, true, text(err))
		return
	}
	if err := unreached(followed); err != nil {
		runner.finish(ctx, true, w.told(w.over(a, nil, err)))
		return
	}

	marked := false
	res, err := archive.Run(ctx, w.to, paths, archive.Options{
		Tags:         append([]string{restic.ArchiveTag, "source=" + src.ID}, src.Tags...),
		Excludes:     src.Excludes,
		Free:         free,
		NotOnline:    src.SkipOnline,
		DeleteWithin: src.Paths,
		At:           w.next(ctx),
		Looking:      w.looking(ctx),
		// Recorded before anything is deleted, so that however the
		// deleting ends, the source says where its files went: Restore
		// can bring them back, deleting that snapshot warns that it is
		// the last copy, and backups stop rather than resuming on a
		// folder that is half gone. If this cannot be saved, nothing is
		// deleted.
		BeforeDelete: func(in []archive.Stored) error {
			if err := a.setArchived(src.ID, in...); err != nil {
				return err
			}
			marked = true
			return nil
		},
	}, w.heard(ctx))

	// Deleting stopped part way: some files are now only in the snapshots.
	// The source stays marked archived, which is what makes them
	// recoverable from the Sources screen.
	partial := w.partly(res, err)
	// Marked, then nothing removed after all: the folder is whole, and
	// calling it archived would stop it being backed up for no reason.
	if err != nil && marked && !partial {
		if uerr := a.setArchived(src.ID); uerr != nil {
			log.Printf("archive: %s is still marked archived as %s, though nothing was deleted: %v",
				src.Name, res.In[0].SnapshotID, uerr)
		}
	}
	err = w.over(a, res, err)

	if partial {
		in := cmp.Or(w.places(), named([]string{w.to[0].Name}))
		if errors.Is(err, errCancelled) {
			runner.cancelled(ctx, fmt.Sprintf("By then %s of it had been deleted here. %s in %s, and %s counts as archived now: Restore brings back what is gone",
				count(int(res.Deleted), "file", "files"), plural(int(res.Deleted), "It is", "They are"), in, src.Name))
			return
		}
		runner.finish(ctx, true, sentences(fmt.Sprintf("%s was only partly archived", src.Name), text(err),
			fmt.Sprintf("It counts as archived now, and every file that was deleted here is in %s: Restore brings them back", in)))
		return
	}
	if err != nil {
		runner.finish(ctx, true, w.told(err))
		return
	}

	msg := w.done(src.Name+" archived", res)
	if res.SkippedBytes > 0 {
		msg += fmt.Sprintf(" (including %s it skips, which is in no backup)", humanBytes(res.SkippedBytes))
	}
	// Skipped files were never stored, so they were never deleted unless that was
	// asked for. Saying so prevents "why is the folder still there".
	if res.LeftFiles > 0 {
		msg += fmt.Sprintf("; %s it skips (%s) left in place", count(int(res.LeftFiles), "file", "files"), humanBytes(res.LeftBytes))
	}
	if res.OnlineFiles > 0 {
		msg += fmt.Sprintf("; %s only online (%s) left as %s", count(int(res.OnlineFiles), "file that is", "files that are"),
			humanBytes(res.OnlineBytes), plural(int(res.OnlineFiles), "it is", "they are"))
	}
	if res.Keys > 0 {
		msg += "; " + count(int(res.Keys), "key of yours stays where it was", "keys of yours stay where they were")
	}
	left := stillHere(src, res.Kept, res.KeptFiles)
	if left != "" {
		left += ". While " + src.Name + " is archived, nothing in it is backed up. Once nothing uses what is left, " +
			"“Archive the rest” in its ⋯ menu stores that too, and frees its space"
	}
	runner.finish(ctx, false, sentences(msg, left))
}

// stillHere says which files an archive did not delete here, by their names in the folder,
// and why: 2 files are still here: “sub\notes.txt” (changed meanwhile) and … These are the
// ones the safety rule protects, and they are always worth naming.
func stillHere(src config.Source, kept []archive.Kept, files int64) string {
	if files == 0 {
		return ""
	}
	names := make([]string, len(kept))
	for i, k := range kept {
		names[i] = fmt.Sprintf("“%s” (%s)", inFolder(src.Paths, k.Path), k.Why)
	}
	return count(int(files), "file is", "files are") + " still here: " + firstOf(names, int(files))
}

// inFolder is a path as seen from the one of these folders that it is in.
func inFolder(roots []string, path string) string {
	for _, root := range roots {
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) && rel != "." {
			return rel
		}
	}
	return path
}

// setArchived marks a source as archived to these storages, or, given none, clears
// the mark.
func (a *App) setArchived(sourceID string, in ...archive.Stored) error {
	var to []config.ArchivedTo
	for _, s := range in {
		to = append(to, config.ArchivedTo{Repo: s.Storage, Snapshot: s.SnapshotID})
	}
	return a.updateCfg(func(c *config.Config) error { return c.SetArchived(sourceID, to...) })
}

// StartRestoreSource brings an archived source back to where it came from.
//
// It is put back the way the Files screen puts things back (restore.PutBack),
// after the same comparison with what is on disk (FilesRestoreCheck), so the
// question it asks is about files that are actually there. conflict says what
// happens to a file that is on disk and differs from the archive; the page
// offers "newer" first: what changed while it was archived, or since, exists
// nowhere else, since an archived source takes no backups.
//
// repoName is the storage it comes from, which the page has from ArchiveCopy, so
// that what is done is what was asked about. "" is the best of those it is in.
// What that one turns out to have lost comes from the others: see bringing. compared is as in
// FilesPutBack.
func (a *App) StartRestoreSource(sourceID, repoName, conflict string, compared int64) string {
	return a.restoreArchived(askedArchive{Source: sourceID, Repo: repoName, Conflict: conflictOf(conflict), Asked: comparedAt(compared)}, "")
}

// restoreArchived queues that. after is as in halfRestore, or "".
func (a *App) restoreArchived(ask askedArchive, after string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	repoName := ask.Repo
	src, ok := cfg.Source(ask.Source)
	if !ok {
		return config.ErrNoFolder.Error()
	}
	if !src.Archived {
		return src.Name + " is not archived, so there is nothing to bring back"
	}
	if len(src.ArchivedIn()) == 0 {
		return "Spareshelf has no note of the backup that " + src.Name + " was archived to. Look for it in Files, and restore it from there."
	}
	if repoName != "" && src.ArchiveIn(repoName) == "" {
		if ask.Last == "" || src.ArchiveIn(ask.Last) == "" {
			return fmt.Sprintf("%s was not archived to “%s”", src.Name, repoName)
		}
		repoName = "" // it was deleted there since, and was coming from another
	}
	var copyOf ArchiveCopyView
	if repoName != "" {
		copyOf = archiveCopy(cfg, src.In(repoName))
	} else {
		copyOf = bestCopy(cfg, src, nil)
	}
	if last := ask.Last; last != "" && last != copyOf.Repo && src.ArchiveIn(last) != "" && notAtHand(cfg, last) == "" {
		if c := archiveCopy(cfg, src.In(last)); !c.Gone && !c.Fallback {
			copyOf = c
		}
	}
	if _, err := openRepo(cfg, copyOf.Repo); err != nil {
		return err.Error()
	}
	if copyOf.Gone {
		return "the archive of " + src.Name + " is no longer in storage, and neither is any backup of it from before it was archived"
	}
	if len(src.Paths) == 0 {
		return src.Name + " has no folder to restore to"
	}
	opt := restore.FileOptions{
		Verify: cfg.Settings.VerifyRestores, Conflict: ask.Conflict, Asked: ask.Asked,
		Suffix: "from archive " + src.ArchivedAt.Local().Format("2006-01-02"),
	}
	return runner.enqueue("restore", src.Name, src.ID, func(ctx context.Context) {
		half := beginRestore(halfRestore{Name: src.Name, Repo: copyOf.Repo, After: after, JobID: src.ID, Archive: &ask})
		(&bringing{a: a, src: src, first: copyOf, opt: opt, half: half}).run(ctx)
	})
}

// StartBackingUpAgain takes a folder off the archived ones as it is on this PC now, without
// bringing anything back. That is for one whose files are here again some other way: its
// archive may be gone from storage, so that nothing is left to bring back. What was archived
// stays in storage, where no cleanup takes it.
func (a *App) StartBackingUpAgain(sourceID string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	src, ok := cfg.Source(sourceID)
	switch {
	case !ok:
		return config.ErrNoFolder.Error()
	case !src.Archived:
		return src.Name + " is not archived, so it is backed up as it is"
	case runner.holds("restore", sourceID):
		return src.Name + " is on its way back already"
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookWithin)
	defer cancel()
	if !coverage.HasMore(ctx, src.Paths, slices.Concat(src.LeftOut(), storage.Never(cfg))) {
		return src.Name + " has nothing in it here that could be backed up, so it stays archived"
	}
	if err := a.setArchived(sourceID); err != nil {
		return err.Error()
	}
	return ""
}

// whetherBack is what becomes of an archived folder when items of a backup of it are put back
// from Files: whether it counts as back on this PC, and is backed up again. ok is false where
// that is no question, because no such folder is archived here.
//
// It counts as back once all of it came out of its archive. An older backup only does where no
// storage has the archive any more: what was changed after that one is in the archive alone,
// and nobody would look for it there.
func whetherBack(cfg *config.Config, g *filesGroup, snapshotID string, items []string) (src config.Source, back, ok bool) {
	src, ok = sourceOf(cfg, g)
	if !ok || !src.Archived {
		return src, false, false
	}
	if !allOf(cfg, g, src, snapshotID, items) {
		return src, false, true
	}
	var left []ArchiveCopyView // what there is to bring it back from
	for _, name := range src.ArchivedIn() {
		if c := archiveCopy(cfg, src.In(name)); !c.Gone {
			left = append(left, c)
		}
	}
	this := slices.IndexFunc(left, func(c ArchiveCopyView) bool { return c.Repo == g.Repo && strings.HasPrefix(snapshotID, c.Snapshot) })
	switch {
	case g.Kind != "source" || addedTo(cfg, src):
		// What was archived later is not the folder, nor is the folder without that all of it.
	case len(left) == 0:
		back = true // so what Files has is all there is
	case this >= 0:
		back = !left[this].Fallback || !slices.ContainsFunc(left, func(c ArchiveCopyView) bool { return !c.Fallback })
	}
	return src, back, true
}

// allOf reports whether items are all that a backup has of a folder.
func allOf(cfg *config.Config, g *filesGroup, src config.Source, snapshotID string, items []string) bool {
	s, _ := g.snap(snapshotID)
	return !slices.ContainsFunc(rootsOf(cfg, s.Paths, src.Paths), func(root string) bool {
		at := restic.LocalPath(root)
		return !slices.ContainsFunc(items, func(it string) bool { return config.Covers(restic.LocalPath(it), at) })
	})
}

// addedTo reports whether something of an archived folder was archived after it, by the list of
// what is stored; see archivedSince.
func addedTo(cfg *config.Config, src config.Source) bool {
	return slices.ContainsFunc(src.Storages(), func(name string) bool {
		g := files.group(name + "/rest:" + src.ID)
		return g != nil && slices.ContainsFunc(g.Snaps, func(s groupSnap) bool { return !s.merged() && s.Time.After(src.ArchivedAt) })
	})
}

// archivable reports whether a source, as the configuration resolves it, could
// be archived right now, and why not when it cannot. Used to decide whether
// the action is offered at all. hurt is the storage that is unsound.
func archivable(cfg *config.Config, hurt map[string]bool, src config.Source) (bool, string) {
	switch {
	case src.Archived:
		return false, "already archived"
	case len(src.Paths) == 0:
		return false, "it has no folder set"
	case src.Repo == "":
		return false, config.ErrNoStorage.Error()
	}
	if _, why := noArchive(cfg, hurt, src); why != "" {
		return false, why
	}
	// Which is what they said last. An archive that is begun all the same asks them.
	for _, name := range src.Storages() {
		if r, _ := cfg.Repo(name); r.Stopped {
			return false, fmt.Sprintf("%s has stopped “%s”, so nothing more can be stored there for now", r.LentBy, name)
		}
	}
	return true, ""
}

// needsSheet is why nothing goes to somebody else's storage yet.
func needsSheet(repo string) string {
	return fmt.Sprintf("the recovery sheet for “%s” has not been saved yet", repo)
}

// foundDamage is why nothing is deleted here for being in storage.
//
// Something there is missing or spoiled that restic still has on its list, and what is on
// the list it takes for stored and does not send again. An archive looks which files the
// storage says it has, and reads none of them back.
func foundDamage(repo string) string {
	return fmt.Sprintf("some of what is in “%s” is damaged, so what is only there might not come back", repo)
}

// keptBeside is sameDrive, replaceable because a test has only one drive for
// both.
var keptBeside = sameDrive

// sameDrive reports whether a folder is on the very drive its backups go to, or
// on the same computer in the network. Archiving it would move its files from
// one folder there to another.
func sameDrive(cfg *config.Config, src config.Source) bool {
	r, ok := cfg.Repo(src.Repo)
	if !ok {
		return false
	}
	there := deviceOf(r)
	if r.Folder() != "" {
		at, err := storage.Find(r)
		if err != nil {
			return false
		}
		r.URL = at
		there = placed(r.Folder())
	}
	return len(src.Paths) > 0 && !slices.ContainsFunc(src.Paths, func(p string) bool { return placed(p) != there })
}

// ArchivePreview is what archiving would free, split by whether a restore
// could bring it back.
type ArchivePreview struct {
	SourceID string `json:"sourceId"`
	Name     string `json:"name"`
	// To is the storage it goes to, and is then only in.
	To []GoesTo `json:"to"`
	// Blocker is why it can't be archived right now, such as a drive that has to be plugged in
	// for it. It comes before the measuring, which can take minutes, and before any question.
	Blocker string `json:"blocker,omitempty"`
	// Stored is what will be backed up and then deleted — recoverable.
	StoredFiles int64 `json:"storedFiles"`
	StoredBytes int64 `json:"storedBytes"`
	// Excluded is what the folder skips, which is in no backup and cannot be
	// restored. LeftOut is the same by name, largest first: "build output and
	// caches" was the only thing the question about deleting it ever said, and
	// a folder of someone's own called build was in there too.
	ExcludedFiles int64     `json:"excludedFiles"`
	ExcludedBytes int64     `json:"excludedBytes"`
	LeftOut       []LeftOut `json:"leftOut"`
	// Linked is what lies in other folders, where links in this one lead. It is stored as
	// well, and stays where it is.
	LinkedFiles int64 `json:"linkedFiles"`
	LinkedBytes int64 `json:"linkedBytes"`
	// LinkedAlone is those of these folders that nothing backs up once this one is archived.
	LinkedAlone []string `json:"linkedAlone,omitempty"`
	// OneDrive is that it is in there, which deletes on every device what is deleted on one.
	OneDrive bool `json:"oneDrive"`
	// Online is what is only online. It is downloaded to be stored, and is part of Stored then,
	// or stays as it is where OnlineStays, and is in neither of the others.
	OnlineFiles int64 `json:"onlineFiles"`
	OnlineBytes int64 `json:"onlineBytes"`
	OnlineStays bool  `json:"onlineStays"`
	// Unreadable patterns mean this preview under-reports what would be freed.
	Unreadable []string `json:"unreadable,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// LeftOut is what a folder skips under one name. Pattern is what StartArchiveSource is given
// when that may go too.
type LeftOut struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Files   int64  `json:"files"`
	Bytes   int64  `json:"bytes"`
	// Ordinary is a name people give folders of their own, and System is what
	// Windows leaves in folders by itself; see config.Skip.
	Ordinary bool `json:"ordinary"`
	System   bool `json:"system"`
}

// PreviewArchive measures the folder before anything is confirmed.
//
// The two figures have to be separate because they mean different things: one
// is moving data to the storage, the other is deleting it outright. A single
// "frees 4.3 GiB" would hide which is which at the only moment it matters.
func (a *App) PreviewArchive(sourceID string) ArchivePreview {
	out := ArchivePreview{SourceID: sourceID, To: []GoesTo{}}
	cfg, err := a.cfg()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	rs, ok := cfg.Source(sourceID)
	if !ok {
		out.Error = config.ErrNoFolder.Error()
		return out
	}
	out.Name, out.To = rs.Name, goesTo(cfg, devicesOf(cfg), rs)
	if job := a.archiveJob(sourceID); job.why != "" {
		out.Blocker = job.why
		return out
	}

	paths, followed, err := handed(context.Background(), cfg, rs)
	if err == nil {
		err = unreached(followed)
	}
	if err != nil {
		out.Blocker = err.Error()
		return out
	}
	for _, l := range followed {
		if !slices.ContainsFunc(cfg.SourcesInRunOrder(), func(s config.Source) bool {
			return s.ID != rs.ID && slices.ContainsFunc(s.Paths, func(p string) bool { return config.Covers(p, l.Target) })
		}) {
			out.LinkedAlone = append(out.LinkedAlone, l.Target)
		}
	}

	out.measure(cfg, rs, paths)
	if rs.SkipOnline && out.OnlineFiles > 0 && out.StoredFiles == 0 {
		out.Blocker = "What is in " + rs.Name + " is only online, so it takes up no space here, and its backups leave it out."
	}
	return out
}

// measure adds up what archiving rs would store of paths, and what it leaves out.
func (out *ArchivePreview) measure(cfg *config.Config, rs config.Source, paths []string) {
	// With case counting, as it does to restic: a folder called Build is
	// stored although "build" is skipped.
	m := excludes.NewExact(rs.Excludes)
	out.Unreadable = m.Unknown
	// Keys stay where they are: one that is on USB only is in no other backup,
	// and one in a folder this skips is not among what may be deleted with it.
	never := (&restic.Repo{Never: storage.Never(cfg)}).Guarded(paths)
	guarded := (&restic.Repo{Aside: cfg.LeftoverGuards()}).Guarded(paths)

	out.OneDrive = slices.ContainsFunc(rs.Paths, storage.InOneDrive)
	out.OnlineStays = rs.SkipOnline
	left := map[string]*LeftOut{}
	for _, root := range paths {
		linked := !slices.ContainsFunc(rs.Paths, func(p string) bool { return config.Covers(p, root) })
		_ = filepath.Walk(root, func(p string, info os.FileInfo, werr error) error {
			if werr != nil || info.IsDir() || !info.Mode().IsRegular() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			by := m.Which(rel)
			switch is := online.Only(info); {
			case never(p) || restic.Staged(strings.ToLower(p)) || by != "" && (guarded(p) || linked):
			case by != "":
				out.ExcludedFiles++
				out.ExcludedBytes += info.Size()
				l := left[by]
				if l == nil {
					s, _ := config.SkipFor(by)
					l = &LeftOut{Name: skipOf(by).Name, Pattern: by, Ordinary: s.Ordinary, System: s.System}
					left[by] = l
				}
				l.Files++
				l.Bytes += info.Size()
			case is && rs.SkipOnline:
				if !linked {
					out.OnlineFiles++
					out.OnlineBytes += info.Size()
				}
			case linked:
				out.LinkedFiles++
				out.LinkedBytes += info.Size()
			default:
				if is {
					out.OnlineFiles++
					out.OnlineBytes += info.Size()
				}
				out.StoredFiles++
				out.StoredBytes += info.Size()
			}
			return nil
		})
	}
	for _, l := range left {
		out.LeftOut = append(out.LeftOut, *l)
	}
	slices.SortFunc(out.LeftOut, func(a, b LeftOut) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	})
}

// AgedTag marks an archive of a source's old files, as opposed to an archive
// of the whole source. Snapshots carrying it are not that source's backups —
// each holds only what one night moved off the disk — so they are kept out of
// its group and shown together as a group of their own.
const agedTagPrefix = "aged="

// queueAgeOut archives and removes the source's files that are old enough,
// once a backup of it has succeeded. Nothing to move is the usual case and is not
// worth a job, so the selection runs first and the job is queued only when it
// found something.
//
// The job selects them again. It can have waited for hours behind an upload, and
// it deletes what it stores.
func (a *App) queueAgeOut(sourceID string) {
	if ageOutWaits(sourceID, time.Now()) {
		return
	}
	queued, sel, why := a.aged(sourceID)
	if why != "" || len(sel) == 0 {
		return
	}
	var total int64
	for _, f := range sel {
		total += f.Size
	}
	name := queued.src.Name
	runner.enqueue("archive", queued.label, "aged:"+sourceID, func(ctx context.Context) {
		w, sel, why := a.aged(sourceID)
		switch {
		case why != "":
			runner.finish(ctx, false, fmt.Sprintf("The old recordings in %s stay here for now: %s.", name, strings.TrimSuffix(why, ".")))
			return
		case len(sel) == 0:
			runner.finish(ctx, false, "There are no old recordings in "+name+" any more, so nothing was archived.")
			return
		}
		res, err := archive.RunFiles(ctx, w.to, sel, archive.Options{
			Tags: []string{restic.ArchiveTag, agedTagPrefix + sourceID}, At: w.next(ctx),
		}, w.heard(ctx))
		partial := w.partly(res, err)
		if err = w.over(a, res, err); err == nil || partial {
			files.soon()
		}
		by := ""
		if partial {
			by = fmt.Sprintf("By then %s from %s had been archived and deleted here", count(int(res.Deleted), "old recording", "old recordings"), name)
		}
		switch {
		case errors.Is(err, errCancelled):
			runner.cancelled(ctx, by)
		case err != nil:
			runner.finish(ctx, true, sentences(w.told(err), by))
		default:
			runner.finish(ctx, false, sentences(w.done(count(int(res.Deleted), "old recording", "old recordings")+" from "+name+" archived", res),
				stillHere(w.src, res.Kept, res.KeptFiles)))
		}
	})
	log.Printf("age out %s: %d file(s), %s queued", name, len(sel), humanBytes(total))
}

// aged reads what moving a source's old files off the disk needs, from the settings
// and the folder as they are now: which files they are, and where they go, which is
// everywhere the folder goes. why is what keeps them here while there are any.
//
// Storage that is not there is nothing to complain about. A drive can be in a drawer
// for weeks, and they are moved when it is back.
func (a *App) aged(sourceID string) (w *archiving, sel []archive.Aged, why string) {
	cfg, err := a.cfg()
	if err != nil {
		return nil, nil, err.Error()
	}
	src, ok := cfg.Source(sourceID)
	if !ok || src.AgeOut == nil || src.AgeOut.Days <= 0 || len(src.AgeOut.Extensions) == 0 {
		return nil, nil, "it is not set to have them moved any more"
	}
	hurt := unsound(cfg)
	for _, in := range src.Each() {
		if why := cfg.BackupBlocker(in); why != "" {
			return nil, nil, why
		}
		if hurt[in.Repo] {
			return nil, nil, foundDamage(in.Repo)
		}
	}
	sel, err = archive.SelectAged(src.Paths, src.Excludes, src.AgeOut.Extensions,
		time.Duration(src.AgeOut.Days)*24*time.Hour, time.Now())
	if err != nil {
		log.Printf("age out %s: %v", src.Name, err)
		return nil, nil, err.Error()
	}
	if src.SkipOnline {
		sel = slices.DeleteFunc(sel, archive.Aged.Online)
	}
	if len(sel) == 0 {
		return nil, nil, ""
	}
	if _, why := noAnswer(cfg, src); why != "" {
		return nil, nil, why
	}
	to, _, why := openAll(cfg, src)
	if why != "" {
		log.Printf("age out %s: %s", src.Name, why)
		return nil, nil, why
	}
	label := fmt.Sprintf("%s recordings over %d days old", src.Name, src.AgeOut.Days)
	return &archiving{
		cfg: cfg, src: src, to: to, label: label, not: "The old recordings in " + src.Name + " were not archived",
		files: len(sel), start: time.Now(),
	}, sel, ""
}

// ageOutAgain is how long a folder's old files are left alone after moving them
// did not work out, or somebody stopped it. Every try reads all of them afresh, and
// it would come after every backup of the folder.
const ageOutAgain = 24 * time.Hour

func ageOutWaits(sourceID string, now time.Time) bool {
	runs, err := history.Default()
	if err != nil {
		return false
	}
	last, err := runs.LastBySource(history.ActionOffload)
	if err != nil {
		return false
	}
	run := last[sourceID]
	if run.Outcome != history.OutcomeFailed && run.Outcome != history.OutcomeCancelled {
		return false
	}
	since := now.Sub(run.Started.Add(run.Duration))
	return since >= 0 && since < ageOutAgain
}

// ArchiveCopyView is the backup an archived source would come back from, for
// the restore question. Rels are the source's folders as Files names them in
// that backup, so the question covers only what is put back.
type ArchiveCopyView struct {
	Repo string `json:"repo"` // the storage it is in
	// Key is the folder there, in Files. It is "" while that storage has not been read
	// since the archive was made: then nobody knows whether it is still in it.
	Key      string   `json:"key"`
	Snapshot string   `json:"snapshot"`
	When     string   `json:"when,omitempty"` // it was made
	Rels     []string `json:"rels"`
	// Fallback: the archive itself is not in this storage any more, and this is the last
	// backup there from before it.
	Fallback bool `json:"fallback"`
	// Gone: neither is.
	Gone bool `json:"gone"`
	// Partly: some of it could not be read any more, and was taken out so that the rest can be.
	Partly bool `json:"partly,omitempty"`
	// Damaged: some of what is in the storage is, so that some files may not come back.
	Damaged bool `json:"damaged,omitempty"`
	// Away is why the storage can't be asked for it now, such as "the drive BACKUP is not
	// plugged in". Instead is then the best of what can be.
	Away    string           `json:"away,omitempty"`
	Instead *ArchiveCopyView `json:"instead,omitempty"`

	roots []string // of the folder in that backup, if that is known; see rootsOf
}

// worse puts copies in the order in which to bring one back, the least first.
//
// What the archive holds and an older backup does not is lost for whoever takes that one, and
// nobody notices. That is worse than having to plug a drive in, or being told that some
// files could not be read.
func (c ArchiveCopyView) worse() int {
	return btoi(c.Gone)<<5 | btoi(c.Fallback)<<4 | btoi(c.Partly)<<3 | btoi(c.Damaged)<<2 | btoi(c.Away != "")<<1 | btoi(c.Key == "")
}

// ArchiveCopy is bestCopy for the question about bringing a folder back.
//
// Where it is in only one storage, the list of what is stored will do, unless that was read
// before the archive was made: whoever tried right away whether it comes back was told that
// it is no longer in storage. Nor will it where the archive was gone, for somebody may have put
// it back since. Where it is in several they are asked, because one that is
// switched off brings nothing back, and another can.
func (a *App) ArchiveCopy(sourceID string) ArchiveCopyView {
	files.waitListed(90 * time.Second)
	cfg, err := a.cfg()
	if err != nil {
		return ArchiveCopyView{}
	}
	src, ok := cfg.Source(sourceID)
	if !ok || !src.Archived || len(src.ArchivedIn()) == 0 {
		return ArchiveCopyView{}
	}
	names := src.ArchivedIn()
	if c := archiveCopy(cfg, src.In(names[0])); len(names) > 1 || c.Key == "" || c.Fallback {
		return bestCopy(cfg, src, askFor(cfg, src, names))
	}
	return bestCopy(cfg, src, nil)
}

// bestCopy is archiveCopy in the storage that a resolved source comes back from
// best, and where several are as good as each other, the nearest: a drive in this PC
// has it back in minutes, and the internet perhaps in a night. said is what they
// answered, if they were asked.
func bestCopy(cfg *config.Config, src config.Source, said map[string]answer) ArchiveCopyView {
	names, hurt, far := src.ArchivedIn(), unsound(cfg), farAway(cfg)
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(far(a), far(b)) })
	best, there := ArchiveCopyView{Repo: src.Repo, Gone: true}, ArchiveCopyView{Gone: true}
	for i, name := range names {
		now, asked := said[name]
		c := archiveCopy(cfg, src.In(name))
		if now.has != nil {
			c = copyIn(cfg, src.In(name), now.has)
		}
		c.Damaged = hurt[name]
		switch {
		case c.Gone:
		case asked:
			c.Away = now.why
		default:
			c.Away = notAtHand(cfg, name)
		}
		if i == 0 || c.worse() < best.worse() {
			best = c
		}
		if c.Away == "" && c.worse() < there.worse() {
			there = c
		}
		if best.worse() == 0 {
			break
		}
	}
	switch {
	case best.Away != "" && !there.Gone:
		best.Instead = &there
	case best.Away == noWord:
		// With nothing better, it is worth a try: it may only be slow.
		best.Away = ""
	}
	return best
}

// notAtHand is why nothing can be had from a storage right now, or "".
func notAtHand(cfg *config.Config, repoName string) string {
	if r, ok := cfg.Repo(repoName); ok {
		if secret := missingSecret(r); secret != "" {
			return "it needs its " + secret + ", which is set in Settings"
		}
	}
	if ok, why := reachable(cfg, repoName); !ok {
		return notWaiting(why)
	}
	return ""
}

// farAway puts storage in the order of how long it takes to get something back
// from it: a drive in this PC, then a computer at home, and then the rest. Each is
// asked once, because it can take a run of ssh to find out where a nickname leads.
func farAway(cfg *config.Config) func(repoName string) int {
	known := map[string]int{}
	return func(name string) int {
		far, asked := known[name]
		if !asked {
			r, _ := cfg.Repo(name)
			switch {
			case !storage.OverNetwork(r):
				far = 0
			case storage.Away(r):
				far = 2
			default:
				far = 1
			}
			known[name] = far
		}
		return far
	}
}

// archiveCopy finds the backup an archived source comes back from, in the storage
// that it is given for: the one it was archived to while storage still has it.
// When it does not (a snapshot removed by hand, or dropped by a repository
// repair) Restore used to stop at "that backup is no longer in storage" while
// Files still showed the folder. The newest backup from before it was archived
// holds the same files, give or take what changed in the minutes between:
// archiving backs the folder up and then removes what that backup holds. A backup
// from after it would hold only what was left on disk, which for an archived
// folder is none of it.
//
// Before the storage box has been listed there is nothing to check against,
// so the recorded snapshot is returned as it is. A list from before it was
// archived says nothing about the archive either.
func archiveCopy(cfg *config.Config, src config.Source) ArchiveCopyView {
	return copyIn(cfg, src, files.folder(src.Repo, src.ID))
}

// copyIn is archiveCopy, with g for what the storage has of the folder: nil is unknown.
func copyIn(cfg *config.Config, src config.Source, g *filesGroup) ArchiveCopyView {
	asRecorded := ArchiveCopyView{Repo: src.Repo, Snapshot: src.ArchiveSnapshot}
	if g == nil {
		return asRecorded
	}
	pick := func(s groupSnap, fallback bool) ArchiveCopyView {
		roots := rootsOf(cfg, s.Paths, src.Paths)
		return ArchiveCopyView{Repo: src.Repo, Key: g.Key, Snapshot: s.ID, When: humanTime(s.Time),
			Rels: relsOf(s.Paths, roots), Fallback: fallback, Partly: s.Partly, roots: roots}
	}
	if s, ok := g.snap(src.ArchiveSnapshot); ok {
		return pick(s, false)
	}
	if !g.Read.After(src.ArchivedAt) {
		return asRecorded
	}
	var best groupSnap
	for _, s := range g.Snaps {
		if s.merged() || s.Empty || src.ArchivedAt.IsZero() || s.Time.After(src.ArchivedAt) {
			continue
		}
		if best.ID == "" || s.Time.After(best.Time) {
			best = s
		}
	}
	if best.ID == "" {
		return ArchiveCopyView{Repo: src.Repo, Gone: true}
	}
	return pick(best, true)
}

// placeOf is where on this PC a folder belongs that a backup is of. This PC may have taken the
// place of another since that one was made, which had its folders somewhere else.
func placeOf(cfg *config.Config, root string) string {
	return cfg.Here(restic.LocalPath(restic.SnapshotPath(root)))
}

// placesOf is placeOf each of them.
func placesOf(cfg *config.Config, roots []string) []string {
	out := make([]string, len(roots))
	for i, root := range roots {
		out[i] = placeOf(cfg, root)
	}
	return out
}

// rootsOf is what restic calls the folders at paths in a backup of roots: by where they were
// when that was made. One that it is not of goes by where it is now.
func rootsOf(cfg *config.Config, roots, paths []string) []string {
	var out []string
	for _, p := range paths {
		in := func(place func(string) string) (found bool) {
			for _, root := range roots {
				if restic.OfFolder([]string{place(root)}, []string{p}) {
					out, found = append(out, restic.TreePath(root)), true
				}
			}
			return found
		}
		if !in(func(root string) string { return placeOf(cfg, root) }) &&
			!in(func(root string) string { return cfg.MovedTo(restic.LocalPath(restic.SnapshotPath(root))) }) {
			out = append(out, restic.TreePath(p))
		}
	}
	return out
}

// backTo is where what a backup has of src goes back to. That is cfg.Here, and that takes what
// is in a folder on the list for this PC's own: with all of the user's folder on it, that is
// also where the other PC had its documents, and here they are somewhere else. The folder that
// is brought back is known, so what belongs in there goes in there.
func backTo(cfg *config.Config, src config.Source) func(string) string {
	return func(path string) string {
		at, moved := cfg.Here(path), cfg.MovedTo(path)
		in := func(at string) bool {
			return slices.ContainsFunc(src.Paths, func(p string) bool { return config.Covers(p, at) })
		}
		if !in(at) && in(moved) {
			return moved
		}
		return at
	}
}

// relsOf names each of a source's folders, by rootsOf, as Files shows it inside
// a backup of roots: "" when the backup has one root, otherwise that root's
// name. A folder the backup does not hold is left out; with none left, the
// whole backup ("") is what there is.
func relsOf(roots, folders []string) []string {
	l := catalog.NewLayout(roots)
	if l.Flat {
		return []string{""}
	}
	var rels []string
	for _, f := range folders {
		want := strings.TrimRight(f, "/")
		for i, r := range l.Roots {
			if strings.EqualFold(r, want) {
				rels = append(rels, l.Names[i])
			}
		}
	}
	if len(rels) == 0 {
		return []string{""}
	}
	return rels
}

// LostArchive is an archived folder whose archive is gone from storage that it was moved to.
// That is over once it is there again, and once the folder is backed up again or off the list.
// Deleting the last of it here has the folder archived no more: see afterDelete.
type LostArchive struct {
	ID   string     `json:"id"`
	Name string     `json:"name"`
	From []LostFrom `json:"from"`
	// In is the storage that has it still, as far as anyone knows.
	In []string `json:"in"`
}

// LostFrom is one that has it no longer. When is of an older backup there that the folder can
// be brought back from instead, if there is one. Moved is that the storage was somewhere else
// when it was archived, and may have the archive there.
type LostFrom struct {
	Repo  string `json:"repo"`
	When  string `json:"when,omitempty"`
	Moved bool   `json:"moved,omitempty"`
}

// all reports that nothing is left of a folder that it could be brought back from.
func (l LostArchive) all() bool {
	return len(l.In) == 0 && !slices.ContainsFunc(l.From, func(f LostFrom) bool { return f.When != "" })
}

// trouble is that for whoever is told of it away from Home.
func (l LostArchive) trouble() trouble {
	var from []string
	for _, f := range l.From {
		from = append(from, f.Repo)
	}
	text := fmt.Sprintf("The archive of %s is not in %s any more", l.Name, named(from))
	switch {
	case l.all():
		return trouble{text: text + ", and neither is an older backup of it"}
	case len(l.In) > 0:
		return trouble{note: true, text: text + ". It is still in " + named(l.In)}
	}
	return trouble{note: true, text: text + ". What is left of it is an older backup"}
}

// older is the storage of these that has an older backup of the folder instead.
func (l LostArchive) older() []string {
	var out []string
	for _, f := range l.From {
		if f.When != "" {
			out = append(out, f.Repo)
		}
	}
	return out
}

// lostOf is what of a folder's archives is lost, by its ID; it is without any if nothing is.
func lostOf(lost []LostArchive, id string) LostArchive {
	i := slices.IndexFunc(lost, func(l LostArchive) bool { return l.ID == id })
	if i < 0 {
		return LostArchive{}
	}
	return lost[i]
}

// onlyThere is the archived folders that come back from repoName and from nowhere else, so
// that it must not go. The settings alone do not tell: they name each storage that a folder was
// archived to, whether it still has the archive or not. So whoever gave up the one that did was
// told that the folder stays archived in the other.
func onlyThere(cfg *config.Config, lost []LostArchive, repoName string) []config.Source {
	var out []config.Source
	for _, s := range cfg.Sources {
		src := cfg.Resolve(s)
		if !src.Archived || !src.GoesTo(repoName) {
			continue
		}
		has := src.ArchiveKept()
		if l := lostOf(lost, src.ID); l.all() && l.ID != "" {
			continue // nothing of it is left there either
		} else if l.ID != "" {
			if has = l.In; len(has) == 0 {
				has = l.older()
			}
			if !slices.Contains(has, repoName) {
				continue
			}
		}
		// Where it was being deleted, nobody knows yet what is left.
		if !slices.ContainsFunc(has, func(name string) bool { return name != repoName && !src.ArchiveLeaves(name) }) {
			out = append(out, src)
		}
	}
	return out
}

// hasArchive reports whether storage has the archive of a resolved source still, by the list of
// what is stored. One that goes by the name of another PC since is not lost.
func hasArchive(cfg *config.Config, src config.Source, repoName string) bool {
	c := archiveCopy(cfg, src.In(repoName))
	return !c.Gone && !c.Fallback || files.isListed(repoName, src.ArchiveIn(repoName))
}

// vanished is the folders whose only archive is gone from repoName without Spareshelf having
// deleted it. has says whether an archive is still there.
//
// Mostly it is the backup that is gone, and not yet the files in it: those go with the next
// cleanup. Until then the folder can be had back, by whoever has the NAS put back what it kept.
func vanished(cfg *config.Config, repoName string, has func(src config.Source) bool) []string {
	r, _ := cfg.Repo(repoName)
	var out []string
	for _, s := range cfg.Sources {
		src := cfg.Resolve(s)
		if !src.Archived || src.ArchiveIn(repoName) == "" || src.ArchiveDropped(repoName) || src.ArchiveLeaves(repoName) ||
			r.MovedAt.After(src.ArchivedAt) || has(src) {
			continue
		}
		if !slices.ContainsFunc(src.ArchivedIn(), func(name string) bool { return name != repoName && hasArchive(cfg, src, name) }) {
			out = append(out, src.Name)
		}
	}
	return out
}

// vanishedFrom is vanished by the list of what is stored.
func vanishedFrom(cfg *config.Config, repoName string) []string {
	return vanished(cfg, repoName, func(src config.Source) bool { return hasArchive(cfg, src, repoName) })
}

// wouldFinish is why storage is not cleaned up that the archives of these are gone from. Each
// way out of it is on Home, where the folder is said to be lost.
func wouldFinish(names []string) string {
	return fmt.Sprintf("the %s of %s %s gone from it, and what is left there of the files would go for good. "+
		"Put %s back, or take %s off the list", plural(len(names), "archive", "archives"), named(names),
		plural(len(names), "is", "are"), plural(len(names), "it", "them"), plural(len(names), "the folder", "those folders"))
}

// lostArchives is every one of them, by the list of what is stored.
func lostArchives(cfg *config.Config) []LostArchive {
	out := []LostArchive{}
	for _, s := range cfg.Sources {
		src := cfg.Resolve(s)
		if !src.Archived {
			continue
		}
		l := LostArchive{ID: src.ID, Name: src.Name, From: []LostFrom{}, In: []string{}}
		var older []LostFrom
		for _, name := range src.ArchivedIn() {
			if hasArchive(cfg, src, name) {
				l.In = append(l.In, name)
				continue
			}
			old := archiveCopy(cfg, src.In(name))
			if leaves := src.ArchiveLeaves(name); leaves || src.ArchiveDropped(name) && !old.Gone {
				if !old.Gone {
					older = append(older, LostFrom{Repo: name, When: old.When})
				}
				continue // somebody had it deleted, and was told what is left
			}
			r, _ := cfg.Repo(name)
			l.From = append(l.From, LostFrom{Repo: name, When: old.When, Moved: r.MovedAt.After(src.ArchivedAt)})
		}
		if len(l.From) > 0 {
			if len(l.In) == 0 { // so that older one is what there is
				l.From = append(l.From, older...)
			}
			out = append(out, l)
		}
	}
	return out
}

// tellArchives has every page and the monitor hear of it when the archives that are lost, by
// the list, are others than they were.
func (m *filesMgr) tellArchives() {
	if m.app == nil {
		return
	}
	cfg, err := m.app.cfg()
	if err != nil {
		return // the scheduler shows this
	}
	now := lostArchives(cfg)
	m.mu.Lock()
	same := len(now) == 0 && len(m.lost) == 0 || reflect.DeepEqual(now, m.lost)
	m.lost = now
	m.mu.Unlock()
	if !same {
		learned()
		beat.poke()
	}
}

// missingArchives names each archived source in repoName whose archive is not in what that
// has, and says where its files can still come from.
func missingArchives(cfg *config.Config, repoName string, has contents) []string {
	var out []string
	for _, src := range cfg.Sources {
		if !src.Archived {
			continue
		}
		rs := cfg.Resolve(src)
		in := rs.In(repoName)
		if !rs.GoesTo(repoName) || in.ArchiveSnapshot == "" || rs.ArchiveDropped(repoName) || rs.ArchiveLeaves(repoName) || has.has(in.ArchiveSnapshot) {
			continue
		}
		msg := fmt.Sprintf("the archive of %s (backup %s) is no longer in it", src.Name, short(in.ArchiveSnapshot))
		others := slices.DeleteFunc(rs.ArchivedIn(), func(name string) bool { return name == repoName || !hasArchive(cfg, rs, name) })
		if len(others) > 0 {
			msg += "; it was archived to " + named(others) + " as well, and Restore brings it back from there"
		} else if c := copyIn(cfg, in, has.folder(repoName, src.ID)); c.Fallback {
			msg += fmt.Sprintf("; Restore brings it back from the backup of %s", c.When)
		} else if c.Gone {
			msg += ", and no backup of it from before it was archived is either"
		}
		out = append(out, msg)
	}
	return out
}
