package vault

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/restic"
	"golang.org/x/sys/windows"
)

// A source added under another spelling of the key's folder — its 8.3 short
// name here — still leaves a USB-only key out. The exclude was the
// configuration's spelling alone, and restic matches the source's.
func TestNeverKeepsAKeyOutUnderAnotherSpelling(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	keys := filepath.Join(dir, "Signing Keys Folder")
	write(t, filepath.Join(keys, "ops.key"), "DUMMY OPS\n")
	write(t, filepath.Join(keys, "recovery.key"), "DUMMY RECOVERY\n")
	long, _ := windows.UTF16PtrFromString(keys)
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	short := windows.UTF16ToString(buf[:n])
	if err != nil || strings.EqualFold(short, keys) {
		t.Skip("this volume makes no 8.3 names")
	}

	repo := repoAt(t, bin, filepath.Join(dir, "repo"), "pw", []string{filepath.Join(keys, "recovery.key")})
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(ctx, []string{short}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Contents(ctx, repo, sum.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.EqualFold(filepath.Base(e.Path), "recovery.key") {
			t.Errorf("a backup of %s took the USB-only key as %s", short, e.Path)
		}
	}
	if len(entries) != 1 {
		t.Errorf("the backup holds %v", paths(entries))
	}
}
