package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// A policy key that got its password is still readable without one in every
// source backup of its folder made before then. Those are reported; backups
// made since hold it with the password and are not.
func TestBackupsFromBeforeAKeyHadItsPasswordAreReported(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "SigningKeys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	ops := filepath.Join(keys, "ops.key")
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if err := os.WriteFile(ops, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	item := config.KeyItem{ID: "key-ops", Name: "ops key", Path: ops, Policy: true}
	cfg := &config.Config{
		Sources: []config.Source{{ID: "src-keys", Name: "SigningKeys", Kind: config.KindFolder,
			Paths: []string{keys}, Repo: "personal", Enabled: true}},
		Keys: &config.KeyVault{Items: []config.KeyItem{item}},
	}
	protected := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	backup := func(at time.Time, snap string) history.Run {
		return history.Run{Started: at, Action: history.ActionBackup, SourceID: "src-keys",
			Outcome: history.OutcomeSuccess, SnapshotID: snap}
	}
	runs := []history.Run{ // newest first
		backup(protected.Add(time.Hour), "after"),
		backup(protected.Add(-time.Hour), "before"),
		backup(protected.Add(-48*time.Hour), "older"),
	}

	// Without a password, nothing is held in a worse form than on the PC.
	if leaks := leaksIn(cfg, runs, nil); len(leaks) != 0 {
		t.Fatalf("a key with no password yet was reported: %+v", leaks)
	}

	if err := vault.ProtectFile(ops, "dummy key password, long enough"); err != nil {
		t.Fatal(err)
	}
	cfg.Keys.Items[0].ProtectedAt = protected
	leaks := leaksIn(cfg, runs, nil)
	if len(leaks) != 1 || !leaks[0].Plain || leaks[0].Backups != 2 {
		t.Fatalf("leaks = %+v, want the two backups from before the password", leaks)
	}
	st := vault.Check(cfg.Keys, leaks)
	if st.State == vault.StateBad {
		t.Errorf("older copies without a password made the vault bad rather than a warning: %v", st.Summary)
	}

	// Given its password before the time was recorded, the file's own time
	// stands in for it.
	cfg.Keys.Items[0].ProtectedAt = time.Time{}
	if err := os.Chtimes(ops, protected, protected); err != nil {
		t.Fatal(err)
	}
	if leaks := leaksIn(cfg, runs, nil); len(leaks) != 1 || leaks[0].Backups != 2 {
		t.Errorf("dated by the file: %+v, want the same two backups", leaks)
	}
}

// A repository the passwords file describes and the settings lack is added,
// so its restored password has something to open; one already there is left.
// Each password is stored where the repository it opens looks for it here, and
// never where another one does.
func TestRestoredPasswordsAddTheirMissingRepositories(t *testing.T) {
	home := newProfile(t)
	// What reaches a storage names the key of the user it was copied from.
	with := func(home string) []string {
		return []string{"rclone.program=ssh -i " + filepath.ToSlash(home) + "/.ssh/id_dummy storagebox"}
	}
	mine := []string{"rclone.program=ssh -p23 me@box"}
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "personal", URL: "sftp:storagebox:docs-archive", Backend: "sftp", Secret: "docs-archive"},
		{Name: "nas", URL: `\\nas\backups`, Backend: "local", Secret: "repo-nas"},
		{Name: "mine", URL: "rclone:", Backend: "rclone", Options: mine, Secret: "repo-mine"},
	}}
	// The settings copied beside the passwords know the server's repository for
	// one that is only looked after here. What they have under a name of the
	// other's is some other repository.
	server := config.Repo{Name: "server", URL: "sftp:storagebox:server", Backend: "sftp", Secret: "server",
		External: true, KeepWithin: "14d", SnapshotHost: "server"}
	known := []config.Repo{server, {Name: "local", URL: `E:\another`, External: true}}
	ps := withTheirRepos([]vault.RepoPassword{
		{Repo: "personal", URL: "sftp:elsewhere:x", Secret: "docs-archive", Password: "older"},
		{Repo: "photos", URL: "rclone:storagebox:photos", Options: with(filepath.Join(filepath.Dir(home), "someone")), Secret: "photos", Password: "p"},
		{Repo: "local", URL: `D:\restic\local`, Secret: "local", Password: "l"},
		{Repo: "half", Secret: "half", Password: "h"},
		{Repo: "server", URL: server.URL, Secret: "server", Password: "s"},
		// Another PC's names for this one's storage, and this one's for another's.
		{Repo: "home", URL: "rclone:", Options: mine, Secret: "personal-2", Password: "m"},
		{Repo: "NAS", URL: `\\elsewhere\backups`, Secret: "repo-nas", Password: "theirs"},
		{Repo: "shared", URL: "rclone:", Options: []string{"rclone.program=ssh -p23 them@box"}, Secret: "shared", Password: "t"},
		// What signs in to the storage comes with what opens the backups.
		{Repo: "bucket", URL: "s3:https://s3.example/mine/spareshelf", Secret: "repo-bucket", Password: "b",
			Account: "KEYID", AccountSecret: "of the key"},
		// Storage that this PC had once. Its password is still in the store, and may
		// be nowhere else.
		{Repo: "attic", URL: `E:\attic`, Secret: "repo-attic", Password: "a"},
	}, known, cfg.Here)
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	for name, pw := range map[string]string{"docs-archive": "current", "repo-nas": "ours", "repo-attic": "of the one before"} {
		if err := store.Set(name, pw); err != nil {
			t.Fatal(err)
		}
	}
	added, err := placePasswords(cfg, ps, nil)
	if want := []string{"“personal-2” (“personal” there)", "“photos”", "“local”", "“server”", "“NAS-2” (“NAS” there)", "“shared”",
		"“bucket”", "“attic”"}; err != nil || !slices.Equal(added, want) {
		t.Fatalf("added %v, want %v: %v", added, want, err)
	}
	if first := cfg.FirstBackupRepo(); first != "personal" {
		t.Errorf("backups would go to %q", first)
	}

	got, err := storePasswords(ps)
	filled := got.filled
	if err != nil || len(filled) != 9 || len(got.differ)+len(got.same) != 0 {
		t.Errorf("stored %+v: %v", got, err)
	}
	bucket, _ := cfg.Repo("bucket")
	if key, err := store.Get(bucket.AccountSecret()); err != nil || key != "of the key" || bucket.Account != "KEYID" || missingSecret(bucket) != "" {
		t.Errorf("signs in to the bucket as %q with %q, and lacks %q: %v", bucket.Account, key, missingSecret(bucket), err)
	}
	// Nothing on this PC is older than the copy that was put back, which would
	// have Keys call the stick out of date.
	if at, err := passwordSet(store, bucket); err != nil || !at.Equal(filled["bucket"]) {
		t.Errorf("the bucket's were set at %v, and noted as set at %v: %v", at, filled["bucket"], err)
	}
	// One of the two changed here since: neither is replaced.
	if err := store.Set(bucket.AccountSecret(), "a newer one"); err != nil {
		t.Fatal(err)
	}
	if again, err := storePasswords(ps); err != nil || len(again.filled) != 0 || len(again.same) != 8 || !slices.Equal(again.differ, []string{"bucket"}) {
		t.Errorf("once more: %+v: %v", again, err)
	}
	if key, _ := store.Get(bucket.AccountSecret()); key != "a newer one" {
		t.Errorf("the newer key was replaced with %q", key)
	}
	if pw, _ := store.Get("repo-attic"); pw != "of the one before" {
		t.Errorf("the password of storage that was here before is %q now", pw)
	}
	for name, want := range map[string]string{"personal": "current", "personal-2": "older", "nas": "ours", "NAS-2": "theirs",
		"mine": "m", "shared": "t", "photos": "p", "attic": "a"} {
		r, _ := cfg.Repo(name)
		if pw, err := store.Get(r.Secret); err != nil || pw != want {
			t.Errorf("%s, under %s, has the password %q, want %q: %v", name, r.Secret, pw, want, err)
		}
	}
	if store.Has("half") {
		t.Error("a password that opens nothing here was stored")
	}
	if r, _ := cfg.Repo("server"); !reflect.DeepEqual(r, server) {
		t.Errorf("another machine's repository came back as %+v", r)
	}
	if r, _ := cfg.Repo("personal"); r.URL != "sftp:storagebox:docs-archive" {
		t.Errorf("an existing repository was changed: %+v", r)
	}
	if r, _ := cfg.Repo("photos"); r.Backend != "rclone" || !slices.Equal(r.Options, with(home)) || r.Secret != "photos" {
		t.Errorf("photos = %+v", r)
	}
	if r, _ := cfg.Repo("local"); r.Backend != "local" || r.External {
		t.Errorf("a repository on a drive came back as %+v", r)
	}
}
