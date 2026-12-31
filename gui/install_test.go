package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The setup lets one choose the folder. A copy in another one was said not to be installed, and
// one in a folder whose name only begins like the usual one's passed for installed.
func TestWhichCopyIsInstalled(t *testing.T) {
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	chosen, build := filepath.Join(t.TempDir(), "My programs [x64]", "Spareshelf"), t.TempDir()
	for _, p := range []string{
		filepath.Join(chosen, "Spareshelf.exe"), filepath.Join(chosen, "unins000.exe"), filepath.Join(chosen, "unins000.dat"),
		filepath.Join(build, "Spareshelf.exe"), filepath.Join(build, "uninstall.txt"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for exe, want := range map[string]bool{
		filepath.Join(local, "Programs", "Spareshelf", "Spareshelf.exe"):     true,
		filepath.Join(local, "programs", "spareshelf", "spareshelf.exe"):     true,
		filepath.Join(local, "Programs", "Spareshelf-old", "Spareshelf.exe"): false,
		filepath.Join(chosen, "Spareshelf.exe"):                              true,
		filepath.Join(build, "Spareshelf.exe"):                               false,
		filepath.Join(build, "gone", "Spareshelf.exe"):                       false,
		"": false,
	} {
		if got := installedPath(exe); got != want {
			t.Errorf("%s: installed is %v", exe, got)
		}
	}
}
