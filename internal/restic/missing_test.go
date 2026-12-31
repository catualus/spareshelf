package restic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A source with one folder present and one not — a drive left unplugged —
// used to come back as a clean success: restic says "does not exist,
// skipping" in plain text only, exits 3, and that was turned into nil. The
// missing folder must arrive as an error event naming it, and a backup with
// nothing there at all must fail, naming what it looked for.
func TestMissingPathIsReportedNotSkipped(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(tmp, "unplugged", "Photos")

	var errs []ErrorEvent
	sum, err := r.Backup(ctx, []string{src, gone}, BackupOptions{}, func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok {
			errs = append(errs, e)
		}
	})
	if err != nil || sum == nil {
		t.Fatalf("the folder that is there should still be backed up: %v", err)
	}
	if len(errs) != 1 || !errs[0].Missing || errs[0].Item != gone {
		t.Fatalf("error events = %+v; want one, marked missing, for %s", errs, gone)
	}

	errs = nil
	_, err = r.Backup(ctx, []string{gone}, BackupOptions{}, func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok {
			errs = append(errs, e)
		}
	})
	var me *MissingError
	if !errors.As(err, &me) || !strings.Contains(err.Error(), gone) {
		t.Fatalf("backing up only a missing folder: err = %v; want a MissingError naming it", err)
	}
	if len(errs) != 0 {
		t.Errorf("a refused backup also emitted %+v", errs)
	}
}
