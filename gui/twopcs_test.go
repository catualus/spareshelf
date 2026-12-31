package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Two accounts of one PC that shared a storage from before Spareshelf asked for a name of their own
// go by one there. Whoever deleted their Documents deleted the other's as well.
func TestTwoAccountsThatGoByOneName(t *testing.T) {
	a, home := freshPC(t, "Letters")
	users := filepath.Dir(home)
	at := func(user, name string) string { return filepath.Join(users, user, name) }
	for _, dir := range []string{at("ann", "Letters"), at("ann", "Photos")} {
		putFile(t, dir, "a.txt", 10)
	}
	given(t, a, "Box", filepath.Join(t.TempDir(), "box"))
	id := backUp(t, a, "Letters")
	cfg := settings(t, a)
	repo, err := openRepo(cfg, "Box")
	if err != nil {
		t.Fatal(err)
	}
	stores := func(dir, source string) {
		t.Helper()
		if _, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{Tags: []string{"source=" + source}}, func(restic.Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	stores(at("ann", "Letters"), id)
	stores(at("ann", "Photos"), "photos")

	of := func() (keys []string) {
		t.Helper()
		snaps, err := repo.Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groupSnapshots(settings(t, a), "Box", snaps) {
			keys = append(keys, strings.ReplaceAll(g.Key+" "+g.PC, cfg.PC, "PC"))
		}
		slices.Sort(keys)
		return keys
	}
	ours, anns := "Box/source:"+id+" ", "Box/source:"+id+"@PC (ann) PC (ann)"
	if got := of(); !slices.Equal(got, []string{"Box/source:photos@PC (ann) PC (ann)", ours, anns}) {
		t.Errorf("Files has %q", got)
	}
	if own, err := ownSnapshots(t.Context(), cfg, repo, "Box", id); err != nil || len(own) != 1 || own[0].Paths[0] != filepath.Join(home, "Letters") {
		t.Errorf("of this account's there are %+v, %v", own, err)
	}
	// A folder of another account that is backed up here on purpose is this one's.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources = append(c.Sources, config.Source{ID: "photos", Name: "Photos", Category: c.Categories[0].ID, Paths: []string{at("ann", "Photos")}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := of(); !slices.Equal(got, []string{"Box/source:photos ", ours, anns}) {
		t.Errorf("with one of Ann's folders on the list, Files has %q", got)
	}
}

// Two PCs back up their Documents into one repository. Every install starts
// with a source called "documents", so its ID alone says nothing about whose
// it is: deleting it on one PC used to delete the other's backups with it.
func TestTwoPCsInOneRepositoryKeepTheirBackupsApart(t *testing.T) {
	repoDir := t.TempDir()
	ctx := context.Background()

	// setUp is a PC with that name, backing up its own Documents.
	setUp := func(name string, sizes ...int) (*App, *config.Config, *restic.Repo) {
		t.Helper()
		a, _, home := newPC(t, repoDir)
		docs := filepath.Join(home, "Documents")
		if err := a.updateCfg(func(c *config.Config) error {
			c.PC = name
			c.Sources = []config.Source{{ID: "documents", Name: "Documents", Kind: config.KindFolder,
				Category: "documents", Enabled: true, Paths: []string{docs}}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		cfg, err := a.cfg()
		if err != nil {
			t.Fatal(err)
		}
		repo, err := openRepo(cfg, "personal")
		if err != nil {
			t.Fatal(err)
		}
		for i, size := range sizes {
			putFile(t, docs, filepath.Join(name, "file "+string(rune('a'+i))+".txt"), size)
			if _, err := repo.Backup(ctx, []string{docs}, restic.BackupOptions{Tags: []string{"source=documents"}},
				func(restic.Event) {}); err != nil {
				t.Fatal(err)
			}
		}
		return a, cfg, repo
	}

	setUp("LAPTOP", 1000, 2000)
	a, cfg, repo := setUp("DESK", 10, 20, 30)

	all, err := repo.Snapshots(ctx, "source=documents")
	if err != nil || len(all) != 5 {
		t.Fatalf("%d backups in the repository, want both PCs' five: %v", len(all), err)
	}
	whose := map[string]string{}
	for _, s := range all {
		whose[s.ID] = s.Hostname
	}
	made := map[string]int{}
	for _, pc := range whose {
		made[pc]++
	}
	if made["DESK"] != 3 || made["LAPTOP"] != 2 {
		t.Fatalf("backups are stored under %v, want 3 by DESK and 2 by LAPTOP", made)
	}
	// Nor is any tag as good as another. A folder can be given some of its own,
	// after Spareshelf's, and one of these reads like Documents'.
	letters := filepath.Join(t.TempDir(), "Letters")
	putFile(t, letters, "a.txt", 5000)
	sum, err := repo.Backup(ctx, []string{letters}, restic.BackupOptions{Tags: []string{"source=letters", "source=documents"}},
		func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	whose[sum.SnapshotID] = "DESK, of Letters"

	// Deleting this PC's Documents names its own backups and nobody else's.
	p := a.PreviewRemoteDelete(ctx, "source", "documents", "personal")
	if p.Error != "" || p.Count != 3 {
		t.Fatalf("deleting Documents would take %d backups, want this PC's 3: %+v", p.Count, p)
	}
	for _, id := range p.SnapshotIDs {
		if whose[id] != "DESK" {
			t.Errorf("deleting this PC's Documents would take %s, made by %s", short(id), whose[id])
		}
	}
	// And the ID of any other is refused if it is sent all the same.
	for id, pc := range whose {
		if pc == "DESK" {
			continue
		}
		if msg := a.StartDeleteRemote("source", "documents", "personal", []string{id}, "", true); !strings.Contains(msg, "not one of this folder's") {
			t.Errorf("deleting %s, made by %s, as this PC's Documents was let through: %q", short(id), pc, msg)
		}
	}

	// What a source stores is measured from its own newest backup, although
	// the laptop's is far larger.
	src, _ := cfg.Source("documents")
	if _, n, bytes, _, err := storedCounts(ctx, cfg, src); err != nil || n != 3 || bytes != 60 {
		t.Errorf("Documents is measured at %d files and %d bytes, want this PC's 3 and 60: %v", n, bytes, err)
	}

	// Files lists the two apart, and opens this PC's for this PC's source.
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ownFiles(t, a)
	files.groups = groupSnapshots(cfg, "personal", snaps)
	files.listedAt = all[0].Time
	if v := a.FilesStored("documents"); len(v.In) != 1 || v.In[0].Key != "personal/source:documents" {
		t.Errorf("this PC's Documents opens %+v in Files", v)
	}
	if d := a.PreviewDeleteStored(ctx, "personal/source:documents"); d.Error != "" || !slices.Equal(d.SnapshotIDs, p.SnapshotIDs) {
		t.Errorf("deleting this PC's Documents from Files takes %d backups, and from its row %d: %s", d.Count, p.Count, d.Error)
	}

	// The laptop's can be deleted from there, as what it is: another PC's.
	const theirs = "personal/source:documents@LAPTOP"
	d := a.PreviewDeleteStored(ctx, theirs)
	if d.Error != "" || d.Count != 2 || d.PC != "LAPTOP" || !d.LastCopy || !d.Unsure {
		t.Fatalf("deleting the laptop's Documents: %+v", d)
	}
	for _, id := range d.SnapshotIDs {
		if whose[id] != "LAPTOP" {
			t.Errorf("deleting the laptop's would take %s, made by %s", short(id), whose[id])
		}
	}
	if msg := a.StartDeleteStored(theirs, p.SnapshotIDs[:1], "", true); !strings.Contains(msg, "not one of this item's") {
		t.Errorf("deleting this PC's own backup as the laptop's was let through: %q", msg)
	}
}
