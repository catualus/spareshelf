package config

import (
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// With OneDrive's own backup switched on, Documents is in OneDrive's folder and
// the one a new install used to begin with is empty.
func TestTheFirstFoldersAreWhereWindowsHasThem(t *testing.T) {
	home := t.TempDir()
	moved := filepath.Join(home, "OneDrive", "Documents")
	asked := knownFolder
	t.Cleanup(func() { knownFolder = asked })
	knownFolder = func(id *windows.KNOWNFOLDERID) (string, error) {
		switch id {
		case windows.FOLDERID_Profile:
			return home, nil
		case windows.FOLDERID_Documents:
			return moved, nil
		}
		return "", errors.New("Windows has no such folder")
	}
	check := func(want map[string]string) {
		t.Helper()
		for _, s := range Default("").Sources {
			if s.Paths[0] != want[s.Name] {
				t.Errorf("%s is %s, want %s", s.Name, s.Paths[0], want[s.Name])
			}
		}
	}
	t.Setenv("USERPROFILE", home)
	check(map[string]string{"Documents": moved, "Desktop": filepath.Join(home, "Desktop"), "Pictures": filepath.Join(home, "Pictures")})

	// A home that is only this program's: the real folders are not in it.
	other := t.TempDir()
	t.Setenv("USERPROFILE", other)
	check(map[string]string{"Documents": filepath.Join(other, "Documents"), "Desktop": filepath.Join(other, "Desktop"),
		"Pictures": filepath.Join(other, "Pictures")})
}
