package restic

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// restic 0.20 reports a file it could not read on stderr. If that event is not
// seen, a backup missing a locked file is recorded as a clean success.
func TestLockedFileReachesEmitFromStderr(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tmp := t.TempDir()
	r := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	for _, n := range []string{"a.txt", "locked.txt"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, _ := windows.UTF16PtrFromString(filepath.Join(src, "locked.txt"))
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)

	var errs []ErrorEvent
	sum, err := r.Backup(ctx, []string{src}, BackupOptions{}, func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok {
			errs = append(errs, e)
		}
	})
	if err != nil || sum == nil {
		t.Fatalf("a partial backup (exit 3) should still return its summary: %v", err)
	}
	if len(errs) != 1 || filepath.Base(errs[0].Item) != "locked.txt" {
		t.Fatalf("error events = %+v; want one, for locked.txt", errs)
	}
}
