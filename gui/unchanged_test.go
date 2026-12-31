package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// The comparison against a real snapshot: identical says so, and every kind of
// change a backup would store says otherwise — while a change only inside
// something excluded does not.
func TestSameAsIndexAgainstARealBackup(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	put := func(rel, data string) {
		p := filepath.Join(src, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(`a.txt`, "alpha")
	put(`docs\b.txt`, "bravo")
	put(`app\node_modules\pkg\index.js`, "x")
	put(`scratch.tmp`, "t")
	put(`Skipped Here\big.bin`, "zzz")
	put(`.filesync-restore-desk-1-1\C\Films\film.bin`, "what a restore was cut off with")
	put(`docs\.FileSync-Restore-desk-1-2\film.bin`, "another one")
	_ = os.MkdirAll(filepath.Join(src, "empty"), 0o755)
	excl := append(config.DefaultExcludes(), filepath.Join(src, "Skipped Here"))

	index := func() *catalog.Index {
		sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{Excludes: excl}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		b := catalog.NewBuilder(sum.SnapshotID, []string{src})
		if err := repo.WalkSnapshot(ctx, sum.SnapshotID, b.Add); err != nil {
			t.Fatal(err)
		}
		return b.Finish()
	}
	x := index()
	check := func(what string, want bool) {
		t.Helper()
		got, why := sameAsIndex(x, []string{src}, excl, nil)
		if got != want {
			t.Errorf("%s: same=%v (%s), want %v", what, got, why, want)
		}
	}

	check("straight after the backup", true)

	put(`app\node_modules\pkg\new.js`, "y")
	put(`other.tmp`, "u")
	put(`Skipped Here\more.bin`, "w")
	put(`.filesync-restore-desk-1-1\C\Films\more.bin`, "v")
	check("changes only in excluded places", true)

	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(filepath.Join(src, "a.txt"), later, later)
	check("a file touched", false)
	x = index()
	check("after backing that up", true)

	put(`docs\c.txt`, "charlie")
	check("a file added", false)
	x = index()

	_ = os.Remove(filepath.Join(src, `docs\c.txt`))
	check("a file removed", false)
	x = index()

	_ = os.MkdirAll(filepath.Join(src, "new folder"), 0o755)
	check("an empty folder added", false)
	x = index()

	put(`docs\b.txt`, "BRAVO") // same size, and likely the same second
	_ = os.Chtimes(filepath.Join(src, `docs\b.txt`), later.Add(time.Hour), later.Add(time.Hour))
	check("a file rewritten", false)

	if same, _ := sameAsIndex(x, []string{src}, []string{"weird[pattern"}, nil); same {
		t.Error("an uninterpretable pattern was compared anyway")
	}
	if same, _ := sameAsIndex(x, []string{src, tmp}, excl, nil); same {
		t.Error("a different set of folders was called the same")
	}
}

// restic runs for a folder at least once a week, however unchanged it looks, and in every
// storage that the folder goes to. Having run for one of them does nothing for the other.
func TestEveryStorageHasItsWeeklyRun(t *testing.T) {
	newProfile(t)
	a, now := &App{}, time.Now()
	const day = 24 * time.Hour
	for _, r := range []history.Run{
		{Repo: "Here", Started: now.Add(-day)},
		{Repo: "USB", Started: now.Add(-8 * day)},
		{Repo: "USB", Started: now.Add(-time.Hour), Unchanged: true},
	} {
		r.Action, r.SourceID, r.Outcome, r.SnapshotID = history.ActionBackup, "letters", history.OutcomeSuccess, "never indexed"
		recordRun(r)
	}
	for repo, want := range map[string]string{
		"Here": "the last backup is not indexed yet", "USB": "due its weekly full run", "NAS": "never backed up there",
	} {
		if _, why := a.unchanged(config.Source{ID: "letters", Repo: repo}, now); why != want {
			t.Errorf("in %s: %q, want %q", repo, why, want)
		}
	}
}

// A key kept on USB only is left out of the backup by restic.Repo.Never, so it
// is not in the index. Passing the same paths to the comparison is what keeps
// that source from looking changed on every run.
func TestAUSBOnlyKeyDoesNotMakeASourceLookChanged(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "SigningKeys")
	_ = os.MkdirAll(src, 0o700)
	for _, f := range []string{"ops.key", "recovery.key"} {
		if err := os.WriteFile(filepath.Join(src, f), []byte("DUMMY"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	never := []string{filepath.Join(src, "recovery.key")}
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test"), Never: never}
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	b := catalog.NewBuilder(sum.SnapshotID, []string{src})
	if err := repo.WalkSnapshot(ctx, sum.SnapshotID, b.Add); err != nil {
		t.Fatal(err)
	}
	x := b.Finish()
	if same, why := sameAsIndex(x, []string{src}, nil, never); !same {
		t.Errorf("a source with a USB-only key looks changed straight after its backup: %s", why)
	}
	if same, _ := sameAsIndex(x, []string{src}, nil, nil); same {
		t.Error("the key is in the backup after all")
	}
}

// restic is given a source's own patterns as --exclude, which respects case: a
// new "Build" folder or "X.TMP" is stored even though "**/build/**" and
// "*.tmp" are excluded. The comparison has to see them as new, as restic does,
// and once a real run has stored them, as unchanged.
func TestExcludesRespectCaseAsResticDoes(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	put := func(rel string) {
		p := filepath.Join(src, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(`a.txt`)
	put(`build\out.bin`)
	put(`docs\readme.txt`)
	put(`scratch.tmp`)
	excl := []string{"**/build/**", "*.tmp"}

	var x *catalog.Index
	backup := func() {
		sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{Excludes: excl}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		b := catalog.NewBuilder(sum.SnapshotID, []string{src})
		if err := repo.WalkSnapshot(ctx, sum.SnapshotID, b.Add); err != nil {
			t.Fatal(err)
		}
		x = b.Finish()
	}
	backup()
	if same, why := sameAsIndex(x, []string{src}, excl, nil); !same {
		t.Fatalf("straight after the backup: %s", why)
	}

	// Beside the existing "build" rather than in place of it: on Windows a
	// "Build" there would be the same folder.
	put(`docs\Build\new.bin`)
	if same, _ := sameAsIndex(x, []string{src}, excl, nil); same {
		t.Error("a new Build folder, which restic stores, was called unchanged")
	}
	backup()
	stored := false
	want := restic.SnapshotPath(filepath.Join(src, `docs\Build\new.bin`))
	x.EachPath(func(_ int32, sp string) { stored = stored || strings.EqualFold(sp, want) })
	if !stored {
		t.Fatal("restic did not store Build: it ignores case after all, and this test is wrong")
	}
	if same, why := sameAsIndex(x, []string{src}, excl, nil); !same {
		t.Errorf("after restic stored the Build folder: %s", why)
	}

	put(`X.TMP`)
	if same, _ := sameAsIndex(x, []string{src}, excl, nil); same {
		t.Error("a new X.TMP, which restic stores, was called unchanged")
	}
	backup()
	if same, why := sameAsIndex(x, []string{src}, excl, nil); !same {
		t.Errorf("after restic stored X.TMP: %s", why)
	}
}
