package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/secrets"
)

// aPC is one for a test alone, with a letter in its folder Docs, which goes to storages by
// these names. save writes down what the test changes in the settings.
func aPC(t *testing.T, storages ...string) (cfg *config.Config, docs string, save func()) {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "Local"))
	docs = filepath.Join(home, "Docs")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "letter.txt"), []byte("Dear Ann"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg = config.Default("")
	cfg.ResticBinary, cfg.PC, cfg.Repos = bin, "desk", nil
	for _, name := range storages {
		cfg.Repos = append(cfg.Repos, config.Repo{Name: name, URL: filepath.Join(home, name), Backend: "local", Secret: "repo-" + name})
	}
	cfg.Sources = []config.Source{{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: cfg.Categories[0].ID,
		Paths: []string{docs}, Repo: storages[0], Also: storages[1:], Enabled: true}}
	save = func() {
		t.Helper()
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	save()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.Repos {
		if err := store.Set(r.Secret, "test"); err != nil {
			t.Fatal(err)
		}
		in, err := openRepo(cfg, r.Name, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Init(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, docs, save
}

// A folder that goes to two storages is backed up into each of them, and the history has
// both. What keeps it out of one does not keep it out of the other, and is told with the
// name of the one that it is about.
func TestAFolderIsBackedUpIntoEachOfItsStorages(t *testing.T) {
	cfg, _, save := aPC(t, "Here", "USB")
	both := slices.Clone(cfg.Repos)

	// went is what a backup says, and what it left behind: how many there are in each, and
	// what the history has of this one, the newest last.
	told := 0
	went := func(ctx context.Context) (said string, in map[string]int, runs []string) {
		t.Helper()
		if _, err := hear(t, func() error { return run(ctx, "backup", "src-docs") }); err != nil {
			said = err.Error()
		}
		in = map[string]int{}
		for _, r := range both {
			from, err := openRepo(&config.Config{ResticBinary: cfg.ResticBinary, Repos: both}, r.Name, 1)
			if err != nil {
				t.Fatal(err)
			}
			snaps, err := from.Snapshots(t.Context(), "source=src-docs")
			if err != nil {
				t.Fatal(err)
			}
			in[r.Name] = len(snaps)
		}
		log, err := history.Default()
		if err != nil {
			t.Fatal(err)
		}
		all, err := log.Recent(0)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all[:len(all)-told] {
			runs = append(runs, fmt.Sprintf("%s %s", r.Repo, r.Outcome))
		}
		slices.Reverse(runs)
		told = len(all)
		return said, in, runs
	}

	said, in, runs := went(t.Context())
	if said != "" || in["Here"] != 1 || in["USB"] != 1 || !slices.Equal(runs, []string{"Here success", "USB success"}) {
		t.Errorf("into both: %q, %v, %q", said, in, runs)
	}

	cfg.Repos[0].Secret = "repo-never-given"
	save()
	said, in, runs = went(t.Context())
	if !strings.HasPrefix(said, "Here: ") || strings.Contains(said, "USB") || in["Here"] != 1 || in["USB"] != 2 ||
		!slices.Contains(runs, "USB success") || slices.Contains(runs, "Here success") {
		t.Errorf("without the password of the first: %q, %v, %q", said, in, runs)
	}

	// Ctrl-C is for all of it, and is no failure.
	cfg.Repos[0].Secret = "repo-Here"
	save()
	ctx, stop := context.WithCancel(t.Context())
	stop()
	said, in, runs = went(ctx)
	if said == "" || in["Here"] != 1 || in["USB"] != 2 || !slices.Equal(runs, []string{"Here cancelled"}) {
		t.Errorf("stopped: %q, %v, %q", said, in, runs)
	}
	if last := recorded(t, history.ActionBackup); last.ErrorMessage != "cancelled" {
		t.Errorf("stopped, the history has %q", last.ErrorMessage)
	}
}

// recorded is the newest run of that kind in the history, or one with nothing in it.
func recorded(t *testing.T, kind history.Action) history.Run {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	all, err := log.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.Action == kind {
			return r
		}
	}
	return history.Run{}
}

// A folder of two places, one of which is a drive that is not plugged in. The other is stored,
// and what is not is named: on the screen, in the history, which the app goes by, and by what
// the program ends with. It said "1 item(s) reported errors" and ended as if all were well.
func TestABackupSaysWhatItLacks(t *testing.T) {
	cfg, docs, save := aPC(t, "Here", "USB")
	away := filepath.Join(filepath.Dir(docs), "Unplugged", "Photos")
	cfg.Sources[0].Paths = append(cfg.Sources[0].Paths, away)
	save()
	_, err := hear(t, func() error { return run(t.Context(), "backup", "src-docs") })
	want := away + " was not found, so it is NOT in this backup"
	if err == nil || exitCode(err) != 3 || strings.Count(err.Error(), want) != 2 {
		t.Errorf("it ends with %d: %v; want 3, and %q for each storage", exitCode(err), err, want)
	}
	last := recorded(t, history.ActionBackup)
	if last.Outcome != history.OutcomePartial || last.ErrorCount != 1 || !slices.Equal(last.Missing, []string{away}) ||
		!strings.HasPrefix(last.ErrorMessage, want) || last.SnapshotID == "" {
		t.Errorf("the history has %+v", last)
	}

	// Something else that is wrong counts for more.
	cfg.Repos[1].Secret = "repo-never-given"
	save()
	if _, err := hear(t, func() error { return run(t.Context(), "backup", "src-docs") }); err == nil || exitCode(err) != 1 {
		t.Errorf("without the password of the second it ends with %d: %v", exitCode(err), err)
	}

	// Nothing of it there is no backup at all.
	cfg.Repos[1].Secret, cfg.Sources[0].Paths = "repo-USB", []string{away}
	save()
	if _, err := hear(t, func() error { return run(t.Context(), "backup", "src-docs") }); err == nil || exitCode(err) != 1 {
		t.Errorf("with nothing of it there it ends with %d: %v", exitCode(err), err)
	}
	if last := recorded(t, history.ActionBackup); last.Outcome != history.OutcomeFailed {
		t.Errorf("with nothing of it there the history has %+v", last)
	}
}

// What there is to back up is told where somebody asks for something else, and a folder that is
// archived is not there to be backed up.
func TestWhatCanBeBackedUp(t *testing.T) {
	cfg, _, save := aPC(t, "Here")
	cfg.Sources = append(cfg.Sources, config.Source{ID: "src-game", Name: "Old game", Kind: config.KindFolder,
		Category: cfg.Categories[0].ID, Paths: []string{`C:\Old game`}, Repo: "Here", Enabled: true, Archived: true})
	save()
	for id, want := range map[string][]string{
		"docs":     {`no source "docs"`, "\n  src-docs  ", " Docs", "\n  src-game  ", " Old game"},
		"src-game": {"Old game is archived", "Bring it back in Spareshelf's window first"},
	} {
		_, err := hear(t, func() error { return run(t.Context(), "backup", id) })
		if err == nil {
			t.Errorf("%s is backed up", id)
			continue
		}
		says(t, err.Error(), want...)
	}
	if last := recorded(t, history.ActionBackup); last.SourceID != "" {
		t.Errorf("the history has %+v", last)
	}
}
