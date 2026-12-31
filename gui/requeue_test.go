package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/secrets"
)

// A backup that waited in the queue runs on the configuration as it is when
// it starts, not as it was when it was queued: a folder swapped meanwhile is
// the one backed up, and a source paused meanwhile is not backed up at all —
// without that being recorded as a failure. Throwaway profile and a local
// repository.
func TestAQueuedBackupReadsTheConfigurationWhenItStarts(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		p, err := exec.LookPath("restic")
		if err != nil {
			t.Skip("restic not installed")
		}
		bin = p
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}

	dirs := map[string]string{}
	for _, name := range []string{"old", "new"} {
		dir := filepath.Join(home, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		dirs[name] = dir
	}
	cfg := config.Default(bin)
	cfg.Sources = []config.Source{{ID: "docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Paths: []string{dirs["old"]}, Repo: "personal", Enabled: true}}
	cfg.Repos = []config.Repo{{Name: "personal", URL: filepath.Join(home, "repo"), Backend: "local", Secret: "test-repo"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil || !strings.HasPrefix(store.Dir, home) {
		t.Fatalf("the password store is not the throwaway one: %v %v", store, err)
	}
	if err := store.Set("test-repo", "test"); err != nil {
		t.Fatal(err)
	}
	repo, err := openRepo(cfg, "personal")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	j := newRunner(t)
	a := &App{}
	// hold puts a job in front that everything else must wait for, as a
	// check would, and returns what lets it finish.
	hold := func() chan struct{} {
		release := make(chan struct{})
		if msg := j.enqueue("check", "personal", "personal", func(ctx context.Context) {
			<-release
			j.finish(ctx, false, "")
		}); msg != "" {
			t.Fatal(msg)
		}
		return release
	}
	edit := func(fn func(*config.Source)) {
		if err := a.updateCfg(func(c *config.Config) error {
			fn(&c.Sources[0])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	release := hold()
	if msg := a.StartBackup("docs"); msg != "" {
		t.Fatal(msg)
	}
	edit(func(s *config.Source) { s.Paths = []string{dirs["new"]} })
	close(release)
	idle(t, j)
	if s := j.snapshot(); s.Failed {
		t.Fatalf("the backup failed: %s", s.Message)
	}
	snaps, err := repo.Snapshots(context.Background())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("%d snapshot(s), %v; want 1", len(snaps), err)
	}
	if got := snaps[0].Paths; len(got) != 1 || !strings.EqualFold(got[0], dirs["new"]) {
		t.Errorf("backed up %q; want the folder the source names now, %s", got, dirs["new"])
	}

	release = hold()
	if msg := a.StartBackup("docs"); msg != "" {
		t.Fatal(msg)
	}
	edit(func(s *config.Source) { s.Enabled = false })
	close(release)
	idle(t, j)
	s := j.snapshot()
	if s.Failed || !strings.Contains(s.Message, "paused") {
		t.Errorf("a source paused while it waited: failed %v, %q", s.Failed, s.Message)
	}
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := logf.Recent(0)
	if err != nil || len(runs) != 1 {
		t.Errorf("%d run(s) recorded, %v; want only the one that ran", len(runs), err)
	}
	if snaps, _ := repo.Snapshots(context.Background()); len(snaps) != 1 {
		t.Errorf("%d snapshot(s) after the paused source's turn; want still 1", len(snaps))
	}
}

// idle waits for the queue to empty, for as long as restic might take.
func idle(t *testing.T, j *jobs) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for j.busy() {
		if time.Now().After(deadline) {
			t.Fatalf("still busy: %+v", j.snapshot())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
