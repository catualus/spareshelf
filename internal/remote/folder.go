package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Folder is one folder on storage, whatever kind of storage that is.
type Folder interface {
	// Each goes through every file in it, however deep it lies, and through none
	// when the folder is not there. do is told of one at a time, by its path from
	// there, with slashes in it.
	Each(ctx context.Context, do func(name string, e Entry)) error
	// Count is Each for a folder in which somebody else can do as they like. It goes on
	// past whatever it is not let into and past more than anyone could count, and tells
	// missed of that, "" for all that comes after. One folder that is closed would
	// otherwise hide everything else that is there.
	Count(ctx context.Context, do func(name string, e Entry), missed func(name string)) error
	// List is what is in a folder in it, or in the folder itself for "".
	List(ctx context.Context, name string) ([]Entry, error)
	// Mkdir makes a folder in it, or the folder itself for "", with those above
	// it that are missing. One that is there already is no error.
	Mkdir(ctx context.Context, name string) error
	// Read is a whole file in it, which may be no larger than most.
	Read(ctx context.Context, name string, most int64) ([]byte, error)
	// Write puts data into a file in it, in place of what was in the file. The
	// folder has to be there, except where there are none, as in S3.
	Write(ctx context.Context, name string, data []byte) error
	// Remove deletes a file in it.
	Remove(ctx context.Context, name string) error
	// Clear deletes everything in it but the file called keep, and tells gone of each
	// file that went, one at a time. A link goes, and what it leads to is left alone.
	// It is over once nothing else is there. What will not go is an error, after the
	// rest is gone.
	Clear(ctx context.Context, keep string, gone func(size int64)) error
	// Close ends the session it is reached through.
	Close() error
}

// Size is how much everything in a folder comes to, and nothing at all when it is
// not there.
func Size(ctx context.Context, f Folder) (int64, error) {
	var total int64
	if err := f.Each(ctx, func(_ string, e Entry) { total = Plus(total, e.Size) }); err != nil {
		return 0, err
	}
	return total, nil
}

// Plus adds a size that storage gave, which can be any number at all. The sum
// stays far below where numbers start again from the other end.
func Plus(total, size int64) int64 {
	const most = 1 << 60
	return min(total+min(max(size, 0), most), most)
}

// In is one folder on the server. A path without a slash in front begins where
// the login starts out.
func (s *SFTP) In(dir string) Folder { return onServer{at: s, dir: dir} }

type onServer struct {
	at   *SFTP
	dir  string
	mine bool // see Private
}

// Private is a folder in which nobody but the login that makes something can get at it, as
// restic has it. A server gives other accounts on it more than that, unless it is told. And
// restic goes by the config of a repository: where a group may read that one, it lets the
// group write everything else.
//
// Only a server is asked. Here Windows goes by the folder, and a bucket by its key.
func Private(f Folder) Folder {
	if on, ok := f.(onServer); ok {
		on.mine = true
		return on
	}
	return f
}

// mode is one of a file or folder, if this is Private.
func (f onServer) mode(mine uint32) uint32 {
	if f.mine {
		return mine
	}
	return 0
}

func (f onServer) Each(ctx context.Context, do func(string, Entry)) error {
	return f.at.Each(ctx, f.dir, do)
}
func (f onServer) Count(ctx context.Context, do func(string, Entry), missed func(string)) error {
	return f.at.Count(ctx, f.dir, do, missed)
}
func (f onServer) List(ctx context.Context, name string) ([]Entry, error) {
	return f.at.List(ctx, path.Join(f.dir, name))
}
func (f onServer) Mkdir(ctx context.Context, name string) error {
	return f.at.mkdirAll(ctx, path.Join(f.dir, name), f.mode(0o700))
}
func (f onServer) Read(ctx context.Context, name string, most int64) ([]byte, error) {
	return f.at.Read(ctx, path.Join(f.dir, name), most)
}
func (f onServer) Write(ctx context.Context, name string, data []byte) error {
	return f.at.write(ctx, path.Join(f.dir, name), data, f.mode(0o600))
}
func (f onServer) Remove(ctx context.Context, name string) error {
	return f.at.Remove(ctx, path.Join(f.dir, name))
}
func (f onServer) Clear(ctx context.Context, keep string, gone func(int64)) error {
	return f.at.Clear(ctx, f.dir, keep, gone)
}
func (f onServer) Close() error { return f.at.Close() }

// In is one folder in a bucket.
func (s *S3) In(bucket, dir string) Folder { return inBucket{s, bucket, dir} }

type inBucket struct {
	at          *S3
	bucket, dir string
}

func (f inBucket) Each(ctx context.Context, do func(string, Entry)) error {
	return f.at.Each(ctx, f.bucket, f.dir, do)
}

// Count has nothing to go past but the end of a list that is too long. No part of a bucket
// is closed to a key that gets the list of it.
func (f inBucket) Count(ctx context.Context, do func(string, Entry), missed func(string)) error {
	err := f.at.Each(ctx, f.bucket, f.dir, do)
	if errors.Is(err, errTooMuch) {
		missed("")
		return nil
	}
	return err
}
func (f inBucket) List(ctx context.Context, name string) ([]Entry, error) {
	return f.at.List(ctx, f.bucket, path.Join(f.dir, name))
}
func (inBucket) Mkdir(context.Context, string) error { return nil } // a name with slashes in it is all there is
func (f inBucket) Read(ctx context.Context, name string, most int64) ([]byte, error) {
	return f.at.Read(ctx, f.bucket, path.Join(f.dir, name), most)
}
func (f inBucket) Write(ctx context.Context, name string, data []byte) error {
	return f.at.Write(ctx, f.bucket, path.Join(f.dir, name), data)
}
func (f inBucket) Remove(ctx context.Context, name string) error {
	return f.at.Remove(ctx, f.bucket, path.Join(f.dir, name))
}
func (f inBucket) Clear(ctx context.Context, keep string, gone func(int64)) error {
	return f.at.Clear(ctx, f.bucket, f.dir, keep, gone)
}
func (inBucket) Close() error { return nil }

// Here is a folder that Windows itself reaches, on a drive or shared by another
// computer.
func Here(dir string) Folder { return onDisk(dir) }

type onDisk string

func (f onDisk) Each(ctx context.Context, do func(name string, e Entry)) error {
	return f.walk(ctx, do, nil)
}

func (f onDisk) Count(ctx context.Context, do func(string, Entry), missed func(string)) error {
	return f.walk(ctx, do, missed)
}

func (f onDisk) walk(ctx context.Context, do func(string, Entry), missed func(string)) error {
	// The folder can itself be a link to another one, or a drive that was given a
	// folder in place of a letter. Without this at the end it would then be a single
	// thing with nothing in it.
	root := strings.TrimRight(string(f), `\/`) + `\`
	return filepath.WalkDir(root, walker{
		dir: string(f),
		name: func(at string) (string, error) {
			name, err := filepath.Rel(root, at)
			return filepath.ToSlash(name), err
		},
		there: func() error { _, err := os.Stat(root); return err },
		do:    do, missed: missed,
	}.each(ctx))
}

// walker tells do of every file in a folder on a drive, for whatever walks through it.
type walker struct {
	dir   string                          // what the folder is called
	name  func(at string) (string, error) // how a path that comes along is written from there
	there func() error                    // nil for as long as the folder can be got to
	do    func(string, Entry)
	// missed is as Folder.Count has it, and nil where the first such thing ends it all.
	missed func(string)
}

func (w walker) each(ctx context.Context) fs.WalkDirFunc {
	things := 0
	return func(at string, e fs.DirEntry, err error) error {
		things++
		name, bad := w.name(at)
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case bad != nil:
			return bad
		case things > maxCounted && w.missed == nil:
			return tooMuch(w.dir)
		case things > maxCounted:
			w.missed("")
			return fs.SkipAll
		// Windows would go through another folder for this one, or say that it is not there.
		case w.missed != nil && err == nil && e.IsDir() && name != "." && noWay(e.Name()):
			w.missed(name)
			return fs.SkipDir
		case errors.Is(err, fs.ErrNotExist): // not made yet, or gone since the list was made
			return nil
		case err == nil && e.IsDir():
			return nil
		}
		var info fs.FileInfo
		if err == nil {
			info, err = e.Info()
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil && w.missed != nil && name != "." && w.there() == nil:
			w.missed(name)
			return nil
		case err != nil:
			return err
		}
		w.do(name, Entry{Name: e.Name(), Size: info.Size(), Changed: info.ModTime()})
		return nil
	}
}

// noWay reports whether Windows leaves off the end of a name when it goes there, and gets
// to something else that way or to nothing. Another system may have made it, or a program
// that asks Windows for it in some other way.
func noWay(name string) bool { return strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") }

func (f onDisk) List(_ context.Context, name string) ([]Entry, error) {
	in, err := os.ReadDir(filepath.Join(string(f), filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	return listed(in), nil
}

// listed is a list that Windows gave.
func listed(in []fs.DirEntry) []Entry {
	out := make([]Entry, 0, len(in))
	for _, e := range in {
		one := Entry{Name: e.Name(), Dir: e.IsDir()}
		if info, err := e.Info(); err == nil && !one.Dir {
			one.Size, one.Changed = info.Size(), info.ModTime()
		}
		out = append(out, one)
	}
	return out
}

func (f onDisk) Mkdir(_ context.Context, name string) error {
	return os.MkdirAll(filepath.Join(string(f), filepath.FromSlash(name)), 0o700)
}

func (f onDisk) Read(_ context.Context, name string, most int64) ([]byte, error) {
	file, err := os.Open(filepath.Join(string(f), name))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readAll(file, name, most)
}

func readAll(file io.Reader, name string, most int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, most+1))
	if err == nil && int64(len(data)) > most {
		return nil, fmt.Errorf("%s: %w", name, ErrTooLarge)
	}
	return data, err
}

// Write puts the file there whole or not at all, as restic does, and has it on the disk
// before it says so: a drive may be pulled out at any moment.
func (f onDisk) Write(ctx context.Context, name string, data []byte) error {
	to := filepath.Join(string(f), filepath.FromSlash(name))
	file, err := os.CreateTemp(filepath.Dir(to), filepath.Base(to)+"-tmp-")
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(file.Name(), to)
		// A virus scanner may have either of them open for a moment. Any other failure only
		// costs the wait.
		for tries := 0; err != nil && tries < 20 && ctx.Err() == nil; tries++ {
			time.Sleep(25 * time.Millisecond)
			err = os.Rename(file.Name(), to)
		}
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

func (f onDisk) Remove(_ context.Context, name string) error {
	return os.Remove(filepath.Join(string(f), name))
}

func (f onDisk) Clear(ctx context.Context, keep string, gone func(int64)) error {
	at, err := Within(string(f))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer at.Close()
	return at.Clear(ctx, keep, gone)
}

func (onDisk) Close() error { return nil }
