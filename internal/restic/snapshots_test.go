package restic

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// endsWellWith has this program stand in for a restic that lists nothing, says this beside it,
// and ends as if all had gone well.
const endsWellWith = "SPARESHELF_TEST_ENDS_WELL_WITH"

// Whoever goes by a list of the backups takes what is not on it for deleted. Up to 0.19, restic
// leaves those out that it cannot read.
func TestAListWithGapsIsNone(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for told, whole := range map[string]bool{
		`Ignoring "1f28661e07": LoadRaw(<snapshot/1f28661e07>): invalid data returned` + "\n": false,
		"could not load snapshots: List(snapshot) failed: Access is denied.\n":                false,
		"unable to open cache: Access is denied.\n":                                           true,
	} {
		t.Setenv(endsWellWith, told)
		repo := &Repo{Binary: self, URL: t.TempDir(), Backend: "local", Password: StaticPassword("test")}
		_, err := repo.Snapshots(t.Context())
		if whole && err != nil {
			t.Errorf("%q beside a whole list is an error: %v", told, err)
		}
		if !whole && (err == nil || !strings.Contains(err.Error(), strings.TrimSpace(told))) {
			t.Errorf("%q beside a list: %v, want that as an error", told, err)
		}
	}
}

// The same with the restic that is installed, which has other words for it.
func TestAnUnreadableBackupIsNoneTheLess(t *testing.T) {
	dir := t.TempDir()
	repo := localRepo(t, filepath.Join(dir, "repo"), "test")
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		at := filepath.Join(dir, name)
		if err := os.WriteFile(at, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Backup(t.Context(), []string{at}, BackupOptions{}, func(Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%d backups, %v", len(snaps), err)
	}
	record := filepath.Join(repo.URL, "snapshots", snaps[0].ID)
	if err := os.Chmod(record, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	repo.CacheDir = filepath.Join(dir, "another cache") // that one has a copy of it
	if snaps, err = repo.Snapshots(t.Context()); err == nil {
		t.Errorf("a list of %d backups where one of two cannot be read", len(snaps))
	}
}

// Something that is taken out of a backup leaves another in its place, which says which it was.
func TestABackupIsKnownAgainOnceSomethingIsTakenOut(t *testing.T) {
	dir := t.TempDir()
	repo, src := localRepo(t, filepath.Join(dir, "repo"), "test"), filepath.Join(dir, "src")
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kept.txt", "key.txt", "other.txt"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{Tags: []string{"source=docs"}}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	was := sum.SnapshotID
	for _, name := range []string{"key.txt", "other.txt"} {
		if err := repo.RewriteOutOf(t.Context(), []string{was}, []string{SnapshotPath(filepath.Join(src, name))}); err != nil {
			t.Fatal(err)
		}
		snaps, err := repo.Snapshots(t.Context())
		if err != nil || len(snaps) != 1 {
			t.Fatalf("%d backups, %v", len(snaps), err)
		}
		if s := snaps[0]; s.ID == was || s.Original != was {
			t.Errorf("without %s, backup %s says it was %q, want %s", name, s.ID, s.Original, was)
		}
		was = snaps[0].ID
	}
}
