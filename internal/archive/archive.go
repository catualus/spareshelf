// Package archive stores a folder remotely and then frees the local space.
//
// This is the other half of the product. Backing up answers "if I lose this,
// can I get it back"; archiving answers "I want this kept but not here", for
// any folder.
//
// The safety rule is the whole design: **nothing is deleted that is not
// demonstrably in the snapshot.** The delete list is not computed from a local
// walk and then checked against the backup; it is derived *from the snapshot
// itself*, so a file that failed to upload is a file that cannot be deleted.
//
// A folder that goes to several storages is archived to all of them, and then
// the rule is about each: nothing is deleted that is not demonstrably in every
// one, as it is on disk. Whoever wants two backups of a folder wants them most
// when it is not here any more, so one storage that is missing, or full, keeps
// the folder here.
//
// The rule has exactly one exception, and it is why Options.Free exists. Files
// an exclude pattern matched are also not in the snapshot, and treating them
// the same way made "free the space" free almost none of it: archiving a web
// project stored the 300 files of source and left 14,000 files of node_modules
// behind, so the folder became unusable while still occupying the disk it was
// meant to give back. Those files were declared disposable when the pattern was
// written, so on request they go too.
//
// The distinction is precise and it is the load-bearing part: a file is deleted
// as excluded only if a pattern demonstrably matches it, and only a pattern that
// somebody was asked about. A file missing from the snapshot for any other
// reason — it appeared mid-run, it failed to upload, a pattern this code cannot
// interpret covered it, it is one of the key vault's — is kept, counted and
// reported, under every option.
package archive

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/restic"
)

// Storage is one that an archive goes to.
type Storage struct {
	Name string
	Repo *restic.Repo
}

// Stored is what one storage has of an archive.
type Stored struct {
	Storage    string
	SnapshotID string
	// Files and Bytes are what the snapshot holds, read back from it.
	Files int64
	Bytes int64
}

// Result is what an archive run stored and freed.
type Result struct {
	// In is what the storages have, in the order they were given in. When a run
	// fails, it is what had come that far.
	In []Stored
	// FreedBytes is what was actually removed from disk. Of a file with several
	// names, that is nothing until the last of them goes.
	FreedBytes int64
	// Deleted counts the stored files removed from disk. When a run fails with
	// it above zero, those files are in each of In and nowhere else.
	Deleted int64
	// SkippedFiles counts the files removed that an exclude pattern matched, which
	// are in no snapshot, and SkippedBytes is what part of FreedBytes they were.
	// LeftFiles and LeftBytes are the ones that are still here.
	SkippedFiles int64
	SkippedBytes int64
	LeftFiles    int64
	LeftBytes    int64
	// KeptFiles counts the files still here that no exclude matched, and Kept is
	// the first few of them. These are never deleted under any option — a file
	// that appeared while the backup ran is not disposable just because it missed
	// the snapshot.
	KeptFiles int64
	Kept      []Kept
	// Keys counts the files still here that are the key vault's, and in no snapshot.
	Keys int64
	// OnlineFiles and OnlineBytes are what is still here by its name alone, being only online;
	// see Options.NotOnline.
	OnlineFiles int64
	OnlineBytes int64
	Warnings    []string
}

// Options controls one archive run.
type Options struct {
	Tags     []string
	Excludes []string
	// Free is the exclude patterns whose files are deleted as well.
	//
	// Without them, archiving a folder that is mostly build output frees the
	// small part and leaves the large one: the folder becomes unusable while
	// still occupying the disk it was meant to give back. Those files were
	// declared disposable when the pattern was written, so when the request is
	// specifically "free the space", honouring that is the point.
	//
	// It has to be asked for, because these files are in no snapshot. Deleting
	// them cannot be undone by a restore. And it is the patterns that somebody
	// was asked about, not a yes to whatever is in Excludes by the time it runs:
	// an archive can wait for hours, and what was ticked as skipped meanwhile
	// went on a yes that had been given to something else. One that is not in
	// Excludes any more counts for nothing.
	Free []string
	// NotOnline leaves what is only online where it is, and out of the snapshot. It takes up no
	// space here. To store it is to download it first, and to delete it, to delete it there.
	NotOnline bool
	// DeleteWithin limits deletion to files under these folders. paths can
	// include the targets of links inside the source, which are backed up
	// with it; a junction to D:\Code must not make archiving Documents delete
	// D:\Code. Empty means paths themselves.
	DeleteWithin []string
	// At is told what comes next, and may be nil: the storage that is about to
	// be sent the files, or to be asked whether it has all of them, by its place
	// in the list, and ThisPC once nothing is left but to delete them. What goes
	// wrong after that is wrong there.
	At func(i int)
	// Looking is told when the folders here are about to be looked through, which
	// comes before they are stored in each storage, and when that is done. It may be
	// nil. In a large folder it takes minutes, with nothing to show for it meanwhile.
	Looking func(on bool)
	// BeforeDelete is called with what every storage has, once, immediately
	// before the first file is removed; an error from it stops the run with
	// nothing deleted. It is where the caller records where the files are
	// going, while that can still fail harmlessly. Recording it afterwards
	// left nothing behind when deleting failed part way: the files already
	// removed were in a snapshot whose ID only the run log held, the source
	// was not marked archived so Restore refused it, and backing up resumed
	// on the half-emptied folder.
	BeforeDelete func(in []Stored) error
}

// ThisPC is what Options.At is told when the storages are done.
const ThisPC = -1

func (o Options) at(i int) {
	if o.At != nil {
		o.At(i)
	}
}

func (o Options) looking(on bool) {
	if o.Looking != nil {
		o.Looking(on)
	}
}

// storedFile is a file in a snapshot, with its size and modification time,
// so a file is deleted only when the snapshot holds the very version that is
// here — not merely a file by that name. A file rewritten between the scan and
// the backup was stored as it was then, which may not be what is on disk by the
// time it would be deleted.
type storedFile struct {
	size  int64
	mtime time.Time
}

// held is what one storage has of the folder, and what was on disk when it was
// sent there.
type held struct {
	Stored
	local  map[string]localFile
	stored map[string]storedFile
}

// Run backs up the given paths to each storage, verifies each snapshot, then
// deletes exactly what all of them hold.
func Run(
	ctx context.Context, to []Storage, paths []string, opt Options,
	emit func(restic.Event),
) (*Result, error) {
	if len(paths) == 0 || len(to) == 0 {
		return nil, fmt.Errorf("nothing to archive")
	}
	if err := allHere(paths); err != nil {
		return nil, err
	}

	res := &Result{}
	all := make([]*held, 0, len(to))
	for i, s := range to {
		opt.at(i)
		h, err := store(ctx, s, paths, opt, emit)
		if h != nil {
			res.In = append(res.In, h.Stored)
		}
		if err != nil {
			return res, err
		}
		// While that took hours, one of the folders can have gone with the drive it is on.
		// What was stored since is without it, and would count as all there is.
		if err := allHere(paths); err != nil {
			return res, err
		}
		all = append(all, h)
	}

	// What is on disk, by what the storages have of it. It is as the last of
	// them found it: storing in the ones before can have taken hours, and a file
	// that went meanwhile is no longer here to delete.
	//
	// Every storage has it as it is here: it may go. An exclude pattern matched
	// it, and no storage has it: it goes where the person was asked about that
	// very pattern and said that what it matches is disposable, which is what
	// makes "free the space" free the space, and stays where they were not.
	// Anything else should have been stored and was not, or was stored as it is
	// no longer, and it survives regardless of what was asked.
	//
	// Case counts, as it does to restic. Ignoring it took a file in "Build"
	// that restic could not read for one that "build" had skipped.
	//
	// A key the vault looks after is never disposable, wherever it lies: a
	// signing key in "build" may be the only one there is.
	scope := opt.DeleteWithin
	if len(scope) == 0 {
		scope = paths
	}
	guards := make([]func(string) bool, 0, len(to))
	for _, s := range to {
		guards = append(guards, s.Repo.Guarded(paths))
	}
	key := func(p string) bool {
		return slices.ContainsFunc(guards, func(guarded func(string) bool) bool { return guarded(p) })
	}
	matches := func(m *excludes.Matcher) func(localFile) bool {
		return func(f localFile) bool {
			rel, err := filepath.Rel(f.root, f.path)
			return err == nil && m.Match(rel)
		}
	}
	m := excludes.NewExact(opt.Excludes)
	byName := matches(m)
	skips := func(f localFile) bool { return byName(f) || restic.Staged(strings.ToLower(f.path)) }
	free := matches(excludes.NewExact(slices.DeleteFunc(slices.Clone(opt.Free), func(p string) bool {
		return !slices.Contains(opt.Excludes, p)
	})))
	var deletable, disposable []localFile
	stay := map[string]string{} // and why
	outside := 0
	here := all[len(all)-1].local
	for _, name := range slices.Sorted(maps.Keys(here)) { // in order, so two runs over the same tree go the same way
		f := here[name]
		in, same, late := 0, true, false
		for _, h := range all {
			was, walked := h.local[name]
			if s, ok := h.stored[name]; ok {
				in++
				same = same && s.size == f.size && s.mtime.Equal(f.mtime) && was.mark.same(f.mark)
			}
			late = late || !walked
		}
		switch {
		case !within(f.path, scope):
			if in == len(all) {
				outside++
			}
		case in == 0 && key(f.path): // which is what will be said of it
		case in == 0 && skips(f):
			if free(f) {
				disposable = append(disposable, f)
			}
		case in == 0 && opt.NotOnline && f.online:
		case in == len(all) && same:
			deletable = append(deletable, f)
		case late:
			stay[f.path] = came
		case in < len(all):
			stay[f.path] = notStored
		default:
			// Stored, but not as it is here: it changed in between. Kept, like
			// a file that changes after the backup.
			stay[f.path] = changed
		}
	}
	if outside > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s stored but left on disk, being reached through links to other folders",
			count(outside, "file was", "files were")))
	}
	if !m.Interpreted() {
		res.Warnings = append(res.Warnings, "Not everything that is to be left out could be told from its name, so whatever "+
			"these patterns match was left on disk: "+strings.Join(m.Unknown, ", "))
	}

	inScope := slices.DeleteFunc(slices.Clone(paths), func(root string) bool { return !within(root, scope) })
	d := newDeleting(res, slices.Concat(deletable, disposable))
	d.notOnline = opt.NotOnline
	for p, why := range stay {
		d.keep(p, why)
	}
	// none is the end of a run that deleted nothing. It counted as an archive, and what was
	// still here was never backed up again.
	none := func() error {
		d.lookBack(inScope, skips, key)
		res.warn()
		return &NoneError{Kept: res.Kept, Files: res.KeptFiles, Outside: outside}
	}
	if len(deletable) == 0 {
		return res, none()
	}

	if err := confirm(ctx, to, opt, emit); err != nil {
		return res, err
	}
	// Storing it can have taken hours, and asking every storage some more. A drive that was
	// pulled out meanwhile counted as emptied: "archived, 300 GB freed", with every file still on it.
	if err := allHere(paths); err != nil {
		return res, err
	}
	if opt.BeforeDelete != nil {
		if err := opt.BeforeDelete(res.In); err != nil {
			return res, &restic.SaidError{Says: "stored as " + short(res.In[0].SnapshotID) +
				", but nothing was deleted, because that could not be written down", Err: err}
		}
	}

	for _, f := range deletable {
		if err := d.stored(ctx, f); err != nil {
			return res, err
		}
	}
	if res.Deleted == 0 {
		return res, none()
	}
	for _, f := range disposable {
		if err := d.skipped(ctx, f); err != nil {
			return res, err
		}
	}

	// Remove directories that are now empty, deepest first. A folder whose only
	// contents were excluded files is empty once those go, so this is what turns
	// "free the space" into an actually empty tree.
	for _, root := range inScope {
		pruneEmptyDirs(root)
	}
	d.lookBack(inScope, skips, key)
	res.warn()
	return res, nil
}

// NoneError is an archive that deleted nothing, although every storage took all it was sent:
// not one of the files here is stored as it is now.
type NoneError struct {
	Kept    []Kept // the first few of them
	Files   int64  // how many there are
	Outside int    // how many were stored and are not in the folder itself, but where a link in it leads
}

func (e *NoneError) Error() string {
	switch {
	case len(e.Kept) > 0:
		return fmt.Sprintf("Nothing was deleted here, because none of it could be. %s, for one: %s.", e.Kept[0].Path, e.Kept[0].Why)
	case e.Outside > 0:
		return "Nothing was deleted here. All that is in it are links to other folders, and what is in those stays."
	}
	return "Nothing was deleted here, because there is nothing in it any more."
}

// store backs the folders up to one storage, and reads back what is there then.
// Once there is a snapshot it returns that, whatever goes wrong after.
//
// The disk is looked at again for each storage, not once for all: what came
// into a folder while the one before it was stored is in this snapshot, and
// would look as if it did not belong there.
func store(ctx context.Context, s Storage, paths []string, opt Options, emit func(restic.Event)) (*held, error) {
	local := map[string]localFile{}
	opt.looking(true)
	for _, root := range paths {
		err := walkFiles(ctx, root, func(p string, info os.FileInfo) {
			local[strings.ToLower(p)] = localFile{path: p, size: info.Size(), mtime: info.ModTime(), look: lookAt(p), root: root}
		})
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if err != nil {
			return nil, &GoneError{Path: root, Err: err}
		}
	}
	opt.looking(false)

	// Read afresh, every file: what is stored now is all there will be of them.
	sum, err := s.Repo.Backup(ctx, paths, restic.BackupOptions{
		Tags:      opt.Tags,
		Excludes:  opt.Excludes,
		NotOnline: opt.NotOnline,
		Force:     true,
	}, emit)
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	if sum == nil || sum.SnapshotID == "" {
		return nil, fmt.Errorf("storing it ended without a backup")
	}
	h := &held{Stored: Stored{Storage: s.Name, SnapshotID: sum.SnapshotID}, local: local, stored: map[string]storedFile{}}

	// Read back what the snapshot actually holds. restic's own summary cannot
	// catch an exclude that matched more than intended: that is a successful
	// backup of almost nothing, reported as success.
	if emit != nil {
		emit(restic.Confirming{})
	}
	var others []string // what is stored and was not here at the walk
	if err := s.Repo.WalkSnapshot(ctx, sum.SnapshotID, func(e restic.Entry) {
		if e.Type != "file" {
			return
		}
		h.Files++
		h.Bytes += e.Size
		p := restic.LocalPath(e.Path)
		name := strings.ToLower(p)
		if _, ok := local[name]; !ok {
			others = append(others, p)
		}
		h.stored[name] = storedFile{e.Size, e.MTime}
	}); err != nil {
		return h, StillHere(fmt.Errorf("list backup %s: %w", short(sum.SnapshotID), err))
	}
	if h.Files == 0 {
		return h, StillHere(fmt.Errorf("the backup that was just made has no files of %s in it", strings.Join(paths, " and ")))
	}
	// Somebody saved a file into the folder while it was walked, or Word had one there for a
	// moment. It is not on the list of what may be deleted, so it is no reason to give all of it
	// up after hours of sending it. But when most of what is stored is nowhere here, the
	// snapshot and the disk are not about the same folder, and that is not a state to
	// start deleting in.
	found := len(h.stored) - len(others)
	if astray := slices.DeleteFunc(others, isHere); len(astray) > found {
		return h, StillHere(fmt.Errorf("the backup that was just made does not match what is on this disk. It has %s in it, for one, "+
			"and that is not there", astray[0]))
	}
	return h, nil
}

func isHere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// GoneError is an archive that did not get to the end, because one of the folders in it cannot
// be got at, as when its drive has been unplugged.
type GoneError struct {
	Path  string
	Link  string // what led there, if it is not one of the folder's own
	Err   error
	Began bool // some of it had been deleted by then
}

func (e *GoneError) Error() string {
	switch {
	case e.Began:
		return e.Path + " cannot be opened any more, so the rest of it was not deleted. If it is on a drive that is not plugged in, " +
			"it is still there"
	case e.Link != "":
		return fmt.Sprintf("%s is a link to %s, which cannot be opened, so nothing was deleted here. If that is on a drive that is "+
			"not plugged in, plug it in and archive it again. If it is gone for good, delete the link first.", e.Link, e.Path)
	}
	return e.Path + " cannot be opened, so nothing was deleted here. If it is on a drive that is not plugged in, " +
		"plug that in and archive it again."
}

func (e *GoneError) Unwrap() error { return e.Err }

// allHere makes sure that every one of the folders is.
func allHere(paths []string) error {
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return &GoneError{Path: p, Err: err}
		}
	}
	return nil
}

// LostError is an archive that deleted nothing, because the storage has lost some
// of what it should have. Found is what restic said of that.
type LostError struct{ Found error }

func (e *LostError) Error() string {
	return "Nothing was deleted here. The storage has lost some of what it should have, so it may not have " +
		"all of these files either. In Settings, press Check beside it to see what is wrong."
}

func (e *LostError) Unwrap() error { return e.Found }

// confirm makes sure of every storage once more, when all of them have the files and
// right before those are deleted. The first may have had them for hours by then.
func confirm(ctx context.Context, to []Storage, opt Options, emit func(restic.Event)) error {
	for i, s := range to {
		opt.at(i)
		if err := allThere(ctx, s.Repo, opt.Tags, emit); err != nil {
			return err
		}
	}
	opt.at(ThisPC)
	return nil
}

// allThere makes sure that what was just stored is in storage, all of it, and may
// stay there.
//
// A snapshot says what files there are, and it can be read back in full while the
// storage no longer has what is in them: a disk that is breaking loses that, and so
// does an owner who makes room. If some of these files were stored before, restic
// went by its own list of what is there and sent nothing. Deleted here on the word
// of that list, they would be gone.
//
// And somebody who lent this PC the storage, and stops it, mostly does that to take it
// back in a few days. What is only there by then is lost. They may also have taken the
// login away instead. Whoever asks with that one is told that nobody wrote anything down
// there, which is what storage without any terms says as well. So the backups have to
// open after that.
func allThere(ctx context.Context, repo *restic.Repo, tags []string, emit func(restic.Event)) error {
	if err := repo.AllThere(ctx, tags, emit); err != nil {
		if restic.Damaged(err.Error()) {
			return &LostError{Found: err}
		}
		return &restic.SaidError{Says: "stored, but nothing was deleted, because the storage could not be checked", Err: err}
	}
	if repo.Lent == nil {
		return nil
	}
	said, err := repo.Lent(ctx)
	if err := cmp.Or(err, said.Closed); err != nil {
		return StillHere(err)
	}
	switch found, err := repo.Look(ctx); {
	case err != nil:
		return StillHere(err)
	case found != restic.FoundOpen:
		return StillHere(errors.New("what was just stored does not open any more"))
	}
	return nil
}

// StillHere is why an archive went wrong, and before it that nothing was deleted. What
// their owner did with the backups would otherwise be read as what happened to the files.
func StillHere(why error) error {
	return &restic.SaidError{Says: "nothing was deleted here", Err: why}
}

// within reports whether p is one of roots or below one, ignoring case as
// Windows does.
func within(p string, roots []string) bool {
	p = strings.ToLower(filepath.Clean(p))
	for _, r := range roots {
		r = strings.ToLower(filepath.Clean(r))
		if p == r || strings.HasPrefix(p, strings.TrimRight(r, `\/`)+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func walkFiles(ctx context.Context, root string, fn func(path string, info os.FileInfo)) error {
	return filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && p == root {
			return err // that is all of it, and not one entry
		}
		if err != nil {
			return nil // unreadable entries are simply not ours to delete
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		fn(p, info)
		return nil
	})
}

// pruneEmptyDirs removes empty directories under root, and root itself if it
// ends up empty. Deepest first, so a directory whose only contents were other
// empty directories also goes.
func pruneEmptyDirs(root string) {
	var dirs []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(d)
		}
	}
}
