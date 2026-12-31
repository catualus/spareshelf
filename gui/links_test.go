package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/history"
)

// Documents with links to two folders on another drive, as programs leave them that move
// folders there. Both are backed up with it; while the drive is away, that is said and no
// archive is made; and once the folder is archived, nothing backs them up any more.
func TestWhatTheLinksInAFolderLeadTo(t *testing.T) {
	a, home := freshPC(t, "Documents")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	onAnotherDrive(t)
	docs, drive := filepath.Join(home, "Documents"), t.TempDir()
	for _, name := range []string{"Photos", "Recordings"} {
		putFile(t, drive, name+`\one.bin`, 20)
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(docs, name), filepath.Join(drive, name)).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v: %s", err, out)
		}
	}
	photos, recordings := filepath.Join(drive, "Photos"), filepath.Join(drive, "Recordings")

	id := backUp(t, a, "Documents")
	if run := lastRun(t); run.Outcome != history.OutcomeSuccess || run.Files != 3 {
		t.Fatalf("the first backup has %d files, not 3: %+v", run.Files, run)
	}
	files.relist()
	refreshCoverage(a, true)
	if got := a.Sources().Sources[0]; !slices.Equal(got.LeadsTo, []string{photos, recordings}) || got.Leads != 2 {
		t.Errorf("it says that %q is backed up as well, %d in all", got.LeadsTo, got.Leads)
	}
	if got := a.CoverageGaps(); len(got) != 0 {
		t.Errorf("it says that %+v is in no backup", got)
	}

	// Without the photos: every backup from now on says so, and not just the first, which is
	// the newest one after that.
	if err := os.Rename(photos, photos+" away"); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(docs, "Photos")
	for i := range 2 {
		files.relist()
		refreshCoverage(a, true)
		backUp(t, a, "Documents")
		run := lastRun(t)
		if run.Outcome != history.OutcomePartial || !slices.Equal(run.Missing, []string{photos}) || run.Files != 2 {
			t.Errorf("backup %d without them: %s, %d files, missing %q", i+1, run.Outcome, run.Files, run.Missing)
		}
		if !strings.Contains(run.ErrorMessage, link+" is a link to "+photos) {
			t.Errorf("backup %d does not say what led there: %q", i+1, run.ErrorMessage)
		}
	}
	files.relist()
	if p := a.PreviewArchive(id); !strings.Contains(p.Blocker, link+" is a link to "+photos) {
		t.Errorf("before an archive it says %+v", p)
	}
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, link+" is a link to "+photos) {
		t.Errorf("an archive without them ends with %q", s.Message)
	}
	if _, err := os.Stat(filepath.Join(docs, "Documents.txt")); err != nil {
		t.Errorf("and it deleted something: %v", err)
	}

	// With them again. What the links lead to is stored, and stays where it is.
	if err := os.Rename(photos+" away", photos); err != nil {
		t.Fatal(err)
	}
	if p := a.PreviewArchive(id); p.Blocker != "" || p.StoredFiles != 1 || p.LinkedFiles != 2 || !slices.Equal(p.LinkedAlone, []string{photos, recordings}) {
		t.Errorf("before an archive with them it says %+v", p)
	}
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	if _, err := os.Stat(filepath.Join(photos, "one.bin")); err != nil {
		t.Errorf("the archive deleted what a link leads to: %v", err)
	}
	refreshCoverage(a, true)
	var alone []string
	for _, g := range a.CoverageGaps() {
		alone = append(alone, g.Target)
	}
	if !slices.Equal(alone, []string{photos, recordings}) {
		t.Errorf("once it is archived, it says that %q is in no backup", alone)
	}
	if got := a.Sources().Sources[0]; len(got.LeadsTo) != 0 || got.Leads != 0 {
		t.Errorf("once it is archived, it says that %q is backed up with it, %d in all", got.LeadsTo, got.Leads)
	}
}

// A folder with a link for each of its files, as a mod manager makes them, is named once.
func TestManyLinksAreNamedTogether(t *testing.T) {
	link := func(i int) coverage.Link {
		return coverage.Link{SourceID: "game", SourceName: "Game", Path: fmt.Sprintf(`C:\Game\%d.pak`, i),
			Target: fmt.Sprintf(`E:\Mods\%d.pak`, i), Holds: true, Files: 1, Bytes: 10}
	}
	var links []coverage.Link
	for i := range 5000 {
		links = append(links, link(i))
	}
	want := []CoverageGap{{Source: "Game", Target: `E:\Mods\0.pak, E:\Mods\1.pak, E:\Mods\2.pak and 4997 more`, Links: 5000, Files: 5000, Bytes: 50_000}}
	if got := gapsOf(links); !slices.Equal(got, want) {
		t.Errorf("Home says %+v", got)
	}
	if got := gapsOf(links[:3]); len(got) != 3 || got[2].Path != links[2].Path || got[2].Links != 0 {
		t.Errorf("of three of them Home says %+v", got)
	}
}
