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

// The Keys screen's own calls, in the order a person makes them, against a
// throwaway profile: home, configuration and password store all live in a
// temporary folder, every key is a dummy, and local folders stand in for the
// storage box and the USB stick. Nothing here touches the real configuration,
// the real keys or the network.
func TestTheKeysScreenFromSetUpToRestoreOnDummyKeys(t *testing.T) {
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
	if h, _ := os.UserHomeDir(); h != home {
		t.Fatalf("the home folder is still %s; refusing to go on", h)
	}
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
		t.Fatalf("the password store is not the throwaway one: %v %v", store, err)
	}
	if err := store.Set("docs-archive", "dummy repository password"); err != nil {
		t.Fatal(err)
	}

	a := &App{}
	const pw = "correct horse battery staple"

	// Set up finds the SSH keys, and nothing else is guessed.
	lookAfter(t, a, config.KeyItem{ID: "ops", Name: "ops key", Path: ops, Policy: true},
		config.KeyItem{ID: "recovery", Name: "recovery key", Path: recovery, Policy: true, USBOnly: true},
		config.KeyItem{ID: "release", Name: "release key", Path: release})
	cfg, _ := config.Load()
	if len(cfg.Keys.Items) != 4 || cfg.Keys.Items[0].ID != "ssh" {
		t.Fatalf("set up found more than the SSH keys: %+v", cfg.Keys.Items)
	}
	cfg.Keys.URL = filepath.Join(home, "storage-box", "key-vault")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if v := a.Keys(); v.State == vault.StateOK || len(v.Summary) == 0 {
		t.Errorf("a vault with no copies reads as safe: %+v", v.Summary)
	}

	// The online copy: a new vault takes the password twice, and the same both
	// times.
	if r := a.BackUpKeys(pw, ""); !r.NeedConfirm {
		t.Fatalf("a new online vault was not confirmed first: %+v", r)
	}
	if r := a.BackUpKeys(pw, pw+"x"); r.Error == "" {
		t.Error("two different passwords created a vault")
	}
	if r := a.BackUpKeys(pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if r := a.BackUpKeys("not the password", ""); !strings.Contains(r.Error, "does not open") {
		t.Errorf("a wrong password: %+v", r)
	}

	// The USB copy. A different password than the online copy's is refused.
	checkStick = func(string) error { return nil }
	defer func() { checkStick = vault.CheckStick }()
	stick := t.TempDir()
	if r := a.CopyKeysToUSB(stick, "another long password", "another long password"); !strings.Contains(r.Error, "same one") {
		t.Errorf("a stick with its own password: %+v", r)
	}
	if r := a.CopyKeysToUSB(stick, pw, ""); !r.NeedConfirm {
		t.Fatalf("a new stick was not confirmed first: %+v", r)
	}
	r := a.CopyKeysToUSB(stick, pw, pw)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	if !strings.Contains(r.Message, "passwords of your storage") {
		t.Errorf("the storage passwords are not on the stick: %s", r.Message)
	}
	if len(r.Removable) != 1 || r.Removable[0].ID != "recovery" {
		t.Fatalf("after a checked USB copy, offered for removal: %+v", r.Removable)
	}

	// The vault is what keeps the recovery key out of every backup, so it
	// cannot simply be forgotten.
	if msg := a.RemoveKey("recovery"); msg == "" {
		t.Error("a USB-only key was forgotten, which would let it go online")
	}

	// Taking the recovery key off the PC reads the stick first, so it needs
	// the stick's password, and then leaves every key safe.
	if msg := a.RemoveKeyFromPC("recovery", stick, "not the password"); msg == "" {
		t.Fatal("the key was removed without opening the stick")
	}
	if msg := a.RemoveKeyFromPC("recovery", stick, pw); msg != "" {
		t.Fatal(msg)
	}
	if _, err := os.Stat(recovery); !os.IsNotExist(err) {
		t.Fatal("the recovery key is still on the PC")
	}
	if v := a.Keys(); !onlyPasswordToDo(v) {
		t.Errorf("after both copies and the removal: %s %v", v.State, v.Summary)
	}

	// Copying to the stick again cannot include the removed key, and must
	// not make it look lost: the stick still holds it from the first copy.
	if r := a.CopyKeysToUSB(stick, pw, ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	if v := a.Keys(); !onlyPasswordToDo(v) {
		t.Errorf("a later copy made the removed key look lost: %s %v", v.State, v.Summary)
	}

	// The PC dies: the ops key and the repository password are gone. The
	// stick brings back both, and the recovery key with them.
	os.Remove(ops)
	if err := store.Delete("docs-archive"); err != nil {
		t.Fatal(err)
	}
	c := a.KeyCopyContents("usb", stick, pw)
	if c.Error != "" || len(c.Groups) != 4 || len(c.Passwords) != 1 || c.Passwords[0].PC != "" {
		t.Fatalf("the stick lists %+v", c)
	}
	for _, g := range c.Groups {
		if g.PC != "" || g.OnPC == (g.Path == ops || g.Path == recovery) || g.USBOnly != (g.Path == recovery) {
			t.Errorf("the stick has this PC's %+v", g)
		}
	}
	if c := a.KeyCopyContents("usb", stick, "not the password"); c.Error == "" {
		t.Error("a wrong password listed the stick")
	}
	if r := a.RestoreKeys("usb", stick, pw, []string{"|" + ops, "|" + recovery}, []string{""}, false); r.Error != "" {
		t.Fatal(r.Error)
	}
	// A password this PC already holds, and that differs, is not overwritten
	// with the older one from the stick.
	if err := store.Set("docs-archive", "changed since the copy"); err != nil {
		t.Fatal(err)
	}
	if r := a.RestoreKeys("usb", stick, pw, nil, []string{""}, false); r.Error != "" ||
		!strings.Contains(r.Message, "Left as it was, because this PC has another password for “personal”") {
		t.Errorf("a differing password: %+v", r)
	}
	if got, _ := store.Get("docs-archive"); got != "changed since the copy" {
		t.Error("the working password was overwritten by the stick's older one")
	}
	if err := store.Delete("docs-archive"); err != nil {
		t.Fatal(err)
	}
	if r := a.RestoreKeys("usb", stick, pw, nil, []string{""}, false); r.Error != "" {
		t.Fatal(r.Error)
	}
	for p, want := range map[string]string{ops: "DUMMY OPS\n", recovery: "DUMMY RECOVERY\n"} {
		if got, err := os.ReadFile(p); err != nil || string(got) != want {
			t.Errorf("%s came back as %q (%v)", p, got, err)
		}
	}
	if got, err := store.Get("docs-archive"); err != nil || got != "dummy repository password" {
		t.Errorf("the repository password came back as %q (%v)", got, err)
	}

	// A restore can only write where the copy came from.
	if r := a.RestoreKeys("online", "", pw, []string{"|" + filepath.Join(home, "elsewhere.key")}, nil, false); r.Error == "" {
		t.Error("a restore wrote outside the copy's own paths")
	}
}

// onlyPasswordToDo is a vault whose one open item is the recovery key's
// password: these dummy keys are plain text, and off the PC Spareshelf cannot
// tell that the stick's copy is not a real key waiting for one.
func onlyPasswordToDo(v KeysView) bool {
	if v.State == vault.StateOK {
		return true
	}
	if v.State == vault.StateBad || len(v.Summary) != 1 {
		return false
	}
	return strings.HasPrefix(v.Summary[0], "No password yet: recovery key")
}
