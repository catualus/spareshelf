package remote

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

const kept = "a-note.json"

// all is every file and folder in a folder on this PC, by its path from there.
func all(t *testing.T, dir string) (in []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(at string, _ os.DirEntry, err error) error {
		if at != dir {
			in = append(in, filepath.ToSlash(at[len(dir)+1:]))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return in
}

func link(t *testing.T, at, to string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func fewAtOnce(t *testing.T, n int) {
	b, l := batch, lull
	batch, lull = n, time.Millisecond
	t.Cleanup(func() { batch, lull = b, l })
}

// Somebody's folder is emptied, whatever kind of storage it is on: all of it goes but for
// one note, and nothing that is beside it or that a link in it leads to.
func TestEmptyingAFolder(t *testing.T) {
	fewAtOnce(t, 10)
	disk, shared, server, bucket := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRET", bucket)
	// This PC's own drive the way another one would see it, which is how a NAS is reached.
	share := `\\localhost\` + strings.Replace(filepath.Join(shared, "space"), ":", "$", 1)
	for _, c := range []struct {
		kind  string
		dir   string // on this PC
		at    Folder
		links bool
	}{
		{"on a drive", filepath.Join(disk, "space"), Here(filepath.Join(disk, "space")), true},
		{"in a shared folder", filepath.Join(shared, "space"), Here(share), true},
		{"on a server", filepath.Join(server, "space"), openSSHServer(t, server).In("space"), true},
		{"in a bucket", filepath.Join(bucket, "hers", "space"),
			(&S3{Endpoint: "http://127.0.0.1:" + port, Key: "KEYID", Secret: "SECRET"}).In("hers", "space"), false},
	} {
		t.Run(c.kind, func(t *testing.T) {
			if c.dir == filepath.Join(shared, "space") && !exists(filepath.Dir(share)) {
				t.Skip("this PC does not share its drives with itself")
			}
			ctx := t.Context()
			nothing := func(int64) { t.Error("something went that was never there") }
			if err := c.at.Clear(ctx, kept, nothing); err != nil {
				t.Errorf("before there is one: %v", err)
			}
			want := layout(t, c.dir)
			for i := range 50 {
				put(t, filepath.Join(c.dir, "data", "ab", fmt.Sprint("another ", i)), 3)
				want += 3
			}
			put(t, filepath.Join(c.dir, "data", kept), 5) // which is only kept at the top
			put(t, filepath.Join(c.dir, kept), 100)
			beside := filepath.Join(filepath.Dir(c.dir), "space 2")
			put(t, filepath.Join(beside, "a photo"), 7)
			if c.links {
				link(t, filepath.Join(c.dir, "a way out"), beside)
				link(t, filepath.Join(c.dir, "data", "cd", "another"), beside)
			}

			// And while that goes on somebody stores more.
			var gone int64
			late, files := 20, 0
			if err := c.at.Clear(ctx, kept, func(size int64) {
				gone, files = gone+size, files+1
				if late > 0 {
					late--
					put(t, filepath.Join(c.dir, "data", fmt.Sprint("new ", late), "late"), 11)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if left := all(t, c.dir); !slices.Equal(left, []string{kept}) && !(c.kind == "in a bucket" && !hasFiles(t, c.dir)) {
				t.Errorf("there is still %.500q", left)
			}
			// The two links can have a size too, which is how long the way is that they lead.
			if want += 5 + 20*11; gone < want || gone > want+2*int64(len(`\\?\`+beside)) {
				t.Errorf("%d bytes in %d files went, and there were %d", gone, files, want)
			}
			if left := all(t, beside); !slices.Equal(left, []string{"a photo"}) {
				t.Errorf("beside it there is %q", left)
			}

			// Whoever does not stop storing something is no reason to go on for ever, nor to
			// leave what is in another folder.
			put(t, filepath.Join(c.dir, "data", "ab", "one"), 1)
			put(t, filepath.Join(c.dir, "snapshots", "one"), 1)
			more := 0
			err := c.at.Clear(ctx, kept, func(int64) {
				more++
				at := filepath.Join(c.dir, "data", "ab", fmt.Sprint(more))
				for try := 1; ; try++ { // the storage may be deleting that folder, which is empty
					err := cmp.Or(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte("x"), 0o600))
					if err == nil {
						return
					}
					if time.Sleep(time.Millisecond); try == 100 {
						t.Error(err)
						return
					}
				}
			})
			if stuck, ok := errors.AsType[Stuck](err); !ok || !errors.Is(stuck, ErrFilling) || more > 100 {
				t.Errorf("filled again %d times: %v", more, err)
			}
			if exists(filepath.Join(c.dir, "snapshots", "one")) {
				t.Error("because of it another folder was not emptied")
			}
			if err := c.at.Clear(ctx, kept, func(int64) {}); err != nil || hasFiles(t, c.dir) {
				t.Errorf("once that has stopped: %v", err)
			}
			if err := c.at.Clear(ctx, kept, nothing); err != nil {
				t.Errorf("once more: %v", err)
			}
			if err := c.at.Clear(ctx, "", func(int64) {}); err != nil || exists(filepath.Join(c.dir, kept)) {
				t.Errorf("with nothing to keep: %v", err)
			}
		})
	}
}

// hasFiles reports whether there is a file in a folder that nobody meant to keep. rclone
// keeps the folders of a bucket that has none.
func hasFiles(t *testing.T, dir string) bool {
	return slices.ContainsFunc(all(t, dir), func(name string) bool {
		info, err := os.Stat(filepath.Join(dir, name))
		return err == nil && !info.IsDir() && name != kept
	})
}

// A folder that somebody else can write in may be made to lead anywhere. Spareshelf has the
// rights of whoever owns the storage there, and does not follow.
func TestAFolderSomebodyElseWritesIn(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	mine, theirs := filepath.Join(dir, "mine"), filepath.Join(dir, "theirs")
	put(t, filepath.Join(mine, kept), 9)
	put(t, filepath.Join(theirs, "config"), 5)
	link(t, filepath.Join(theirs, "elsewhere"), mine)

	f, err := Within(theirs)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	counted(t, f, theirs, 5+size(t, filepath.Join(theirs, "elsewhere")))
	if in, err := f.List(ctx, ""); err != nil || len(in) != 2 || in[0].Dir || in[1].Dir {
		t.Errorf("in it: %+v, %v", in, err)
	}
	for name, err := range map[string]error{
		"a list":       func() error { _, err := f.List(ctx, "elsewhere"); return err }(),
		"a file":       func() error { _, err := f.Read(ctx, "elsewhere/"+kept, 100); return err }(),
		"to write":     f.Write(ctx, "elsewhere/"+kept, []byte("no")),
		"to write new": f.Write(ctx, "elsewhere/new", []byte("no")),
		"a folder":     f.Mkdir(ctx, "elsewhere/new"),
		"to delete":    f.Remove(ctx, "elsewhere/"+kept),
		"above it":     f.Remove(ctx, "../mine/"+kept),
	} {
		if err == nil {
			t.Errorf("%s: a link was followed", name)
		}
	}
	if err := f.Mkdir(ctx, "keys/deep"); err != nil {
		t.Error(err)
	}
	if err := f.Write(ctx, "keys/deep/one", []byte("12345")); err != nil {
		t.Error(err)
	}
	if got, err := f.Read(ctx, "keys/deep/one", 5); string(got) != "12345" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := f.Read(ctx, "keys/deep/one", 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte too many: %v", err)
	}

	// The folder is swapped for a link once it is open, and Spareshelf stays in the one
	// that it has looked at.
	if err := os.Rename(theirs, theirs+" then"); err != nil {
		t.Logf("a folder that is open cannot be renamed here: %v", err)
	} else {
		link(t, theirs, mine)
	}
	if err := f.Clear(ctx, "", func(int64) {}); err != nil {
		t.Error(err)
	}
	if left := all(t, mine); !slices.Equal(left, []string{kept}) {
		t.Errorf("of the owner's own there is %q left", left)
	}
	f.Close()

	if !exists(theirs + " then") {
		if err := os.Remove(theirs); err != nil {
			t.Fatal(err)
		}
		link(t, theirs, mine)
	}
	if f, err := Within(theirs); err == nil {
		f.Close()
		t.Error("a folder that is a link was taken for theirs")
	}
	if err := Here(theirs).Clear(ctx, "", func(int64) {}); err == nil || !exists(filepath.Join(mine, kept)) {
		t.Errorf("a folder that is a link was emptied: %v", err)
	}
	for _, all := range []string{`C:\`, `C:`, `\\localhost\C$`, `\\localhost\C$\`, "", "."} {
		if f, err := Within(all); err == nil {
			f.Close()
			t.Errorf("%q could be emptied", all)
		}
	}

	// Further up in the same share they may write as well.
	put(t, filepath.Join(dir, "the owner's", "space", kept), 9)
	put(t, filepath.Join(dir, "hers", "space", "config"), 5)
	space := `\\localhost\` + strings.Replace(filepath.Join(dir, "hers", "space"), ":", "$", 1)
	if !exists(space) {
		t.Skip("this PC does not share its drives with itself")
	}
	if f, err := Within(space); err != nil {
		t.Errorf("a folder in a folder of theirs: %v", err)
	} else {
		f.Close()
	}
	if err := os.Rename(filepath.Join(dir, "hers"), filepath.Join(dir, "hers then")); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(dir, "hers"), filepath.Join(dir, "the owner's"))
	if f, err := Within(space); err == nil {
		f.Close()
		t.Error("a folder that is behind a link was taken for theirs")
	} else if !strings.Contains(err.Error(), `\hers: `) {
		t.Errorf("it does not say what the link is: %v", err)
	}
}

// shut has a folder let nobody look into it, not even whoever owns it.
func shut(t *testing.T, dir string) {
	t.Helper()
	if out, err := exec.Command("icacls", dir, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", dir, "/reset").Run() })
}

// asIs is a path that Windows takes as it is written, whatever it ends with.
func asIs(path string) string { return `\\?\` + path }

// Somebody can close a folder of their own, and call another one what Windows cannot get
// to. Whatever else is there counts all the same, and it is told that this is not all.
func TestCountingPastWhatIsClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "space")
	for _, name := range []string{"config", "data/ab/one", "closed/in it", "data/closed/in it"} {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), 5)
	}
	shut(t, filepath.Join(dir, "closed"))
	shut(t, filepath.Join(dir, "data", "closed"))
	for _, name := range []string{`data\x.\in it`, `y `} {
		at := asIs(filepath.Join(dir, name))
		put(t, at, 5)
		t.Cleanup(func() { _, _ = os.Remove(at), os.Remove(filepath.Dir(at)) })
	}
	put(t, filepath.Join(dir, "data", "x", "beside it"), 5) // which must not count twice
	within, err := Within(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer within.Close()

	files := []string{"config", "data/ab/one", "data/x/beside it", "y "}
	for name, c := range map[string]struct {
		at          Folder
		has, missed []string
	}{
		"on a drive":         {Here(dir), files, []string{"closed", "data/closed", "data/x."}},
		"in a shared folder": {within, files, []string{"closed", "data/closed", "data/x."}},
		"on a server": {pretend(t, func(dir string, told int) []Entry {
			switch {
			case told > 0:
			case dir == "space":
				return []Entry{{Name: "closed", Dir: true}, {Name: "config", Size: 5}, {Name: "data", Dir: true}}
			case dir == "space/data":
				return []Entry{{Name: "ab", Dir: true}, {Name: "closed", Dir: true}}
			case dir == "space/data/ab":
				return []Entry{{Name: "one", Size: 5}}
			}
			return nil
		}).In("space"), []string{"config", "data/ab/one"}, []string{"closed", "data/closed"}},
	} {
		if err := c.at.Each(t.Context(), func(string, Entry) {}); err == nil {
			t.Errorf("%s: a folder that is closed was passed over, and nobody is told", name)
		}
		var has, missed []string
		if err := c.at.Count(t.Context(), func(name string, e Entry) {
			if has = append(has, name); e.Size != 5 {
				t.Errorf("%s is %+v", name, e)
			}
		}, func(name string) { missed = append(missed, name) }); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		slices.Sort(has)
		slices.Sort(missed)
		if !slices.Equal(has, c.has) || !slices.Equal(missed, c.missed) {
			t.Errorf("%s: it counts %q and misses %q, want %q and %q", name, has, missed, c.has, c.missed)
		}
	}
	// With all of it closed there is nothing to tell.
	if err := Here(filepath.Join(dir, "closed")).Count(t.Context(), func(string, Entry) {}, func(string) {}); err == nil {
		t.Error("a folder that is closed itself was counted")
	}
	if err := pretend(t, func(string, int) []Entry { return nil }).In("closed").
		Count(t.Context(), func(string, Entry) {}, func(string) {}); err == nil {
		t.Error("a folder that is closed itself was counted on a server")
	}
}

func size(t *testing.T, at string) int64 {
	t.Helper()
	info, err := os.Lstat(at)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// One file that cannot be deleted is no reason to leave the rest.
func TestAFileThatWillNotGo(t *testing.T) {
	fewAtOnce(t, 10)
	dir := filepath.Join(t.TempDir(), "space")
	layout(t, dir)
	name := filepath.Join(dir, "data", "00", "pack one")
	open, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	err = Here(dir).Clear(t.Context(), kept, func(int64) {})
	if stuck, ok := errors.AsType[Stuck](err); !ok || !strings.Contains(stuck.Error(), "pack one") {
		t.Errorf("a file that somebody has open: %v", err)
	}
	if left := all(t, dir); !slices.Equal(left, []string{"data", "data/00", "data/00/pack one"}) {
		t.Errorf("besides that one there is %.300q", left)
	}
	open.Close()
	if err := Here(dir).Clear(t.Context(), kept, func(int64) {}); err != nil || len(all(t, dir)) > 0 {
		t.Errorf("once it is closed: %v, and there is %q", err, all(t, dir))
	}
}

// Windows leaves off the dot or the space that a name ends with, and so it gets to another
// thing or to none. That is one more that will not go.
func TestANameThatWindowsCannotGetTo(t *testing.T) {
	fewAtOnce(t, 10)
	dir := filepath.Join(t.TempDir(), "space")
	layout(t, dir)
	put(t, filepath.Join(dir, "data", "00", "x"), 1)
	for _, name := range []string{`data\00\x.`, `data\01\y \in it`} {
		at := asIs(filepath.Join(dir, name))
		put(t, at, 1)
		t.Cleanup(func() { _, _ = os.Remove(at), os.Remove(filepath.Dir(at)) })
	}
	err := Here(dir).Clear(t.Context(), kept, func(int64) {})
	if _, ok := errors.AsType[Stuck](err); !ok || !strings.Contains(err.Error(), "cannot get to") {
		t.Errorf("it says %v", err)
	}
	if left := all(t, asIs(dir)); !slices.Equal(left, []string{"data", "data/00", "data/00/x.", "data/01", "data/01/y ", "data/01/y /in it"}) {
		t.Errorf("there is %.300q left", left)
	}
}

// Whoever has the server may have it say anything, here as well.
func TestEmptyingAnOddServer(t *testing.T) {
	fewAtOnce(t, 100)
	once := func(in ...Entry) func(string, int) []Entry {
		return func(_ string, told int) []Entry {
			if told > 0 {
				return nil
			}
			return in
		}
	}
	names, looks, deepest := 0, 0, 0
	for name, c := range map[string]struct {
		next func(dir string, told int) []Entry
		want string
	}{
		// Which is no server that keeps what it says it deleted: a backup makes the folder
		// again that it was storing in, by the same name.
		"where a folder is made again and again": {func(dir string, told int) []Entry {
			switch {
			case told > 0:
				return nil
			case dir == "space":
				return []Entry{{Name: "data", Dir: true}}
			case dir == "space/data":
				return []Entry{{Name: "ab", Dir: true}}
			}
			if looks++; looks%2 == 0 {
				return nil
			}
			return []Entry{{Name: fmt.Sprint(looks)}}
		}, ErrFilling.Error()},
		"that keeps what it deletes": {once(Entry{Name: "config", Size: 5}), "still has it"},
		// Were that taken for deleted, each folder around it would be gone through ten times
		// as often as the one in it.
		"that knows nothing of what is deep down in it": {func(dir string, told int) []Entry {
			switch deepest++; {
			case told > 0:
				return nil
			case deepest > 100:
				t.Error("it is looked at again and again")
				return nil
			case strings.Count(dir, "/") < 8:
				return []Entry{{Name: "deeper", Dir: true}}
			}
			return []Entry{{Name: "not there"}}
		}, "still has it"},
		"with a way out":              {once(Entry{Name: "../../mine", Size: 5}), "a name that is none"},
		"with a folder for a way out": {once(Entry{Name: "../mine", Dir: true}), "a name that is none"},
		"with a file without a name":  {once(Entry{Size: 5}), "a name that is none"},
		"with folders without end":    {once(Entry{Name: strings.Repeat("deeper ", 20), Dir: true}), "too much in it"},
		"that never runs out": {func(string, int) []Entry {
			names++
			return []Entry{{Name: fmt.Sprint(names)}}
		}, ErrFilling.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
			defer stop()
			err := pretend(t, c.next).In("space").Clear(ctx, kept, func(int64) {})
			if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want something with %q", err, c.want)
			}
			if _, stuck := errors.AsType[Stuck](err); stuck != (c.want == ErrFilling.Error() || c.want == "still has it") {
				t.Errorf("as something that would not go, while the rest did: %v", stuck)
			}
		})
	}
	for _, all := range []string{"", ".", "/", "//", "./"} {
		if err := pretend(t, once(Entry{Name: "a"})).In(all).Clear(t.Context(), kept, func(int64) {}); err != errWhole {
			t.Errorf("%q: %v", all, err)
		}
		if all != "." && all != "./" {
			if err := (&S3{Endpoint: "http://127.0.0.1:1", Key: "k", Secret: "s"}).In("b", all).
				Clear(t.Context(), kept, func(int64) {}); err != errWhole {
				t.Errorf("%q of a bucket: %v", all, err)
			}
		}
	}
}

// provider is a bucket that behaves in the ways that providers do, and not all of them all
// the time.
type provider struct {
	sync.Mutex
	files map[string]int
	still map[string]int // how many lists a file is still in after it was deleted
	busy  int            // how many requests it is too busy for
	locks string         // a file that nobody may delete
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.Lock()
	defer p.Unlock()
	no := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
	}
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	if r.Method == http.MethodDelete {
		switch {
		case p.busy > 0:
			p.busy--
			no(http.StatusServiceUnavailable, "SlowDown")
		case key == p.locks:
			no(http.StatusForbidden, "AccessDenied")
		default:
			if _, ok := p.files[key]; ok {
				delete(p.files, key)
				p.still[key] = 2
			}
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	keys := []string{}
	for key := range p.files {
		keys = append(keys, key)
	}
	for key, n := range p.still {
		if keys = append(keys, key); n == 1 {
			delete(p.still, key)
		} else {
			p.still[key]--
		}
	}
	slices.Sort(keys)
	from := r.URL.Query().Get("continuation-token")
	keys = slices.DeleteFunc(keys, func(k string) bool { return k <= from || !strings.HasPrefix(k, r.URL.Query().Get("prefix")) })
	more := len(keys) > 3
	keys = keys[:min(len(keys), 3)]
	fmt.Fprintf(w, "<ListBucketResult><IsTruncated>%v</IsTruncated>", more)
	if more {
		fmt.Fprintf(w, "<NextContinuationToken>%s</NextContinuationToken>", keys[len(keys)-1])
	}
	for _, k := range keys {
		fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>2026-12-24T18:00:00.000Z</LastModified><Size>%d</Size></Contents>", k, p.files[k])
	}
	fmt.Fprint(w, "</ListBucketResult>")
}

func TestEmptyingABucketOfAProvider(t *testing.T) {
	fewAtOnce(t, 10)
	p := &provider{still: map[string]int{}, busy: 3, files: map[string]int{
		"spareshelf/": 0, "spareshelf/" + kept: 9, "spareshelf/config": 5, "spareshelf/data/": 0, "spareshelf//odd": 1, "spareshelf/a/../b": 1,
		"spareshelf 2/config": 5, "spareshelf": 1, "other": 1,
	}}
	for i := range 20 {
		p.files[fmt.Sprintf("spareshelf/data/ab/%d", i)] = 10
	}
	srv := httptest.NewServer(p)
	defer srv.Close()
	at := &S3{Endpoint: srv.URL, Key: "k", Secret: "s"}
	var gone int64
	if err := at.In("b", "spareshelf").Clear(t.Context(), kept, func(n int64) { gone += n }); err != nil {
		t.Fatal(err)
	}
	left := []string{}
	for key := range p.files {
		left = append(left, key)
	}
	slices.Sort(left)
	if want := []string{"other", "spareshelf", "spareshelf 2/config", "spareshelf/" + kept}; !slices.Equal(left, want) || gone != 207 {
		t.Errorf("%d bytes went, and there is %q, want %q", gone, left, want)
	}

	// What a list says of the time, which providers have in it, and all of a bucket.
	var when []time.Time
	if err := at.In("b", "").Each(t.Context(), func(_ string, e Entry) { when = append(when, e.Changed) }); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC); len(when) != 4 || slices.ContainsFunc(when, func(at time.Time) bool { return !at.Equal(want) }) {
		t.Errorf("of all the bucket it tells %v", when)
	}

	p.files["spareshelf/a"], p.files["spareshelf/locked"], p.locks = 1, 1, "spareshelf/locked"
	if err := at.In("b", "spareshelf").Clear(t.Context(), kept, func(int64) {}); err == nil || err.Error() != "AccessDenied" {
		t.Errorf("a file that is locked: %v", err)
	}
	if _, ok := p.files["spareshelf/a"]; ok {
		t.Error("because of it another one stayed")
	}
	p.locks, p.busy = "", 1000
	if err := at.In("b", "spareshelf").Clear(t.Context(), kept, func(int64) {}); err == nil || err.Error() != "SlowDown" {
		t.Errorf("a storage that stays busy: %v", err)
	}

	// Some storage has something in the list of a folder that is in another.
	odd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			t.Errorf("it deletes %s", r.URL.Path)
		}
		fmt.Fprint(w, "<ListBucketResult><Contents><Key>mine/config</Key><Size>5</Size></Contents></ListBucketResult>")
	}))
	defer odd.Close()
	if err := (&S3{Endpoint: odd.URL, Key: "k", Secret: "s"}).In("b", "spareshelf").Clear(t.Context(), kept, func(int64) {}); err == nil {
		t.Error("a file that is somewhere else was taken for theirs")
	}
}

func TestEmptyingIsStopped(t *testing.T) {
	fewAtOnce(t, 10)
	dir := filepath.Join(t.TempDir(), "space")
	layout(t, dir)
	enough := errors.New("enough")
	ctx, stop := context.WithCancelCause(t.Context())
	files := 0
	if err := Here(dir).Clear(ctx, kept, func(int64) {
		if files++; files == 5 {
			stop(enough)
		}
	}); err != enough {
		t.Errorf("stopped: %v", err)
	}
	if left := len(all(t, dir)); left < 200 || files > 5+sideBySide {
		t.Errorf("after %d files it stopped, and there are %d things left", files, left)
	}
}
