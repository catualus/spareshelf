// Package restore puts snapshot contents back on disk.
//
// It exists because restoring to the original location on Windows is not the
// obvious one-liner it looks like. restic stores "C:\Users\x" as "/C/Users/x",
// and restoring with --target C:\ writes C:\C\Users\x — the drive letter
// becomes a directory. So a restore-in-place has to land in a staging tree and
// then be renamed into position, and the rename has to happen on the same
// volume or it degrades into a multi-gigabyte copy.
//
// Everything here was learned from restoring real data and is shared rather
// than duplicated, because a second copy of this logic would drift from the
// one that has actually been proven against it.
package restore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// Options controls one restore.
type Options struct {
	// Verify reads every restored file back and compares it with the backup, which
	// is the only thing that catches a file that never got written as it should.
	Verify bool
	// Include limits the restore to these paths, in snapshot form. Empty means
	// the whole snapshot.
	Include []string
	// KeepNewer leaves a file on disk in place when it is newer than the
	// snapshot's copy, rather than replacing it. Bringing back an archived
	// folder wants this: a file changed while it was being archived, or since,
	// exists nowhere else — an archived source takes no backups — and the
	// replaced copy is deleted once the restore is in. Restoring a chosen
	// version does not: going back to that version is the point.
	KeepNewer bool
	// Paths is the folders that the snapshot is of, for ToFolder: with some of the
	// same in the chosen folder already, all of it goes into one of its own there,
	// and Name is what to call that. Without Paths a folder for the same drive is
	// enough for it.
	Paths []string
	Name  string

	// Fetching, if set, is told the folder that everything is fetched into before it goes to
	// where it belongs. It is where Result.Left will be, for whoever is to find that after the
	// PC was turned off in the middle.
	Fetching func(dir string)

	// again is that some of it may be there already, from a restore that was cut off, and own
	// that nobody but a restore puts anything there. So whatever the backup does not have in
	// what is restored came from another one, and goes.
	again, own bool
	// open, if set, has whoever runs this be able to use what has come so far.
	open func()
}

func (o Options) unlock() {
	if o.open != nil {
		o.open()
	}
}

// Result is what a restore actually did.
type Result struct {
	SnapshotID string
	Files      int64
	Bytes      int64
	// Doubt is why it cannot be said that what came back is what the backup has,
	// although that was asked for.
	Doubt string
	// Lost is what did not come back although it was asked for, while the rest did.
	Lost []Lost
	// Unsound is everything that turned out not to be in the storage as it was stored,
	// for whoever looks after that. Some of it may not have been needed here.
	Unsound []Lost
	// Target is where the files ended up, which for ToFolder need not be where the
	// user picked, so saying so is the difference between a restore they can find
	// and one they cannot.
	Target string
	// Left is where the files are that had come when a restore ended before its time,
	// some of them only in part. Restoring the same to the same place goes on from
	// there. LeftBytes is about how much that is, or 0 where it is not known. But for
	// ToFolder, whose folder is for whoever finds it, it is there for as long as Kept.
	Left      string
	LeftBytes int64
	// LeftBefore is that all of that is from an earlier restore of less, which can still go on
	// from it. This one had not fetched anything yet.
	LeftBefore bool
	// Unreached is that nothing was fetched of some of it, since the drive that it goes to was
	// not there or did not take it. What was refused is among Lost.
	Unreached bool
	// Warnings are non-fatal problems worth reporting, such as a staging
	// directory that could not be cleaned up.
	Warnings []string
	// Kept is how many files on disk were newer than the snapshot and were
	// left in place (Options.KeepNewer).
	Kept int
}

// ToFolder restores into a directory of the user's choosing, in restic's own
// layout: writing C:\Restored\C\Users\x is harmless when the user picked
// C:\Restored, and several source paths cannot collide.
//
// It is in a folder of its own until all of it is there, and then goes where
// nothing of the same is yet. So a second restore into the same folder writes
// over nothing that somebody has changed there since the first. If it ends
// before its time, that folder stays, and the next one goes on in it: it may
// have taken hours to get so far.
func ToFolder(
	ctx context.Context, repo *restic.Repo, snapshotID, target string,
	opt Options, emit func(restic.Event),
) (*Result, error) {
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("no destination given")
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", target, err)
	}
	work, again, err := unfinished(ctx, target, snapshotID, opt)
	if _, said := errors.AsType[Refused](err); said || err != nil && ctx.Err() != nil {
		return nil, err
	}
	if err != nil {
		return nil, Refused(fmt.Sprintf("Windows does not let Spareshelf write to %s, so nothing was restored: %v", target, reason(err)))
	}
	// Until the last file is out of there, or another restore would go on in a folder that this
	// one is about to delete.
	defer func() {
		inUse.unlock(work)
		inUse.end(work)
	}()
	if opt.again = again; opt.Fetching != nil {
		opt.Fetching(work)
	}
	// On the way down to someone's folder there is a copy of C:\Users, which
	// nobody but an administrator may delete.
	opt.open = func() { unlock(work) }

	res := &Result{SnapshotID: snapshotID, Target: target}
	some, come := again, int64(0) // restic makes the files before it has anything to put into them
	all := opt
	if len(opt.Include) == 0 && slices.ContainsFunc(opt.Paths, restic.OnShare) {
		all.Include = restic.Tops(opt.Paths) // which is all of it, and without which there would be nothing of the share
	}
	c, err := run(ctx, repo, snapshotID, work, all, func(ev restic.Event) {
		if s, ok := ev.(restic.Status); ok && s.BytesDone > 0 {
			some, come = true, max(come, s.BytesDone)
		}
		if emit != nil {
			emit(ev)
		}
	})
	whole, lerr := res.leaveOut(work, []string{"/"}, c, err, func(Lost) bool { return false })
	left := func() {
		if some && !empty(work) {
			res.Left, res.LeftBytes = work, come
		} else {
			_ = inUse.clear(work)
		}
	}
	if lerr != nil {
		left()
		return res, lerr
	}
	if all, ok := errors.AsType[*LostError](err); ok {
		res.Lost = all.Lost // each by its name
	}
	if len(whole) == 0 {
		left() // for when the storage has it again, or another does
		return res, &LostError{res.Lost}
	}
	res.Files, res.Bytes = tally(work)
	if res.Target, err = finished(work, target, opt); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("all of it is there, but it could not be moved out of %s: %v", work, reason(err)))
	}
	return res, nil
}

// ToOriginal restores the given snapshot paths back where they came from, or
// where that is on a PC that took another's place. Each file in the snapshot
// replaces the one on disk; files on disk that the snapshot does not hold are
// kept. See mergeIn.
//
// paths are real Windows paths, as recorded on the snapshot.
func ToOriginal(
	ctx context.Context, repo *restic.Repo, snapshotID string, paths []string,
	opt Options, emit func(restic.Event),
) (*Result, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("this backup does not say where its files belong; restore it to a chosen folder instead")
	}
	here := make([]string, len(paths))
	for i, p := range paths {
		here[i] = repo.Place(p)
	}
	// Replacing a path means removing what is there first. For a drive root
	// that is the whole drive, staging folder included.
	for _, p := range here {
		c := filepath.Clean(p)
		if vol := filepath.VolumeName(c); vol == "" || c == vol || c == vol+string(os.PathSeparator) {
			return nil, fmt.Errorf("%s is a whole drive or share; restore it to a chosen folder instead", p)
		}
	}
	// Every path has to be on one volume, because the whole approach depends on
	// the final move being a rename. Restoring a snapshot that spans C: and D:
	// in one go would silently copy instead. Two paths on C: are not on one when
	// another drive is mounted in a folder there.
	top := topOf(here[0])
	for _, p := range here[1:] {
		if other := topOf(p); !strings.EqualFold(other, top) {
			return nil, fmt.Errorf(
				"this backup is of something on %s and on %s; restore it to a chosen folder instead",
				strings.TrimRight(top, `\`), strings.TrimRight(other, `\`))
		}
	}
	staging, err := stagingFor(here[0], newStaging)
	if err != nil {
		return nil, err
	}
	repo, emit = remembering(repo, emit)

	res := &Result{SnapshotID: snapshotID, Target: strings.Join(here, ", ")}
	opt.open = func() { unlock(staging) }
	// done is what came of one run of restic, of a path of the snapshot or of all of it.
	// Everything goes back as one step here, so a single file that is lost ends it.
	done := func(c *came, of string, err error) error {
		if err == nil && len(c.lost) > 0 {
			err = &LostError{c.lost}
		}
		if all, ok := errors.AsType[*LostError](err); ok {
			for i := range all.Lost { // restic names them from where it was told to begin
				all.Lost[i].Path = path.Join(of, all.Lost[i].Path)
			}
		}
		res.take(c, err)
		if err == nil {
			return nil
		}
		// The next one starts anew, so what there is of this one would only take up room.
		if rerr := RemoveStaging(staging); rerr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("could not remove staging directory %s: %v", staging, rerr))
		}
		return err
	}

	// stagedFor is where path i of the snapshot is after restic has run.
	var stagedFor func(i int, p string) string
	if len(opt.Include) == 0 {
		// Each path on its own, as snapshot:path, which restores that folder's
		// contents and nothing above it. Restoring the whole snapshot recreated
		// C\Users and the rest of the way down inside the staging folder, with
		// restic copying each one's Windows permissions from the snapshot —
		// and the real C:\Users lets an ordinary user list it, not create in
		// it. A restore that stopped part-way left that folder behind, and
		// every later restore of the same snapshot then failed to create
		// C\Users\<name> inside it: "produced nothing".
		//
		// snapshot:path only names a folder. A snapshot of single files — an
		// aged-recordings archive lists each file as a path — is refused with
		// "not a directory", so such a path is restored with --include
		// instead, into a folder of its own, and found under its tree path.
		// The tree path keeps the drive letter's case as backed up: restic
		// matches it exactly, and "C:" did not find a snapshot of "c:\x".
		files := map[int]string{}
		stagedFor = func(i int, _ string) string {
			if f, ok := files[i]; ok {
				return f
			}
			return filepath.Join(staging, fmt.Sprintf("%d", i))
		}
		for i, p := range paths {
			dir := filepath.Join(staging, fmt.Sprintf("%d", i))
			tree := restic.TreePath(p)
			of := tree
			c, err := run(ctx, repo, snapshotID+":"+tree, dir, opt, emit)
			if err != nil && strings.Contains(err.Error(), "not a directory") {
				one := opt
				one.Include = []string{tree}
				c, err = run(ctx, repo, snapshotID, dir, one, emit)
				files[i], of = filepath.Join(dir, filepath.FromSlash(tree)), "/"
			}
			if err := done(c, of, err); err != nil {
				return res, err
			}
		}
	} else {
		// A selection of files keeps restic's own layout: the include
		// patterns are absolute snapshot paths.
		stagedFor = func(_ int, p string) string {
			return filepath.Join(staging, filepath.FromSlash(restic.SnapshotPath(p)))
		}
		c, err := run(ctx, repo, snapshotID, staging, opt, emit)
		if err := done(c, "/", err); err != nil {
			return res, err
		}
	}

	res.Files, res.Bytes = tally(staging)

	// Move each restored root into place. Same volume, so these are renames.
	// The previous copies are kept until every path is in, so a failure on the
	// second path undoes the first as well — a game's manifest restored
	// without its files is worse than neither.
	var merges []*merged
	undoAll := func() string {
		var notes []string
		for i := len(merges) - 1; i >= 0; i-- {
			if n := merges[i].undo(); n != "" {
				notes = append(notes, n)
			}
		}
		return strings.Join(notes, "")
	}
	for i, p := range here {
		staged := stagedFor(i, paths[i])
		if _, statErr := os.Lstat(staged); statErr != nil {
			// A partial restore (--include) legitimately produces nothing for
			// paths outside the selection, so this is only an error when the
			// whole snapshot was asked for.
			if len(opt.Include) > 0 {
				continue
			}
			return res, fmt.Errorf("restore produced nothing at %s for %s; nothing was changed%s", staged, p, undoAll())
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return res, fmt.Errorf("create %s: %w; nothing was changed%s", filepath.Dir(p), err, undoAll())
		}
		m, err := mergeIn(staged, p, snapshotID, opt.KeepNewer)
		if err != nil {
			return res, fmt.Errorf("%w; nothing was changed%s", err, undoAll())
		}
		merges = append(merges, m)
	}
	var kept int
	var missed int64
	for _, m := range merges {
		kept += m.kept
		missed += m.missed
		res.Files, res.Bytes = res.Files-m.missed, res.Bytes-m.missedBytes
		res.Warnings = append(res.Warnings, m.warnings...)
		if warn := m.finish(); warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
	}
	if kept > 0 {
		res.Kept = kept
		note := fmt.Sprintf("%d files on disk were newer than the backup and were kept as they were", kept)
		if kept == 1 {
			note = "1 file on disk was newer than the backup and was kept as it was"
		}
		res.Warnings = append(res.Warnings, note)
	}

	// Clean up staging last, and report rather than swallow a failure.
	//
	// restic copies the source ACLs onto the staging tree, so a directory like
	// "Program Files (x86)" ends up denying the current user the delete. The
	// contents have already been renamed out, so what remains is an empty
	// skeleton — harmless, but it accumulates one per restore, and a deferred
	// RemoveAll whose error goes nowhere means nobody ever finds out.
	if err := RemoveStaging(staging); err != nil {
		res.Warnings = append(res.Warnings,
			fmt.Sprintf("could not remove staging directory %s: %v", staging, err))
	}
	if missed > 0 && res.Files == 0 {
		return res, fmt.Errorf("nothing was restored: %s", strings.Join(res.Warnings, "; "))
	}
	return res, nil
}

// mergeIn puts what was restored at staged into place at p.
//
// It is a merge, not a swap. Every file in the snapshot replaces the one at its
// path; anything on disk that the snapshot does not hold is left where it is.
// The swap this replaced renamed the whole of p aside and deleted it, which
// destroyed exactly the files no backup has: what the source's excludes kept
// out, files that were locked when it ran, keys deliberately never sent
// online, and everything made since. Archiving even told the user it had left
// such files alone, and the restore then deleted them.
//
// Replaced files go aside first and are deleted only once everything is in
// place, so a failure partway — a file held open, say — undoes what was done
// and leaves p as it was.
// merged is one path restored into place, with what it replaced kept aside
// until the whole restore is known to have worked.
type merged struct {
	// undo puts back what was there before, returning "" or a note on what
	// could not be put back and where it is.
	undo func() string
	// finish deletes the replaced copies, returning a warning if it cannot.
	finish func() string
	// kept is how many files were newer on disk and left alone.
	kept int
	// warnings are of what else is not as it is in the snapshot, and missed and missedBytes of
	// how much is not back for that.
	warnings            []string
	missed, missedBytes int64
}

// put is something that was put at dst: old is where dst's previous entry went, if it had one,
// and was is what there was of it, see allIn.
type put struct {
	dst, old string
	was      map[string]fs.FileInfo
}

// allIn is everything at p, by where it is from there.
func allIn(p string) map[string]fs.FileInfo {
	all := map[string]fs.FileInfo{}
	_ = filepath.WalkDir(p, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			all[strings.TrimPrefix(at, p)] = info
		}
		return nil
	})
	return all
}

// touched says whether somebody has saved something there since, or has moved it there. It is
// not in the snapshot then, and taking it away would be to delete the only one there is. When
// something was changed is not asked: a folder that is moved there keeps that for what is in it.
func (m put) touched() bool {
	for at, now := range allIn(m.dst) {
		was, ok := m.was[at]
		if !ok || now.IsDir() != was.IsDir() || !now.IsDir() && !alike(was.Size(), was.ModTime(), now) {
			return true
		}
	}
	return false
}

// asideFor is a folder beside p, for what this restore replaces, that no
// earlier restore is using. One left by an earlier restore that could not
// be undone holds the user's only copy of something, so it is never reused
// or cleared.
func asideFor(p, snapshotID string) (string, error) {
	base := p + ".spareshelf-old-" + safeName(snapshotID) + "-" + time.Now().Format("20060102-150405")
	for n := 1; n < 100; n++ {
		cand := base
		if n > 1 {
			cand = fmt.Sprintf("%s-%d", base, n)
		}
		if _, err := os.Lstat(cand); errors.Is(err, fs.ErrNotExist) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no free name beside %s for the copies a restore replaces", p)
}

// mergeIn moves the restored tree at staged into p. Each file replaces its
// counterpart, whose previous copy is moved aside; directories merge; what is
// on disk but not in the snapshot is left alone. On error everything this
// call moved is put back before it returns.
func mergeIn(staged, p, snapshotID string, keepNewer bool) (*merged, error) {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		// Nothing there: the restored tree goes in whole, as one rename.
		whole := put{dst: p, was: allIn(staged)}
		if err := moveBy(moveNew, staged, p, nil); err != nil {
			return nil, fmt.Errorf("move %s into place at %s: %w", staged, p, err)
		}
		return &merged{
			undo: func() string {
				if whole.touched() {
					return fmt.Sprintf("; %s was restored where nothing was and is left there, since something was saved in it meanwhile", p)
				}
				if err := os.Rename(p, staged); err != nil {
					return fmt.Sprintf("; %s was restored where nothing was and could not be taken away again: %v", p, err)
				}
				return ""
			},
			finish: func() string {
				if info, err := os.Lstat(p); err != nil || !info.IsDir() {
					return rooted([]string{p})
				}
				// The folder is staging's own, and only what is in it came out
				// of the backup.
				if err := settleFolder(p); err != nil {
					return openToOthers(p, err)
				}
				return ""
			},
		}, nil
	} else if err != nil {
		return nil, fmt.Errorf("look at %s: %w", p, err)
	}

	aside, err := asideFor(p, snapshotID)
	if err != nil {
		return nil, err
	}

	var done []put
	// stuck is previous copies that are already known not to be back in
	// place, so the aside holding them must be kept.
	var stuck []string
	undo := func() string {
		left := append([]string(nil), stuck...)
		var saved []string
		for i := len(done) - 1; i >= 0; i-- {
			m := done[i]
			if m.touched() {
				saved = append(saved, m.dst)
				if m.old != "" {
					left = append(left, m.old)
				}
				continue
			}
			// What was put at dst came from the snapshot, which still has it.
			if err := os.RemoveAll(m.dst); err != nil {
				left = append(left, m.dst)
				continue
			}
			if m.old != "" {
				if err := moveNew(m.old, m.dst); err != nil {
					left = append(left, m.old)
				}
			}
		}
		done = nil
		said := ""
		if len(saved) > 0 {
			said = fmt.Sprintf("; %s was saved meanwhile and is left as it is", strings.Join(saved, ", "))
		}
		if len(left) > 0 {
			return said + fmt.Sprintf("; could not put back %s — the previous copies are under %s",
				strings.Join(left, ", "), aside)
		}
		_ = os.RemoveAll(aside)
		return said
	}

	// newer reports whether the file at dst was changed after the snapshot's
	// copy at src. restic restores each file's modification time, so this
	// compares the two versions, not when the restore ran.
	kept := 0
	var warnings []string
	var missed, missedBytes int64
	leave := func(src, why string) {
		files, bytes := tally(src)
		missed, missedBytes, warnings = missed+files, missedBytes+bytes, append(warnings, why)
	}
	newer := func(src, dst string) bool {
		if !keepNewer {
			return false
		}
		have, err := os.Lstat(dst)
		if err != nil || !have.Mode().IsRegular() {
			return false
		}
		snap, err := os.Lstat(src)
		if err != nil || !snap.Mode().IsRegular() {
			return false
		}
		return have.ModTime().After(snap.ModTime())
	}

	// place moves src to dst, moving whatever is at dst aside first.
	place := func(src, dst, rel string) error {
		if newer(src, dst) {
			// The copy on disk is the only one of this version; the snapshot's
			// stays in staging and goes with it.
			kept++
			return nil
		}
		is, err := os.Lstat(src)
		if err != nil {
			return err
		}
		old := ""
		if have, err := os.Lstat(dst); err == nil {
			if have.IsDir() {
				// No backup has what is in it, or this one would have a folder there too.
				leave(src, folderHere(dst))
				return nil
			}
			old = filepath.Join(aside, rel)
			if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
				return err
			}
			meanwhile("before it is moved aside", dst)
			if err := os.Rename(dst, old); err != nil {
				return fmt.Errorf("move %s aside: %w; is it open?", dst, err)
			}
			if newer(src, old) { // it was saved a moment ago
				if err := moveNew(old, dst); err != nil {
					stuck = append(stuck, old)
					return fmt.Errorf("move %s back, which was saved a moment ago: %w", dst, err)
				}
				kept++
				return nil
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		was := allIn(src)
		meanwhile("once it is moved aside", dst)
		err = moveBy(moveNew, src, dst, nil)
		if errors.Is(err, errChanged) && !is.IsDir() {
			// Somebody saved it in that moment, or a program that missed it has made an empty
			// one. That stays, and what was there before is not back if this is undone.
			if old != "" {
				stuck = append(stuck, old)
			}
			alt, err := moveFree(src, func() (string, error) { return freeName(dst, "from backup") }, nil)
			if err != nil {
				return fmt.Errorf("move %s beside what was saved there a moment ago: %w", dst, err)
			}
			warnings = append(warnings, fmt.Sprintf("%s was saved while it was being restored and stays; the backed-up one is %s", dst, alt))
			done = append(done, put{dst: alt, was: was})
			return nil
		}
		if err != nil {
			if old != "" {
				if berr := moveNew(old, dst); berr != nil {
					// The previous copy is only in the aside now.
					stuck = append(stuck, old)
				}
			}
			return fmt.Errorf("move %s into place: %w", dst, err)
		}
		done = append(done, put{dst: dst, old: old, was: was})
		return nil
	}

	walkErr := filepath.WalkDir(staged, func(src string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(staged, src)
		if err != nil {
			return err
		}
		dst := p
		if rel != "." {
			dst = filepath.Join(p, rel)
		}
		if !d.IsDir() {
			return place(src, dst, rel)
		}
		// A directory merges into one already there, and otherwise goes in
		// whole — which is also how a file standing where the snapshot has a
		// directory gets replaced. A link to a folder is one: someone has moved
		// it to where there is more room.
		if info, err := os.Stat(dst); err == nil && info.IsDir() {
			return nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		} else if err == nil && keepNewer && info.Mode().IsRegular() {
			if folder, err := d.Info(); err == nil && info.ModTime().After(folder.ModTime()) {
				leave(src, fileHere(dst))
				return fs.SkipDir
			}
		}
		if err := place(src, dst, rel); err != nil {
			return err
		}
		return fs.SkipDir
	})
	if walkErr != nil {
		return nil, fmt.Errorf("restore into %s: %w%s", p, walkErr, undo())
	}

	return &merged{
		undo:     undo,
		kept:     kept,
		warnings: warnings,
		missed:   missed, missedBytes: missedBytes,
		finish: func() string {
			var in []string
			for _, m := range done {
				in = append(in, m.dst)
			}
			warn := rooted(in)
			if err := removeAside(aside); err != nil {
				warn = fmt.Sprintf("the replaced copies under %s could not be removed: %v", aside, err)
			}
			return warn
		},
	}, nil
}

// rooted has what was moved into place get its permissions from there. It was
// restored at the root of a drive, and what that passes on lets every account
// on the PC read and change it: letters came back into Documents open to all.
func rooted(moved []string) (warn string) {
	for _, p := range moved {
		if err := settle(p); err != nil {
			warn = openToOthers(p, err)
		}
	}
	return warn
}

func openToOthers(p string, err error) string {
	return fmt.Sprintf("other accounts on this PC may be able to read and change %s: %v", p, err)
}

// removeAside deletes the previous copies of replaced files. They are the
// user's own files, so unlike staging their permissions are never taken over
// to force the delete: what cannot be removed is left and reported.
func removeAside(root string) error {
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.RemoveAll(root); err == nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr == nil {
			if info, err := d.Info(); err == nil {
				_ = os.Chmod(p, info.Mode()|0o200)
			}
		}
		return nil
	})
	return os.RemoveAll(root)
}

// safeName reduces an identifier to something usable as a directory name.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "snapshot"
	}
	return b.String()
}
