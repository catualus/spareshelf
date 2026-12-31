package restore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// lock opens p with no sharing at all, as a program holding it would.
func lock(t *testing.T, p string) func() {
	t.Helper()
	name, _ := windows.UTF16PtrFromString(p)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("lock %s: %v", p, err)
	}
	return func() { _ = windows.CloseHandle(h) }
}

// A program that has a file open keeps it from being replaced, and that is waited for. What
// it saves as it lets go of the file is newer than anything that somebody agreed to replace.
func TestPutBackLeavesWhatIsSavedWhileItWaits(t *testing.T) {
	tmp := t.TempDir()
	staging, live := filepath.Join(tmp, "staging"), filepath.Join(tmp, "proj", "letter.txt")
	then := time.Now().Add(-24 * time.Hour)
	staged(t, staging, live, "backed up", then)
	write(t, live, "on the PC")
	if err := os.Chtimes(live, then.Add(time.Hour), then.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	name, _ := windows.UTF16PtrFromString(live)
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	const saved = "saved just now"
	done := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		var n uint32
		err := windows.WriteFile(h, []byte(saved), &n, nil)
		done <- errors.Join(err, windows.CloseHandle(h))
	}()

	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(live), FileOptions{
		Conflict: Replace, Suffix: "from backup", Asked: time.Now(), wait: newPatience(t.Context()),
	}, res)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := read(t, live); got != saved || res.Replaced != 0 || res.Since != 1 {
		t.Errorf("there is %q, and %+v", got, res)
	}
	if got := read(t, filepath.Join(tmp, "proj", "letter (from backup).txt")); got != "backed up" {
		t.Errorf("beside it is %q", got)
	}
}

// A file held open partway through must leave the destination exactly as it
// was — not half old, half restored.
func TestMergeInUndoesEverythingWhenAFileIsHeldOpen(t *testing.T) {
	tmp := t.TempDir()
	staged, p := filepath.Join(tmp, "staged"), filepath.Join(tmp, "dest")
	write(t, filepath.Join(staged, "a.txt"), "backup a")
	write(t, filepath.Join(staged, "b.txt"), "backup b")
	write(t, filepath.Join(staged, "c", "new.txt"), "backup new")
	write(t, filepath.Join(p, "a.txt"), "disk a")
	write(t, filepath.Join(p, "b.txt"), "disk b")
	write(t, filepath.Join(p, "extra.txt"), "disk extra")

	unlock := lock(t, filepath.Join(p, "b.txt"))
	_, err := mergeIn(staged, p, "s", false)
	unlock()
	if err == nil {
		t.Fatal("mergeIn succeeded although b.txt could not be replaced")
	}
	for name, want := range map[string]string{"a.txt": "disk a", "b.txt": "disk b", "extra.txt": "disk extra"} {
		if got := read(t, filepath.Join(p, name)); got != want {
			t.Errorf("%s = %q after a failed restore, want the original %q", name, got, want)
		}
	}
	if fileExists(filepath.Join(p, "c", "new.txt")) {
		t.Error("a failed restore left part of the snapshot in place")
	}
}
