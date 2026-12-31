package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// The key vault against a real USB stick and real storage over SFTP, which is
// the only place drive detection, the copy of restic.exe onto slow flash, and
// restic's rewrite and prune over SFTP can be shown to work.
//
// Skipped unless asked for. Every key is a dummy in a throwaway profile, and
// the password is a test one:
//
//	SPARESHELF_LIVE_STICK=E:\                            a stick with no "Spareshelf Keys" folder;
//	                                                     the folder this makes is removed afterwards
//	SPARESHELF_LIVE_VAULT=sftp:box:key-vault-test       a repository that does not exist yet,
//	                                                     whose name ends in -test; left for removal
//	                                                     by hand, since restic cannot delete one
func TestTheKeyVaultOnARealStickAndStorageBox(t *testing.T) {
	stick := os.Getenv("SPARESHELF_LIVE_STICK")
	online := os.Getenv("SPARESHELF_LIVE_VAULT")
	if stick == "" && online == "" {
		t.Skip("set SPARESHELF_LIVE_STICK and/or SPARESHELF_LIVE_VAULT")
	}
	if online != "" && !strings.HasSuffix(online, "-test") {
		t.Fatalf("SPARESHELF_LIVE_VAULT must name a throwaway repository ending in -test, not %q", online)
	}
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		p, err := exec.LookPath("restic")
		if err != nil {
			t.Skip("restic not installed")
		}
		bin = p
	}
	if stick != "" {
		if _, err := os.Stat(filepath.Join(stick, vault.USBFolder)); err == nil {
			t.Fatalf("%s already has a %q folder; this test only writes to a stick without one", stick, vault.USBFolder)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(filepath.Join(stick, vault.USBFolder)); err != nil {
				t.Errorf("remove the test copy from the stick: %v", err)
			}
		})
	}

	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ops := filepath.Join(home, "SigningKeys", "ops.key")
	recovery := filepath.Join(home, "SigningKeys", "recovery.key")
	release := filepath.Join(home, "Documents", "tools", ".release_key.pem")
	put(ops, "DUMMY OPS\n")
	put(recovery, "DUMMY RECOVERY\n")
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

	a := &App{}
	const pw = "live test password, not a real one"
	lookAfter(t, a, config.KeyItem{ID: "ops", Name: "ops key", Path: ops, Policy: true},
		config.KeyItem{ID: "recovery", Name: "recovery key", Path: recovery, Policy: true, USBOnly: true},
		config.KeyItem{ID: "release", Name: "release key", Path: release})
	cfg, _ := config.Load()
	cfg.Keys.URL = filepath.Join(home, "no-online-copy")
	if online != "" {
		cfg.Keys.URL = online
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	if online != "" {
		if r := a.BackUpKeys(pw, ""); !r.NeedConfirm {
			t.Fatalf("%s should not exist yet: %+v", online, r)
		}
		if r := a.BackUpKeys(pw, pw); r.Error != "" {
			t.Fatal(r.Error)
		} else {
			t.Log("online: " + r.Message)
		}
		// Mark a key USB-only after it went online: it is flagged, and taking
		// it out rewrites and prunes the real repository.
		if msg := a.SetKeyUSBOnly("release", true); msg != "" {
			t.Fatal(msg)
		}
		if !hasOnline(a.Keys(), "release", "held") {
			t.Error("a USB-only key still in the online copy is not flagged")
		}
		if r := a.PurgeOnlineKey("release", pw); r.Error != "" {
			t.Fatal(r.Error)
		}
		if hasOnline(a.Keys(), "release", "held") {
			t.Error("the key is still flagged after it was taken out")
		}
		c := a.KeyCopyContents("online", "", pw)
		if c.Error != "" {
			t.Fatal(c.Error)
		}
		for _, g := range c.Groups {
			if strings.EqualFold(g.Path, release) || strings.EqualFold(g.Path, recovery) {
				t.Errorf("the online copy holds %s", g.Path)
			}
		}
		os.Remove(ops)
		if r := a.RestoreKeys("online", "", pw, []string{"|" + ops}, nil, false); r.Error != "" {
			t.Fatal(r.Error)
		}
		if got, _ := os.ReadFile(ops); string(got) != "DUMMY OPS\n" {
			t.Errorf("the ops key came back from the box as %q", got)
		}
		if hasOnline(a.Keys(), "ops", "changed") {
			t.Error("a key restored from the online copy reads as changed since that copy")
		}
	}

	if stick != "" {
		var found bool
		for _, d := range vault.Drives() {
			if strings.EqualFold(d.Root, stick) {
				found = true
				t.Logf("stick: %s, serial %s, removable %v, %d MiB free", d.Name(), d.Serial, d.Removable, d.FreeBytes>>20)
			}
		}
		if !found {
			t.Fatalf("%s is not offered as a drive for a USB copy", stick)
		}
		if r := a.CopyKeysToUSB(stick, pw, ""); !r.NeedConfirm {
			t.Fatalf("a new stick was not confirmed first: %+v", r)
		}
		r := a.CopyKeysToUSB(stick, pw, pw)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		t.Log("usb: " + r.Message)
		for _, f := range []string{"restic.exe", "HOW TO RESTORE.txt", filepath.Join("vault", "config")} {
			if _, err := os.Stat(filepath.Join(stick, vault.USBFolder, f)); err != nil {
				t.Errorf("the stick has no %s", f)
			}
		}
		if msg := a.RemoveKeyFromPC("recovery", stick, pw); msg != "" {
			t.Fatal(msg)
		}
		if online != "" {
			// The release key went USB-only in the online part, so it is
			// offered for removal too.
			if msg := a.RemoveKeyFromPC("release", stick, pw); msg != "" {
				t.Fatal(msg)
			}
		}
		if _, err := os.Stat(recovery); !os.IsNotExist(err) {
			t.Fatal("the recovery key is still on the PC")
		}
		if r := a.CopyKeysToUSB(stick, pw, ""); r.Error != "" {
			t.Fatal(r.Error)
		}
		// Without an online copy in this run the others rightly ask for one;
		// the recovery key, kept on the stick only, must read as safe either way.
		v := a.Keys()
		for _, it := range v.Items {
			if it.ID == "recovery" && it.State != vault.StateOK {
				t.Errorf("the recovery key after a later copy: %s %v", it.State, it.Problems)
			}
		}
		if online != "" && v.State != vault.StateOK {
			t.Errorf("after both copies and the removal: %s %v", v.State, v.Summary)
			for _, it := range v.Items {
				t.Logf("  %s: online=%s usb=%d/%d %v", it.ID, it.Online, it.USBCurrent, it.USBOlder, it.Problems)
			}
		}
		if err := store.Delete("docs-archive"); err != nil {
			t.Fatal(err)
		}
		if r := a.RestoreKeys("usb", stick, pw, []string{"|" + recovery}, []string{""}, false); r.Error != "" {
			t.Fatal(r.Error)
		}
		if got, _ := os.ReadFile(recovery); string(got) != "DUMMY RECOVERY\n" {
			t.Errorf("the recovery key came back from the stick as %q", got)
		}
		if got, _ := store.Get("docs-archive"); got != "dummy repository password" {
			t.Error("the repository password did not come back from the stick")
		}
	}
}

func hasOnline(v KeysView, id, state string) bool {
	for _, it := range v.Items {
		if it.ID == id {
			return it.Online == state
		}
	}
	return false
}
