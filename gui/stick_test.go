package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

const (
	stickPW     = "correct horse battery staple"
	stickSerial = "1234-ABCD"
)

// sharedStick is a stick that several PCs of one test copy their keys to: a folder, as
// they are. Each of them has a user of its own, whose folders are all in users.
type sharedStick struct {
	*testing.T
	*App
	bin, users, root string
}

func newStick(t *testing.T) *sharedStick {
	t.Helper()
	s := &sharedStick{t, &App{}, installedRestic(t), t.TempDir(), t.TempDir()}
	checkStick = func(string) error { return nil }
	volumeOf = func(path string) (string, string, error) {
		if config.Covers(s.root, path) {
			return "KEYS", stickSerial, nil
		}
		return vault.VolumeOf(path)
	}
	listDrives = func() []vault.Drive {
		return []vault.Drive{{Root: s.root, Label: "KEYS", Serial: stickSerial, Removable: true, HasVault: vault.HasUSBVault(s.root)}}
	}
	t.Cleanup(func() { checkStick, volumeOf, listDrives = vault.CheckStick, vault.VolumeOf, vault.Drives })
	return s
}

func (s *sharedStick) at(user string, parts ...string) string {
	return filepath.Join(append([]string{s.users, user}, parts...)...)
}

// pc goes on as user, on a PC of that name with the settings of a new install and what
// change makes of them.
func (s *sharedStick) pc(user, name string, change func(c *config.Config)) {
	s.Helper()
	become(s.T, s.at(user))
	cfg := config.Default(s.bin)
	cfg.PC = name
	change(cfg)
	if err := cfg.Save(); err != nil {
		s.Fatal(err)
	}
}

func (s *sharedStick) file(path, body string) string {
	s.Helper()
	return writeText(s.T, path, body)
}

// writeText writes a file, with the folders around it.
func writeText(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// sshKey is a private key as far as its first line tells, which is what a .ssh folder is
// looked after for.
func sshKey(whose string) string { return "-----BEGIN OPENSSH PRIVATE KEY-----\n" + whose + "\n" }

func (s *sharedStick) read(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// copy copies this PC's keys to the stick, and returns what is said about it.
func (s *sharedStick) copy() string {
	s.Helper()
	r := s.CopyKeysToUSB(s.root, stickPW, stickPW)
	if r.Error != "" {
		s.Fatal(r.Error)
	}
	return r.Message
}

// saved is this PC's settings, and the store of its passwords.
func (s *sharedStick) saved() (*config.Config, *secrets.Store) {
	s.Helper()
	cfg, err := config.Load()
	if err != nil {
		s.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		s.Fatal(err)
	}
	return cfg, store
}

func (s *sharedStick) password(name, password string) {
	s.Helper()
	_, store := s.saved()
	if err := store.Set(name, password); err != nil {
		s.Fatal(err)
	}
}

// opens is the password that this PC has for a storage.
func (s *sharedStick) opens(repo string) string {
	s.Helper()
	cfg, store := s.saved()
	r, ok := cfg.Repo(repo)
	if !ok {
		s.Fatalf("there is no storage %s: %+v", repo, cfg.Repos)
	}
	pw, err := store.Get(r.Secret)
	if err != nil {
		s.Errorf("the password of %s, under %s: %v", repo, r.Secret, err)
	}
	return pw
}

func (s *sharedStick) says(message string, parts ...string) {
	s.Helper()
	for _, part := range parts {
		if !strings.Contains(message, part) {
			s.Errorf("it does not say %q: %s", part, message)
		}
	}
}

// lookAfter starts the vault with what is found on this PC, and puts keys on its list
// as well. One that is to be on USB only is so from now on.
func lookAfter(t *testing.T, a *App, keys ...config.KeyItem) {
	t.Helper()
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range keys {
		if it.USBOnly {
			it.USBOnlySince = time.Now()
		}
		cfg.Keys.Items = append(cfg.Keys.Items, it)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

// newPolicyKey writes a new signing key without a password.
func newPolicyKey(t *testing.T, path string) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

// The PC that is gone can have had a newer Spareshelf than the one that was installed on its
// successor. Set up by its settings, that one would leave out what it doesn't know of them.
func TestAStickOfANewerSpareshelf(t *testing.T) {
	s := newStick(t)
	s.pc("ann", "LAPTOP", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "backups"), Backend: "local", Secret: "repo-nas"}}
	})
	s.password("repo-nas", "ann's")
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	s.copy()
	cfg, _ := s.saved()
	cfg.PC = "DESK"
	stick := vaultRepo(cfg, vault.USBRepo(s.root), stickPW, false)
	if _, err := stick.BackupStdin(t.Context(), vault.SettingsFile, []byte(`{"version": 99, "pc": "DESK", "places": {}}`), []string{vault.TagSettings}); err != nil {
		t.Fatal(err)
	}

	become(t, s.at("ben"))
	r := s.SetUpFromStick(s.root, stickPW, "", "")
	if len(r.Ask) != 2 || r.Ask[0].Name != "DESK" || r.Ask[0].Problem != "its settings on the stick are "+fromNewer ||
		r.Ask[1].Name != "LAPTOP" || r.Ask[1].Problem != "" {
		t.Errorf("it asks about %+v", r.Ask)
	}
	if r := s.SetUpFromStick(s.root, stickPW, "DESK", setupReplaces); r.Error != "the settings on that stick are "+fromNewer {
		t.Errorf("taken all the same: %+v", r)
	}
	if cfg, _ := s.saved(); len(cfg.Repos) != 0 || cfg.PC != config.ThisPC() {
		t.Errorf("then this PC has %+v", cfg)
	}
	if r := s.SetUpFromStick(s.root, stickPW, "LAPTOP", setupReplaces); r.Error != "" || s.opens("NAS") != "ann's" {
		t.Errorf("by the other one's: %+v", r)
	}
}

// Two people have an account each on one PC, whose name both backups were stored under. The
// folders of the one were taken for those of a PC that was gone, and either could delete the
// other's backups.
func TestASecondAccountOnAPCHasBackupsOfItsOwn(t *testing.T) {
	s := newStick(t)
	pc := config.ThisPC()
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("ann's"))
	s.pc("ann", pc, func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "Sync", "backups"), Backend: "local", Secret: "repo-nas"}}
	})
	s.password("repo-nas", "ann's")
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	s.copy()

	become(t, s.at("ben"))
	want := StickPC{Name: pc, Folders: []string{"Documents", "Desktop", "Pictures"}, SameName: true, Account: true,
		Apart: pc + " (ben)", Likely: setupBeside}
	ask := func() StickPC {
		t.Helper()
		r := s.SetUpFromStick(s.root, stickPW, "", "")
		if len(r.Ask) != 1 {
			t.Fatalf("it does not ask what this is to %s: %+v", pc, r)
		}
		r.Ask[0].At = time.Time{}
		return r.Ask[0]
	}
	if got := ask(); !reflect.DeepEqual(got, want) {
		t.Errorf("it asks about %+v, want %+v", got, want)
	}
	if cfg, _ := s.saved(); cfg.Keys != nil || len(cfg.Repos) > 0 || cfg.PC != pc {
		t.Errorf("asking changed the settings: %+v", cfg)
	}
	r := s.SetUpFromStick(s.root, stickPW, pc, setupBeside)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	s.says(r.Message, "Its backups go by the name “"+pc+" (ben)”, apart from "+pc+"'s, which are in Files under that name.")
	cfg, _ := s.saved()
	if cfg.PC != pc+" (ben)" || cfg.Mine("NAS", pc) {
		t.Errorf("this account's backups go by the name %q", cfg.PC)
	}
	for _, f := range cfg.Sources {
		if !config.Covers(s.at("ben"), f.Paths[0]) {
			t.Errorf("%s is %s, in the other one's folder", f.Name, f.Paths[0])
		}
	}
	if s.read(s.at("ben", ".ssh", "id_box")) != sshKey("ann's") || s.opens("NAS") != "ann's" {
		t.Error("the key and the password did not come over")
	}
	if nas, _ := cfg.Repo("NAS"); nas.URL != s.at("ben", "Sync", "backups") {
		t.Errorf("storage in the user's own folder is at %s", nas.URL)
	}
	// The next one to come beside them has a name of its own again.
	s.copy()
	become(t, s.at("ben2"))
	if r := s.SetUpFromStick(s.root, stickPW, "", ""); len(r.Ask) != 2 || r.Ask[0].Name != pc+" (ben)" || !r.Ask[0].Account ||
		r.Ask[0].Apart != pc+" (ben2)" || r.Ask[1].Name != pc {
		t.Errorf("a third account is asked %+v", r)
	}

	// The same PC, with Windows installed anew: nobody has the folder of that name now.
	for _, user := range []string{"ann", "ben"} {
		if err := os.RemoveAll(s.at(user)); err != nil {
			t.Fatal(err)
		}
	}
	become(t, s.at("carl"))
	all := s.SetUpFromStick(s.root, stickPW, "", "").Ask
	for _, one := range all {
		if !one.SameName || one.Account || one.Likely != setupReplaces {
			t.Errorf("the same PC, set up anew, is asked %+v", one)
		}
	}
	if len(all) != 2 {
		t.Errorf("it is asked about %+v", all)
	}
}

// One key that has no place on this PC was the end of every set-up from its stick. Neither
// is what this PC has already any reason to do without the rest, nor may it be lost by it.
func TestASetUpBringsBackWhatItCan(t *testing.T) {
	s := newStick(t)
	signIn := func(user, account string) []string {
		return []string{"rclone.program=ssh -i " + filepath.ToSlash(s.at(user, ".ssh", "id_box")) + " " + account + "@box"}
	}
	drive := filepath.Join(t.TempDir(), "second drive") // the new PC has none
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("OLD-PC's"))
	s.file(s.at("ann", ".ssh", "id_box.pub"), "ITS OTHER HALF")
	s.file(filepath.Join(drive, "sign.key"), "FOR SIGNING")
	s.file(s.at("ann", "keys", "recovery.key"), "FOR A STICK ALONE")
	s.file(s.at("ann", "keys", "old.key"), "NO LONGER LOOKED AFTER")
	if err := os.MkdirAll(s.at("ann", "tokens"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.pc("ann", "OLD-PC", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: "rclone:", Backend: "rclone", Secret: "repo-nas", Options: signIn("ann", "u1")}}
		c.Keys = &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{
			{ID: "ssh", Name: "SSH keys", Path: s.at("ann", ".ssh")},
			{ID: "sign", Name: "sign.key", Path: filepath.Join(drive, "sign.key")},
			{ID: "recovery", Name: "recovery.key", Path: s.at("ann", "keys", "recovery.key"), USBOnly: true},
			{ID: "old", Name: "old.key", Path: s.at("ann", "keys", "old.key")},
			{ID: "tokens", Name: "tokens", Path: s.at("ann", "tokens")}, // with nothing in it
		}}
	})
	s.password("repo-nas", "of the NAS")
	s.says(s.copy(), "Copied 4 keys (5 files) to KEYS (", " There is nothing in “tokens”, so nothing of it was copied.")
	if msg := s.RemoveKeyFromPC("recovery", s.root, stickPW); msg != "" {
		t.Fatal(msg)
	}
	if msg := s.RemoveKey("old"); msg != "" {
		t.Fatal(msg)
	}
	s.copy()

	for _, gone := range []string{s.at("ann"), drive} {
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
	}
	s.file(drive, "a file, where a folder would have to go")

	// This one has storage of its own by now, whose key has the same name. A storage that
	// was removed left its password. And its keys are looked after, but not copied yet.
	mine := s.file(s.at("ben", ".ssh", "id_box"), sshKey("NEW-PC's"))
	license := s.file(s.at("ben", "license.key"), "ADDED BY HAND")
	s.pc("ben", "NEW-PC", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "Mine", URL: "rclone:", Backend: "rclone", Secret: "repo-mine", Options: signIn("ben", "u2")}}
	})
	s.password("repo-mine", "of the new one's")
	s.password("repo-nas", "of one that is gone")
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if err := s.updateCfg(func(c *config.Config) error { return addKey(c, license) }); err != nil {
		t.Fatal(err)
	}
	if list := s.Setup(); list == nil || len(list.Sticks) != 1 || !list.KeyVault {
		t.Fatalf("a PC that looks after its keys and copied none is not offered the stick: %+v", list)
	}

	r := s.SetUpFromStick(s.root, stickPW, "OLD-PC", setupReplaces)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	s.says(r.Message, "Put back 2 key files.", "Not put back: "+filepath.Join(drive, "sign.key")+".", "Once that is put right, Restore on the Keys page brings it back.",
		"On the stick alone stay old.key and recovery.key: OLD-PC had removed them from the PC or from its list.",
		"This PC signs in to its storage with another id_box, which stays as it is. The one from the copy is beside it, as id_box_2.",
		"stays: the storage Mine, the key license.key.", "Stored the password of “NAS”.")

	beside := s.at("ben", ".ssh", "id_box_2")
	for path, want := range map[string]string{mine: sshKey("NEW-PC's"), beside: sshKey("OLD-PC's"), beside + ".pub": "ITS OTHER HALF",
		license: "ADDED BY HAND", s.at("ben", "keys", "recovery.key"): "", s.at("ben", "keys", "old.key"): ""} {
		if got := s.read(path); got != want {
			t.Errorf("%s has %q, want %q", path, got, want)
		}
	}
	cfg, store := s.saved()
	for name, want := range map[string]string{"NAS": beside, "Mine": mine} {
		if r, _ := cfg.Repo(name); !strings.Contains(r.Options[0], filepath.ToSlash(want)+" ") {
			t.Errorf("%s is signed in to with %q, want the key %s", name, r.Options, want)
		}
	}
	if nas, own := s.opens("NAS"), s.opens("Mine"); nas != "of the NAS" || own != "of the new one's" {
		t.Errorf("the passwords are %q and %q", nas, own)
	}
	if pw, _ := store.Get("repo-nas"); pw != "of one that is gone" {
		t.Errorf("the password of storage that was removed here is %q now", pw)
	}
	names := map[string]bool{}
	for _, it := range cfg.Keys.Items {
		if names[it.ID] {
			t.Errorf("two keys are called %s", it.ID)
		}
		names[it.ID] = true
		if it.ID == "recovery" && (!it.USBOnly || it.RemovedAt.IsZero() || it.Path != s.at("ben", "keys", "recovery.key")) {
			t.Errorf("the key that is on sticks alone is %+v", it)
		}
	}
	if !slices.ContainsFunc(cfg.Keys.Items, func(it config.KeyItem) bool { return it.Path == license }) {
		t.Error("the key that had been added here is not looked after any more")
	}

	// The stick was read a moment ago, and is as good as it was then.
	if r := s.CheckKeyStick(stickSerial, stickPW); r.Error != "" {
		t.Errorf("straight after it the stick is called bad: %s", r.Error)
	}
	for _, it := range s.Keys().Items {
		t.Logf("%s: %s, on %d sticks and %d older: %q", it.Name, it.State, it.USBCurrent, it.USBOlder, it.Problems)
		if it.Name == "SSH keys" && it.USBCurrent+it.USBOlder == 0 || it.Name == "recovery.key" && it.State != vault.StateOK {
			t.Errorf("%s is on no stick, it says: %+v", it.Name, it)
		}
	}
	if r := s.SetUpFromStick(s.root, stickPW, "OLD-PC", setupReplaces); r.Error == "" {
		t.Error("a PC that is set up could be set up over it once more")
	}
}

// What another PC kept off everything online stays off it when it is put back on this one,
// which may not look after any keys yet. The folder it comes back into is backed up.
func TestAKeyForSticksAloneComesBackAsOne(t *testing.T) {
	s := newStick(t)
	was := map[string]string{}
	for _, name := range []string{"ops.key", "recovery.key"} {
		was[name] = s.at("ann", "Documents", "keys", name)
		newPolicyKey(t, was[name])
	}
	ops := s.read(was["ops.key"])
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("ann's"))
	s.pc("ann", "OLD-PC", func(c *config.Config) {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{
			{ID: "ssh", Name: "SSH keys", Path: s.at("ann", ".ssh")},
			{ID: "ops", Name: "Ops key", Path: was["ops.key"], Policy: true},
			{ID: "recovery", Name: "Recovery key", Path: was["recovery.key"], Policy: true, USBOnly: true},
		}}
	})
	s.copy()
	if err := os.RemoveAll(s.at("ann")); err != nil {
		t.Fatal(err)
	}

	// This one's has a password by now, and the copy's has none.
	mine := s.at("ben", "Documents", "keys", "ops.key")
	newPolicyKey(t, mine)
	if err := vault.ProtectFile(mine, "the key's own password"); err != nil {
		t.Fatal(err)
	}
	s.pc("ben", "NEW-PC", func(c *config.Config) {})
	c := s.KeyCopyContents(config.CopyUSB, s.root, stickPW)
	if c.Error != "" || len(c.Groups) != 3 || len(c.Passwords) != 0 {
		t.Fatalf("the stick has %+v", c)
	}
	var ids []string
	for _, g := range c.Groups {
		ids = append(ids, g.ID)
		if g.PC != "OLD-PC" || !config.Covers(s.at("ben"), g.Path) || g.USBOnly != (g.Name == "Recovery key") || g.OnPC != (g.Name == "Ops key") {
			t.Errorf("the list has %+v", g)
		}
	}
	r := s.RestoreKeys(config.CopyUSB, s.root, stickPW, ids, nil, false)
	if r.Error != "" || len(r.Unprotect) != 1 {
		t.Fatalf("%+v", r)
	}
	t.Log(r.Message)
	s.says(r.Message, "Put back 2 files.", "“Recovery key” is marked “USB only”, as on the PC it is from, so no backup takes it online.")
	cfg, _ := s.saved()
	recovery := s.at("ben", "Documents", "keys", "recovery.key")
	if got := cfg.NeverOnline(); !slices.Equal(got, []string{recovery}) || s.read(recovery) == "" {
		t.Errorf("what must not go online is %q", got)
	}
	// The others are looked after as well now, as they are on a PC that sets its vault up.
	if cfg.Keys == nil || !slices.ContainsFunc(cfg.Keys.Items, func(it config.KeyItem) bool { return it.Path == s.at("ben", ".ssh") }) {
		t.Errorf("the vault that it began has %+v", cfg.Keys)
	}
	if !slices.ContainsFunc(cfg.Keys.Items, func(it config.KeyItem) bool {
		return it.Path == mine && it.Name == "Ops key" && it.Policy && !it.USBOnly
	}) ||
		len(cfg.Keys.Items) != 3 {
		t.Errorf("of the other key that came back it knows nothing: %+v", cfg.Keys.Items)
	}

	// The one that was asked about is asked for by the name it was given for that.
	if s.read(mine) == ops || r.Unprotect[0].Path != mine {
		t.Fatalf("it put %+v in the place of the one with a password", r.Unprotect[0])
	}
	if r = s.RestoreKeys(config.CopyUSB, s.root, stickPW, []string{r.Unprotect[0].ID}, nil, true); r.Error != "" || s.read(mine) != ops {
		t.Errorf("putting it back anyway: %+v", r)
	}
}

// Windows does not open a password any more once somebody else has reset its own, and says no
// more than that. It was taken for one that is there, by everything that asks for one that
// is not; and one of them stopped every copy of the keys.
func TestAPasswordThatWindowsDoesNotOpen(t *testing.T) {
	s := newStick(t)
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("ann's"))
	repos := []config.Repo{{Name: "NAS", URL: s.at("ann", "nas"), Backend: "local", Secret: "repo-nas"},
		{Name: "Box", URL: s.at("ann", "box"), Backend: "local", Secret: "repo-box"},
		{Name: "Cloud", URL: "s3:https://s3.example/ann", Backend: "s3", Secret: "repo-cloud", Account: "KEYID"}}
	s.pc("ann", "PC", func(c *config.Config) {
		c.Repos = repos
		c.Keys = &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{{ID: "ssh", Name: "SSH keys", Path: s.at("ann", ".ssh")}}}
	})
	cfg, store := s.saved()
	account := repos[2].AccountSecret()
	right := map[string]string{"repo-nas": "of the NAS", "repo-box": "of the box", "repo-cloud": "of the cloud", account: "of the account"}
	seal := func(names ...string) { // the file is as it was, and as old
		t.Helper()
		for _, name := range names {
			path := filepath.Join(store.Dir, name+".dpapi")
			was, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			s.file(path, "sealed by somebody else")
			if err := os.Chtimes(path, was.ModTime(), was.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, pw := range right {
		s.password(name, pw)
	}
	for _, name := range []string{"NAS", "Box"} {
		repo, err := openRepo(cfg, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Init(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	// A first copy goes without it, and says so.
	seal("repo-box")
	msg := s.copy()
	s.says(msg, "The passwords of your storage are on it too.", "Not on it: the password of “Box”, which Windows does not open any more. "+
		"Type it again in Settings, from the recovery sheet, and copy to this stick once more.")
	needs := func() map[string]string {
		out := map[string]string{}
		for _, m := range s.Maintenance() {
			out[m.Repo] = m.Needs
		}
		return out
	}
	if got := needs(); got["Box"] != "password" || got["NAS"] != "" {
		t.Errorf("it lacks %v", got)
	}
	if msg := s.SetRepoPassword("Box", "of something else"); !strings.Contains(msg, "does not open Box") {
		t.Errorf("a wrong one: %q", msg)
	}
	if msg := s.SetRepoPassword("Box", right["repo-box"]); msg != "" || needs()["Box"] != "" {
		t.Errorf("typed again it still lacks %v: %s", needs(), msg)
	}

	// A later one has it from the copy before, whichever half of it is lost.
	if msg := s.copy(); strings.Contains(msg, "Windows") {
		t.Errorf("with all of them there: %s", msg)
	}
	seal("repo-box", account)
	if err := store.Delete("repo-nas"); err != nil {
		t.Fatal(err)
	}
	for range 2 { // from the one that had them, and from one that had them from it
		msg = s.copy()
		s.says(msg, "The passwords of “NAS”, “Box” and “Cloud” on it are the ones that the stick had before:")
		if strings.Contains(msg, "Not on it") {
			t.Errorf("it says that some are not: %s", msg)
		}
	}
	if got := s.KeysSummary(); slices.ContainsFunc(got.Summary, func(s string) bool { return strings.Contains(s, "password") }) {
		t.Errorf("a new copy would not help, and it is asked for all the same: %q", got.Summary)
	}
	r := s.RestoreKeys(config.CopyUSB, s.root, stickPW, nil, []string{""}, false)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	s.says(r.Message, "Stored the passwords of “Box”, “Cloud” and “NAS”.")
	for name, want := range right {
		if got, err := store.Get(name); err != nil || got != want {
			t.Errorf("%s is %q, want %q: %v", name, got, want, err)
		}
	}
}

// Whoever backs up to a drive or a NAS has no key of their own, and no less to lose with the
// PC. Copying was refused to them, and asked of them on Home for as long as they had Spareshelf.
func TestAStickForSomebodyWithoutAKey(t *testing.T) {
	s := newStick(t)
	s.file(s.at("ann", ".ssh", "known_hosts"), "nas ssh-ed25519 AAAA")
	s.pc("ann", "PC", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "nas"), Backend: "local", Secret: "repo-nas"}}
	})
	s.password("repo-nas", "of the NAS")
	if got := s.KeysSummary(); len(got.Summary) > 0 {
		t.Errorf("somebody without a key is told about theirs: %q", got.Summary)
	}
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if v := s.Keys(); len(v.Items) > 0 || len(v.Summary) != 1 {
		t.Errorf("the vault begins with %+v and says %q", v.Items, v.Summary)
	}
	msg := s.copy()
	t.Log(msg)
	s.says(msg, "Copied the passwords of your storage and Spareshelf's settings to KEYS (", ") and read them back: identical to this PC.")
	if got := s.KeysSummary(); len(got.Summary) > 0 {
		t.Errorf("with a copy of all there is: %q", got.Summary)
	}
	if r := s.CheckKeyStick(stickSerial, stickPW); r.Error != "" {
		t.Error(r.Error)
	} else {
		t.Log(r.Message)
	}

	become(t, s.at("ben"))
	r := s.SetUpFromStick(s.root, stickPW, "PC", setupReplaces)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	if s.opens("NAS") != "of the NAS" || strings.Contains(r.Message, "key") {
		t.Errorf("it says %q", r.Message)
	}
}

// What the old PC stored is under its user's folders. Files and Restore put it there again,
// also where the new PC's user has another name: all of it was fetched, and then Windows
// refused the folder. What the old PC had archived is nowhere else.
func TestWhatTheOldPCStoredComesBackIntoTheNewUsersFolders(t *testing.T) {
	s := newStick(t)
	newRunner(t)
	onAnotherDrive(t)
	ownFiles(t, s.App)
	s.pc("ann", "OLD-PC", func(c *config.Config) {
		c.Sources = nil
		for _, name := range []string{"Photos", "Letters"} {
			c.Sources = append(c.Sources, config.Source{ID: config.NewID("src", name), Name: name, Kind: config.KindFolder,
				Category: c.Categories[0].ID, Paths: []string{s.at("ann", name)}, Schedule: config.ScheduleManual, Enabled: true})
		}
	})
	given(t, s.App, "NAS", filepath.Join(t.TempDir(), "nas"))
	putFile(t, s.at("ann", "Photos"), `2019\sea.jpg`, 3000)
	putFile(t, s.at("ann", "Letters"), `old\a.txt`, 100)
	putFile(t, s.at("ann", "Letters"), "b.txt", 200)
	letters, photos := backUp(t, s.App, "Letters"), configIDFor(t, s.App, "Photos")
	moveAway(t, s.App, photos)
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	s.copy()
	if err := os.RemoveAll(s.at("ann")); err != nil {
		t.Fatal(err)
	}

	const newest = ""
	all := []string{""}
	for _, user := range []string{"ben", "carl"} {
		become(t, s.at(user))
		ownFiles(t, s.App)
		if r := s.SetUpFromStick(s.root, stickPW, "OLD-PC", setupReplaces); r.Error != "" {
			t.Fatal(r.Error)
		} else if !slices.Equal(r.Missing, []string{"Letters"}) {
			t.Errorf("%s is told that these are not here yet: %q", user, r.Missing)
		}
		listNow(t)
		check := func(id string) RestoreCheck {
			t.Helper()
			key := sourceKey("NAS", id)
			g := files.group(key)
			if g == nil {
				t.Fatalf("there is no %s in %+v", key, files.snapshotGroups())
			}
			for newest := g.latest(); files.index(newest.ID) == nil; files.run(files.next()) {
				files.request(g, newest, false)
			}
			c := s.FilesRestoreCheck(key, newest, all)
			if where := s.at(user, strings.TrimPrefix(id, "src-")); c.Error != "" || !c.Known ||
				len(c.Where) != 1 || !strings.EqualFold(c.Where[0], where) {
				t.Errorf("%s: it goes back to %q, not %s: %+v", user, c.Where, where, c)
			}
			return c
		}
		put := func(id string) {
			t.Helper()
			if msg := s.FilesPutBack(sourceKey("NAS", id), newest, all, "skip", 0); msg != "" {
				t.Fatal(msg)
			}
		}

		if user == "ben" {
			// Restore, before anybody has looked at what is stored: the storage is asked.
			files.mu.Lock()
			files.groups = nil
			clear(files.asked)
			files.mu.Unlock()
			if msg := s.StartRestoreSource(photos, "", "newer", 0); msg != "" {
				t.Fatal(msg)
			}
		} else {
			if c := check(photos); c.Missing != 1 || c.Archived != "Photos" || !c.Back {
				t.Errorf("before all of the archive is put back: %+v", c)
			}
			put(photos)
		}
		idle(t, runner)
		if j := runner.snapshot(); j.Failed || !fileThere(s.at(user, "Photos", "2019", "sea.jpg")) || sourceView(t, s.App, photos).Archived {
			t.Errorf("%s: failed %v, still archived %v, %q", user, j.Failed, sourceView(t, s.App, photos).Archived, j.Message)
		}

		listNow(t)
		if c := check(letters); c.Missing != 2 || c.Same != 0 {
			t.Errorf("%s has none of the letters yet: %+v", user, c)
		}
		put(letters)
		idle(t, runner)
		if c := check(letters); c.Same != 2 || c.Extra != 0 {
			t.Errorf("%s has all the letters: %+v", user, c)
		}
		old := s.at(user, "Letters", "old")
		if v := s.FileVersions(t.Context(), sourceKey("NAS", letters), newest, "old/a.txt"); v.Local != filepath.Join(old, "a.txt") || v.OnDisk != "matches" {
			t.Errorf("%s: a letter's versions: %+v", user, v)
		}
		// Skipping what is ticked there writes the path into a pattern.
		if a := s.AnalyseSource(t.Context(), letters); a.Basis != "backup" || len(a.Folders) != 1 || a.Folders[0].Path != old {
			t.Errorf("%s: what is in the folder: %+v", user, a)
		}
		if p := s.PreviewRemoteDelete(t.Context(), "source", letters, "NAS"); p.Error != "" || p.LastCopy {
			t.Errorf("%s has the letters, and their backups count as the only copy: %+v", user, p)
		}
	}
	if fileThere(s.at("ann")) {
		t.Error("something was put into the old user's folder")
	}
}

// A .ssh folder that is a link, to one that is kept with other settings or on another drive,
// was copied as the link: "1 key (0 files) … identical to this PC".
func TestAFolderOfKeysThatIsALink(t *testing.T) {
	s := newStick(t)
	link := func(at, to string) {
		t.Helper()
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v: %s", err, out)
		}
	}
	dots := t.TempDir()
	s.file(filepath.Join(dots, "ssh", "id_box"), sshKey("ann's"))
	s.file(filepath.Join(dots, "work", "id_work"), sshKey("ann's other"))
	link(filepath.Join(dots, "ssh", "work"), filepath.Join(dots, "work"))
	real := restic.FinalPath(filepath.Join(dots, "ssh"))
	s.pc("ann", "PC", func(c *config.Config) {})
	link(s.at("ann", ".ssh"), filepath.Join(dots, "ssh"))

	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	at := func() string {
		t.Helper()
		cfg, _ := s.saved()
		if len(cfg.Keys.Items) != 1 {
			t.Fatalf("the vault has %+v", cfg.Keys.Items)
		}
		return cfg.Keys.Items[0].Path
	}
	if at() != real {
		t.Errorf("a new vault looks after %s, want %s", at(), real)
	}
	// One that was set up before.
	if err := s.updateCfg(func(c *config.Config) error { c.Keys.Items[0].Path = s.at("ann", ".ssh"); return nil }); err != nil {
		t.Fatal(err)
	}
	if it := s.Keys().Items[0]; it.Files != 1 {
		t.Errorf("before the copy it has %d files", it.Files)
	}
	msg := s.copy()
	t.Log(msg)
	s.says(msg, "Copied 1 key (1 file) to KEYS (", " What "+filepath.Join(real, "work")+" leads to is not in it, because that is a link.")
	if at() != real {
		t.Errorf("after a copy it looks after %s, want %s", at(), real)
	}
	if it := s.Keys().Items[0]; it.State != vault.StateOK || it.USBCurrent != 1 {
		t.Errorf("it is copied, and says %+v", it)
	}
	// And the status of a folder that has been emptied is not that of one that is safe.
	if err := os.Remove(filepath.Join(real, "id_box")); err != nil {
		t.Fatal(err)
	}
	if it := s.Keys().Items[0]; it.State != vault.StateBad || it.OnPC {
		t.Errorf("with its key gone it says %+v", it)
	}
	if err := s.updateCfg(func(c *config.Config) error { return addKey(c, t.TempDir()) }); err == nil {
		t.Error("a folder with nothing in it was added as a key")
	}
}

// Two keys can have one name, such as two projects' "deploy.key". What was meant for the one
// was done to the other: with the second marked for sticks alone, it was the first that no
// backup took any more, and the second went online.
func TestTwoKeysOfOneName(t *testing.T) {
	home, a := newProfile(t), &App{}
	one, two := putFile(t, home, `shop\deploy.key`, 20), putFile(t, home, `blog\deploy.key`, 20)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{}
		for _, path := range []string{one, two} {
			if err := addKey(c, path); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	items := cfg.Keys.Items
	if len(items) != 2 || items[0].ID == items[1].ID || items[1].Name != "deploy.key (blog)" {
		t.Fatalf("they are %+v", items)
	}
	if msg := a.SetKeyUSBOnly(items[1].ID, true); msg != "" {
		t.Fatal(msg)
	}
	if cfg, err = config.Load(); err != nil || !slices.Equal(cfg.NeverOnline(), []string{two}) {
		t.Errorf("what must not go online is %q, want %q: %v", cfg.NeverOnline(), two, err)
	}
}
