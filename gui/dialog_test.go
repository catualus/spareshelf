package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Closing a folder picker is an answer. It was shown as a failure, in red, by
// every button that opens one.
func TestAClosedPickerIsNoError(t *testing.T) {
	if path, err := chosen("", errors.New("cancelled by user")); path != "" || err != nil {
		t.Errorf("closed: %q, %v; want nothing chosen, and no error", path, err)
	}
	denied := errors.New("access is denied")
	if _, err := chosen("", denied); err != denied {
		t.Errorf("a picker that did not open: %v, want its error", err)
	}
	if path, err := chosen(`D:\Photos`, nil); path != `D:\Photos` || err != nil {
		t.Errorf("chosen: %q, %v", path, err)
	}
}

// The error is told by its words, so an update of Wails that puts it another
// way has to be noticed here rather than by whoever presses Cancel.
func TestWailsStillSaysCancelledByUser(t *testing.T) {
	if src := wailsSource(t, "internal/go-common-file-dialog/cfd/errors.go"); !strings.Contains(src, `errors.New("cancelled by user")`) {
		t.Errorf("Wails has other words for a closed picker now; chosen in main.go looks for the old ones:\n%s", src)
	}
}

// ownEnv is the environment from before the tests got a profile of their own.
var ownEnv = os.Environ()

// wailsSource is a file of the Wails that Spareshelf is built with. Go keeps that in the profile
// of whoever runs the tests, unless it was told another place.
func wailsSource(t *testing.T, file string) string {
	t.Helper()
	list := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/wailsapp/wails/v3")
	list.Env = ownEnv
	out, err := list.Output()
	if err != nil {
		t.Skipf("the source of Wails is not at hand: %v", err)
	}
	src, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), filepath.FromSlash(file)))
	if err != nil {
		t.Fatalf("what Spareshelf goes by in Wails has moved: %v", err)
	}
	return string(src)
}
