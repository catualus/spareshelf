package restic

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// The long read-only listings must not take a lock: one held through a
// minutes-long listing made a prune or delete started meanwhile fail at once.
//
// A lock cannot be held exclusively from outside for the length of a test,
// so the repository is made unable to take one at all: its locks folder is
// replaced by a file. Anything that tries to lock fails; anything that does
// not, lists as usual.
func TestListingsTakeNoLock(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		if p, err := exec.LookPath("restic"); err == nil {
			bin = p
		} else {
			t.Skip("restic not installed")
		}
	}
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	repo := &Repo{Binary: bin, URL: repoDir, Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a.txt", filepath.Join("sub", "b.txt")} {
		if err := os.WriteFile(filepath.Join(src, f), []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := repo.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	id := sum.SnapshotID

	locks := filepath.Join(repoDir, "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, []byte("no locks here"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The trap works: a command that does lock is refused.
	if err := repo.Check(ctx, "", func(Event) {}); err == nil {
		t.Fatal("a check ran in a repository that cannot be locked, so this test proves nothing")
	}

	if entries, err := repo.BrowseAll(ctx, id); err != nil || len(entries) == 0 {
		t.Errorf("BrowseAll: %d entries, %v", len(entries), err)
	}
	if files, err := repo.ListFiles(ctx, id); err != nil || len(files) != 2 {
		t.Errorf("ListFiles: %q, %v", files, err)
	}
	var walked int
	if err := repo.WalkSnapshot(ctx, id, func(Entry) { walked++ }); err != nil || walked == 0 {
		t.Errorf("WalkSnapshot: %d entries, %v", walked, err)
	}
	var in []string
	if err := repo.WalkSnapshot(ctx, id, func(e Entry) { in = append(in, e.Name) }, SnapshotPath(filepath.Join(src, "sub"))); err != nil ||
		!slices.Equal(in, []string{"sub", "b.txt"}) {
		t.Errorf("WalkSnapshot of one folder: %q, %v", in, err)
	}
	if snaps, err := repo.Snapshots(ctx); err != nil || len(snaps) != 1 {
		t.Errorf("Snapshots: %d, %v", len(snaps), err)
	}
}
