package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// Giving both policy keys their passwords through the Keys screen's own calls,
// against a throwaway profile, two temporary folders standing in for two USB
// sticks, and a local folder for the storage box. Every key is a dummy.
func TestBothPolicyKeysGetTheirPasswordsEverywhere(t *testing.T) {
	bin := installedRestic(t)
	home := newProfile(t)

	put := func(p, body string) {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ops := filepath.Join(home, "SigningKeys", "ops.key")
	recovery := filepath.Join(home, "SigningKeys", "recovery.key")
	opsKey := newPolicyKey(t, ops)
	recKey := newPolicyKey(t, recovery)
	release := filepath.Join(home, "Documents", "tools", ".release_key.pem")
	put(release, "DUMMY RELEASE\n")
	put(filepath.Join(home, ".ssh", "id_dummy"), sshKey("DUMMY"))
	if err := withStorage(bin).Save(); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil || !strings.HasPrefix(store.Dir, home) {
		t.Fatalf("the password store is not the throwaway one: %v", err)
	}
	if err := store.Set("docs-archive", "dummy repository password"); err != nil {
		t.Fatal(err)
	}

	// Two sticks, each with a serial of its own; plugged says which are in.
	stick1, stick2 := t.TempDir(), t.TempDir()
	serials := map[string][2]string{stick1: {"STICK1", "1111-1111"}, stick2: {"STICK2", "2222-2222"}}
	plugged := map[string]bool{stick1: true, stick2: true}
	checkStick = func(string) error { return nil }
	volumeOf = func(path string) (string, string, error) {
		for root, s := range serials {
			if config.Covers(root, path) {
				return s[0], s[1], nil
			}
		}
		return vault.VolumeOf(path)
	}
	listDrives = func() []vault.Drive {
		var out []vault.Drive
		for root, s := range serials {
			if plugged[root] {
				out = append(out, vault.Drive{Root: root, Label: s[0], Serial: s[1], Removable: true,
					HasVault: vault.HasUSBVault(root)})
			}
		}
		return out
	}
	defer func() { checkStick, volumeOf, listDrives = vault.CheckStick, vault.VolumeOf, vault.Drives }()

	a := &App{}
	const vpw = "the vault password, not a key's"
	const opsPW = "the ops key password here"
	const recPW = "the recovery key password"
	lookAfter(t, a, config.KeyItem{ID: "key-ops", Name: "ops key", Path: ops, Policy: true},
		config.KeyItem{ID: "key-recovery", Name: "recovery key", Path: recovery, Policy: true, USBOnly: true},
		config.KeyItem{ID: "release", Name: "release key", Path: release})
	cfg, _ := config.Load()
	online := filepath.Join(home, "storage-box", "key-vault")
	cfg.Keys.URL = online
	cfg.Save()
	if r := a.BackUpKeys(vpw, vpw); r.Error != "" {
		t.Fatal(r.Error)
	}
	for _, s := range []string{stick1, stick2} {
		if r := a.CopyKeysToUSB(s, vpw, vpw); r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	if msg := a.RemoveKeyFromPC("key-recovery", stick1, vpw); msg != "" {
		t.Fatal(msg)
	}

	item := func(id string) vault.ItemStatus {
		for _, it := range a.Keys().Items {
			if it.ID == id {
				return it
			}
		}
		t.Fatalf("no item %s", id)
		return vault.ItemStatus{}
	}
	if is := item("key-ops"); is.Protect != "pc" || is.Password != "no" {
		t.Fatalf("ops before: %+v", is)
	}
	if is := item("key-recovery"); is.Protect != "usb" || is.Password != "no" {
		t.Fatalf("recovery before: %+v", is)
	}

	// --- ops.key, on this PC.
	plainOps, _ := os.ReadFile(ops)
	for _, bad := range []struct{ pw, confirm, vault, why string }{
		{opsPW, opsPW + "x", vpw, "different"},
		{vpw, vpw, vpw, "vault password"},
		{"short", "short", vpw, "at least"},
		{opsPW, opsPW, "not the vault password", "does not open"},
	} {
		r := a.ProtectKey("key-ops", bad.pw, bad.confirm, bad.vault)
		if !strings.Contains(r.Error, bad.why) {
			t.Errorf("refusal %q: %+v", bad.why, r)
		}
		if now, _ := os.ReadFile(ops); string(now) != string(plainOps) {
			t.Fatalf("a refused protection (%s) changed ops.key", bad.why)
		}
	}
	r := a.ProtectKey("key-ops", opsPW, opsPW, vpw)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log("ops: " + r.Message)
	data, _ := os.ReadFile(ops)
	if k, err := policykey.Open(data, opsPW); err != nil || !policykey.Same(k, opsKey) {
		t.Fatalf("ops.key after: %v", err)
	}
	if len(r.Stale) != 3 {
		t.Errorf("old copies offered for removal: %+v", r.Stale)
	}
	if is := item("key-ops"); is.Password != "yes" || is.Online != "current" || is.USBCurrent != 2 || is.Protect != "" {
		t.Errorf("ops after: %+v", is)
	}

	// --- recovery.key, on the sticks only, with stick 2 out at first.
	if r := a.ProtectUSBKey("key-recovery", stick1, opsPW, opsPW, vpw); !strings.Contains(r.Error, "give each key its own") {
		t.Errorf("the ops password on the recovery key: %+v", r)
	}
	plugged[stick2] = false
	r = a.ProtectUSBKey("key-recovery", stick1, recPW, recPW, vpw)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	if !strings.Contains(r.Message, "STICK2") {
		t.Errorf("the missing stick is not named: %s", r.Message)
	}
	if strings.Contains(r.Message, "Not plugged in, so still without the password: STICK1") {
		t.Errorf("the stick just written is called missing: %s", r.Message)
	}
	if is := item("key-recovery"); is.Password != "no" || len(is.NoPassword) != 1 || is.Protect != "usb" {
		t.Errorf("recovery with stick 2 still plain: %+v", is)
	}
	plugged[stick2] = true
	if r := a.ProtectUSBKey("key-recovery", stick1, "a wrong recovery password", "a wrong recovery password", vpw); r.Error == "" {
		t.Error("an already protected key accepted another password")
	}
	if r := a.ProtectUSBKey("key-recovery", stick1, recPW, recPW, vpw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if is := item("key-recovery"); is.Password != "yes" || is.Protect != "" || len(is.StaleIn) != 2 {
		t.Errorf("recovery after both sticks: %+v", is)
	}
	if _, err := os.Stat(recovery); !os.IsNotExist(err) {
		t.Fatal("protecting the recovery key put it on this PC")
	}
	if es, _ := os.ReadDir(filepath.Dir(recovery)); len(es) != 1 {
		t.Errorf("beside ops.key: %v", es)
	}

	// The online copy never held the recovery key, then or now.
	ctx := context.Background()
	repoAt := func(url string) *restic.Repo {
		return &restic.Repo{Binary: bin, URL: url, Backend: "local", Connections: 2, Password: restic.StaticPassword(vpw)}
	}
	if held, _ := vault.Holding(ctx, repoAt(online)); func() bool { _, ok := vault.HolderOf(held, recovery); return ok }() {
		t.Error("the online copy holds the recovery key")
	}

	// --- the old copies without a password come out of every place.
	keyPW := map[string]string{"key-ops": opsPW, "key-recovery": recPW}
	if r := a.RemoveOldKeyCopies("key-ops", "online", "", recPW, vpw); r.Error == "" {
		t.Error("old copies went with the other key's password")
	}
	for _, p := range a.Keys().Items {
		for _, s := range p.StaleIn {
			if r := a.RemoveOldKeyCopies(p.ID, s.Where, s.Serial, keyPW[p.ID], vpw); r.Error != "" {
				t.Fatalf("remove %s from %s: %s", p.ID, s.Label, r.Error)
			}
		}
	}
	if v := a.Keys(); v.State != vault.StateOK {
		t.Errorf("after everything: %s %v", v.State, v.Summary)
	}
	for _, place := range []string{online, vault.USBRepo(stick1), vault.USBRepo(stick2)} {
		for _, path := range []string{ops, recovery} {
			vs, err := vault.Versions(ctx, repoAt(place), path)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range vs {
				if !v.Locked {
					t.Errorf("%s still holds %s without a password in %.8s", place, filepath.Base(path), v.Snapshot.ID)
				}
			}
		}
	}

	// Back from a stick, the recovery key opens with its password.
	if r := a.RestoreKeys("usb", stick2, vpw, []string{"|" + recovery}, nil, false); r.Error != "" {
		t.Fatal(r.Error)
	}
	got, _ := os.ReadFile(recovery)
	if k, err := policykey.Open(got, recPW); err != nil || !policykey.Same(k, recKey) {
		t.Errorf("the restored recovery key: %v", err)
	}

	// A crash's leftover beside a key is cleared the next time the screen
	// is read.
	os.WriteFile(ops+".unprotected-feed", plainOps, 0o600)
	a.Keys()
	if _, err := os.Stat(ops + ".unprotected-feed"); !os.IsNotExist(err) {
		t.Error("a leftover copy without a password survived the Keys screen")
	}
}

// Two sticks that disagree — one holding a recovery key made after the
// other's — are not made to agree by overwriting the newer one; and the ops
// key cannot take the recovery key's password even when that key is only on
// a stick.
func TestADifferentKeyOnAnotherStickIsLeftAlone(t *testing.T) {
	bin := installedRestic(t)
	home := newProfile(t)
	newKey := func(path string) { newPolicyKey(t, path) }
	ops := filepath.Join(home, "SigningKeys", "ops.key")
	recovery := filepath.Join(home, "SigningKeys", "recovery.key")
	newKey(ops)
	newKey(recovery)
	config.Default(bin).Save()

	stick1, stick2 := t.TempDir(), t.TempDir()
	serials := map[string][2]string{stick1: {"STICK1", "1111-1111"}, stick2: {"STICK2", "2222-2222"}}
	checkStick = func(string) error { return nil }
	volumeOf = func(path string) (string, string, error) {
		for root, s := range serials {
			if config.Covers(root, path) {
				return s[0], s[1], nil
			}
		}
		return vault.VolumeOf(path)
	}
	listDrives = func() []vault.Drive {
		var out []vault.Drive
		for root, s := range serials {
			out = append(out, vault.Drive{Root: root, Label: s[0], Serial: s[1], Removable: true,
				HasVault: vault.HasUSBVault(root)})
		}
		return out
	}
	defer func() { checkStick, volumeOf, listDrives = vault.CheckStick, vault.VolumeOf, vault.Drives }()

	a := &App{}
	const vpw = "the vault password, not a key's"
	const recPW = "the recovery key password"
	lookAfter(t, a, config.KeyItem{ID: "key-ops", Name: "ops key", Path: ops, Policy: true},
		config.KeyItem{ID: "key-recovery", Name: "recovery key", Path: recovery, Policy: true, USBOnly: true})
	cfg, _ := config.Load()
	cfg.Keys.URL = filepath.Join(home, "storage-box", "key-vault")
	cfg.Save()
	if r := a.CopyKeysToUSB(stick1, vpw, vpw); r.Error != "" {
		t.Fatal(r.Error)
	}
	newKey(recovery) // a new recovery key, copied only to stick 2
	if r := a.CopyKeysToUSB(stick2, vpw, vpw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if msg := a.RemoveKeyFromPC("key-recovery", stick2, vpw); msg != "" {
		t.Fatal(msg)
	}
	ctx := context.Background()
	s2 := &restic.Repo{Binary: bin, URL: vault.USBRepo(stick2), Backend: "local", Connections: 2,
		Password: restic.StaticPassword(vpw)}
	// A failed read must not pass for "no versions": it would look like stick
	// 2 lost its key when nothing touched it.
	before, err := vault.Versions(ctx, s2, recovery)
	if err != nil {
		t.Fatalf("read stick 2 before: %v", err)
	}
	if len(before) == 0 {
		t.Fatal("stick 2 holds no copy of the recovery key to begin with")
	}

	// Protecting from stick 1 — the older key — must not reach stick 2.
	r := a.ProtectUSBKey("key-recovery", stick1, recPW, recPW, vpw)
	if !strings.Contains(r.Message, "different") {
		t.Errorf("stick 2's different key was not left alone: %+v", r)
	}
	after, err := vault.Versions(ctx, s2, recovery)
	if err != nil {
		t.Fatalf("read stick 2 after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("stick 2 changed: %d versions before, %d after", len(before), len(after))
	}
	for i := range after {
		if after[i].Snapshot.ID != before[i].Snapshot.ID || !bytes.Equal(after[i].Data, before[i].Data) {
			t.Errorf("stick 2's copy in snapshot %.8s changed", before[i].Snapshot.ID)
		}
	}
	if after[0].Locked {
		t.Error("stick 2's key was given a password")
	}

	// The recovery key is only on sticks now, and has recPW on stick 1.
	if r := a.ProtectKey("key-ops", recPW, recPW, vpw); !strings.Contains(r.Error, "give each key its own") {
		t.Errorf("the ops key took the recovery key's password: %+v", r)
	}
}
