package restore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// A restore can take days, and it can be cut off: the PC is turned off, the line drops, or
// somebody needs that line for a while. Everything that had come was thrown away then, and the
// next one began from nothing.
//
// Now it stays in its staging folder, with a note of what it is, and the next restore of the
// same takes that folder over. restic compares what is there with the backup, block by block,
// and fetches what is missing.

// noteName is the file with that note. Everything else in a staging folder is in a folder that
// is called after a drive or a server. The two have kept their names from when Spareshelf was called
// FileSync: one on another PC looks for no others, and can want the same folder at the same time.
const noteName = "filesync-restore.json"

// lockName is a file that is open for as long as a restore is at it; see lockFolder.
const lockName = "filesync-restore.lock"

// note is what a staging folder is for.
type note struct {
	// Items is what was to be restored, as the backup calls it.
	Items []string `json:"items"`
	// Snapshot is the backup that it was to come from.
	Snapshot string `json:"snapshot"`
	// Bytes is how much of it had come, where that is known.
	Bytes int64 `json:"bytes,omitempty"`
	// Began is when the first restore that fetched into it did.
	Began time.Time `json:"began,omitzero"`
}

func readNote(dir string) (note, bool) {
	var n note
	data, err := os.ReadFile(filepath.Join(dir, noteName))
	return n, err == nil && json.Unmarshal(data, &n) == nil && len(n.Items) > 0
}

func (n note) write(dir string) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	// Without its note nobody would go on from there, so there is always a whole one.
	// It is on the disk before it goes by that name, or a PC that loses its power a moment later
	// has an empty one.
	at := filepath.Join(dir, noteName)
	f, err := os.OpenFile(at+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = cmp.Or(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(at+".new", at)
}

// hasNote reports whether there is one, or nobody can say right now. What can't be read may be
// all that a restore had fetched in days.
func hasNote(dir string) bool { return exists(filepath.Join(dir, noteName)) }

// ours reports whether p, in the folder that a restore fetches into at dir, is a file of
// Spareshelf's own.
func ours(dir, p string) bool {
	name := filepath.Base(p)
	return filepath.Dir(p) == filepath.Clean(dir) && (name == lockName || name == noteName || name == noteName+".new")
}

// empty reports whether nothing of what a restore had fetched is in dir. Where that can't be
// looked at it says no, since the drive or the server that it is on may only be away for now.
func empty(dir string) bool {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		_, err = os.Stat(filepath.VolumeName(dir) + string(os.PathSeparator))
		return err == nil
	}
	found := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !ours(dir, p) {
			found = true
			return fs.SkipAll
		}
		return err
	})
	return err == nil && !found
}

// goesOnIn reports whether what a restore of n had fetched is all for one of items as well. One
// of a single file has to leave alone what came of the folder around it: that is waited for.
func (n note) goesOnIn(items []string) bool {
	return !slices.ContainsFunc(n.Items, func(was string) bool {
		return !slices.ContainsFunc(items, func(it string) bool { return under(was, it) })
	})
}

// using is the staging folders that this program does something with right now, with the lock of
// each.
type using struct {
	mu   sync.Mutex
	dirs map[string]folderLock
}

var inUse = using{dirs: map[string]folderLock{}}

func (u *using) has(dir string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, has := u.dirs[strings.ToLower(dir)]
	return has
}

// begin reports whether nothing else was using dir until now, in this program or another.
func (u *using) begin(dir string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	key := strings.ToLower(dir)
	if _, has := u.dirs[key]; has {
		return false
	}
	l, held, _ := lockFolder(dir, true) // some servers take none, and then there is only this program
	if held {
		return false
	}
	u.dirs[key] = l
	return true
}

// unlock takes the lock away, for when the folder is to be moved or deleted. It counts as in use
// for this program until the end.
func (u *using) unlock(dir string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if l, has := u.dirs[strings.ToLower(dir)]; has {
		u.release(l)
		u.dirs[strings.ToLower(dir)] = noLock
		_ = os.Remove(filepath.Join(dir, lockName))
	}
}

func (u *using) end(dir string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if l, has := u.dirs[strings.ToLower(dir)]; has {
		u.release(l)
		delete(u.dirs, strings.ToLower(dir))
	}
}

// clear deletes dir, which begin was asked for. That can take minutes, so the lock goes last.
func (u *using) clear(dir string) error {
	defer u.end(dir)
	_ = os.Remove(filepath.Join(dir, noteName))
	all, _ := os.ReadDir(dir)
	for _, e := range all {
		if e.Name() != lockName {
			_ = RemoveStaging(filepath.Join(dir, e.Name()))
		}
	}
	u.unlock(dir)
	if os.Remove(dir) == nil {
		return nil
	}
	if held, _ := lockedBy(dir); held {
		return nil // another restore has begun in there this very moment
	}
	return RemoveStaging(dir)
}

// A server goes on for a while with a file being open to a PC that has lost its power, or its
// connection. Until then what that PC had fetched looks as if it were in use.
var (
	serverPatience = time.Minute
	serverPause    = 5 * time.Second
)

// awaitServer waits for that while stuck says that there is such a folder in dir, and returns
// why nothing is restored if it stays so. To begin from nothing without a word would be hours of
// fetching the same again.
func awaitServer(ctx context.Context, dir string, stuck func() bool) error {
	if !restic.OnNetwork(dir) {
		return nil
	}
	for until := time.Now().Add(serverPatience); stuck(); {
		if ctx.Err() == nil && time.Now().After(until) {
			return Refused("what an earlier restore had fetched to " + driveOf(dir) + " is still in use, as far as that server can tell, " +
				"so nothing was restored. It can take some minutes to notice that this PC was cut off. Restore once more then")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(serverPause):
		}
	}
	return nil
}

// fetching is a staging folder of a restore that another one can go on from.
type fetching struct {
	dir  string
	note note
	// again is that an earlier one had fetched some of it.
	again   bool
	was     note      // and what that was of
	come    int64     // how much of it there is by now, as far as restic has said
	wrote   bool      // that some of it is from this one
	renewed time.Time // when the date of the folder was
}

// stuckIn is whether what a restore of items can go on from in dir is still held for a Spareshelf
// of this PC that has ended; see awaitServer.
func stuckIn(dir string, items []string) func() bool {
	return func() bool {
		return slices.ContainsFunc(stagingIn(dir), func(s stagingDir) bool {
			n, some := readNote(s.dir)
			return s.held && s.orphan && !inUse.has(s.dir) && some && n.goesOnIn(items)
		})
	}
}

// secured has what an earlier restore had fetched to at be ready to go on in: closed to others
// as a new one is, all of it open to whoever runs this, and without links. One that somebody else
// has put there would lead what is written, and what is deleted, to wherever they like. Those of
// the backup's own restic makes anew. It reports whether that is so.
func secured(at string) bool {
	unlinked(at) // before anybody's permissions are changed in there
	closeOff(at)
	unlock(at) // that is done when a restore ends, and that one may have been killed
	return unlinked(at)
}

// fetchInto has a folder in dir for a restore of items: the one of an earlier restore of the
// same that was cut off, or else a new one.
func fetchInto(ctx context.Context, dir, snapshotID string, items []string) (*fetching, error) {
	if err := awaitServer(ctx, dir, stuckIn(dir, items)); err != nil {
		return nil, err
	}
	now := time.Now()
	n := note{Items: items, Snapshot: snapshotID, Began: now}
	for _, was := range leftIn(dir, snapshotID, items) {
		at := was.dir
		if !inUse.begin(at) {
			continue // another restore was quicker
		}
		if !secured(at) {
			inUse.end(at)
			continue
		}
		goOn := n
		goOn.Bytes = was.note.Bytes
		// A backup that was made since can have files that were changed after that one began.
		if !was.note.Began.IsZero() && sameBackup(was.note.Snapshot, snapshotID) {
			goOn.Began = was.note.Began
		}
		if err := goOn.write(at); err != nil {
			inUse.end(at)
			return nil, err
		}
		renew(at)
		SweepStaging(dir)
		return &fetching{dir: at, note: goOn, again: true, was: was.note, come: goOn.Bytes, renewed: now}, nil
	}
	at, err := newStaging(dir)
	if err != nil {
		return nil, err
	}
	inUse.begin(at)
	if err := n.write(at); err != nil {
		_ = inUse.clear(at)
		return nil, err
	}
	return &fetching{dir: at, note: n, renewed: now}, nil
}

// left is a staging folder that a restore was cut off with.
type left struct {
	stagingDir
	note note
}

// leftIn is each of those in dir that a restore of items can go on from, one of the same backup
// first. One of another backup will do as well, such as that of an archive which two storages
// have: whatever is not the same in this one is written anew, and what it does not have goes.
func leftIn(dir, snapshotID string, items []string) (found []left) {
	for _, s := range stagingIn(dir) {
		n, some := readNote(s.dir)
		if !s.idle || !some || !n.goesOnIn(items) || !mine(s.dir) {
			continue
		}
		if l := (left{s, n}); sameBackup(n.Snapshot, snapshotID) {
			found = slices.Insert(found, 0, l)
		} else {
			found = append(found, l)
		}
	}
	return found
}

// sameBackup reports whether two IDs are of one, which may be cut short.
func sameBackup(a, b string) bool {
	return isID(a) && isID(b) && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// renew has it count as in use just now. By its date is told when it has been Kept.
func renew(dir string) {
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
}

// unlinked takes every link out of a folder that restic is to go on in, and reports whether none
// is left. What they lead to stays. There may be one in a folder that can't be looked into.
func unlinked(root string) bool {
	none := true
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || isLink(p, d) && os.Remove(p) != nil {
			none = false
		}
		return nil
	})
	return none
}

// heard is emit, which goes by what restic says to know how much has come.
func (f *fetching) heard(emit func(restic.Event)) func(restic.Event) {
	return func(ev restic.Event) {
		if s, ok := ev.(restic.Status); ok {
			f.come, f.wrote = max(f.come, s.BytesDone), f.wrote || s.Writing
			if time.Since(f.renewed) > time.Hour {
				// Another PC that restores to the same server goes by that date.
				f.renewed = time.Now()
				renew(f.dir)
			}
		}
		emit(ev)
	}
}

// over is that the restore has ended with err. What had come stays if there is anything to go on
// from, and r says so.
//
// Not where the drive was full: whatever else goes on there needs the room more than another
// restore needs the time.
func (f *fetching) over(r *Result, err error) {
	_, full := errors.AsType[fullError](err)
	// restic makes the files before it has anything to put into them.
	if err != nil && !full && (f.again || f.come > 0) && !empty(f.dir) {
		f.note.Bytes = f.come
		if f.again && !f.wrote && !f.note.goesOnIn(f.was.Items) {
			// One of more than that was begun and ended at once. What there is is still all
			// for the one before.
			r.LeftBefore = f.was.write(f.dir) == nil
		}
		if !r.LeftBefore {
			_ = f.note.write(f.dir) // it is there from before, with less in it
		}
		unlock(f.dir) // so that whoever finds it can delete it
		renew(f.dir)
		r.Left, r.LeftBytes = f.dir, f.come
		inUse.end(f.dir)
		return
	}
	if rerr := inUse.clear(f.dir); rerr != nil {
		r.Warnings = append(r.Warnings, "could not remove "+f.dir+": "+rerr.Error())
	}
}

// fetched is how many files of items there are in a staging folder, and how large they are.
func fetched(dir string, items []string) (files, bytes int64) {
	for _, it := range items {
		n, size := tally(stagedAt(dir, it))
		files, bytes = files+n, bytes+size
	}
	return files, bytes
}

// room is nil if there is enough of it on the drive of p for what is still to be fetched. What
// other restores were cut off with goes if that is all it takes, and res says so. wanted is
// FileOptions'.
func (p part) room(ctx context.Context, snapshotID string, items []string, wanted func(dir string) bool, res *FilesResult) error {
	free := freeAt(p.top)
	if free <= 0 || p.size <= free {
		return nil
	}
	need := p.size
	in := []string{p.top} // where stagingFor has them, in that order
	if near := nearest(p.first); !strings.EqualFold(near, p.top) {
		in = append(in, near)
	}
	goOn := ""
	for _, dir := range in {
		// Until a server has let go of it, what came does not count as that, and there would be no
		// room for all of it anew.
		if err := awaitServer(ctx, dir, stuckIn(dir, items)); err != nil {
			return err
		}
		if l := leftIn(dir, snapshotID, items); goOn == "" && len(l) > 0 {
			goOn = l[0].dir
			_, there := fetched(goOn, p.take)
			if need -= there; need <= free {
				return nil
			}
		}
	}
	var spare []string
	more := int64(0)
	for _, dir := range in {
		for _, s := range stagingIn(dir) {
			if s.idle && mine(s.dir) && s.dir != goOn && !(wanted != nil && wanted(s.dir)) {
				_, size := tally(s.dir)
				spare, more = append(spare, s.dir), more+size
			}
		}
	}
	if need > free+more {
		return noRoom(p.first, need, free)
	}
	for _, dir := range spare {
		if !inUse.begin(dir) || inUse.clear(dir) != nil {
			return noRoom(p.first, need, free)
		}
	}
	res.Warnings = append(res.Warnings, "what an earlier restore had fetched before it was cut off was deleted, to make room for this one")
	return nil
}

// Renew has what a restore was cut off with be Kept from ended on, unless it is already. It is for
// when that comes out only later, as after the PC lost its power, and for a drive that was not
// there when the restore ended.
func Renew(dir string, ended time.Time) {
	if info, err := os.Lstat(dir); err == nil && info.ModTime().Before(ended) &&
		isLeft(dir) && strings.HasPrefix(filepath.Base(dir), stagingName) {
		_ = os.Chtimes(dir, ended, ended)
	}
}

// Discard deletes what a restore was cut off with, which is at a Result's Left. Anything else it
// lets be, and what a restore is doing something with.
func Discard(dir string) error {
	switch {
	case !exists(dir):
		return nil
	case !isLeft(dir):
		return errors.New(dir + " is not what a restore has left, so it stays")
	case !inUse.begin(dir):
		return errors.New("a restore is using " + dir + " right now")
	}
	return inUse.clear(dir)
}

// Came reports whether there is anything in dir that a restore had fetched, for one that ended
// without a word.
func Came(dir string) bool { return isLeft(dir) && !empty(dir) }

// CameOf is the ID of the backup that what came in dir is of, as far as that is noted there.
func CameOf(dir string) string {
	if !isLeft(dir) {
		return ""
	}
	n, _ := readNote(dir)
	return n.Snapshot
}

// isLeft reports whether dir is a folder that a restore fetches into, by its name and what it is.
func isLeft(dir string) bool {
	name := filepath.Base(dir)
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && (strings.HasPrefix(name, stagingName) || strings.HasPrefix(name, unfinishedName))
}
