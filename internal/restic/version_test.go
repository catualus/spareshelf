package restic

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestVersionNote(t *testing.T) {
	for v, want := range map[string]string{
		"0.19.1":  "",
		"0.20.0":  "",
		"0.20.3":  "",
		"0.21.0":  "newer",
		"1.0.0":   "newer",
		"0.18.1":  "older",
		"0.9.6":   "older",
		"garbage": "could not read",
	} {
		got := VersionNote(v)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("VersionNote(%q) = %q, want one saying %q", v, got, want)
		}
	}
}

// The restic that build.ps1 puts in the installer, which is the one nearly
// everybody runs, is one Spareshelf was tested with.
func TestTheInstallersResticIsTested(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "build.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\$resticVersion = '([^']+)'`).FindSubmatch(script)
	if m == nil {
		t.Fatal("build.ps1 no longer says which restic the installer brings")
	}
	if note := VersionNote(string(m[1])); note != "" {
		t.Error(note)
	}
}

// The installed restic is one this build was tested with. When this fails
// after a restic update, run the real-restic tests in this package and
// internal/restore, then add the release to testedMinors.
func TestInstalledResticIsTested(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	v, err := BinaryVersion(ctx, bin)
	if err != nil {
		t.Fatal(err)
	}
	if note := VersionNote(v); note != "" {
		t.Fatal(note)
	}
}
