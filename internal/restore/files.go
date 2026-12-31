package restore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// Restoring chosen files, as the file browser does, rather than whole sources.
//
// The two operations here differ from ToFolder and ToOriginal in what they
// promise about the destination.
//
// ToFolder keeps restic's layout, so restoring one file from
// C:\Users\x\Documents\report.docx into D:\Restored produces
// D:\Restored\C\Users\x\Documents\report.docx: five folders deep to reach the
// one thing that was asked for. That is the right trade for a whole snapshot
// and the wrong one for "save a copy of this file", which is what someone
// picking files in a browser means. SaveTo puts each chosen item directly in
// the chosen folder, the way copying out of any file manager does.
//
// ToOriginal puts every file in the snapshot in place of the one on disk, as
// one step that is undone if any part of it fails, with no say over files that
// differ. PutBack writes only the files that were chosen, asks what to do with
// each one that differs (Conflict), and never deletes anything that is not in
// the backup. The application restores in place through PutBack alone, after
// comparing with what is on disk; ToOriginal remains for the command line.

// Conflict says what happens when a restored file would land on a different
// file that is already there.
type Conflict string

const (
	// Replace puts the backed-up version in place of the one on disk.
	Replace Conflict = "replace"
	// KeepBoth places the backed-up version beside it under a new name.
	KeepBoth Conflict = "keep-both"
	// Skip leaves what is on disk alone.
	Skip Conflict = "skip"
	// Newer keeps whichever copy was changed last: the backed-up version
	// replaces one on disk that is older, and one on disk that is newer is
	// left alone. Bringing back an archived folder wants this, as ToOriginal's
	// KeepNewer did: a file changed while it was archived, or since, exists
	// nowhere else, since an archived source takes no backups.
	Newer Conflict = "newer"
)

// FileOptions controls a file-level restore.
type FileOptions struct {
	Verify   bool
	Conflict Conflict
	// Suffix goes into the name of a backed-up copy kept beside the current
	// one, as in "report (from backup 2026-09-20).docx". It says where the
	// extra file came from, which a bare "(2)" does not.
	Suffix string
	// Asked is when what is on disk was compared for whoever chose Replace, or zero. What was
	// changed there after that they never agreed to lose, and a restore can wait for hours
	// behind a large backup: such a file stays, and the backed-up one goes beside it.
	Asked time.Time
	// Into continues an earlier SaveTo into the same folder: a chosen folder
	// that it has is merged into the copy placed then, rather than placed again
	// beside it as "Name (2)". SaveTo records each folder it places, so passing
	// the same map to each call is all a caller restoring one selection from
	// several snapshots has to do.
	Into map[string]string
	// Fetching is as in Options.
	Fetching func(dir string)
	// Wanted reports whether what an earlier restore was cut off with, in dir, is waited for by
	// one that is still to come. Then it is not deleted to make room for this one.
	Wanted func(dir string) bool
	// Except, if not nil, is for PutBack: the places of files that do not come from this backup,
	// whatever is there. A newer backup has them.
	Except func(at string) bool

	// settle has each file that is put back take from the folder it goes into what it had
	// from the one that it was in; see settled.
	settle bool
	// began is when this restore did. A file with a later date than that is one
	// whose own could not be restored.
	began time.Time
	// wait is for files that something else has open.
	wait *patience
	// at is where things belong that are put back.
	at *places
}

func (o FileOptions) except(at string) bool { return o.Except != nil && o.Except(at) }

// FilesResult is what a file-level restore did.
type FilesResult struct {
	Result
	Created  int64 // were missing, now restored
	Replaced int64 // differed, now the backed-up version
	Renamed  int64 // differed, backed-up version kept beside it
	Since    int64 // of those in Renamed, the ones that were to be replaced, but were changed since; see Asked
	Same     int64 // already identical, left alone
	Skipped  int64 // differed, left alone as asked, or because a file and a folder differ
	// Result.Kept counts files left alone under Newer because the copy on
	// disk was changed after the backup's.
	// Placed is where each chosen item ended up, for SaveTo.
	Placed []string
	// Merged is the folders that an earlier call had placed and that something was added to; see
	// FileOptions' Into.
	Merged []string
	// Absent is what was chosen and is not in the backup at all.
	Absent []string

	later []func() // see closedAs
}

// SaveTo restores items — snapshot paths of files or folders — into dest, each
// landing directly in dest under its own name. A name already taken gets
// " (2)", " (3)" and so on, so nothing in dest is ever overwritten.
//
// If it ends before its time, what had come stays, and the next one goes on from there.
func SaveTo(
	ctx context.Context, repo *restic.Repo, snapshotID string, items []string,
	dest string, opt FileOptions, emit func(restic.Event),
) (*FilesResult, error) {
	items = topmost(items)
	if len(items) == 0 {
		return nil, errors.New("nothing was chosen to restore")
	}
	if strings.TrimSpace(dest) == "" {
		return nil, errors.New("no destination given")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dest, err)
	}

	// Staged inside dest, so moving the items out is a rename on the same
	// volume rather than a second copy of everything.
	res := &FilesResult{Result: Result{SnapshotID: snapshotID, Target: dest}}
	into, err := fetchInto(ctx, dest, snapshotID, items)
	if err != nil && ctx.Err() != nil {
		return nil, err
	}
	if why, said := errors.AsType[Refused](err); said {
		// To whoever restores several backups this one is still to come.
		res.Unreached = true
		for _, it := range items {
			res.refuse(it, false, string(why))
		}
		return res, err
	}
	if err != nil {
		return nil, fmt.Errorf("prepare %s: %w", dest, err)
	}
	staging := into.dir
	if opt.Fetching != nil {
		opt.Fetching(staging)
	}
	repo, emit = remembering(repo, emit)

	open := func() {
		if anyLocked(staging, items) {
			adopt(staging)
		}
	}
	c, err := run(ctx, repo, snapshotID, staging,
		Options{Include: items, Verify: opt.Verify, open: open, again: into.again, own: true}, into.heard(emit))
	whole, err := res.leaveOut(staging, items, c, err, func(Lost) bool { return false })
	var refused string
	if err == nil {
		opt.wait = newPatience(ctx)
		files, bytes := tally(staging)
		refused = res.refusal(func() { placeFlat(staging, whole, dest, opt, res) })
		res.filled()
		// restic counts the folders it made on the way down as files restored, so
		// one file comes back as "5 files". Count what arrived.
		left, size := tally(staging)
		res.Files, res.Bytes = files-left, bytes-size
	}
	into.over(&res.Result, c.spent(whole, err))
	if err != nil {
		return res, err
	}
	if len(res.Placed) == 0 && res.Files == 0 {
		if refused == "" && len(res.Lost) > 0 {
			return res, &LostError{res.Lost}
		}
		// Not that the backup lacked it, when it was all there and Windows
		// would not have it in dest.
		return res, Refused(cmp.Or(refused, "the backup did not contain what was chosen"))
	}
	return res, nil
}

// Refused is why nothing of a restore ended up where it was to go. This PC said
// so and not the storage, and the words are for whoever asked for it as they
// are: what a file is called is no hint at what went wrong.
type Refused string

func (r Refused) Error() string { return string(r) }

// GaveUp is why a restore did not go on, in words of that sort. Another one would come
// to the same end right now, whatever files it is of.
type GaveUp string

func (g GaveUp) Error() string { return string(g) }

// reason is why a file could not be moved or looked at, without the names of
// it, for a sentence that has them.
func reason(err error) error {
	var link *os.LinkError
	var at *fs.PathError
	switch {
	case errors.As(err, &link):
		return link.Err
	case errors.As(err, &at):
		return at.Err
	}
	return err
}

// stagedAt is where restic puts an item of a snapshot that is restored into
// staging.
func stagedAt(staging, item string) string {
	return filepath.Join(staging, filepath.FromSlash(restic.SnapshotPath(item)))
}

// without has r say why an item is not at stagedAt. That the backup did not have it
// is one reason, and that Windows will not let it be looked at is another.
func (r *FilesResult) without(item string, err error) {
	if errors.Is(err, fs.ErrNotExist) {
		r.Warnings = append(r.Warnings, restic.Base(item)+" was not in the backup")
		r.Absent = append(r.Absent, item)
		return
	}
	r.refuse(item, false, fmt.Sprintf("could not get at the restored copy of %s: %v", restic.Base(item), reason(err)))
}

// refuse has r say that this PC did not take something that came back.
func (r *FilesResult) refuse(p string, folder bool, why string) {
	r.Lost = append(r.Lost, Lost{Path: p, Folder: folder, Why: why})
}

// refusal does something, and returns why the first thing that it did not put in place is not.
func (r *FilesResult) refusal(do func()) string {
	lost, said := len(r.Lost), len(r.Warnings)
	do()
	switch {
	case len(r.Lost) > lost:
		return r.Lost[lost].Why
	case len(r.Warnings) > said:
		return r.Warnings[said]
	}
	return ""
}

// anyLocked reports whether whoever runs this may not use all of the items that
// were restored into staging.
func anyLocked(staging string, items []string) bool {
	return slices.ContainsFunc(items, func(it string) bool { return locked(stagedAt(staging, it)) })
}

// placeFlat moves each staged item into dest under a free name, or into the
// folder that an earlier call has put it in.
func placeFlat(staging string, items []string, dest string, opt FileOptions, res *FilesResult) {
	for _, it := range items {
		from := stagedAt(staging, it)
		info, err := os.Lstat(from)
		if err != nil {
			res.without(it, err)
			continue
		}
		// By all of its path: two folders by the same name in different places
		// are not one.
		known := strings.ToLower(it)
		if prev, ok := opt.Into[known]; ok && info.IsDir() {
			if pi, err := os.Lstat(prev); err == nil && pi.IsDir() {
				mergeTree(from, prev, it, opt, res)
				res.Merged = append(res.Merged, prev)
				continue
			}
		}
		free := func(p string) (string, error) { return freeName(p, "") }
		if info.IsDir() {
			free = freeFolder
		}
		target, err := moveFree(from, func() (string, error) { return free(filepath.Join(dest, restic.Base(it))) }, opt.wait)
		if err != nil && info.IsDir() && target != "" && os.Mkdir(target, 0o755) == nil {
			// Something has a file in it open, which is no reason to do without the others.
			res.closedAs(from, target)
			mergeTree(from, target, it, opt, res)
			if !holds(target) {
				_ = RemoveStaging(target)
				continue
			}
			err = nil
		}
		if err != nil {
			res.refuse(it, info.IsDir(), fmt.Sprintf("could not place %s in %s: %v", restic.Base(it), dest, reason(err)))
			continue
		}
		res.settled(target, opt)
		res.Placed = append(res.Placed, target)
		if opt.Into != nil && info.IsDir() {
			opt.Into[known] = target
		}
	}
}

// mergeTree moves what is in from, which was at of in the backup, into to, folder
// by folder. A file whose name is taken there is kept under a free name: both are
// what was asked for.
func mergeTree(from, to, of string, opt FileOptions, res *FilesResult) {
	entries, err := os.ReadDir(from)
	if err != nil {
		res.refuse(of, true, fmt.Sprintf("could not read %s: %v", from, reason(err)))
		return
	}
	for _, e := range entries {
		src, dst, in := filepath.Join(from, e.Name()), filepath.Join(to, e.Name()), path.Join(of, e.Name())
		if e.IsDir() {
			switch di, err := os.Lstat(dst); {
			case err == nil && di.IsDir():
				mergeTree(src, dst, in, opt, res)
				continue
			case errors.Is(err, fs.ErrNotExist):
				if move(src, dst, opt.wait) == nil {
					res.settled(dst, opt)
					continue
				}
				if os.Mkdir(dst, 0o755) == nil { // as above: the others in it
					res.closedAs(src, dst)
					mergeTree(src, dst, in, opt, res)
					continue
				}
			}
		}
		dst, err := moveFree(src, func() (string, error) { return freeName(dst, "") }, opt.wait)
		if err != nil {
			res.refuse(in, e.IsDir(), fmt.Sprintf("could not place %s in %s: %v", e.Name(), to, reason(err)))
			continue
		}
		res.settled(dst, opt)
	}
}

// settled has something that was just moved to at take after the folder that it is in now: all of
// it that is where it was backed up from, and of a copy what brought no permissions with it.
func (r *FilesResult) settled(at string, opt FileOptions) {
	if info, err := os.Lstat(at); err == nil && isLink(at, fs.FileInfoToDirEntry(info)) {
		return // the permissions would be those of what it leads to
	}
	as := settleNew
	if opt.settle {
		as = settle
	}
	if err := as(at); err != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("permissions of %s: %v", at, err))
	}
}

// Add counts another restore's results into r, for one request carried out
// as several restores.
func (r *FilesResult) Add(o *FilesResult) {
	if o == nil {
		return
	}
	r.Files += o.Files
	r.Bytes += o.Bytes
	r.Created += o.Created
	r.Replaced += o.Replaced
	r.Renamed += o.Renamed
	r.Since += o.Since
	r.Same += o.Same
	r.Skipped += o.Skipped
	r.Kept += o.Kept
	r.Placed = append(r.Placed, o.Placed...)
	r.Merged = append(r.Merged, o.Merged...)
	r.Warnings = append(r.Warnings, o.Warnings...)
	r.Lost = append(r.Lost, o.Lost...)
	r.Unsound = append(r.Unsound, o.Unsound...)
	r.Absent = append(r.Absent, o.Absent...)
	r.Doubt = cmp.Or(r.Doubt, o.Doubt)
	r.Unreached = r.Unreached || o.Unreached
	// Another storage may have gone on from what one was cut off with, and be through with it.
	if o.Left != "" || r.Left != "" && !exists(r.Left) {
		r.Left, r.LeftBytes, r.LeftBefore = o.Left, o.LeftBytes, o.LeftBefore
	}
}

// PutBack restores items to where they were backed up from, merging into what
// is there now. On a PC that took another's place that is where that one's
// folders are here.
//
// Files missing on disk are recreated, but for those of opt.Except. A file
// that is on disk and identical is left alone. A file that is on disk and
// different is handled as opt.Conflict says. Nothing on disk is deleted: a file that exists now but is not in the
// backup is not the restore's business, and removing it would destroy work
// done since the backup was taken.
//
// Also if it ends with an error, what was put back until then is counted. What had come and was
// not put back yet stays, and the next one of the same goes on from there.
func PutBack(
	ctx context.Context, repo *restic.Repo, snapshotID string, items []string,
	opt FileOptions, emit func(restic.Event),
) (*FilesResult, error) {
	items = topmost(items)
	if len(items) == 0 {
		return nil, errors.New("nothing was chosen to restore")
	}
	if opt.Conflict == "" {
		opt.Conflict = Skip
	}
	repo, emit = remembering(repo, emit)
	opt.began, opt.wait, opt.at = time.Now(), newPatience(ctx), placesFor(repo, items)

	var targets []string
	for _, it := range items {
		local := opt.at.of(it, true)
		if filepath.VolumeName(local) == "" {
			return nil, Refused(restic.Base(it) + " did not come from a Windows PC, so there is no place for it here; save it to a folder instead")
		}
		targets = append(targets, local)
	}
	res := &FilesResult{Result: Result{SnapshotID: snapshotID, Target: strings.Join(targets, ", ")}}
	defer func() {
		res.filled()
		// What was actually handled, file by file — not restic's count, which
		// includes every folder it created in staging.
		res.Files = res.Created + res.Replaced + res.Renamed + res.Same + res.Skipped + int64(res.Kept)
	}()

	emit(restic.Fetching{Again: true}) // what is here is gone through first
	var parts []part
	var err error
	refused := res.refusal(func() { parts, err = plan(ctx, repo, snapshotID, items, opt, res) })
	if err != nil {
		return res, err
	}
	// Before anything is fetched, or the first of two drives is through, after an hour, when
	// it turns out that there is no room on the second.
	for _, p := range parts {
		if err := p.room(ctx, snapshotID, items, opt.Wanted, res); err != nil {
			return res, err
		}
	}
	for _, p := range parts {
		why, err := p.putBack(ctx, repo, snapshotID, items, opt, res, emit)
		if err != nil {
			return res, err
		}
		refused = cmp.Or(refused, why)
	}
	switch there := res.Created + res.Replaced + res.Renamed + res.Same + int64(res.Kept); {
	case refused != "" && there == 0:
		// Nothing is where it belongs. That was reported as restored, with a
		// problem, and an archived folder counted as back on the PC after it.
		return res, Refused(refused)
	case len(res.Lost) > 0 && there+res.Skipped == 0:
		return res, &LostError{res.Lost}
	}
	return res, nil
}

// putBack fetches what is needed on one drive, and puts it in place. items is all that was
// asked for. refused is why the first thing that did not go there did not.
func (p part) putBack(ctx context.Context, repo *restic.Repo, snapshotID string, items []string, opt FileOptions,
	res *FilesResult, emit func(restic.Event)) (refused string, err error) {
	var into *fetching
	staging, err := stagingFor(p.first, func(dir string) (at string, err error) {
		if into, err = fetchInto(ctx, dir, snapshotID, items); err != nil {
			return "", err
		}
		return into.dir, nil
	})
	if err != nil && ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil { // which is no reason for another drive to do without its files
		res.Unreached = true
		for _, it := range p.take {
			res.refuse(it, false, err.Error())
		}
		return err.Error(), nil
	}
	var ended error
	defer func() { into.over(&res.Result, cmp.Or(err, ended)) }()
	if into.note.Began.Before(opt.began) {
		opt.began = into.note.Began // a file that came then may have been without its date since
	}
	if opt.Fetching != nil {
		opt.Fetching(staging)
	}
	open := func() {
		if anyLocked(staging, p.take) {
			adopt(staging)
		}
	}
	opt.settle = true
	c, err := run(ctx, repo, snapshotID, staging,
		Options{Include: p.take, Verify: opt.Verify, open: open, again: into.again, own: true}, into.heard(emit))
	whole, err := res.leaveOut(staging, p.take, c, err, spared(ctx, repo, snapshotID, p.take, c.lost, opt, res))
	if err != nil {
		return "", err
	}
	ended = c.spent(whole, nil)
	_, size := fetched(staging, whole)
	res.Bytes += size
	return res.refusal(func() {
		for _, it := range whole {
			if p.sure && !exists(stagedAt(staging, it)) {
				res.refuse(it, false, spoilt(restic.Unlike{Gone: true}))
				continue
			}
			merge(staging, it, opt, res)
		}
	}), nil
}

// spared reports of a file that did not come back whether anyone will miss it, going by what is
// on disk in its place: that is the same, or would have been left as it is. It counts it in res
// as what it is then.
func spared(ctx context.Context, repo *restic.Repo, snapshotID string, items []string, lost []Lost,
	opt FileOptions, res *FilesResult) func(Lost) bool {
	// What they are like in the backup is asked of it, and only if there is something to
	// compare that with: of a file that did not come back there may be nothing here at all.
	var was map[string]restic.Entry
	look := func() {
		was = map[string]restic.Entry{}
		for _, l := range lost {
			was[l.Path] = restic.Entry{}
		}
		_ = repo.WalkSnapshot(ctx, snapshotID, func(e restic.Entry) {
			if _, asked := was[e.Path]; asked {
				was[e.Path] = e
			}
		}, listed(items)...)
	}
	return func(l Lost) bool {
		if opt.except(opt.at.of(l.Path, false)) {
			return true
		}
		have, err := os.Lstat(opt.at.of(l.Path, false))
		if err != nil || have.IsDir() {
			return false
		}
		if was == nil {
			look()
		}
		want := was[l.Path]
		switch known := want.Path != ""; {
		case known && alike(want.Size, want.MTime, have):
			res.Same++
		case opt.Conflict == Skip:
			res.Skipped++
		case opt.Conflict == Newer && known && have.ModTime().After(want.MTime):
			res.Kept++
		default:
			return false
		}
		return true
	}
}

// listed is what to ask restic to list so that these are among it. Its command line takes only
// so many names, and all of the backup has them too.
func listed(items []string) []string {
	if len(items) > 50 {
		return nil
	}
	return items
}

// cannotMake says why a folder that something goes back into could not be made.
// On a new PC it is most often that of a user by a name that nobody has there,
// and only an administrator may make one of those.
func cannotMake(dir string, err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Sprintf("Windows does not let you make %s; save a copy to a folder of your own instead", dir)
	}
	return fmt.Sprintf("could not make %s: %v", dir, reason(err))
}

// merge places one staged item's files where they belong.
func merge(staging, item string, opt FileOptions, res *FilesResult) {
	root := stagedAt(staging, item)
	if _, err := os.Lstat(root); err != nil {
		res.without(item, err)
		return
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		at := item + filepath.ToSlash(p[len(root):])
		if err != nil {
			res.refuse(at, d != nil && d.IsDir(), fmt.Sprintf("could not get at the restored copy of %s: %v", path.Base(at), reason(err)))
			return nil
		}
		target := opt.at.of(at, d.IsDir())

		if !d.IsDir() && opt.except(target) {
			return nil // it came along with the folder that it is in
		}
		if d.IsDir() {
			// A link that leads to a folder is one here: somebody has moved it to
			// where there is more room.
			info, serr := os.Stat(target)
			switch {
			case serr == nil && !info.IsDir():
				// A file where the backup has a folder. Replacing a file with a
				// whole folder is not a merge, so leave both alone and say so.
				res.Warnings = append(res.Warnings, fileHere(target))
				files, _ := tally(p)
				res.Skipped += files
				return filepath.SkipDir
			case serr != nil:
				if mkErr := res.makeFolder(staging, at, target, opt); mkErr != nil {
					res.refuse(at, true, cannotMake(target, mkErr))
					return filepath.SkipDir
				}
			}
			return nil
		}
		if err := res.makeFolder(staging, path.Dir(at), filepath.Dir(target), opt); err != nil {
			res.refuse(at, false, cannotMake(filepath.Dir(target), err))
			return nil
		}
		placeOne(p, at, target, opt, res)
		return nil
	})
}

// makeFolder makes target, which was at in the backup, and what that is in, as far as it is not
// there. Who may use a folder comes from the backup with it, before anything is in there: what
// is in a folder that was closed to others was open to them, once that folder had been deleted
// and put back.
func (r *FilesResult) makeFolder(staging, at, target string, opt FileOptions) error {
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return nil
	}
	up, in := filepath.Dir(target), path.Dir(at)
	if in == "/" || in == at || up == target || !strings.EqualFold(opt.at.of(in, true), up) {
		return os.MkdirAll(target, 0o755) // of what is above there is nothing in the backup
	}
	if err := r.makeFolder(staging, in, up, opt); err != nil {
		return err
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		return err
	}
	r.closedAs(stagedAt(staging, at), target)
	return nil
}

// closedAs has a folder that was just made at to be for those that from, the restored one, is
// for, if that has permissions of its own.
func (r *FilesResult) closedAs(from, to string) {
	later, err := likewise(from, to)
	if later != nil {
		r.later = append(r.later, func() {
			if err := later(); err != nil {
				r.Warnings = append(r.Warnings, fmt.Sprintf("permissions of %s: %v", to, err))
			}
		})
	}
	if err != nil {
		r.Warnings = append(r.Warnings, openToOthers(to, err))
	}
}

// filled is that nothing more goes into the folders that were made.
func (r *FilesResult) filled() {
	for _, do := range r.later {
		do()
	}
	r.later = nil
}

func fileHere(p string) string {
	return p + " is a file on disk but a folder in the backup; left alone"
}

func folderHere(p string) string {
	return p + " is a folder on disk but a file in the backup; left alone"
}

// placeOne puts one staged file, which was at of in the backup, at target, according to what is
// there.
func placeOne(staged, of, target string, opt FileOptions, res *FilesResult) {
	placed := func(at string, count *int64) {
		*count++
		res.settled(at, opt)
	}
	refused := func(doing string, err error) {
		res.refuse(of, false, fmt.Sprintf("%s: %v", doing, reason(err)))
	}
	have, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		err := moveBy(moveNew, staged, target, opt.wait)
		if errors.Is(err, errChanged) && exists(target) { // since a moment ago
			placeOne(staged, of, target, opt, res)
			return
		}
		if err != nil {
			refused("restore "+target, err)
			return
		}
		placed(target, &res.Created)
		if exists(target + oldSuffix) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s was being replaced when a restore was cut off; what was there before is %s", target, target+oldSuffix))
		}
		return
	}
	if err != nil {
		refused("check "+target, err)
		return
	}
	if have.IsDir() {
		res.Warnings = append(res.Warnings, folderHere(target))
		res.Skipped++
		return
	}
	want, err := os.Lstat(staged)
	if err == nil && alike(want.Size(), want.ModTime(), have) {
		res.Same++
		return
	}

	mode := opt.Conflict
	if mode == Newer {
		// restic restores each file's modification time, so this compares
		// the two versions, not when the restore ran. Where it could not, it
		// has just been made, and nobody can tell which of them is newer.
		if err == nil && (have.ModTime().After(want.ModTime()) || !opt.began.IsZero() && want.ModTime().After(opt.began)) {
			res.Kept++
			return
		}
		mode = Replace
	}
	beside := func() bool {
		if err == nil && isBeside(target, opt.Suffix, want.Size(), want.ModTime()) {
			res.Same++
			return false
		}
		alt, err := moveFree(staged, func() (string, error) { return freeName(target, opt.Suffix) }, opt.wait)
		if err != nil {
			refused("restore "+target+" beside what is there", err)
			return false
		}
		placed(alt, &res.Renamed)
		return true
	}
	switch mode {
	case Replace:
		if changedAfter(opt.Asked, target, have) {
			if beside() {
				res.Since++
			}
			return
		}
		err := moveOver(staged, target, have, opt.wait)
		if left, ok := errors.AsType[leftAside](err); ok {
			res.Warnings = append(res.Warnings, target+": "+left.Error())
		}
		switch {
		case errors.Is(err, errChanged):
			if beside() {
				res.Since++
			}
		case err != nil:
			refused("replace "+target, whyNot(target, err))
		default:
			placed(target, &res.Replaced)
		}
	case KeepBoth:
		beside()
	default:
		res.Skipped++
	}
}

// changedAfter says whether the file at p was changed after at, or put there: with a restore that
// goes on days later somebody may have copied their own there meanwhile, and a copy keeps the
// date of what it was copied from. A date that is still to come says nothing about when that was.
func changedAfter(at time.Time, p string, have fs.FileInfo) bool {
	after := func(when time.Time) bool { return when.After(at) && !when.After(time.Now()) }
	return !at.IsZero() && (after(have.ModTime()) || after(arrived(p)))
}

// isBeside reports whether the backed-up version of the file at p is beside it already, from a
// restore of the same that was cut off later on.
func isBeside(p, suffix string, size int64, changed time.Time) bool {
	if suffix == "" {
		return false // a bare number says nothing about what it is
	}
	dir, stem, ext := parted(p, suffix)
	have, err := os.Lstat(filepath.Join(dir, stem+ext))
	// What is in OneDrive is no regular file to Go.
	return err == nil && have.Mode()&(fs.ModeDir|fs.ModeSymlink) == 0 && alike(size, changed, have)
}

// alike is the same judgement restic makes before rewriting a file: equal
// size and modification time. Two seconds of slack covers FAT volumes, which
// store times at that resolution.
func alike(size int64, changed time.Time, have fs.FileInfo) bool {
	if size != have.Size() {
		return false
	}
	d := changed.Sub(have.ModTime())
	return d < 2*time.Second && d > -2*time.Second
}

// Alike reports whether a file here is the one that a backup has with this size and date, as far
// as those can tell.
func Alike(size int64, changed time.Time, have fs.FileInfo) bool { return alike(size, changed, have) }

// FreeAt is how much room there is on the drive that dir is on, or 0 where that can't be said.
func FreeAt(dir string) int64 { return freeAt(dir) }

// freeName returns p if nothing is there, otherwise a variant that is free.
// With a suffix the first variant is "name (suffix).ext"; after that, or
// without one, it is "name (2).ext", "name (3).ext" and so on.
func freeName(p, suffix string) (string, error) {
	dir, stem, ext := parted(p, suffix)
	if suffix != "" {
		p = filepath.Join(dir, stem+ext)
	}
	return firstFree(p, filepath.Join(dir, stem), ext)
}

// parted is p in three parts, with the suffix in the name if there is one.
func parted(p, suffix string) (dir, stem, ext string) {
	dir, base := filepath.Split(p)
	ext = filepath.Ext(base)
	stem = strings.TrimSuffix(base, ext)
	if ext == base { // ".gitignore" is all extension and no name
		stem, ext = base, ""
	}
	if suffix != "" {
		stem += " (" + suffix + ")"
	}
	return dir, stem, ext
}

// freeFolder does the same for a folder. What is after a point in its name belongs to it.
func freeFolder(p string) (string, error) { return firstFree(p, p, "") }

// firstFree tries name, and then what stem and ext make with a number between them.
//
// Windows not being able to tell is not the same as a name being taken. With a
// memory card taken out, or a server that stopped answering, it cannot tell of
// any name there is, and this went on asking for as long as Spareshelf ran.
func firstFree(name, stem, ext string) (string, error) {
	for n := 2; ; n++ {
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return name, nil
		} else if err != nil {
			return "", err
		}
		name = fmt.Sprintf("%s (%d)%s", stem, n, ext)
	}
}

// topmost drops any item inside another item, and duplicates. Restoring a
// folder already brings back everything in it; listing a file inside it as
// well would look, after the folder has been placed, like a file that was
// missing from the backup.
func topmost(items []string) []string {
	norm := make([]string, 0, len(items))
	for _, it := range items {
		if p := strings.TrimRight(restic.SnapshotPath(it), "/"); p != "" {
			norm = append(norm, p)
		}
	}
	// Sorted, a folder comes before anything inside it — but not necessarily
	// immediately before: "/C/a b" sorts between "/C/a" and "/C/a/x". So each
	// path is checked against every ancestor kept so far, not only the last.
	sort.Strings(norm)
	kept := map[string]bool{}
	var out []string
	for _, p := range norm {
		if kept[p] {
			continue
		}
		inside := false
		for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
			if kept[d] {
				inside = true
				break
			}
		}
		if !inside {
			kept[p] = true
			out = append(out, p)
		}
	}
	return out
}
