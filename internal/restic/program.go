package restic

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
)

// Program is the restic to run: the one the settings name, if it is there, and
// otherwise the one that comes with Spareshelf, the one WinGet installs, or
// whichever is on the PATH.
//
// Where restic was on the day Spareshelf first ran used to be written down and
// believed from then on. With restic installed some other way since, or
// Spareshelf moved to another folder, every backup failed for want of a program
// that was there all along.
func Program(named string) string {
	for _, p := range append([]string{named}, places()...) {
		if p == "" {
			continue
		}
		if found, err := exec.LookPath(p); err == nil {
			return found
		}
	}
	return cmp.Or(named, "restic")
}

func places() []string {
	var out []string
	if self, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(self), "restic.exe"))
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		out = append(out, filepath.Join(local, "Microsoft", "WinGet", "Links", "restic.exe"))
	}
	return append(out, "restic")
}
