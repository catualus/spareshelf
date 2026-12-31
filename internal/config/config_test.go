package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// An archived source keeps its paths so a restore knows where to put things
// back, and is still enabled. Nothing in the scheduler looked at Archived, so
// it stayed due forever: every run failed with "all source directories/files do
// not exist", the failure scheduled a retry, and the retry failed identically.
func TestArchivedSourcesAreNotBackedUp(t *testing.T) {
	archived := Source{
		ID: "a", Name: "Archived thing", Enabled: true,
		Paths: []string{`C:\gone`}, Archived: true,
	}
	if archived.Backupable() {
		t.Error("an archived source was offered for backup")
	}
	if why := archived.BackupBlocker(); why == "" {
		t.Error("no reason was given for refusing it")
	} else if !strings.Contains(why, "archived") {
		t.Errorf("the reason should say it is archived, got %q", why)
	}

	live := Source{ID: "b", Enabled: true, Paths: []string{`C:\here`}}
	if !live.Backupable() {
		t.Errorf("an ordinary source was refused: %s", live.BackupBlocker())
	}
	paused := Source{ID: "c", Enabled: false, Paths: []string{`C:\here`}}
	if paused.Backupable() {
		t.Error("a paused source was offered for backup")
	}
	empty := Source{ID: "d", Enabled: true}
	if empty.Backupable() {
		t.Error("a source with no paths was offered for backup")
	}
}

// The run order is what the scheduler iterates, so the filter has to be there
// and not only on the individual check.
func TestRunOrderLeavesOutArchivedSources(t *testing.T) {
	c := &Config{
		Categories: []Category{{ID: "x", Repo: "r", Priority: PriorityNormal}},
		Sources: []Source{
			{ID: "live", Category: "x", Enabled: true, Paths: []string{`C:\a`}},
			{ID: "archived", Category: "x", Enabled: true, Paths: []string{`C:\b`}, Archived: true},
			{ID: "paused", Category: "x", Enabled: false, Paths: []string{`C:\c`}},
		},
	}
	got := c.SourcesInRunOrder()
	if len(got) != 1 || got[0].ID != "live" {
		var ids []string
		for _, s := range got {
			ids = append(ids, s.ID)
		}
		t.Errorf("run order = %v, want [live]", ids)
	}
}

// On the first start several look for the settings at once. One that found none wrote new ones
// over what another had saved by then.
func TestNewSettingsReplaceNoneThatWereSaved(t *testing.T) {
	for range 30 {
		t.Setenv("APPDATA", t.TempDir())
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if c, err := LoadOrNew(); err != nil || c == nil {
					t.Errorf("%v, %v", c, err)
				}
			})
		}
		wg.Go(func() {
			if _, err := LoadOrNew(); err != nil {
				t.Error(err)
			}
			if err := Update(func(c *Config) error { c.ResticBinary = "mine"; return nil }); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if c, err := Load(); err != nil || c.ResticBinary != "mine" {
			t.Fatalf("what was saved is gone: %v", err)
		}
	}
}

// Two changes made at once both land. Each is a load, an edit and a save of
// the whole file, and without one lock across all three a slow writer saved
// its older copy over a change made in the meantime — the archive job's
// Archived flag, or a key's USB-only flag.
func TestConcurrentUpdatesLoseNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	if p, err := Path(); err != nil || !strings.HasPrefix(p, dir) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	if err := Update(func(*Config) error { return nil }); err != ErrNoConfig {
		t.Fatalf("an update with no configuration: %v", err)
	}
	if err := Default("restic").Save(); err != nil {
		t.Fatal(err)
	}
	before, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	const n = 40
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- Update(func(c *Config) error {
				c.Upsert(Source{ID: fmt.Sprintf("src-%d", i), Name: "x", Kind: KindFolder,
					Paths: []string{`C:\x`}})
				return nil
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	after, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(after.Sources) - len(before.Sources); got != n {
		t.Errorf("%d of %d concurrent changes were kept", got, n)
	}

	// A refused change saves nothing.
	if err := Update(func(c *Config) error {
		c.Sources = nil
		return fmt.Errorf("no")
	}); err == nil {
		t.Fatal("the refusal was not returned")
	}
	if again, _ := Load(); len(again.Sources) != len(after.Sources) {
		t.Error("a refused change was saved")
	}
}

// A settings file that cannot be read falls back on the copy kept before its
// last write, keeps the unreadable one aside, and says so.
func TestAnUnreadableConfigFallsBackOnThePreviousOne(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	p, err := Path()
	if err != nil || !strings.HasPrefix(p, dir) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	c := Default("restic")
	c.Sources = append(c.Sources, Source{ID: "first", Name: "First", Enabled: true})
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c.Sources = append(c.Sources, Source{ID: "second", Name: "Second", Enabled: true})
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + PreviousSuffix); err != nil {
		t.Fatalf("no previous copy was kept: %v", err)
	}
	if err := os.WriteFile(p, []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load with a previous copy to fall back on: %v", err)
	}
	if _, ok := got.Source("first"); !ok {
		t.Error("the previous copy was not the one loaded")
	}
	if Recovered() == "" {
		t.Error("nothing says the settings were recovered")
	}
	aside, _ := filepath.Glob(p + ".unreadable-*")
	if len(aside) != 1 {
		t.Fatalf("the unreadable file was not kept aside: %v", aside)
	}
	if b, _ := os.ReadFile(aside[0]); string(b) != "{ not json" {
		t.Errorf("the file kept aside holds %q", b)
	}

	// A save after that must not make the unreadable file the previous copy.
	if err := got.Save(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p + PreviousSuffix); !strings.Contains(string(b), `"first"`) {
		t.Error("the previous copy is no longer a readable configuration")
	}

	// It is the older copy still, whichever change has been saved to it since.
	// Written again by hand it is not, and saying so any longer would be wrong.
	if _, err := Load(); err != nil || Recovered() == "" {
		t.Errorf("after a save: %v, and the note says %q", err, Recovered())
	}
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	mine := strings.Replace(string(good), `"First"`, `"Written by hand"`, 1)
	if err := os.WriteFile(p, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(); err != nil || Recovered() != "" {
		t.Errorf("after the file was corrected: %v, and the note says %q", err, Recovered())
	} else if s, _ := got.Source("first"); s.Name != "Written by hand" {
		t.Errorf("what was written by hand is not in use: %q", s.Name)
	}
}
