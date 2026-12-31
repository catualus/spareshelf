package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/maintenance"
)

// These exercise remote deletion against real storage: that of whoever runs them,
// as their own settings have it. It has to be an SSH server whose key may only
// append, with a maintenance key in the settings, since the append-only forced
// command, the maintenance window and restic's refusal to forget without a policy
// are all properties of the far end, not of anything mockable here.
//
// They are skipped unless explicitly asked for, because one of them destroys
// data.

// Read-only. Resolves what deleting a source would destroy.
func TestPreviewRemoteDeleteResolvesRealSnapshots(t *testing.T) {
	id := os.Getenv("SPARESHELF_PREVIEW_SOURCE")
	if id == "" {
		t.Skip("set SPARESHELF_PREVIEW_SOURCE to a source ID")
	}
	a := &App{}
	p := a.PreviewRemoteDelete(context.Background(), "source", id, firstStorage(t, a, id))
	if p.Error != "" {
		t.Fatalf("preview failed: %s", p.Error)
	}
	t.Logf("%s in %q: %d snapshot(s), %d bytes, %s .. %s, lastCopy=%v, blocker=%q",
		p.Name, p.Repo, p.Count, p.Bytes, p.Oldest, p.Newest, p.LastCopy, p.Blocker)

	if p.Blocker != "" {
		return // nothing stored, which is a valid answer
	}
	if p.Count != len(p.SnapshotIDs) {
		t.Errorf("count %d but %d IDs — the confirmation would misstate what is destroyed",
			p.Count, len(p.SnapshotIDs))
	}
	for _, id := range p.SnapshotIDs {
		if len(id) < 8 {
			t.Errorf("snapshot ID %q is not a full ID; forget would be ambiguous", id)
		}
	}
}

// Destructive. Deletes every snapshot for one source from the storage box, and
// checks the repository is left append-only afterwards.
func TestDeleteRemoteEndToEnd(t *testing.T) {
	id := os.Getenv("SPARESHELF_DELETE_SOURCE")
	if id == "" {
		t.Skip("set SPARESHELF_DELETE_SOURCE to destroy that source's snapshots")
	}
	a := &App{}
	repoName := firstStorage(t, a, id)

	before := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
	if before.Error != "" {
		t.Fatalf("preview: %s", before.Error)
	}
	if before.Count == 0 {
		t.Fatalf("nothing stored for %q, so there is nothing to test", id)
	}
	t.Logf("deleting %d snapshot(s) of %q from %q", before.Count, before.Name, before.Repo)

	if msg := a.StartDeleteRemote("source", id, repoName, before.SnapshotIDs, before.ArchivedAs, before.LastCopy); msg != "" {
		t.Fatalf("StartDeleteRemote: %s", msg)
	}

	deadline := time.Now().Add(10 * time.Minute)
	for {
		st := a.Job()
		if !st.Running {
			if st.Failed {
				t.Fatalf("delete failed: %s", st.Message)
			}
			t.Logf("finished: %s", st.Message)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("delete did not finish within 10 minutes")
		}
		time.Sleep(2 * time.Second)
	}

	after := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
	if after.Count != 0 {
		t.Errorf("%d snapshot(s) survived the delete", after.Count)
	}
}

// Self-contained: creates its own source, backs it up, deletes it from the box
// and checks nothing of it survives. Nothing pre-existing is touched, so this
// is the version that is safe to run.
func TestDeleteRemoteRoundTripOnAThrowawaySource(t *testing.T) {
	if os.Getenv("SPARESHELF_LIVE_DELETE") == "" {
		t.Skip("set SPARESHELF_LIVE_DELETE=1 to run against your own storage")
	}
	a := &App{}

	dir := t.TempDir()
	for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f),
			[]byte("delete drill "+f+" "+time.Now().Format(time.RFC3339Nano)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := "delete-drill-" + time.Now().Format("150405")

	if msg := a.AddFolder(dir, FolderChoices{Name: name, Category: "projects", Schedule: "manual", Priority: "normal"}); msg != "" {
		t.Fatalf("AddFolder: %s", msg)
	}
	id := configIDFor(t, a, name)
	t.Cleanup(func() { _ = a.RemoveSource(id) })
	awaitJob(t, a, 10*time.Minute) // the add starts the first backup

	repoName := firstStorage(t, a, id)
	before := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
	if before.Error != "" {
		t.Fatalf("preview: %s", before.Error)
	}
	if before.Count == 0 {
		t.Fatal("the backup stored nothing, so there is nothing to delete")
	}
	t.Logf("stored %d snapshot(s), %d bytes as %q", before.Count, before.Bytes, before.Name)

	if msg := a.StartDeleteRemote("source", id, repoName, before.SnapshotIDs, before.ArchivedAs, before.LastCopy); msg != "" {
		t.Fatalf("StartDeleteRemote: %s", msg)
	}
	awaitJob(t, a, 20*time.Minute)

	after := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
	if after.Count != 0 {
		t.Errorf("%d snapshot(s) survived the delete", after.Count)
	}
	// The whole point of the window: it has to be shut again afterwards.
	assertAppendOnly(t, a, before.Repo)
}

// firstStorage is the storage that a folder goes to, or the first of them.
func firstStorage(t *testing.T, a *App, id string) string {
	t.Helper()
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	src, ok := cfg.Source(id)
	if !ok {
		t.Fatalf("no source %q", id)
	}
	return src.Repo
}

func configIDFor(t *testing.T, a *App, name string) string {
	t.Helper()
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Sources {
		if s.Name == name {
			return s.ID
		}
	}
	t.Fatalf("no source named %q was created", name)
	return ""
}

func awaitJob(t *testing.T, a *App, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		st := a.Job()
		// busy rather than Running: between two queued jobs Running is
		// briefly false, and returning there would report the wrong result.
		if !runner.busy() {
			if st.Failed {
				t.Fatalf("job failed: %s", st.Message)
			}
			if st.Message != "" {
				t.Logf("job: %s", st.Message)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish within %s (phase: %s)", limit, st.Phase)
		}
		time.Sleep(2 * time.Second)
	}
}

// assertAppendOnly asks the far end, rather than trusting that Close returned
// nil. A window left open is the one failure nothing else here would notice.
func assertAppendOnly(t *testing.T, a *App, repoName string) {
	t.Helper()
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		t.Fatalf("no repository %q", repoName)
	}
	w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	open, err := w.IsOpen(ctx)
	if err != nil {
		t.Fatalf("could not check the maintenance window: %v", err)
	}
	if open {
		t.Errorf("the repository was left WRITABLE after the delete")
	}
}
