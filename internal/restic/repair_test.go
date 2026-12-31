package restic

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const aPack = "02f8270d85e913f14798b06d9880bfc872319991bfaa2dea4f8630460215b1bb"

func TestWhichFilesAreBroken(t *testing.T) {
	for msg, want := range map[string][]string{
		"pack " + aPack + ": does not exist\n": {aPack},
		"  decrypting blob <tree/afe820e1> from pack " + aPack + " failed: ciphertext verification failed\n":      {aPack},
		"Load(<data/02f8270d85>, 0, 0) failed: open a: The system cannot find the file specified.":                {aPack[:10]},
		"pack " + aPack + " contains 2 errors: [blob afe820e1c6d5: decrypting blob <data/afe820e1> from pack 02]": {aPack},
		"error for tree 567dcad3:\n":                          nil,
		"Load(<index/02f8270d85>, 0, 0) failed: no such file": nil,
	} {
		if got := BrokenIn(msg); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", msg, got, want)
		}
	}
}

// restic says it in words only, and as Go writes a text with something odd in it.
func TestWhatIsSaidOfGaps(t *testing.T) {
	said := `
snapshot a1fc263e of [C:\data] at 2026-12-01 12:00:45.4868714 +0000 UTC by DESK\ann@desk
  file "/C/data/film 1.bin": removed missing content
  file "/C/data/a \"b\" \u200bc.bin": removed missing content
  dir "/C/data/deep": replaced with empty directory
would save new snapshot

snapshot d4fc263e of [C:\data] at 2026-12-01 12:00:46.4868714 +0000 UTC by DESK\ann@desk
would save new snapshot

snapshot b2fc263e of [C:\data] at 2026-12-01 12:00:46.4868714 +0000 UTC by DESK\ann@desk

snapshot c3fc263e of [C:\data] at 2026-12-01 12:00:47.4868714 +0000 UTC by DESK\ann@desk
  dir "/": not readable
would delete empty snapshot

snapshot e5fc263e of [C:\data] at 2026-12-01 12:00:48.4868714 +0000 UTC by DESK\ann@desk

would modify 3 snapshots
`
	got, err := gapsIn(said)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v, %v", got, err)
	}
	if g := got[0]; g.Snapshot != "a1fc263e" || g.Nothing || !slices.Equal(g.Folders, []string{"/C/data/deep"}) ||
		!slices.Equal(g.Files, []string{"/C/data/film 1.bin", "/C/data/a \"b\" \u200bc.bin"}) {
		t.Errorf("%+v", g)
	}
	// It has a folder in common with the one before, and restic names what is in there only once.
	if g := got[1]; g.Snapshot != "d4fc263e" || g.Nothing || len(g.Files)+len(g.Folders) > 0 {
		t.Errorf("%+v", g)
	}
	if g := got[2]; g.Snapshot != "c3fc263e" || !g.Nothing {
		t.Errorf("%+v", g)
	}
	if got, err := gapsIn("\nno snapshots would be modified\n"); err != nil || len(got) > 0 {
		t.Errorf("of none: %+v, %v", got, err)
	}
	if _, err := gapsIn("  file \"/x\": removed missing content\n"); err == nil {
		t.Error("a file of no backup was taken")
	}
}

func TestKeepReadableNeedsNames(t *testing.T) {
	if err := (&Repo{}).KeepReadable(t.Context(), nil); err == nil {
		t.Error("with none named, restic would take all of them")
	}
}

// Of a file that is on none of restic's lists, restic keeps nothing and deletes it all the same.
func TestWhatIsOnNoListIsPutOnOneFirst(t *testing.T) {
	tmp := t.TempDir()
	at := filepath.Join(tmp, "repo")
	repo := &Repo{Binary: resticHere(t), URL: at, Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	lists := func() []string {
		found, err := filepath.Glob(filepath.Join(at, "index", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	store := func(name string) (snapshot string) {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(strings.Repeat(name, 1000)), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := repo.Backup(t.Context(), []string{filepath.Join(tmp, name)}, BackupOptions{}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	one := store("one.txt")
	was, packs := lists(), stored(t, repo)
	two := store("two.txt")
	for what, spoil := range map[string]func(list string) error{
		"gone":    os.Remove,
		"damaged": func(list string) error { return os.WriteFile(list, []byte("not what it was"), 0o600) },
	} {
		for _, list := range lists() {
			if !slices.Contains(was, list) || what == "damaged" {
				if err := os.Chmod(list, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := spoil(list); err != nil {
					t.Fatal(err)
				}
			}
		}
		var sound []string // which somebody takes for broken, and which are on no list
		for _, p := range stored(t, repo) {
			if !slices.Contains(packs, p) || what == "damaged" {
				sound = append(sound, p)
			}
		}
		before := len(stored(t, repo))
		if err := repo.TakeOut(t.Context(), sound, t.TempDir(), func(Event) {}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if n := len(stored(t, repo)); n < before && what == "gone" && n < 2 {
			t.Errorf("%s: of %d files there are %d", what, before, n)
		}
		if err := repo.Check(t.Context(), "100%", func(Event) {}); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		for _, id := range []string{one, two} {
			if files, err := repo.ListFiles(t.Context(), id); err != nil || len(files) != 1 {
				t.Errorf("%s: %q in backup %s: %v", what, files, id[:8], err)
			}
		}
	}
}

// One folder can be looked into beside another whose list is gone.
func TestAFolderIsListedByItself(t *testing.T) {
	tmp := t.TempDir()
	repo := &Repo{Binary: resticHere(t), URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	put := func(names ...string) string {
		for _, name := range names {
			p := filepath.Join(tmp, "w", filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sum, err := repo.Backup(t.Context(), []string{filepath.Join(tmp, "w")}, BackupOptions{}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	odd := "é \u200bü [1].txt"
	first := put("gone/a.txt")
	was := stored(t, repo)
	id := put("kept/" + odd)
	for _, p := range was {
		at := filepath.Join(tmp, "repo", "data", p[:2], p)
		if err := os.Chmod(at, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
	}
	repo.CacheDir = filepath.Join(tmp, "another cache")
	root := TreePath(filepath.Join(tmp, "w"))
	got, err := repo.ListFolder(t.Context(), id, root+"/kept")
	if err != nil || len(got) != 1 || got[0].Name != odd || got[0].Path != root+"/kept/"+odd || got[0].Type != "file" || got[0].Size == 0 || got[0].MTime.IsZero() {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := repo.ListFolder(t.Context(), id, root); err != nil || len(got) != 2 || got[0].Type != "dir" {
		t.Errorf("the one above: %+v, %v", got, err)
	}
	if got, err := repo.ListFolder(t.Context(), id, root+"/gone"); err == nil || !Unsound(err.Error()) {
		t.Errorf("the lost one: %+v, %v", got, err)
	}
	// A search goes on past it, and says so in the middle of its answer.
	for p, want := range map[string]string{"/kept/" + odd: "has", "/kept/other.txt": "", "/gone/a.txt": "unread"} {
		has, unread, err := repo.Holding(t.Context(), []string{id}, []string{root + p})
		if err != nil || has[id] != (want == "has") || unread[id] != (want == "unread") {
			t.Errorf("whether it has %s: %v, unread %v, %v", p, has, unread, err)
		}
	}
	last := put("kept/more.txt")
	has, unread, err := repo.Holding(t.Context(), []string{id, first, last}, []string{root + "/kept/" + odd, root + "/gone/a.txt"})
	if err != nil || !has[id] || !has[last] || has[first] || len(unread) != 1 || !unread[first] {
		t.Errorf("of three: %v, unread %v, %v", has, unread, err)
	}
	many := []string{root + "/kept/" + odd, root + "/gone/a.txt", root + "/kept/none.txt"}
	for _, more := range []int{0, 20_000} { // each by its name, or all of it
		for i := range more {
			many = append(many, fmt.Sprintf("%s/kept/%d", root, i))
		}
		var in []Entry
		lost, err := repo.FindIn(t.Context(), last, many, func(e Entry) { in = append(in, e) })
		if err != nil || !lost || len(in) != 1 || in[0].Name != odd || in[0].Path != root+"/kept/"+odd || in[0].Type != "file" || in[0].Size == 0 || !in[0].MTime.Equal(got[0].MTime) {
			t.Errorf("what is at %d paths: %+v, lost %v, %v", len(many), in, lost, err)
		}
	}
	for _, none := range []string{"/none", "/kept/" + odd} {
		if got, err := repo.ListFolder(t.Context(), id, root+none); err != nil || len(got) > 0 {
			t.Errorf("%s: %+v, %v", none, got, err)
		}
	}
}

// restic writes its answer and what went wrong into the same stream, and from two places.
func TestAnAnswerWithTroubleInIt(t *testing.T) {
	x, y := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, said := range []string{
		"[{\"matches\":[{\"path\":\"/C/k\"}],\"hits\":1,\"snapshot\":\"" + x + "\"}Unable to load tree " + y + "\n ... which belongs to snapshot " + y + "\n]\n",
		"[{\"matches\":[Unable to load tree " + y + "\n{\"path\":\"/C/k\"} ... which belongs to snapshot " + y + "\r\n],\"hits\":1,\"snapshot\":\"" + x + "\"}]\n",
	} {
		hits, lost, err := answerIn([]byte(said))
		if err != nil || len(hits) != 1 || hits[0].Snapshot != x || len(hits[0].Matches) != 1 || hits[0].Matches[0].Path != "/C/k" || !slices.Equal(lost, []string{y}) {
			t.Errorf("%q: %+v, %v, %v", said, hits, lost, err)
		}
	}
	if hits, lost, err := answerIn([]byte("[]\n")); err != nil || hits == nil || len(hits)+len(lost) > 0 {
		t.Errorf("nothing: %v, %v, %v", hits, lost, err)
	}
}

func stored(t *testing.T, repo *Repo) []string {
	t.Helper()
	out, err := repo.Stored(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return out
}
