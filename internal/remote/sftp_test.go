package remote

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// openSSHServer is a session with OpenSSH's own SFTP server, the one that comes
// with Git, over a pipe: it needs no network and no sign-in.
func openSSHServer(t *testing.T, dir string) *SFTP {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is not installed")
	}
	bin, libraries := "", ""
	for up := filepath.Dir(git); up != filepath.Dir(up); up = filepath.Dir(up) {
		if at := filepath.Join(up, "usr", "lib", "ssh", "sftp-server.exe"); exists(at) {
			bin, libraries = at, filepath.Join(up, "usr", "bin")
			break
		}
	}
	if bin == "" {
		t.Skip("this Git comes without an SFTP server")
	}
	c := exec.Command(bin, "-e")
	c.Dir = dir
	// Only Git's own shell has these on the path already.
	c.Env = append(os.Environ(), "PATH="+libraries+string(os.PathListSeparator)+os.Getenv("PATH"))
	in, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Skip("it does not start: ", err)
	}
	s, err := openSFTP(t.Context(), in, out, func() error { out.Close(); return c.Wait() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func put(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

// a repository, as far as anyone counting it is concerned.
func layout(t *testing.T, dir string) (size int64) {
	t.Helper()
	add := func(name string, n int) {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), n)
		size += int64(n)
	}
	add("config", 155)
	add("keys/0a73", 462)
	add("index/53662c", 1200)
	for i := range 256 {
		at := "data/" + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16])
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(at)), 0o755); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			add(at+"/pack one", 1000+i)
			add(at+"/päck two", 7)
		}
	}
	return size
}

// counted checks that a folder is told of as it is in dir: every file by its path and
// when it was written, which is just now, and want bytes in all.
func counted(t *testing.T, f Folder, dir string, want int64) {
	t.Helper()
	if n, err := Size(t.Context(), f); n != want || err != nil {
		t.Errorf("%d bytes count as %d, %v", want, n, err)
	}
	var there, told []string
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			there = append(there, filepath.ToSlash(p[len(dir)+1:]))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Each(t.Context(), func(name string, e Entry) {
		told = append(told, name)
		if path.Base(name) != e.Name || e.Dir || time.Since(e.Changed) > 20*time.Minute {
			t.Errorf("%s is %+v", name, e)
		}
	}); err != nil {
		t.Error(err)
	}
	slices.Sort(there)
	slices.Sort(told)
	if !slices.Equal(there, told) {
		t.Errorf("there are %d files, and it tells of %d: %.300q", len(there), len(told), told)
	}
}

func TestAServersFiles(t *testing.T) {
	dir := t.TempDir()
	s := openSSHServer(t, dir)
	ctx := t.Context()

	start, err := s.Start(ctx)
	if err != nil || !strings.HasSuffix(start, filepath.Base(dir)) {
		t.Fatalf("it starts in %q, %v", start, err)
	}
	if n, err := Size(ctx, s.In("space")); n != 0 || err != nil {
		t.Errorf("a folder that is not there holds %d, %v", n, err)
	}
	if err := s.Mkdir(ctx, "space"); err != nil {
		t.Fatal(err)
	}
	want := layout(t, filepath.Join(dir, "space"))
	counted(t, s.In("space"), filepath.Join(dir, "space"), want)
	in, err := s.List(ctx, "space")
	if err != nil || len(in) != 4 {
		t.Errorf("in it: %v, %v", in, err)
	}
	for _, e := range in {
		if e.Dir == (e.Name == "config") {
			t.Errorf("%+v is taken for the other kind", e)
		}
	}

	// More than one request's worth, and nothing at all.
	for _, data := range [][]byte{bytes.Repeat([]byte("0123456789"), 9000), {}} {
		name := "space/ä file"
		if err := s.Write(ctx, name, data); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Read(ctx, name, 1<<20); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%d bytes came back of %d, %v", len(got), len(data), err)
		}
		if e, err := s.Stat(ctx, name); err != nil || e.Dir || e.Size != int64(len(data)) {
			t.Errorf("it is %+v, %v", e, err)
		}
	}
	if err := s.Write(ctx, "space/ä file", []byte("short")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(ctx, "space/ä file", 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte too many: %v", err)
	}
	if err := s.Remove(ctx, "space/ä file"); err != nil {
		t.Error(err)
	}
	if _, err := s.Stat(ctx, "space/ä file"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleted, and still there: %v", err)
	}
	if err := s.Rmdir(ctx, "space"); err == nil {
		t.Error("a folder with things in it was deleted")
	}
	for range 2 { // the second time it is there
		if err := s.In("space/deep").Mkdir(ctx, "er/still"); err != nil {
			t.Error(err)
		}
	}
	if in, err := s.In("space/deep").List(ctx, "er"); err != nil || len(in) != 1 || in[0].Name != "still" || !in[0].Dir {
		t.Errorf("in the folders that were made: %v, %v", in, err)
	}
	if err := s.MkdirAll(ctx, "space/config/below a file"); err == nil {
		t.Error("a folder was made in a file")
	}
	if free, total, err := s.Space(ctx, "space"); err != nil || free <= 0 || total < free {
		t.Errorf("%d free of %d, %v", free, total, err)
	}
}

func TestASessionThatIsOver(t *testing.T) {
	s := openSSHServer(t, t.TempDir())
	s.out.Close() // as when the line drops
	if _, err := s.Stat(t.Context(), "."); err == nil {
		t.Error("it still answers")
	}
	ctx, stop := context.WithCancelCause(t.Context())
	stop(errors.New("enough"))
	other := openSSHServer(t, t.TempDir())
	if _, err := other.Stat(ctx, "."); err == nil || err.Error() != "enough" {
		t.Errorf("stopped from this side: %v", err)
	}
}

// Somebody tires of waiting while a server opens a file. That is closed all the same, or a server
// on Windows would not delete it. And no server that never answers is waited for long.
func TestAFileThatNobodyWaitsForAnyMore(t *testing.T) {
	for name, silent := range map[string]bool{"it opens it": false, "it never says": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			enough := errors.New("enough")
			ctx, stop := context.WithCancelCause(t.Context())
			asked, over := 0, make(chan struct{})
			s := pretend(t, func(string, int) []Entry {
				asked++
				stop(enough)
				if silent {
					<-over
				}
				return nil
			})
			defer close(over)
			began := time.Now()
			if err := s.Write(ctx, "note", []byte("a word")); err != enough {
				t.Errorf("stopped: %v", err)
			}
			if long := time.Since(began); silent != (long >= afterwards) || long > afterwards+5*time.Second {
				t.Errorf("it took %s", long)
			}
			if silent {
				return
			}
			if err := s.Remove(t.Context(), "note"); err != nil {
				t.Errorf("it is still there: %v", err)
			}
			if err := s.Write(ctx, "note", []byte("a word")); err != enough || asked != 1 {
				t.Errorf("once more: %v, after it was asked for %d of them", err, asked)
			}
		})
	}
}

// Anything can answer at an address. None of it may hang Spareshelf up, or fill
// its memory.
func TestWhatIsNotSFTP(t *testing.T) {
	number := func(n uint32) string { return string(binary.BigEndian.AppendUint32(nil, n)) }
	version := number(5) + "\x02" + number(3)
	for name, says := range map[string]string{
		"a welcome":             "Welcome to my server!\r\n",
		"another answer":        number(5) + "\x65" + number(3),
		"an older version":      number(5) + "\x02" + number(2),
		"nothing":               "",
		"a length and no more":  number(9),
		"a length of nothing":   number(0),
		"a greeting, then gone": version,
		"a list without an end": version + number(9) + "\x68" + number(1) + number(1<<31),
		"a name it breaks off":  version + number(13) + "\x68" + number(1) + number(1) + number(1<<31-1),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			_, out := io.Pipe()
			s, err := openSFTP(ctx, strings.NewReader(says), discard{out}, func() error { return nil })
			if err == nil {
				_, err = s.RealPath(ctx, ".")
			}
			if err == nil || ctx.Err() != nil {
				t.Errorf("it was taken for SFTP: %v", err)
			}
		})
	}
}

// pretend is a session with a server whose folders have in them whatever next says:
// what comes after so many answers about the same folder, and nil for no more. It lets
// nobody into a folder called "closed", and of a file called "not there" it says that it
// is not when it is to be deleted. next is also asked of each file that is opened, for which
// what it says is no matter, and nothing is deleted while one is open.
func pretend(t *testing.T, next func(dir string, told int) []Entry) *SFTP {
	t.Helper()
	asks, out := io.Pipe()
	in, says := io.Pipe()
	type list struct {
		dir  string
		told int
	}
	go func() {
		defer says.Close()
		open, opened, files := map[string]*list{}, 0, 0
		for {
			var head [4]byte
			if _, err := io.ReadFull(asks, head[:]); err != nil {
				return
			}
			ask := make([]byte, binary.BigEndian.Uint32(head[:]))
			if _, err := io.ReadFull(asks, ask); err != nil {
				return
			}
			b := body{rest: ask[1:]}
			id := b.u32()
			m := message{fxStatus}.u32(id).u32(statusOK).str("").str("")
			switch ask[0] {
			case fxInit:
				m = message{fxVersion}.u32(3)
			case fxOpendir:
				dir := b.str()
				if path.Base(dir) == "closed" {
					m = message{fxStatus}.u32(id).u32(statusDenied).str("Permission denied").str("")
					break
				}
				opened++
				name := strconv.Itoa(opened)
				open[name] = &list{dir: dir}
				m = message{fxHandle}.u32(id).str(name)
			case fxOpen:
				next(b.str(), 0)
				files++
				m = message{fxHandle}.u32(id).str("a file")
			case fxRemove:
				if path.Base(b.str()) == "not there" {
					m = message{fxStatus}.u32(id).u32(statusNoFile).str("No such file").str("")
				} else if files > 0 {
					m = message{fxStatus}.u32(id).u32(4).str("It is in use").str("")
				}
			case fxClose:
				name := b.str()
				if delete(open, name); name == "a file" {
					files--
				}
			case fxReaddir:
				l := open[b.str()]
				all := next(l.dir, l.told)
				if l.told++; all == nil {
					m = message{fxStatus}.u32(id).u32(statusEOF).str("").str("")
					break
				}
				m = message{fxName}.u32(id).u32(uint32(len(all)))
				for _, e := range all {
					mode := uint32(0o100600)
					if e.Dir {
						mode = modeDir
					}
					m = m.str(e.Name).str("").u32(1 | 4).u64(uint64(e.Size)).u32(mode)
				}
			}
			if _, err := says.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(m))), m...)); err != nil {
				return
			}
		}
	}()
	s, err := openSFTP(t.Context(), in, out, func() error { out.Close(); return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// Whoever has the server may have it say anything. Counting comes to an end before
// this PC's memory does, or the evening.
func TestAServerWithoutAnEnd(t *testing.T) {
	many := func(dir bool) []Entry {
		all := make([]Entry, 1000)
		for i := range all {
			all[i] = Entry{Name: strconv.Itoa(i), Dir: dir}
		}
		return all
	}
	folders, files := many(true), many(false)
	for name, c := range map[string]struct {
		next func(dir string, told int) []Entry
		// counts is whether it can all the same be told how much there is at least. A list
		// that makes no sense is no list.
		counts bool
	}{
		"a thousand folders in each": {func(_ string, told int) []Entry {
			if told > 0 {
				return nil
			}
			return folders
		}, true},
		"one in another in another": {func(_ string, told int) []Entry {
			if told > 0 {
				return nil
			}
			return []Entry{{Name: strings.Repeat("deeper ", 10), Dir: true}}
		}, true},
		"a list that goes on":      {func(string, int) []Entry { return files }, true},
		"and has nothing in it":    {func(string, int) []Entry { return []Entry{} }, false},
		"or the same thing always": {func(string, int) []Entry { return []Entry{{Name: ".", Dir: true}, {Name: "..", Dir: true}} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var most, lists atomic.Int64
			before := runtime.NumGoroutine()
			s := pretend(t, func(dir string, told int) []Entry {
				lists.Add(1)
				most.Store(max(most.Load(), int64(runtime.NumGoroutine()-before)))
				return c.next(dir, told)
			})
			ctx, stop := context.WithTimeout(t.Context(), 4*time.Minute) // looking for data races, it takes one
			defer stop()
			if n, err := Size(ctx, s.In("space")); err == nil || ctx.Err() != nil || most.Load() > 200 {
				t.Errorf("after %d lists, with %d things going on at once: %d, %v", lists.Load(), most.Load(), n, err)
			}
			missed := 0
			err := s.In("space").Count(ctx, func(string, Entry) {}, func(string) { missed++ })
			if (err == nil) != c.counts || (missed > 0) != c.counts || ctx.Err() != nil {
				t.Errorf("counted as far as it goes, it misses %d things: %v", missed, err)
			}
		})
	}
	s := pretend(t, func(_ string, told int) []Entry {
		if told > 0 {
			return nil
		}
		return []Entry{{Name: "a", Size: 1 << 62}, {Name: "b", Size: 1 << 62}, {Name: "c", Size: -1}}
	})
	if n, err := Size(t.Context(), s.In("space")); err != nil || n < 1<<59 {
		t.Errorf("more than there can be counts as %d, %v", n, err)
	}
	if got := brief("\x1b[2Jno\r\n\u202e " + strings.Repeat("a", 5000)); len(got) > 1000 || !strings.HasPrefix(got, "[2Jno") ||
		strings.ContainsAny(got, "\x1b\r\n\u202e") {
		t.Errorf("a long story: %.100q", got)
	}
}

// discard takes whatever is sent.
type discard struct{ io.Closer }

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func TestAFolderHere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "space")
	f := Here(dir)
	ctx := t.Context()
	if n, err := Size(ctx, f); n != 0 || err != nil {
		t.Errorf("a folder that is not there holds %d, %v", n, err)
	}
	want := layout(t, dir)
	counted(t, f, dir, want)
	way := filepath.Join(filepath.Dir(dir), "a way to it")
	link(t, way, dir)
	counted(t, Here(way), dir, want)
	counted(t, Here(dir+`\`), dir, want)
	if err := f.Write(ctx, "a file", []byte("12345")); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Read(ctx, "a file", 5); string(got) != "12345" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := f.Read(ctx, "a file", 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte too many: %v", err)
	}
	// In place of what is there, and with nothing left over where that cannot be.
	if err := f.Write(ctx, "a file", []byte("123")); err != nil {
		t.Error(err)
	}
	if got, err := f.Read(ctx, "a file", 5); string(got) != "123" || err != nil {
		t.Errorf("written again: %q, %v", got, err)
	}
	if err := errors.Join(f.Mkdir(ctx, "a folder/in it"), f.Remove(ctx, "a file")); err != nil {
		t.Error(err)
	}
	was, err := f.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Write(ctx, "a folder", []byte("12345")); err == nil {
		t.Error("a file was written where a folder is")
	}
	if now, err := f.List(ctx, ""); err != nil || len(now) != len(was) {
		t.Errorf("that left %v, %v", now, err)
	}
	if _, err := f.Read(ctx, "a file", 5); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleted, and still there: %v", err)
	}
	stopped, stop := context.WithCancelCause(ctx)
	stop(errors.New("enough"))
	if _, err := Size(stopped, f); err == nil || err.Error() != "enough" {
		t.Errorf("stopped from this side: %v", err)
	}
}
