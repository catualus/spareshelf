package restic

import (
	"os"
	"path/filepath"
	"testing"
)

// The restic in the settings is the one that runs while it is there. When it is
// not, the ones that are get their turn, the one beside Spareshelf first.
func TestProgramFindsTheResticThatIsThere(t *testing.T) {
	put := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("a program"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
		return path
	}
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	onPath := t.TempDir()
	t.Setenv("PATH", onPath)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	gone := filepath.Join(local, "gone", "restic.exe")
	if got := Program(gone); got != gone {
		t.Errorf("with none anywhere: %s, want the one in the settings, which is what to complain about", got)
	}
	if got := Program(""); got != "restic" {
		t.Errorf("with none anywhere, and none in the settings: %s", got)
	}
	// Each of these comes before the ones put there earlier.
	for _, at := range []string{
		filepath.Join(onPath, "restic.exe"),
		filepath.Join(local, "Microsoft", "WinGet", "Links", "restic.exe"),
		filepath.Join(filepath.Dir(self), "restic.exe"),
	} {
		put(at)
		for _, named := range []string{"", gone} {
			if got := Program(named); got != at {
				t.Errorf("with %q in the settings: %s, want %s", named, got, at)
			}
		}
	}
	mine := put(filepath.Join(local, "mine", "restic.exe"))
	if got := Program(mine); got != mine {
		t.Errorf("the one in the settings is there, and %s would run", got)
	}
}
