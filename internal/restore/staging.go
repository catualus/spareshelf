package restore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/procgroup"
	"github.com/catualus/spareshelf/internal/restic"
)

// What a restore fetches goes into a folder of its own first, and from there to where it
// belongs once it is known to be whole. That folder is on the same drive, so that moving
// something is no second copy of it.

// stagingName begins the name of each such folder. The PC and the process that made it come next.
const stagingName = restic.StagingName

// PCName is what this PC is called. Tests have a name of their own in each process, so that those
// which run at the same time leave each other's folders alone, and those of whoever runs them.
var PCName = os.Hostname

// thisPC tells the folders of this PC from those that another one has made on the same server.
func thisPC() string {
	name, _ := PCName()
	sum := sha256.Sum256([]byte(strings.ToLower(name)))
	return fmt.Sprintf("%x", sum[:3])
}

// newStaging makes such a folder in dir, and clears away those that are no longer in use there.
//
// What a folder or a drive passes on can let every account of this PC in, to read what is fetched
// and to change it before it is where it belongs, for a week if that is cut off. So the folder is
// closed to all but whoever restores, and what is in it has to take after the folder that it goes
// to in the end; see settle and settleNew.
func newStaging(dir string) (string, error) {
	SweepStaging(dir)
	at, err := os.MkdirTemp(dir, stagingPrefix())
	if err == nil {
		closeOff(at)
	}
	return at, err
}

func stagingPrefix() string { return fmt.Sprintf("%s%s-%d-", stagingName, thisPC(), os.Getpid()) }

// stagingFor makes one for something that goes to p: at the top of the drive, out of the way of
// what is backed up from there, or as near to p as it may be made. make is how.
func stagingFor(p string, make func(dir string) (string, error)) (string, error) {
	at, err := make(topOf(p))
	said, why := errors.AsType[Refused](err)
	if err != nil && !why {
		at, err = make(nearest(p))
		said, why = errors.AsType[Refused](err)
	}
	switch {
	case err == nil:
		return at, nil
	case why:
		return "", said
	case errors.Is(err, fs.ErrNotExist):
		return "", Refused(driveOf(p) + `\ is not there right now, so nothing was restored to it`)
	}
	return "", Refused(fmt.Sprintf("Windows does not let Spareshelf write to %s, so nothing was restored: %v", driveOf(p), reason(err)))
}

// nearest is the folder that is there already of those that p is in, p itself included.
func nearest(p string) string {
	for {
		info, err := os.Stat(p)
		if err == nil && info.IsDir() || filepath.Dir(p) == p {
			return p
		}
		p = filepath.Dir(p)
	}
}

// driveOf is what to call the drive that p is on, or the share, in a sentence.
func driveOf(p string) string {
	if name := strings.TrimRight(filepath.VolumeName(p), `\`); name != "" {
		return name
	}
	return p
}

// unlock has whoever runs this be able to use all of what restic has put into dir.
func unlock(dir string) {
	if locked(dir) {
		adopt(dir)
	}
}

// RemoveStaging deletes a staging tree, working past the two things that stop
// it: read-only bits, and inherited ACLs.
//
// restic reproduces the source's permissions on what it restores, so a staging
// copy of a tree containing something like "C:\Users" ends up with that
// directory's ACL — which denies the current user the delete. The contents have
// already been renamed out by then, so what is left is an empty skeleton, but
// one accumulates at the drive root per in-place restore. A drill found exactly
// that, and clearing it by hand needed takeown and icacls.
//
// os.Chmod does not touch Windows ACLs, so resetting them means asking Windows.
func RemoveStaging(root string) error {
	if err := os.RemoveAll(root); err == nil {
		return nil
	}

	// Read-only bits first; they are the cheaper and more common cause.
	writable(root)
	if err := os.RemoveAll(root); err == nil {
		return nil
	}

	// And once more, since a folder with the permissions of C:\Users keeps its bit until then.
	// On a drive it goes in spite of that, and on a share it does not.
	resetACLs(root)
	writable(root)
	return os.RemoveAll(root)
}

// writable takes the read-only bit off everything in root, as far as Windows lets it.
func writable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			_ = os.Chmod(p, info.Mode()|0o200)
		}
		return nil
	})
}

// Kept is for how long what a restore had fetched when it was cut off is there for the next one
// to go on from. It is also after how long without a change a staging folder is no longer in use
// where nobody can tell whose it was.
const Kept = 7 * 24 * time.Hour

var stateOf = procgroup.StateOf // a test has a process of somebody else's

// SweepStaging removes the staging folders in dir that earlier restores have left there because
// they were cut off. One that another restore can go on from goes when it has been Kept. So does
// one of another PC, or of a Spareshelf that did not write into the name whose it is: it may be in
// use.
//
// Called before a new one is made. Errors are deliberately ignored: failing to tidy up after a
// previous restore is no reason to refuse this one.
func SweepStaging(dir string) {
	for _, s := range stagingIn(dir) {
		old := time.Since(s.changed) > Kept
		switch {
		case s.held, !(s.idle && !s.noted || (s.idle || s.pid == 0) && old):
		case !mine(s.dir):
			// Whoever made it may still be changing what is in there, so nobody's permissions
			// are touched for it.
			_ = os.RemoveAll(s.dir)
		case !s.noted:
			_ = RemoveStaging(s.dir)
		case inUse.begin(s.dir):
			_ = inUse.clear(s.dir)
		}
	}
}

// stagingDir is a staging folder that there is.
type stagingDir struct {
	dir     string
	changed time.Time
	pid     int  // of the program of this PC that made it, or 0 where that cannot be told
	noted   bool // it says what it is for, so another restore can go on from there
	held    bool // a restore is at it right now
	idle    bool // none is, and it is this PC's
	orphan  bool // the program of this PC that made it has ended
}

// stagingIn is every such folder in dir.
func stagingIn(dir string) (found []stagingDir) {
	all, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range all {
		name, ok := strings.CutPrefix(e.Name(), stagingName)
		s := stagingDir{dir: filepath.Join(dir, e.Name())}
		info, err := os.Lstat(s.dir)
		if !ok || err != nil || !info.IsDir() {
			continue
		}
		s.changed = info.ModTime()
		if own, ok := strings.CutPrefix(name, thisPC()+"-"); ok {
			_, _ = fmt.Sscanf(own, "%d-", &s.pid)
		}
		s.noted = hasNote(s.dir)
		var told bool
		s.held, told = lockedBy(s.dir)
		s.orphan = s.pid > 0 && (s.pid == os.Getpid() || !procgroup.Running(s.pid, s.changed))
		switch s.held = s.held || inUse.has(s.dir); {
		case s.pid <= 0:
			s.pid = 0
		case s.held:
		case told && s.noted: // one without a note may be of a restore that takes no lock
			s.idle = true
		case s.pid == os.Getpid():
			s.idle = s.noted
		case stateOf(s.pid) == procgroup.Hidden:
			// That of somebody else who is signed in on this PC. Windows does not say what it is,
			// and it may be fetching into there right now.
			s.pid = 0
		default:
			s.idle = s.orphan
		}
		found = append(found, s)
	}
	return found
}

// unfinishedName begins the name of a folder that a whole backup is restored into.
const unfinishedName = "Unfinished restore of "

// unfinished is the folder in target that a backup is restored into until all of it is there,
// and whether an earlier restore of the same one got only as far as that. Its name is for
// whoever finds it. It is in use from here on, until the caller ends that.
func unfinished(ctx context.Context, target, snapshotID string, opt Options) (work string, again bool, err error) {
	work = filepath.Join(target, unfinishedName+"backup "+shortID(snapshotID))
	// Only an ID is sure to be of the same backup, and what was chosen of it may have been
	// something else.
	for n := 1; len(opt.Include) == 0 && isID(snapshotID); n++ {
		at := work
		if n > 1 { // as freeFolder names them
			at = fmt.Sprintf("%s (%d)", work, n)
		}
		info, err := os.Lstat(at)
		if err != nil {
			break
		}
		// That of somebody else who uses this PC is closed to whoever runs this, or would not be
		// closed to them. Theirs is by the next name then.
		if !info.IsDir() || !mine(at) {
			continue
		}
		if err := awaitServer(ctx, at, func() bool {
			held, _ := lockedBy(at)
			return held && !inUse.has(at)
		}); err != nil {
			return "", false, err
		}
		if !inUse.begin(at) {
			return "", false, Refused("what an earlier restore of this backup left in " + at + " is being deleted or gone on with right now, " +
				"so nothing was restored")
		}
		if _, err := os.ReadDir(at); err == nil && secured(at) {
			return at, true, nil
		}
		inUse.unlock(at)
		inUse.end(at)
	}
	if work, err = freeFolder(work); err != nil {
		return "", false, err
	}
	if err = os.Mkdir(work, 0o755); err != nil {
		return "", false, err
	}
	closeOff(work)
	inUse.begin(work)
	return work, false, nil
}

func isID(s string) bool { return len(s) >= 8 && strings.Trim(s, "0123456789abcdef") == "" }

func shortID(s string) string {
	if isID(s) {
		return s[:8]
	}
	return safeName(s)
}

// finished moves what was restored into work, a folder in target, to where it stays, and says
// where that is. It is target, unless that has something of the same backup's folders already:
// somebody may have been working on what an earlier restore put there. Then it stays in a folder
// of its own.
func finished(work, target string, opt Options) (string, error) {
	paths := slices.Concat(opt.Include, opt.Paths)
	taken := slices.ContainsFunc(paths, func(p string) bool { return exists(inside(target, restic.TreePath(p))) })
	if !taken && up(work, target, len(paths) > 0) == nil {
		_ = inUse.clear(work)
		return target, nil
	}
	name := opt.Name
	if name == "" {
		name = strings.TrimPrefix(filepath.Base(work), unfinishedName)
	}
	own, err := freeFolder(filepath.Join(target, name))
	// Not work itself by another name, since that is closed to others and passes that on.
	if err == nil {
		err = os.Mkdir(own, 0o755)
	}
	if err == nil {
		if err = up(work, own, false); err != nil {
			_ = os.Remove(own)
		}
	}
	if err != nil {
		return work, err
	}
	_ = inUse.clear(work)
	return own, nil
}

// exists reports whether there is anything at p, or nobody can say.
func exists(p string) bool {
	_, err := os.Lstat(p)
	return !missing(err)
}

// up moves everything in from, but the lock, to where it is in to. A folder that is in both is
// gone into if that is allowed: it is on the way to those that were backed up. If there is
// anything else in the way, nothing is moved.
func up(from, to string, into bool) (err error) {
	var done [][2]string
	defer func() {
		if err != nil {
			for _, m := range slices.Backward(done) {
				_ = os.Rename(m[1], m[0])
			}
		}
	}()
	root := from
	var each func(from, to string) error
	each = func(from, to string) error {
		all, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, e := range all {
			src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
			if ours(root, src) {
				continue
			}
			if info, err := os.Stat(dst); err == nil && info.IsDir() && e.IsDir() && into {
				if err := each(src, dst); err != nil {
					return err
				}
				continue
			}
			if exists(dst) {
				return fmt.Errorf("%s is there already", dst)
			}
			if err := move(src, dst, nil); err != nil {
				return err
			}
			done = append(done, [2]string{src, dst})
		}
		return nil
	}
	if err = each(from, to); err == nil {
		for _, m := range done {
			_ = settleNew(m[1])
		}
	}
	return err
}

// patience is how long a restore waits altogether for files that something else has open. With
// none given it waits for each as long as it does for a single one.
type patience struct {
	ctx  context.Context
	left time.Duration
}

// perFile is how long it waits for one. What is refused for longer than that is refused.
var perFile = 10 * time.Second

func newPatience(ctx context.Context) *patience { return &patience{ctx, time.Minute} }

// patiently does something to a file, again and again while it is in use.
//
// A restore has just written thousands of files, and antivirus scanning or the search indexer
// opening them is the norm, not the exception: a rename of their folder in that window fails
// with "access denied" or a sharing violation and succeeds a second later. Failing the whole
// restore on the first try, as it used to, made it fail most of the time on a large folder.
func patiently(p *patience, do func() error) error {
	if p == nil {
		p = &patience{context.Background(), perFile}
	}
	wait, until := 100*time.Millisecond, max(0, p.left-perFile)
	for {
		err := do()
		if err == nil || !transientRenameError(err) || p.left <= until {
			return err
		}
		select {
		case <-p.ctx.Done():
			return err
		case <-time.After(wait):
		}
		p.left -= wait
		if wait < time.Second {
			wait *= 2
		}
	}
}

// move is os.Rename that waits out a file held open for a moment, and that copies one which
// belongs on another drive.
func move(src, dst string, p *patience) error { return moveBy(os.Rename, src, dst, p) }

// meanwhile is where a test does what somebody may do at the worst moment, which it says.
var meanwhile = func(when, p string) {}

// errChanged is that a file was changed while it was waited for, or is there now where none was.
var errChanged = errors.New("it was changed a moment ago")

// oldSuffix is on the name of a file that is being replaced, for the moment that takes. If the
// PC goes off right then, the file is there by that name.
const oldSuffix = ".spareshelf-old"

// leftAside is errChanged where what was there before, a program that is running for instance,
// could not be deleted, and is by this name now.
type leftAside string

func (l leftAside) Error() string { return "what was there before is in use and is now " + string(l) }
func (l leftAside) Unwrap() error { return errChanged }

// moveFree is move to a name that is free, which free gives. Where something has taken it by
// then, that stays and there is another one.
func moveFree(src string, free func() (string, error), p *patience) (dst string, err error) {
	for range 10 {
		if dst, err = free(); err != nil {
			return dst, err
		}
		if err = moveBy(moveNew, src, dst, p); !errors.Is(err, errChanged) {
			break
		}
	}
	return dst, err
}

// moveOver is move to where have is, as long as that stays as it is. What is open in a
// program is often waited for until it is saved there.
func moveOver(src, dst string, have fs.FileInfo, p *patience) error {
	return moveBy(func(src, dst string) error { return replace(src, dst, have) }, src, dst, p)
}

// moveBy is move, with how a file gets its place on the same drive.
func moveBy(put func(src, dst string) error, src, dst string, p *patience) error {
	try := func(src string) error { return patiently(p, func() error { return put(src, dst) }) }
	err := try(src)
	if otherDrive(err) {
		if info, serr := os.Lstat(src); serr == nil && info.Mode().IsRegular() {
			return moveAcross(src, dst, try)
		}
	}
	return err
}
