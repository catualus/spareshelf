package catalog

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

func dir(p string) restic.Entry { return restic.Entry{Path: p, Name: base(p), Type: "dir"} }
func file(p string, size int64) restic.Entry {
	return restic.Entry{Path: p, Name: base(p), Type: "file", Size: size, MTime: time.Unix(1_700_000_000, 0)}
}
func base(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[i+1:]
		}
	}
	return p
}

// The shape restic produces: the ancestors of the root first, then the tree
// depth-first, each folder before what it contains.
func sample() []restic.Entry {
	return []restic.Entry{
		dir("/C"), dir("/C/Users"), dir("/C/Users/x"), dir("/C/Users/x/Projects"),
		file("/C/Users/x/Projects/README.md", 100),
		dir("/C/Users/x/Projects/zeta"),
		file("/C/Users/x/Projects/zeta/a.go", 10),
		dir("/C/Users/x/Projects/Alpha"),
		dir("/C/Users/x/Projects/Alpha/src"),
		file("/C/Users/x/Projects/Alpha/src/main.go", 1000),
		file("/C/Users/x/Projects/Alpha/src/Util.go", 500),
		file("/C/Users/x/Projects/b.txt", 1),
	}
}

func build(t *testing.T, roots []string, entries []restic.Entry) *Index {
	t.Helper()
	b := NewBuilder("snap1", roots)
	for _, e := range entries {
		b.Add(e)
	}
	if b.Orphans != 0 {
		t.Errorf("%d entries lost their parent", b.Orphans)
	}
	return b.Finish()
}

func names(x *Index, ids []int32) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = x.Name[id]
	}
	return out
}

func TestTheRootIsTheBackedUpFolderNotTheDrive(t *testing.T) {
	x := build(t, []string{`C:\Users\x\Projects`}, sample())
	// Ancestors are not part of the source; its contents are.
	got := names(x, x.Children(0))
	want := []string{"Alpha", "zeta", "b.txt", "README.md"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("root children %v, want %v (folders first, then files, ignoring case)", got, want)
	}
}

func TestLookupRelPathAndSnapshotPathAgree(t *testing.T) {
	x := build(t, []string{`C:\Users\x\Projects`}, sample())
	i, ok := x.Lookup("Alpha/src/main.go")
	if !ok {
		t.Fatal("main.go not found")
	}
	if got := x.RelPath(i); got != "Alpha/src/main.go" {
		t.Errorf("RelPath = %q", got)
	}
	if got := x.SnapshotPath(i); got != "/C/Users/x/Projects/Alpha/src/main.go" {
		t.Errorf("SnapshotPath = %q", got)
	}
	if _, ok := x.Lookup("Alpha/nope"); ok {
		t.Error("a missing path was found")
	}
	if i, ok := x.Lookup(""); !ok || i != 0 {
		t.Error("the empty path should be the source itself")
	}
}

func TestFolderTotalsCountEverythingBeneath(t *testing.T) {
	x := build(t, []string{`C:\Users\x\Projects`}, sample())
	if x.Files() != 5 || x.Bytes() != 1611 {
		t.Errorf("source totals %d files %d bytes, want 5 / 1611", x.Files(), x.Bytes())
	}
	alpha, _ := x.Lookup("Alpha")
	if x.SubFiles(alpha) != 2 || x.SubBytes(alpha) != 1500 {
		t.Errorf("Alpha totals %d / %d, want 2 / 1500", x.SubFiles(alpha), x.SubBytes(alpha))
	}
	if !x.HasChildFolders(alpha) {
		t.Error("Alpha contains src, a folder")
	}
	src, _ := x.Lookup("Alpha/src")
	if x.HasChildFolders(src) {
		t.Error("src contains only files")
	}
}

func TestSeveralRootsBecomeFoldersAndMapBackToTheirOwnPaths(t *testing.T) {
	entries := []restic.Entry{
		dir("/C"), dir("/C/a"), dir("/C/a/src"), file("/C/a/src/x.go", 1),
		dir("/D"), dir("/D/b"), dir("/D/b/src"), file("/D/b/src/y.go", 2),
	}
	x := build(t, []string{`C:\a\src`, `D:\b\src`}, entries)
	got := names(x, x.Children(0))
	if len(got) != 2 || got[0] != "src" || got[1] != "src (2)" {
		t.Fatalf("roots shown as %v, want [src, src (2)] — two roots with one name", got)
	}
	i, ok := x.Lookup("src (2)/y.go")
	if !ok {
		t.Fatal("y.go not found under the second root")
	}
	if p := x.SnapshotPath(i); p != "/D/b/src/y.go" {
		t.Errorf("SnapshotPath = %q, want /D/b/src/y.go", p)
	}
	j, _ := x.Lookup("src")
	if p := x.SnapshotPath(j); p != "/C/a/src" {
		t.Errorf("a root maps to %q, want /C/a/src", p)
	}
}

// restic keeps a share as one folder, with the server's name in front. Nobody calls it that.
func TestAShareIsCalledWhatComesAfterItsServer(t *testing.T) {
	entries := []restic.Entry{
		dir("/D"), dir("/D/b"), file("/D/b/y.go", 2),
		dir(`/\\nas\photos`), dir(`/\\nas\photos/2024`), file(`/\\nas\photos/2024/sea.jpg`, 3),
		dir(`/\\old\photos`), file(`/\\old\photos/hill.jpg`, 4),
	}
	x := build(t, []string{`\\nas\photos\`, `D:\b`, `\\old\photos`}, entries)
	if got, want := names(x, x.Children(0)), []string{"b", "photos", "photos (2)"}; !slices.Equal(got, want) {
		t.Errorf("roots shown as %q, want %q", got, want)
	}
	for rel, want := range map[string]string{
		"photos/2024/sea.jpg": `/\\nas\photos/2024/sea.jpg`,
		"photos (2)/hill.jpg": `/\\old\photos/hill.jpg`,
	} {
		if i, ok := x.Lookup(rel); !ok || x.SnapshotPath(i) != want {
			t.Errorf("%s is %q in the backup (%v), want %q", rel, x.SnapshotPath(i), ok, want)
		}
	}
}

func TestSearchIgnoresCaseCountsEverythingAndHonoursTheLimit(t *testing.T) {
	x := build(t, []string{`C:\Users\x\Projects`}, sample())
	hits, total := x.Search("GO", 1)
	if total != 3 || len(hits) != 1 {
		t.Errorf("total %d hits %d, want 3 total (a.go, main.go, Util.go) and 1 returned", total, len(hits))
	}
	if _, total := x.Search("util", 10); total != 1 {
		t.Errorf("case-insensitive search found %d, want 1", total)
	}
	if hits, _ := x.Search("   ", 10); hits != nil {
		t.Error("a blank query matched something")
	}
	// Non-ASCII names go through the slow path and must still match.
	b := NewBuilder("s", []string{`C:\d`})
	b.Add(dir("/C"))
	b.Add(dir("/C/d"))
	b.Add(file("/C/d/Überblick.txt", 1))
	y := b.Finish()
	if _, total := y.Search("überblick", 10); total != 1 {
		t.Error("a non-ASCII name was not found case-insensitively")
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	x := build(t, []string{`C:\Users\x\Projects`}, sample())
	dir := t.TempDir()
	if err := Save(dir, x); err != nil {
		t.Fatal(err)
	}
	if !Has(dir, "snap1") {
		t.Fatal("saved index not found")
	}
	y, err := Load(dir, "snap1")
	if err != nil {
		t.Fatal(err)
	}
	if y.Len() != x.Len() || y.Files() != x.Files() || y.Bytes() != x.Bytes() {
		t.Errorf("round trip changed the index: %d/%d/%d vs %d/%d/%d",
			y.Len(), y.Files(), y.Bytes(), x.Len(), x.Files(), x.Bytes())
	}
	if fmt.Sprint(names(y, y.Children(0))) != fmt.Sprint(names(x, x.Children(0))) {
		t.Error("child order changed across a round trip")
	}
	i, ok := y.Lookup("Alpha/src/main.go")
	if !ok || y.SnapshotPath(i) != "/C/Users/x/Projects/Alpha/src/main.go" {
		t.Error("lookup broke across a round trip")
	}

	Prune(dir, map[string]bool{})
	if Has(dir, "snap1") {
		t.Error("Prune kept an index nobody asked to keep")
	}
}

// A link can name a drive with a small letter, and restic has it like that. Files did without
// the folder, as if it had never been backed up. What was put down before is read anew, and only
// that: of a folder with something in it nothing is wrong.
func TestADriveWithASmallLetter(t *testing.T) {
	games := []restic.Entry{dir("/C"), dir("/C/Docs"), file("/C/Docs/b.txt", 1), dir("/d"), dir("/d/games"), file("/d/games/a.bin", 5)}
	both := build(t, []string{`C:\Docs`, `d:\games`}, games)
	i, ok := both.Lookup("games/a.bin")
	if !ok || both.SnapshotPath(i) != "/d/games/a.bin" {
		t.Errorf("beside another folder it is there: %v", ok)
	}
	alone := build(t, []string{`d:\games`}, games)
	if i, ok := alone.Lookup("a.bin"); !ok || alone.SnapshotPath(i) != "/d/games/a.bin" {
		t.Errorf("by itself it is there: %v", ok)
	}

	for _, c := range []struct {
		what    string
		roots   []string
		entries []restic.Entry
		stays   bool
	}{
		{"with something in each", []string{`C:\Docs`, `d:\games`}, games, true},
		{"with nothing of one", []string{`C:\Docs`, `d:\games`}, games[:3], false},
		{"with something in it", []string{`C:\Docs`}, games, true},
		{"with nothing at all", []string{`C:\Docs`}, games[:2], false},
	} {
		s, bare := stored{Format: 1}, build(t, c.roots, c.entries)
		s.Name, s.Parent, s.RootNames, s.Flat = bare.Name, bare.Parent, bare.RootNames, bare.Flat
		if s.hollow() == c.stays {
			t.Errorf("an index of before %s stays: %v", c.what, !c.stays)
		}
	}
}

func TestADamagedIndexIsRefusedRatherThanMisread(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(fileFor(dir, "bad"), []byte("not an index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "bad"); err == nil {
		t.Error("a damaged index loaded")
	}
}

// The shape of a very large source: half a million entries must build and
// search quickly enough to be done in the background without anyone noticing.
func TestLargeIndexBuildsAndSearchesQuickly(t *testing.T) {
	b := NewBuilder("big", []string{`C:\big`})
	b.Add(dir("/C"))
	b.Add(dir("/C/big"))
	for d := 0; d < 5000; d++ {
		dp := fmt.Sprintf("/C/big/node_modules/pkg%d", d)
		if d == 0 {
			b.Add(dir("/C/big/node_modules"))
		}
		b.Add(dir(dp))
		for f := 0; f < 100; f++ {
			b.Add(file(fmt.Sprintf("%s/index%d_%d.js", dp, f%10, f/10), 100))
		}
	}
	start := time.Now()
	x := b.Finish()
	if x.Files() != 500_000 {
		t.Fatalf("built %d files, want 500000", x.Files())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("finishing took %s", took)
	}
	start = time.Now()
	_, total := x.Search("INDEX7", 100)
	if total != 50_000 {
		t.Errorf("search found %d, want 50000", total)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("searching half a million names took %s", took)
	}
}

// Before a snapshot is indexed, the browser still has to know where a path in
// it lives, and it must agree with what the index says once it exists.
func TestLayoutAgreesWithTheIndex(t *testing.T) {
	entries := []restic.Entry{
		dir("/C"), dir("/C/a"), dir("/C/a/src"), file("/C/a/src/x.go", 1),
		dir("/D"), dir("/D/b"), dir("/D/b/src"), file("/D/b/src/y.go", 2),
	}
	x := build(t, []string{`D:\b\src`, `C:\a\src`}, entries)
	l := NewLayout([]string{`C:\a\src`, `D:\b\src`})
	for _, rel := range []string{"src", "src/x.go", "src (2)", "src (2)/y.go"} {
		i, ok := x.Lookup(rel)
		if !ok {
			t.Fatalf("%s not in the index", rel)
		}
		if p, ok := l.SnapshotPath(rel); !ok || p != x.SnapshotPath(i) {
			t.Errorf("layout maps %s to %q, index to %q", rel, p, x.SnapshotPath(i))
		}
	}
	if _, ok := l.SnapshotPath(""); ok {
		t.Error("the virtual top of a multi-root source mapped to a snapshot path")
	}
	flat := NewLayout([]string{`C:\Users\x\Projects`})
	if p, _ := flat.SnapshotPath("a/b.txt"); p != "/C/Users/x/Projects/a/b.txt" {
		t.Errorf("flat layout gave %q", p)
	}
}

// Two nights' archives of one folder read as one folder, each file traced back
// to the snapshot that holds it, and a path in both resolved to the newest.
func TestMergeArchives(t *testing.T) {
	root := []string{`C:\V\Clips`}
	mk := func(id string, entries ...restic.Entry) *Index {
		b := NewBuilder(id, root)
		for _, e := range append([]restic.Entry{dir("/C"), dir("/C/V"), dir("/C/V/Clips")}, entries...) {
			b.Add(e)
		}
		return b.Finish()
	}
	newer := mk("night2", dir("/C/V/Clips/Game A"), file("/C/V/Clips/Game A/b.mp4", 20),
		file("/C/V/Clips/Game A/same.mp4", 7))
	older := mk("night1", dir("/C/V/Clips/game a"), file("/C/V/Clips/game a/a.mp4", 10),
		file("/C/V/Clips/game a/same.mp4", 5), dir("/C/V/Clips/Game B"), file("/C/V/Clips/Game B/c.mp4", 30))

	x := Merge("all", []*Index{newer, older})
	if x.Files() != 4 || x.Bytes() != 20+7+10+30 {
		t.Fatalf("files %d bytes %d", x.Files(), x.Bytes())
	}
	if got := names(x, x.Children(0)); fmt.Sprint(got) != "[Game A Game B]" {
		t.Errorf("top level %v", got)
	}
	for rel, want := range map[string]string{
		"Game A/a.mp4": "night1", "Game A/b.mp4": "night2", "Game A/same.mp4": "night2", "Game B/c.mp4": "night1",
	} {
		i, ok := x.Lookup(rel)
		if !ok {
			t.Errorf("%s missing", rel)
			continue
		}
		if got := x.OriginOf(i); got != want {
			t.Errorf("%s from %s, want %s", rel, got, want)
		}
	}
	if i, _ := x.Lookup("Game B/c.mp4"); x.SnapshotPath(i) != "/C/V/Clips/Game B/c.mp4" {
		t.Errorf("snapshot path %s", x.SnapshotPath(i))
	}
	if i, _ := newer.Lookup("Game A/b.mp4"); newer.OriginOf(i) != "night2" {
		t.Error("an ordinary index does not report its own snapshot")
	}
}

// One backup stands in for another only if every file of that one is in it, as it is there.
func TestOneHoldsAnother(t *testing.T) {
	root := []string{`C:\Users\x\Projects`}
	all := build(t, root, sample())
	but := func(change func(e restic.Entry) (restic.Entry, bool)) *Index {
		var entries []restic.Entry
		for _, e := range sample() {
			if e, keep := change(e); keep {
				entries = append(entries, e)
			}
		}
		return build(t, root, entries)
	}
	only := func(name string, change func(e *restic.Entry)) *Index {
		return but(func(e restic.Entry) (restic.Entry, bool) {
			if e.Name == name {
				change(&e)
			}
			return e, true
		})
	}
	without := func(names ...string) *Index {
		return but(func(e restic.Entry) (restic.Entry, bool) {
			return e, !slices.Contains(names, e.Name)
		})
	}
	var elsewhere, small []restic.Entry
	for _, e := range sample() {
		at := e
		if e.Path == "/C/Users/x/Projects/b.txt" {
			at.Path = "/C/Users/x/Projects/zeta/b.txt"
		}
		elsewhere = append(elsewhere, at)
		e.Path = strings.Replace(e.Path, "/C/Users", "/c/users", 1)
		small = append(small, e)
	}
	for _, x := range []struct {
		name        string
		other       *Index
		holds, held bool
	}{
		{"the same", build(t, root, sample()), true, true},
		{"the same, with its folder written in another way", build(t, []string{`c:\users\x\Projects`}, small), true, true},
		{"one file less, the first of its folder", without("main.go"), true, false},
		{"one file less, the last of its folder", without("README.md"), true, false},
		{"files less in several folders", without("a.go", "Util.go", "b.txt"), true, false},
		{"one that has grown", only("Util.go", func(e *restic.Entry) { e.Size++ }), false, false},
		{"one that has changed and is as large", only("Util.go", func(e *restic.Entry) { e.MTime = e.MTime.Add(time.Second) }), false, false},
		{"one with another name", only("b.txt", func(e *restic.Entry) { e.Path, e.Name = "/C/Users/x/Projects/c.txt", "c.txt" }), false, false},
		{"one with its name in capitals", only("b.txt", func(e *restic.Entry) { e.Path, e.Name = "/C/Users/x/Projects/B.txt", "B.txt" }), false, false},
		{"one in another folder", build(t, root, elsewhere), false, false},
		{"a link in place of a file", only("b.txt", func(e *restic.Entry) { e.Type = "symlink" }), false, false},
		{"another folder with the same in it", build(t, []string{`C:\Users\x\Projects`, `D:\b\src`}, sample()), false, false},
	} {
		if got := all.Holds(x.other); got != x.holds {
			t.Errorf("%s: it has everything of that: %v, want %v", x.name, got, x.holds)
		}
		if got := x.other.Holds(all); got != x.held {
			t.Errorf("%s: that has everything of it: %v, want %v", x.name, got, x.held)
		}
	}
}
