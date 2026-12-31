package restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// A snapshot of single files, backed up under a lowercase drive letter, as an
// aged-recordings archive is: snapshot:path refuses a file, and restic keeps
// the letter's case, so both used to fail before anything was restored.
func TestToOriginalRestoresAFileUnderALowercaseDrive(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	tmp := t.TempDir()
	repo := &restic.Repo{
		Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test"),
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, "clips")
	clip := filepath.Join(dir, "a.mp4")
	write(t, clip, "recording")
	write(t, filepath.Join(dir, "other.mp4"), "not in the snapshot")
	lower := strings.ToLower(clip[:1]) + clip[1:]
	sum, err := repo.Backup(ctx, []string{lower}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(clip); err != nil {
		t.Fatal(err)
	}

	res, err := ToOriginal(ctx, repo, sum.SnapshotID, []string{lower}, Options{}, nil)
	if err != nil {
		t.Fatalf("ToOriginal: %v (%+v)", err, res)
	}
	if got := read(t, clip); got != "recording" {
		t.Errorf("a.mp4 = %q, want the backed-up file", got)
	}
	if got := read(t, filepath.Join(dir, "other.mp4")); got != "not in the snapshot" {
		t.Error("a file beside the restored one was touched")
	}

	// A folder that has the name by now stays, and then nothing is back.
	if err := os.Remove(clip); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(clip, "mine.txt"), "mine")
	res, err = ToOriginal(ctx, repo, sum.SnapshotID, []string{lower}, Options{}, nil)
	if err == nil || !strings.Contains(err.Error(), "is a folder on disk") || res.Files != 0 || res.Bytes != 0 {
		t.Errorf("it says %v, and %+v", err, res)
	}
	if got := read(t, filepath.Join(clip, "mine.txt")); got != "mine" {
		t.Errorf("in the folder is %q", got)
	}
}
