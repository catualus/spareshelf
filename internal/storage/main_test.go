package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	if restic.AnswerSSH() {
		return
	}
	storagetest.WindowsSSH()
	OwnDrive = func(string) bool { return false } // a folder here is somebody's NAS in most of these
	os.Exit(m.Run())
}

// resticHere is the restic on this PC, for a test that needs a real one.
func resticHere(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	return bin
}

// newProfile gives this program folders of its own for everything it keeps, and
// ssh a list of its own of the servers it knows. They are those of someone whose
// name has a space in it, and a letter that English has not: restic and ssh each
// take such a path apart in their own way.
func newProfile(t *testing.T) (home string) {
	t.Helper()
	home = filepath.Join(t.TempDir(), "Jürgen Müller")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	was := sshOptions
	// Of the options here this is the one that takes several files, with a space
	// between them, so it gets a path without any.
	sshOptions += " -o UserKnownHostsFile=" + restic.Quoted(filepath.Join(t.TempDir(), "known_hosts"))
	t.Cleanup(func() { sshOptions = was })
	return home
}

func put(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// field is which part of what someone typed an error is about.
func field(err error) string {
	if found := Problems(err); len(found) == 1 {
		return found[0].Field
	}
	return fmt.Sprintf("not one problem: %v", err)
}
