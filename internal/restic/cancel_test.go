package restic

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Cancelling a real backup part-way must come back as the reason it was
// cancelled — not as whatever restic printed while it was being killed.
func TestCancelledBackupReportsWhy(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	buf := make([]byte, 8<<20)
	for i := 0; i < 24; i++ { // incompressible, so it takes a moment
		_, _ = rand.Read(buf)
		if err := os.WriteFile(filepath.Join(src, "blob"+string(rune('a'+i))), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	why := errors.New("cancelled by the user")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	once := false
	start := time.Now()
	_, err := repo.Backup(ctx, []string{src}, BackupOptions{}, func(ev Event) {
		if _, ok := ev.(Status); ok && !once {
			once = true
			cancel(why)
		}
	})
	t.Logf("backup returned after %s: %v", time.Since(start).Round(time.Millisecond), err)
	if !once {
		t.Skip("the backup finished before it could be cancelled")
	}
	if !errors.Is(err, why) {
		t.Errorf("got %v, want the cancel reason", err)
	}
}

// A cancelled backup must not leave its lock behind for the next exclusive
// operation to trip over.
func TestCancelledBackupLeavesNoLock(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	buf := make([]byte, 8<<20)
	for i := 0; i < 16; i++ {
		_, _ = rand.Read(buf)
		_ = os.WriteFile(filepath.Join(src, "blob"+string(rune('a'+i))), buf, 0o644)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	once := false
	_, _ = repo.Backup(ctx, []string{src}, BackupOptions{}, func(ev Event) {
		if _, ok := ev.(Status); ok && !once {
			once = true
			cancel(errors.New("stop"))
		}
	})
	if !once {
		t.Skip("finished before it could be cancelled")
	}
	locks, _ := os.ReadDir(filepath.Join(tmp, "repo", "locks"))
	if len(locks) != 0 {
		t.Errorf("%d lock(s) left behind by a cancelled backup", len(locks))
	}
}
