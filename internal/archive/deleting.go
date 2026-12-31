package archive

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

// localFile is a file on disk. It is kept by its lowercased path because
// Windows treats two spellings as one file, but the real spelling is carried
// alongside: it is what gets passed to os.Remove, and deleting by a name the
// caller never saw is the kind of shortcut that works until it does not.
type localFile struct {
	path  string
	size  int64
	mtime time.Time
	look
	root string // the folder it was found in
}

// look is what there is to know of a file besides its size and date.
type look struct {
	mark
	// names is how many names it has, or 0 if nobody says. Its contents are gone when the last
	// one is. id is what tells them for names of the same file, for one that has several.
	names uint32
	id    fileID
}

// fileID is a file on any of this PC's drives, whatever its name. It is as Windows has it.
type fileID struct {
	volume uint64
	file   [16]byte
}

// mark tells what a file is like now from what it is like after any change to it, its size
// and date aside. Those two are not enough where the file is deleted next: a VeraCrypt
// container that is used while the archive is on its way keeps both, and what had been
// stored of it was not what went.
//
// It is the number that Windows gave its last change, which nobody can set back, and the
// time of that, for a drive on which changes are not numbered. Reading a file moves neither.
// A drive that knows nothing of the kind gives none, and there the size and date have to do.
//
// They have to do as well for a file that is only online, in OneDrive. To read one is to
// have it fetched, and that moves both.
type mark struct {
	number, changed int64
	online          bool
}

// same reports whether a file that had this mark first and has the other now is as it was.
func (m mark) same(now mark) bool { return m == now || m.online }

// Kept is a file that is still here once its folder has been archived, and why.
type Kept struct{ Path, Why string }

const (
	notStored = "not stored"
	changed   = "changed meanwhile"
	came      = "came meanwhile"
	open      = "open in another program"
)

// few is how many of the files that are still here are told by name.
const few = 10

// keep counts a file that is still here.
func (r *Result) keep(path, why string) {
	r.KeptFiles++
	if len(r.Kept) < few {
		r.Kept = append(r.Kept, Kept{Path: path, Why: why})
	}
}

// warn has the history say of each of them why it is here, as far as they are told by name.
func (r *Result) warn() {
	for _, k := range r.Kept {
		r.Warnings = append(r.Warnings, k.Path+" is still here: "+k.Why)
	}
	if more := r.KeptFiles - int64(len(r.Kept)); more > 0 {
		r.Warnings = append(r.Warnings, count(more, "more file is", "more files are")+" still here")
	}
}

// count is a number with what it is of: "1 file", "3 files".
func count[N int | int64](n N, one, many string) string {
	if n != 1 {
		one = many
	}
	return fmt.Sprintf("%d %s", n, one)
}

// deleting takes files off this PC.
type deleting struct {
	res *Result
	// others are the names of the files that have more than one, which are still to go.
	others map[fileID][]string
	// now is the mark of such a file since one of its names went. Windows takes that for a
	// change to the file, and the other names would never go.
	now map[fileID]mark
	why map[string]string // what did not go, by its lowercased path
	// notOnline is as in Options.
	notOnline bool
}

func newDeleting(res *Result, files []localFile) *deleting {
	d := &deleting{res: res, others: map[fileID][]string{}, now: map[fileID]mark{}, why: map[string]string{}}
	for _, f := range files {
		if f.id != (fileID{}) {
			d.others[f.id] = append(d.others[f.id], f.path)
		}
	}
	return d
}

func (d *deleting) keep(path, why string) { d.why[strings.ToLower(path)] = why }

// stored deletes a file that every storage has, while it is still the one they have.
//
// One that has been written to since, by an autosave or a download that ends, may hold more than
// they do, and stays. So does one that another program has open, and it keeps none of
// the rest here. An error is that there is no use in going on.
func (d *deleting) stored(ctx context.Context, f localFile) error {
	info, err := os.Lstat(f.path)
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(err, fs.ErrNotExist):
		return d.missing(f)
	case err != nil:
		d.keep(f.path, reason(err))
		return nil
	}
	was, is := f.mark, lookAt(f.path)
	if now, ok := d.now[f.id]; ok {
		was = now
	}
	if info.Size() != f.size || !info.ModTime().Equal(f.mtime) || was != (mark{}) && !was.same(is.mark) {
		d.keep(f.path, changed)
		return nil
	}
	gone, err := d.remove(f, is)
	if gone {
		d.res.Deleted++
	}
	return err
}

// skipped deletes a file that is in no backup, and was to go as well.
func (d *deleting) skipped(ctx context.Context, f localFile) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	before := d.res.FreedBytes
	gone, err := d.remove(f, lookAt(f.path))
	if gone {
		d.res.SkippedFiles++
		d.res.SkippedBytes += d.res.FreedBytes - before
	}
	return err
}

func (d *deleting) remove(f localFile, is look) (gone bool, err error) {
	switch err := os.Remove(f.path); {
	case errors.Is(err, fs.ErrNotExist):
		return false, d.missing(f)
	case err != nil:
		d.keep(f.path, reason(err))
		return false, nil
	}
	if is.names <= 1 {
		d.res.FreedBytes += f.size
		return true, nil
	}
	left := slices.DeleteFunc(d.others[f.id], func(p string) bool { return p == f.path })
	d.others[f.id] = left
	for _, p := range left {
		if m := lookAt(p).mark; m != (mark{}) {
			d.now[f.id] = m
			break
		}
	}
	return true, nil
}

// missing is what to make of a file that is not here any more. Somebody may have deleted it. But
// a drive that has been pulled out is missing every file, and nothing on it was deleted.
func (d *deleting) missing(f localFile) error {
	if f.root == "" {
		return nil
	}
	if _, err := os.Stat(f.root); err != nil {
		return &GoneError{Path: f.root, Err: err, Began: d.res.Deleted > 0}
	}
	return nil
}

// reason is why a file could not be deleted, in a few words.
func reason(err error) string {
	if isOpen(err) {
		return open
	}
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		err = e.Err
	}
	return "could not be deleted: " + strings.TrimSuffix(err.Error(), ".")
}

// lookBack counts what is in the folders after that: what they skip, and what else there is.
//
// It goes by what is there and not by what did not go, since some of it may have come while
// the archive was on its way.
func (d *deleting) lookBack(roots []string, skips func(localFile) bool, key func(path string) bool) {
	seen := map[string]bool{} // one of the folders can be in another
	for _, root := range roots {
		_ = walkFiles(context.Background(), root, func(p string, info os.FileInfo) {
			name := strings.ToLower(p)
			if seen[name] {
				return
			}
			seen[name] = true
			why, known := d.why[name]
			switch {
			case known:
				d.res.keep(p, why)
			case key(p):
				d.res.Keys++
			case skips(localFile{path: p, root: root}):
				d.res.LeftFiles++
				d.res.LeftBytes += info.Size()
			case d.notOnline && lookAt(p).online:
				d.res.OnlineFiles++
				d.res.OnlineBytes += info.Size()
			default:
				d.res.keep(p, came)
			}
		})
	}
}
