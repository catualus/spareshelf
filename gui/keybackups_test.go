package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// A key was in a folder for a while. The backups from then are deleted, and those from before
// and after stay. The warning only knows when they were made, until the storage has been asked.
func TestOnlyTheBackupsWithAKeyAreDeleted(t *testing.T) {
	a, home := freshPC(t, "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	work, key := filepath.Join(home, "Work"), filepath.Join(home, "Work", "Release [1]", "signing.key")
	var made []string
	round := func(change func() error) {
		t.Helper()
		if err := change(); err != nil {
			t.Fatal(err)
		}
		id := backUp(t, a, "Work")
		files.relist()
		g := files.group(sourceKey("Here", id))
		if g == nil || len(g.Snaps) != len(made)+1 {
			t.Fatalf("after %d backups the list has %+v", len(made)+1, g)
		}
		made = append(made, g.Snaps[0].ID)
	}
	write := func(p, what string) error { return os.WriteFile(p, []byte(what), 0o600) }
	round(func() error { return write(filepath.Join(work, "a.txt"), "before") })
	round(func() error {
		if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
			return err
		}
		return write(key, "secret")
	})
	round(func() error { return write(filepath.Join(work, "a.txt"), "with it") })
	round(func() error { return os.Rename(key, filepath.Join(home, "signing.key")) }) // it was moved away for a while
	if err := os.Rename(filepath.Join(home, "signing.key"), key); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "signing", Name: "signing key", Path: key, USBOnly: true, USBOnlySince: time.Now()}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // what comes now is after it was marked
	round(func() error { return write(filepath.Join(work, "a.txt"), "after") })

	id := configIDFor(t, a, "Work")
	if l := a.Keys().Leaks; len(l) != 1 || l[0].Backups != 4 || l[0].SourceID != id {
		t.Fatalf("before the storage is asked: %+v", l)
	}
	p := a.PreviewKeyDelete(t.Context(), "signing", id, "Here")
	if p.Error+p.Blocker != "" || p.Count != 2 || p.Stay != 3 || !slices.Equal(p.SnapshotIDs, made[1:3]) || p.LastCopy || p.Again != "" {
		t.Fatalf("the question is %+v, and the backups were %q", p, made)
	}
	if l := a.Keys().Leaks; len(l) != 1 || l[0].Backups != 2 {
		t.Errorf("once it has been asked: %+v", l)
	}
	if msg := a.StartDeleteRemote("source", id, "Here", p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || !strings.HasPrefix(s.Message, "2 backups of Work deleted from Here, 3 others are still there") {
		t.Errorf("it ends with %+v", s)
	}
	files.relist()
	files.reading.Wait() // the delete has had it read again as well
	var left []string
	for _, s := range files.group(sourceKey("Here", id)).Snaps {
		left = append(left, s.ID)
	}
	if want := []string{made[4], made[3], made[0]}; !slices.Equal(left, want) {
		t.Errorf("left are %q, want %q", left, want)
	}
	if l := a.Keys().Leaks; len(l) != 0 {
		t.Errorf("and there is still a warning: %+v", l)
	}
	if p := a.PreviewKeyDelete(t.Context(), "signing", id, "Here"); p.Error != "" || p.Count != 0 || !strings.Contains(p.Blocker, "No backup of it in “Here” has signing key in it") {
		t.Errorf("asked for once more: %+v", p)
	}
	if p := a.PreviewKeyDelete(t.Context(), "another", id, "Here"); p.Error == "" || p.Count != 0 {
		t.Errorf("of a key that nobody knows: %+v", p)
	}
}

// The archive of a folder is among the backups with the key, and so is what was archived after it.
// The older backup stays, and the folder comes back from that. Nothing of it is lost.
func TestAnArchiveIsDeletedForTheKeyInIt(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	work := filepath.Join(home, "Work")
	id := backUp(t, a, "Work")
	key := putFile(t, work, "signing.key", 50)
	moveAway(t, a, id)
	putFile(t, work, "signing.key", 60)
	putFile(t, work, "later.txt", 70)
	if s := putAway(t, a, id); s.Failed {
		t.Fatal(s.Message)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "signing", Name: "signing key", Path: key, USBOnly: true, USBOnlySince: time.Now().Add(time.Second)}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A repair was cut off, and what it had stored is in there still.
	repo := opened(t, a, "Here")
	if _, err := repo.Backup(t.Context(), []string{putFile(t, t.TempDir(), "signing.key", 50)},
		restic.BackupOptions{Tags: []string{restic.MendingTag}}, func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
	listNow(t)

	p := a.PreviewKeyDelete(t.Context(), "signing", id, "Here")
	if p.Error+p.Blocker != "" || p.Count != 1 || p.Stay != 1 || !p.NotHere || p.Older == "" || p.Later != 1 || p.LaterIn != "Work — archived later" {
		t.Fatalf("the question is %+v", p)
	}
	if msg := a.StartDeleteRemote("source", id, "Here", p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || !strings.HasPrefix(s.Message, "1 backup of Work deleted from Here, 1 other is still there") {
		t.Errorf("it ends with %+v", s)
	}
	if left, err := repo.Snapshots(t.Context(), restic.MendingTag); err != nil || len(left) > 0 {
		t.Errorf("of the repair there is %+v, %v", left, err)
	}
	listNow(t)
	cfg := settings(t, a)
	if lost, gone := lostArchives(cfg), vanishedFrom(cfg, "Here"); len(lost)+len(gone) > 0 {
		t.Errorf("it counts as lost: %+v, %q", lost, gone)
	}
	if c := a.ArchiveCopy(id); !c.Fallback || c.Gone || c.When != p.Older {
		t.Errorf("it comes back from %+v, want the one of %s", c, p.Older)
	}
	if !torn(cfg, cfg.Resolve(cfg.Sources[slices.IndexFunc(cfg.Sources, func(s config.Source) bool { return s.ID == id })]), "Here") {
		t.Error("the older backup counts as a whole copy")
	}
	p = a.PreviewKeyDelete(t.Context(), "signing", id, "Here")
	if p.Error != "" || p.Count != 0 || !strings.Contains(p.Blocker, "1 backup in “Here” has signing key in it") || !strings.Contains(p.Blocker, "“Work — archived later”") {
		t.Errorf("asked once more: %+v", p)
	}
	if l := a.Keys().Leaks; len(l) != 1 || l[0].Backups != 1 {
		t.Errorf("the warning is %+v", l)
	}
	if err := os.Remove(filepath.Join(work, "Work.txt")); err == nil {
		t.Error("the folder was not empty")
	}
	broughtBack(t, a, id, filepath.Join(work, "Work.txt"))
	if src, _ := settings(t, a).Source(id); src.Archived || len(src.ArchiveGone) > 0 {
		t.Errorf("it is back, as %+v", src)
	}

	// Only what was archived later is left, and the key is in that.
	listNow(t)
	deleted(t, a, id, "Here")
	listNow(t)
	if l := a.Keys().Leaks; len(l) != 1 || l[0].Backups != 1 {
		t.Errorf("with nothing else left, the warning is %+v", l)
	}
	p = a.PreviewKeyDelete(t.Context(), "signing", id, "Here")
	if p.Error != "" || p.Count != 0 || !strings.Contains(p.Blocker, "“Work — archived later”") || strings.Contains(p.Blocker, "stored nothing") {
		t.Errorf("with nothing else left: %+v", p)
	}
}

// The folder that a key would be in can't be read in any of the backups. Nobody is told then that
// they are without it.
func TestAKeyInWhatCanNotBeRead(t *testing.T) {
	a, work, id, snaps := withoutAList(t)
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "signing", Name: "signing key", Path: filepath.Join(work, "deep", "signing.key"),
			USBOnly: true, USBOnlySince: time.Now().Add(time.Second)}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	for range 2 {
		p := a.PreviewKeyDelete(t.Context(), "signing", id, "Here")
		if p.Error != "" || p.Count != 0 || !strings.Contains(p.Blocker, "is in 2 other backups could not be looked up") || strings.Contains(p.Blocker, "the warning goes") {
			t.Errorf("the question is %+v", p)
		}
		if l := a.Keys().Leaks; len(l) != 2 || l[0].Backups != len(snaps) || l[1].Backups != len(snaps) { // in either storage
			t.Errorf("the warning is %+v", l)
		}
	}
}

// A policy key belongs into backups once it has a password. So only those from before that count,
// whatever is in the ones that were made since.
func TestAKeyWithAPasswordStaysInItsBackups(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	key := filepath.Join(home, "Work", "ops.key")
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	id := backUp(t, a, "Work")
	if err := vault.ProtectFile(key, "dummy key password, long enough"); err != nil {
		t.Fatal(err)
	}
	item := config.KeyItem{ID: "ops", Name: "ops key", Path: key, Policy: true, ProtectedAt: time.Now()}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{item, {ID: "other", Name: "other key", Path: filepath.Join(home, "Work", "Work.txt")}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	backUp(t, a, "Work")

	p := a.PreviewKeyDelete(t.Context(), "ops", id, "Here")
	if p.Error+p.Blocker != "" || p.Count != 1 || p.Stay != 1 || p.LastCopy {
		t.Errorf("the question is %+v", p)
	}
	// One that may be online is in no backup by mistake.
	if p := a.PreviewKeyDelete(t.Context(), "other", id, "Here"); p.Error == "" || p.Count != 0 {
		t.Errorf("of a key that may be there: %+v", p)
	}
	// Once it is to be on USB only, both of them count. Archived, the folder is in the backups
	// alone, and the one that stays has all of it.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys.Items[0] = config.KeyItem{ID: "ops", Name: "ops key", Path: key, USBOnly: true, USBOnlySince: time.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	files.relist()
	files.reading.Wait()
	if p := a.PreviewKeyDelete(t.Context(), "ops", id, "Here"); p.Error+p.Blocker != "" || p.Count != 2 || p.Stay != 1 || p.LastCopy {
		t.Errorf("once it is archived: %+v", p)
	}
}

// Where a key is in a backup goes by what the folder was called when that was made.
func TestWhereAKeyIsInABackup(t *testing.T) {
	cfg := &config.Config{}
	for _, x := range []struct {
		root, key string
		want      []string
	}{
		{`C:\Work`, `C:\Work\keys\a.key`, []string{"/C/Work/keys/a.key"}},
		{`c:\work`, `C:\Work\keys\a.key`, []string{"/c/work/keys/a.key"}},
		{`C:\Work\keys`, `C:\Work`, []string{"/C/Work/keys"}}, // a folder of keys that has this in it
		{`C:\`, `C:\a.key`, []string{"/C/a.key"}},
		{`C:\Workshop`, `C:\Work\a.key`, nil},
	} {
		var got []string
		for _, p := range keyIn(cfg, x.root, x.key, x.key) {
			if !slices.Contains(got, p) {
				got = append(got, p)
			}
		}
		if !slices.Equal(got, x.want) {
			t.Errorf("%s in %s is at %q, want %q", x.key, x.root, got, x.want)
		}
	}
}
