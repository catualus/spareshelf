package remote

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// maxRounds is how often one folder is looked at again, with something else in it
	// each time.
	maxRounds = 2000
	// tooOften is how many times one is emptied that somebody fills again.
	tooOften = 10
)

// Replaceable, so that a test needs neither thousands of files nor minutes.
var (
	// batch is how much of a folder is deleted before it is looked at again. There can
	// be any number of files in one, and nobody has to know all of them at once.
	batch = 4096
	// lull is what storage is given to notice that it has deleted something, a little
	// more of it each time.
	lull = 200 * time.Millisecond
)

// ErrFilling is a folder that somebody puts more into all the time. It comes as a Stuck.
var ErrFilling = errors.New("something new is stored there as fast as it can be deleted")

// errWhole is for a mistake of Spareshelf's own. It deletes what is in one folder, and
// there is none that could be all of somebody's storage.
var errWhole = errors.New("Spareshelf does not delete everything on a storage")

// Stuck is why something in a folder is still there once the rest of it was deleted. The
// storage answers, and later it may let go of that as well: on some, a file stays for as
// long as somebody has it open.
type Stuck struct{ error }

func (s Stuck) Unwrap() error { return s.error }

// clearing is how a folder is emptied, whatever kind of storage it is on.
//
// Somebody may be storing something there meanwhile, and some storage has a file in its
// lists for a while after it was deleted. So each folder is looked at again, until
// nothing is in it.
type clearing struct {
	// some is a part of what is in a folder, with the whole path of each, and nothing
	// only when nothing is left that should go. all is that there is no more than that.
	some func(ctx context.Context, dir string) (in []Entry, all bool, err error)
	// remove deletes a file, and rmdir a folder with nothing in it.
	remove, rmdir func(ctx context.Context, name string) error
	// gone is told of each file that was deleted, one at a time.
	gone func(size int64)

	mu      sync.Mutex
	deleted int
}

// empty deletes everything in a folder. What will not go is left, everything else goes
// all the same, and the first such thing is the error.
func (c *clearing) empty(ctx context.Context, dir string) error {
	var before map[string]bool // what was in it the last time
	whole := false             // whether that was all
	same, filled := 0, 0       // how often there was only that, and how often more once all was gone
	for round := 0; ; round++ {
		in, all, err := c.some(ctx, dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if len(in) == 0 {
			return nil
		}
		var files, folders []Entry
		now, fresh := make(map[string]bool, len(in)), false
		for _, e := range in {
			now[e.Name] = true
			fresh = fresh || !before[e.Name]
			if e.Dir {
				folders = append(folders, e)
			} else {
				files = append(files, e)
			}
		}
		if same++; fresh {
			same = 0
		}
		if fresh && whole {
			filled++
		}
		switch {
		case same == nothingNew:
			return Stuck{fmt.Errorf("%s: the storage says that it deleted this, and still has it", brief(in[0].Name))}
		case filled >= tooOften, round == maxRounds:
			return Stuck{fmt.Errorf("%s: %w", brief(dir), ErrFilling)}
		}
		if err := pause(ctx, time.Duration(same+filled)*lull); err != nil {
			return err
		}

		was := c.deleted
		var first error // that would not go
		over := func(err error) error {
			var no Stuck
			switch {
			case err == nil:
				c.deleted++
				return nil
			// Somebody else was quicker. It is not called deleted: some storage says this of
			// what it has all the same, and every folder around that would be gone through
			// again and again for it.
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case errors.As(err, &no):
				if first == nil || errors.Is(err, ErrFilling) { // which is why, whatever else would not go
					first = no.error
				}
				return nil
			}
			return err
		}
		err = together(ctx, files, func(ctx context.Context, e Entry) error {
			err := c.remove(ctx, e.Name)
			c.mu.Lock()
			defer c.mu.Unlock()
			if err == nil {
				c.gone(e.Size)
			}
			return over(err)
		})
		if err != nil {
			return err
		}
		again := false // whether there was something in a folder that had been emptied
		for _, e := range folders {
			n := c.deleted
			err := c.empty(ctx, e.Name)
			again = again || before[e.Name] && c.deleted > n
			if err == nil {
				err = c.rmdir(ctx, e.Name)
			}
			if err := over(err); err != nil {
				return err
			}
		}
		if again {
			same = 0
			filled++
		}
		if first != nil && c.deleted == was || errors.Is(first, ErrFilling) {
			return Stuck{first}
		}
		before, whole = now, all
	}
}

// together does something with each of all, a few at a time, and with no more of them
// after the first error.
func together[T any](ctx context.Context, all []T, do func(context.Context, T) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	next := make(chan T)
	var wg sync.WaitGroup
	for range min(sideBySide, len(all)) {
		wg.Go(func() {
			for one := range next {
				if err := do(ctx, one); err != nil {
					stop(err)
					return
				}
			}
		})
	}
	for _, one := range all {
		select {
		case next <- one:
			continue
		case <-ctx.Done():
		}
		break
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

func pause(ctx context.Context, long time.Duration) error {
	select {
	case <-time.After(long):
		return context.Cause(ctx)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Clear deletes everything in a folder, however deep it lies, but for the file in it
// that is called keep. The folder itself stays. A link goes, and what it leads to is left
// alone. A Stuck is that something in it would not go.
func (s *SFTP) Clear(ctx context.Context, dir, keep string, gone func(size int64)) error {
	dir = path.Clean(dir)
	if dir == "." || dir == "/" {
		return errWhole
	}
	no := func(err error) error {
		var said *StatusError
		if errors.As(err, &said) {
			return Stuck{err}
		}
		return err
	}
	enough := errors.New("enough of it for now")
	c := clearing{
		some: func(ctx context.Context, at string) (in []Entry, all bool, err error) {
			err = s.each(ctx, at, func(e Entry) error {
				switch {
				case e.Name == "", strings.Contains(e.Name, "/"):
					// It would lead out of the folder, or be the folder.
					return fmt.Errorf("%s: the server has something there with a name that is none: %q", brief(at), brief(e.Name))
				case at == dir && e.Name == keep && !e.Dir:
					return nil
				case len(at)+len(e.Name) > longestPath:
					return tooMuch(dir)
				}
				e.Name = path.Join(at, e.Name)
				if in = append(in, e); len(in) == batch {
					return enough
				}
				return nil
			})
			if errors.Is(err, enough) {
				return in, false, nil
			}
			return in, true, no(err)
		},
		remove: func(ctx context.Context, name string) error { return no(s.Remove(ctx, name)) },
		rmdir:  func(ctx context.Context, name string) error { return no(s.Rmdir(ctx, name)) },
		gone:   gone,
	}
	return c.empty(ctx, dir)
}

// Clear deletes everything in a folder of a bucket but for the file in it that is called
// keep. That is every name that begins like the folder, those included that no other list
// here has: some keep a folder as a file with nothing in it, and a bucket with one of
// them in it cannot be deleted.
func (s *S3) Clear(ctx context.Context, bucket, dir, keep string, gone func(size int64)) error {
	under := strings.Trim(dir, "/")
	if under == "" {
		return errWhole
	}
	under += "/"
	c := clearing{
		some: func(ctx context.Context, _ string) (in []Entry, all bool, err error) {
			q := url.Values{"prefix": {under}}
			for range 100 * nothingNew { // as in Each
				p, err := s.page(ctx, bucket, q)
				if err != nil {
					return nil, false, err
				}
				for _, f := range p.Files {
					switch {
					case !strings.HasPrefix(f.Key, under):
						return nil, false, fmt.Errorf("%s/%s: the storage has %q in its list, which is somewhere else", bucket, dir, brief(f.Key))
					case f.Key != under+keep:
						in = append(in, Entry{Name: f.Key, Size: f.Size})
					}
				}
				if len(in) > 0 || !p.More {
					return in, !p.More, nil
				}
				q.Set("continuation-token", p.Next)
			}
			return nil, false, fmt.Errorf("%s/%s: the storage's list goes on, and there is nothing in it", bucket, dir)
		},
		// Asked for so much at once, a storage now and then says that it is busy.
		remove: func(ctx context.Context, name string) error {
			for try := 0; ; try++ {
				err := s.Remove(ctx, bucket, name)
				var said *S3Error
				switch {
				case err == nil:
					return nil
				case errors.As(err, &said) && said.Status < 500 && said.Status != http.StatusTooManyRequests:
					return Stuck{err}
				case try == 4, ctx.Err() != nil:
					return err
				}
				if err := pause(ctx, 2*lull<<try); err != nil {
					return err
				}
			}
		},
		gone: gone,
	}
	return c.empty(ctx, dir)
}

// Within is Here for a folder that somebody else can write in as well. Nothing that is
// done through it gets out of that folder, whatever they have put there: a link in it
// could lead to anything that is open to whoever uses this PC.
func Within(dir string) (Folder, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) || strings.TrimSuffix(dir, `\`) == filepath.VolumeName(dir) {
		return nil, errWhole
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// The folder itself can be a link by now. Asked for once it is open, for it could
	// also be made one in between.
	is, err := os.Lstat(dir)
	if err == nil {
		var at fs.FileInfo
		if at, err = root.Stat("."); err == nil && (!is.IsDir() || !os.SameFile(is, at)) {
			err = &fs.PathError{Op: "open", Path: dir, Err: ErrElsewhere}
		}
	}
	if err == nil {
		err = Straight(dir)
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return inRoot{root, dir}, nil
}

// ErrElsewhere is a link in the place of a folder.
var ErrElsewhere = errors.New("it leads somewhere else now")

// Straight is nil for a folder on another computer that no link leads to, and for one that is
// not there yet. Whoever may write further up in the same share can put a link there, and then
// the folder is somebody else's by the same name. On this PC's own drives the way is its
// owner's to choose.
func Straight(dir string) error {
	share := filepath.VolumeName(dir)
	if !strings.HasPrefix(share, `\\`) {
		return nil
	}
	for at := filepath.Clean(dir); len(at) > len(share)+1; at = filepath.Dir(at) {
		is, err := os.Lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case !is.IsDir():
			return &fs.PathError{Op: "open", Path: at, Err: ErrElsewhere}
		}
	}
	return nil
}

type inRoot struct {
	at  *os.Root
	dir string
}

func (f inRoot) Each(ctx context.Context, do func(name string, e Entry)) error {
	return f.walk(ctx, do, nil)
}

func (f inRoot) Count(ctx context.Context, do func(string, Entry), missed func(string)) error {
	return f.walk(ctx, do, missed)
}

func (f inRoot) walk(ctx context.Context, do func(string, Entry), missed func(string)) error {
	return fs.WalkDir(f.at.FS(), ".", walker{
		dir:   f.dir,
		name:  func(at string) (string, error) { return at, nil },
		there: f.there,
		do:    do, missed: missed,
	}.each(ctx))
}

// there is nil for as long as the folder can be got to.
func (f inRoot) there() error { _, err := f.at.Stat("."); return err }

func (f inRoot) List(_ context.Context, name string) ([]Entry, error) {
	in, err := fs.ReadDir(f.at.FS(), cmp.Or(name, "."))
	return listed(in), err
}

func (f inRoot) Mkdir(_ context.Context, name string) error {
	if name == "" {
		return nil
	}
	return f.at.MkdirAll(filepath.FromSlash(name), 0o700)
}

func (f inRoot) Read(_ context.Context, name string, most int64) ([]byte, error) {
	file, err := f.at.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readAll(file, name, most)
}

func (f inRoot) Write(_ context.Context, name string, data []byte) error {
	return f.at.WriteFile(filepath.FromSlash(name), data, 0o600)
}

func (f inRoot) Remove(_ context.Context, name string) error {
	return f.at.Remove(filepath.FromSlash(name))
}

func (f inRoot) Close() error { return f.at.Close() }

func (f inRoot) Clear(ctx context.Context, keep string, gone func(size int64)) error {
	// Windows says of a file that somebody has open what it says of a server that is
	// gone, as far as the error goes. With the server gone, the folder is as well.
	no := func(err error) error {
		var said *fs.PathError
		if !errors.As(err, &said) || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if f.there() != nil {
			return err
		}
		return Stuck{err}
	}
	// What Windows would get to by such a name is something else, or nothing.
	odd := func(name string) error {
		if !noWay(name) {
			return nil
		}
		return Stuck{&fs.PathError{Op: "remove", Path: filepath.Join(f.dir, filepath.FromSlash(name)),
			Err: errors.New("Windows cannot get to a name that ends like this")}}
	}
	remove := func(ctx context.Context, name string) error {
		if err := odd(name); err != nil {
			return err
		}
		return no(f.at.Remove(filepath.FromSlash(name)))
	}
	c := clearing{
		some: func(ctx context.Context, at string) (out []Entry, all bool, err error) {
			if err := odd(at); err != nil {
				return nil, false, err
			}
			dir, err := f.at.Open(cmp.Or(filepath.FromSlash(at), "."))
			if err != nil {
				return nil, false, no(err)
			}
			defer dir.Close()
			for len(out) == 0 && !all {
				in, err := dir.ReadDir(batch)
				for _, e := range listed(in) {
					if at == "" && e.Name == keep && !e.Dir {
						continue
					}
					e.Name = path.Join(at, e.Name)
					out = append(out, e)
				}
				if all = len(in) < batch; err != nil && !errors.Is(err, io.EOF) {
					return nil, false, no(err)
				}
			}
			return out, all, nil
		},
		remove: remove, rmdir: remove, // which leaves a folder that has something in it
		gone: gone,
	}
	return c.empty(ctx, "")
}
