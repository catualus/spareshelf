package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
)

// A delete takes the snapshot IDs the page sends back. They must be the
// target's own: an ID of another source's — a preview left over from another
// row — is refused before anything is queued. Throwaway profile and a local
// repository; nothing here touches the real configuration or the network.
func TestDeleteRefusesSnapshotsThatAreNotTheTargets(t *testing.T) {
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

	cfg := config.Default(bin)
	cfg.Sources = nil
	cfg.Repos = []config.Repo{{Name: "personal", URL: filepath.Join(home, "repo"), Backend: "local", Secret: "test-repo"}}
	for _, id := range []string{"a", "b"} {
		dir := filepath.Join(home, "src-"+id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(id), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Sources = append(cfg.Sources, config.Source{ID: id, Name: "Source " + id, Kind: config.KindFolder,
			Category: "documents", Paths: []string{dir}, Repo: "personal", Enabled: true})
	}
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
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, src := range cfg.Sources {
		sum, err := repo.Backup(ctx, src.Paths, restic.BackupOptions{Tags: []string{"source=" + src.ID}},
			func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		ids[src.ID] = sum.SnapshotID
	}

	a, j := &App{}, newRunner(t)
	ownFiles(t, a)
	left := func() []string {
		t.Helper()
		snaps, err := repo.Snapshots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var of []string
		for _, s := range snaps {
			of = append(of, restic.SourceOf(s.Tags))
		}
		slices.Sort(of)
		return of
	}
	msg := a.StartDeleteRemote("source", "a", "personal", []string{ids["a"], ids["b"]}, "", true)
	if !strings.Contains(msg, "not one of") {
		t.Errorf("deleting source a with source b's snapshot: %q; want a refusal", msg)
	}

	// Nor is anything deleted from where another machine keeps its backups.
	external := func(on bool) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].External = on; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	external(true)
	if msg := a.StartDeleteRemote("source", "a", "personal", []string{ids["a"]}, "", true); !strings.Contains(msg, "another machine") {
		t.Errorf("deleting from another machine's repository: %q; want a refusal", msg)
	}
	external(false)
	idle(t, j)
	if got := left(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("after two refusals the backups left are of %q", got)
	}

	// Its own goes, straight from the drive it is on.
	if msg := a.StartDeleteRemote("source", "a", "personal", []string{ids["a"]}, "", true); msg != "" {
		t.Fatal(msg)
	}
	idle(t, j)
	if s := j.snapshot(); s.Failed || strings.Contains(s.Message, "append-only") {
		t.Errorf("the delete said: failed %v, %q", s.Failed, s.Message)
	}
	if got := left(); !slices.Equal(got, []string{"b"}) {
		t.Errorf("the backups left are of %q, want only b's", got)
	}
}
