package maintenance

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// serversOwn is storage that a server backs up to, and that is only looked after here.
func serversOwn() config.Repo {
	return config.Repo{Name: "server-db", URL: "sftp:box:server-db", Backend: "sftp", Secret: "server-db",
		External: true, KeepWithin: "14d", SnapshotHost: "server"}
}

// An external repository is pruned without a window, so ForRepo has nothing to
// build — and must say so rather than guess at a forced command to rewrite.
func TestExternalRepoHasNoWindow(t *testing.T) {
	w, err := ForRepo(serversOwn(), "key")
	if err != nil || !w.Direct || w.Host != "" {
		t.Errorf("for storage that is reached over plain SFTP: %+v, %v", w, err)
	}
}

// A policy with no host filter is refused before restic is started — the
// binary here does not exist, so reaching it would fail differently.
func TestPruneExternalRefusesAnIncompletePolicy(t *testing.T) {
	repo := &restic.Repo{Binary: filepath.Join(t.TempDir(), "no-restic.exe"),
		Password: restic.StaticPassword("x")}
	r := serversOwn()
	r.SnapshotHost = ""
	err := PruneExternal(context.Background(), repo, r, nil)
	if err == nil || !strings.Contains(err.Error(), "snapshotHost") {
		t.Errorf("got %v, want the missing host filter named", err)
	}
}
