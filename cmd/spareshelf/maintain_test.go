package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// What only says what it would do does nothing.
func TestADryRunDeletesNothing(t *testing.T) {
	cfg, docs, _ := aPC(t, "Here")
	repo, err := openRepo(cfg, "Here", 1)
	if err != nil {
		t.Fatal(err)
	}
	there := func() int {
		t.Helper()
		snaps, err := repo.Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(snaps)
	}
	for _, text := range []string{"one", "two", "three", "four"} {
		if err := os.WriteFile(filepath.Join(docs, "letter.txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := hear(t, func() error { return run(t.Context(), "backup", "src-docs") }); err != nil {
			t.Fatal(err)
		}
	}
	said, err := hear(t, func() error { return run(t.Context(), "maintain", "Here", "--dry-run") })
	if err != nil {
		t.Fatal(err)
	}
	says(t, said, "Docs keeps ", "dry run — nothing was changed")
	if n := there(); n != 4 {
		t.Errorf("after a dry run there are %d of 4", n)
	}
	if last := recorded(t, history.ActionPrune); !last.Started.IsZero() {
		t.Errorf("a dry run is in the history as %+v", last)
	}
	if _, err := hear(t, func() error { return run(t.Context(), "maintain", "Here") }); err != nil {
		t.Fatal(err)
	}
	if n := there(); n >= 4 || n == 0 {
		t.Errorf("after one that is meant there are %d of 4", n)
	}
}

// The archive of a folder is gone, and nobody here has deleted it. The files in it go with the next
// cleanup, and until then the folder can be had back.
func TestNothingIsDeletedWhereAnArchiveHasVanished(t *testing.T) {
	cfg, docs, save := aPC(t, "Here")
	repo, err := openRepo(cfg, "Here", 1)
	if err != nil {
		t.Fatal(err)
	}
	store := func() string {
		t.Helper()
		sum, err := repo.Backup(t.Context(), []string{docs}, restic.BackupOptions{Force: true}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	archive := store()
	store()
	cfg.Sources[0].Archived, cfg.Sources[0].ArchivedAt, cfg.Sources[0].ArchiveSnapshot = true, time.Now(), archive
	save()
	maintain := func() error {
		t.Helper()
		_, err := hear(t, func() error { return run(t.Context(), "maintain", "Here") })
		return err
	}
	if err := maintain(); err != nil {
		t.Errorf("with the archive there: %v", err)
	}
	if err := repo.ForgetIDs(t.Context(), []string{archive}, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := maintain(); err == nil || !strings.Contains(err.Error(), "the only archive of Docs is gone from Here") {
		t.Errorf("with the archive gone: %v", err)
	}
}

// A lock that somebody holds who is at work stays, unless all are asked for.
func TestUnlockLeavesWhoeverIsAtWork(t *testing.T) {
	cfg, docs, _ := aPC(t, "Here")
	at := filepath.Join(filepath.Dir(docs), "Here")
	other := exec.Command(cfg.ResticBinary, "-r", at, "backup", "--stdin", "--stdin-filename", "x")
	other.Env = append(os.Environ(), "RESTIC_PASSWORD=test")
	in, err := other.StdinPipe() // it waits for more until that is closed
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = other.Wait() }()
	locks := func() int {
		t.Helper()
		all, err := os.ReadDir(filepath.Join(at, "locks"))
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	for end := time.Now().Add(30 * time.Second); locks() == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the other one took no lock")
		}
	}
	if _, err := hear(t, func() error { return run(t.Context(), "unlock", "Here") }); err != nil {
		t.Fatal(err)
	}
	if locks() != 1 {
		t.Error("the lock of a run that is at work was taken away")
	}
	if _, err := hear(t, func() error { return run(t.Context(), "unlock", "Here", "--all") }); err != nil {
		t.Fatal(err)
	}
	if locks() != 0 {
		t.Error("with --all it is still there")
	}
}

// Without its recovery sheet nobody could open what is in somebody else's storage. And what has no
// file in it is a copy of nothing.
func TestABackupThatWouldBeOfNoUse(t *testing.T) {
	cfg, docs, save := aPC(t, "Here")
	backup := func() error {
		t.Helper()
		_, err := hear(t, func() error { return run(t.Context(), "backup", "src-docs") })
		return err
	}
	cfg.Repos[0].LentBy, cfg.Repos[0].SheetDue = "Cat", true
	save()
	if err := backup(); err == nil || !strings.Contains(err.Error(), "the recovery sheet for “Here” has not been saved yet") {
		t.Errorf("without the sheet: %v", err)
	}
	if last := recorded(t, history.ActionBackup); last.Outcome == history.OutcomeSuccess {
		t.Errorf("without the sheet the history has %+v", last)
	}

	cfg.Repos[0].LentBy, cfg.Repos[0].SheetDue = "", false
	cfg.Sources[0].Excludes = []string{"*.txt"}
	save()
	if err := backup(); err == nil || !strings.Contains(err.Error(), "Nothing in Docs was stored") {
		t.Errorf("with everything in %s skipped: %v", docs, err)
	}
	if last := recorded(t, history.ActionBackup); last.Outcome != history.OutcomeFailed {
		t.Errorf("with everything skipped the history has %+v", last)
	}
}
