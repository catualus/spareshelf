package archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

func write(t *testing.T, p string, data string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// Old recordings are chosen; screenshots, recent recordings and anything the
// source excludes are not.
func TestSelectAged(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 10, 17, 4, 0, 0, 0, time.Local)
	old, recent := now.AddDate(0, 0, -20), now.AddDate(0, 0, -3)
	write(t, filepath.Join(root, "Game A", "old.mp4"), "a", old)
	write(t, filepath.Join(root, "Game A", "OLD2.MKV"), "b", old)
	write(t, filepath.Join(root, "Game A", "new.mp4"), "c", recent)
	write(t, filepath.Join(root, "Game A", "shot.png"), "d", old)
	write(t, filepath.Join(root, "Game B", "cache", "x.mp4"), "e", old)

	got, err := SelectAged([]string{root}, []string{"**/cache/**"}, []string{"mp4", ".mkv"}, 14*24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || filepath.Base(got[0].Path) != "OLD2.MKV" || filepath.Base(got[1].Path) != "old.mp4" {
		t.Errorf("got %+v", got)
	}
	if _, err := SelectAged([]string{root}, nil, []string{"mp4"}, 0, now); err == nil {
		t.Error("an age of zero was accepted")
	}
}

func testRepo(t *testing.T) *restic.Repo {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return repo
}

// into is these repositories as the storage that something is archived to: "one", "two".
func into(repos ...*restic.Repo) []Storage {
	var to []Storage
	for i, repo := range repos {
		to = append(to, Storage{Name: []string{"one", "two", "three"}[i], Repo: repo})
	}
	return to
}

// The files are stored, verified and deleted; their neighbours are not
// touched; and a cleanup never removes an archive, even one with a newer
// archive of the same path.
func TestRunFilesStoresVerifiesDeletes(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()
	root := t.TempDir()
	old := time.Now().AddDate(0, 0, -30)
	a := filepath.Join(root, "Game", "a.mp4")
	keep := filepath.Join(root, "Game", "shot.png")
	write(t, a, "first recording", old)
	write(t, keep, "screenshot", old)

	sel, err := SelectAged([]string{root}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
	if err != nil || len(sel) != 1 {
		t.Fatalf("select: %v %+v", err, sel)
	}
	opt := Options{Tags: []string{restic.ArchiveTag, "aged=src-test"}}
	res, err := RunFiles(ctx, into(repo), sel, opt, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.In[0].Files != 1 || res.FreedBytes != int64(len("first recording")) {
		t.Errorf("result %+v", res)
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Error("the archived file is still on disk")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("a file that was not chosen was deleted")
	}

	// The same path again, recorded later: two archives of one path from one
	// day, which is where a history of one a day would take the first for a
	// spare.
	write(t, a, "a different recording", old)
	sel, _ = SelectAged([]string{root}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
	if _, err := RunFiles(ctx, into(repo), sel, opt, func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%d archives stored, %v", len(snaps), err)
	}
	policy := maintenance.Policy{
		Folders: map[string]maintenance.Folder{"src-test": {Paths: []string{root}, Keep: config.Retention{Daily: 1}}},
		Mine:    func(string) bool { return true },
	}
	if gone := policy.Plan(snaps).Remove; len(gone) > 0 {
		t.Errorf("a cleanup would remove %d of the archives, each the only copy of a recording", len(gone))
	}
}

// A file that changed between being chosen and being deleted stays: what was
// stored is no longer what is there.
func TestRunFilesKeepsAChangedFile(t *testing.T) {
	repo := testRepo(t)
	root := t.TempDir()
	old := time.Now().AddDate(0, 0, -30)
	a := filepath.Join(root, "a.mp4")
	write(t, a, "recording", old)
	sel, _ := SelectAged([]string{root}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
	sel[0].MTime = sel[0].MTime.Add(-time.Hour) // as if it was rewritten since

	res, err := RunFiles(context.Background(), into(repo), sel, Options{Tags: []string{restic.ArchiveTag}}, func(restic.Event) {})
	if none, ok := errors.AsType[*NoneError](err); !ok || none.Files != 1 || none.Kept[0] != (Kept{a, changed}) {
		t.Errorf("it ended with %v", err)
	}
	if res.KeptFiles != 1 || res.FreedBytes != 0 {
		t.Errorf("result %+v", res)
	}
	if _, err := os.Stat(a); err != nil {
		t.Error("a changed file was deleted")
	}
}
