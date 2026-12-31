package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// another is a second stick, which is plugged in until plug takes it out.
func (s *sharedStick) another(label, serial string) (root string, plug func(in bool)) {
	s.Helper()
	root = s.TempDir()
	here, drives, volume := true, listDrives, volumeOf
	volumeOf = func(path string) (string, string, error) {
		if config.Covers(root, path) {
			return label, serial, nil
		}
		return volume(path)
	}
	listDrives = func() []vault.Drive {
		out := drives()
		if here {
			out = append(out, vault.Drive{Root: root, Label: label, Serial: serial, Removable: true, HasVault: vault.HasUSBVault(root)})
		}
		return out
	}
	return root, func(in bool) { here = in }
}

// twoKeys has ann's PC look after a folder of keys and one that is kept on sticks alone, and
// the password of a storage, all of which go on the stick.
func (s *sharedStick) twoKeys() (recovery string) {
	s.Helper()
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("ann's"))
	recovery = s.file(s.at("ann", "keys", "recovery.key"), "the only one")
	s.pc("ann", "DESK", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "backups"), Backend: "local", Secret: "repo-nas"}}
		c.Keys = &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{
			{ID: "ssh", Name: "SSH keys", Path: s.at("ann", ".ssh")},
			{ID: "recovery", Name: "Recovery key", Path: recovery, USBOnly: true},
		}}
	})
	s.password("repo-nas", "ann's")
	s.copy()
	return recovery
}

func (s *sharedStick) off(id, root string) {
	s.Helper()
	if msg := s.RemoveKeyFromPC(id, root, stickPW); msg != "" {
		s.Fatal(msg)
	}
}

// sticks is those on the Keys page, by their serial.
func (s *sharedStick) sticks() map[string]StickView {
	out := map[string]StickView{}
	for _, v := range s.Keys().Sticks {
		out[v.Serial] = v
	}
	return out
}

// home is what Home says about the keys.
func (s *sharedStick) home() string { return strings.Join(s.KeysSummary().Summary, "\n") }

func (s *sharedStick) item(id string) vault.ItemStatus {
	s.Helper()
	for _, it := range s.Keys().Items {
		if it.ID == id {
			return it
		}
	}
	s.Fatalf("there is no key %s", id)
	return vault.ItemStatus{}
}

// largest is the largest file in a folder.
func largest(t *testing.T, dir string) (at string) {
	t.Helper()
	most := int64(-1)
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil && info.Size() > most {
			at, most = p, info.Size()
		}
		return nil
	}); err != nil || at == "" {
		t.Fatalf("no file in %s: %v", dir, err)
	}
	return at
}

// bens has ben's PC copy a key that is kept on sticks alone, and goes back to ann's.
func (s *sharedStick) bens() {
	s.Helper()
	s.file(s.at("ben", "box", "id_box"), sshKey("ben's"))
	s.pc("ben", "LAPTOP", func(c *config.Config) {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "box", Name: "Box key", Path: s.at("ben", "box", "id_box"), USBOnly: true}}}
	})
	s.copy()
	become(s.T, s.at("ann"))
}

// Two PCs copy to one stick, and what one of them is told to do with it concerns the other as
// well: the folder with both copies is deleted.
func TestAStickThatTwoPCsShare(t *testing.T) {
	s := newStick(t)
	s.twoKeys()
	s.bens()
	in := filepath.Join(s.root, vault.USBFolder)
	aside := filepath.Join(s.root, "aside")

	goBad(t, largest(t, filepath.Join(vault.USBRepo(s.root), "data")))
	r := s.CheckKeyStick(stickSerial, stickPW)
	t.Log(r.Error)
	s.says(r.Error, "“LAPTOP”", "goes with that folder")
	if !strings.Contains(r.Error, "the only place that has “Box key” of “LAPTOP”") && !strings.Contains(r.Error, "Look on “LAPTOP” first") {
		t.Error("nobody is told that a key of the other PC may be there alone")
	}
	if v := s.sticks()[stickSerial]; !slices.Equal(v.Others, []string{"LAPTOP"}) {
		t.Errorf("the page has %+v", v)
	}

	// Put aside and back again it is as damaged as before.
	for _, move := range [][2]string{{in, aside}, {aside, in}} {
		if err := os.Rename(move[0], move[1]); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{in: config.FaultGone, aside: config.FaultDamaged}[move[0]]
		if v := s.sticks()[stickSerial]; v.Fault != want {
			t.Errorf("moved to %s it is %q, want %q", filepath.Base(move[1]), v.Fault, want)
		}
	}

	// ben does as he was told, and has keys where ann's PC had some.
	if err := os.RemoveAll(in); err != nil {
		t.Fatal(err)
	}
	s.copy()
	if v := s.sticks()[stickSerial]; v.Fault != "" {
		t.Fatalf("copied to anew it is %+v", v)
	}
	if err := os.RemoveAll(in); err != nil {
		t.Fatal(err)
	}
	s.file(s.at("ben", ".ssh", "id_box"), sshKey("ben's"))
	s.pc("ben", "LAPTOP", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ben", "backups"), Backend: "local", Secret: "repo-nas"}}
		c.Keys = &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{{ID: "ssh", Name: "SSH keys", Path: s.at("ben", ".ssh")}}}
	})
	s.password("repo-nas", "ben's")
	s.copy()
	if err := os.RemoveAll(s.at("ben")); err != nil { // on ann's PC there is no such user
		t.Fatal(err)
	}
	become(t, s.at("ann"))
	if v := s.sticks()[stickSerial]; v.Fault != config.FaultGone {
		t.Errorf("another PC made the vault anew, and it is %+v", v)
	}
	if r := s.CheckKeyStick(stickSerial, stickPW); !r.Faulty {
		t.Errorf("ann's check of what ben copied: %+v", r)
	}

	// A copy that was made before it was noted which vault it is in.
	if err := s.updateCfg(func(c *config.Config) error {
		c.Keys.Copies[0].Vault, c.Keys.Copies[0].Fault = nil, ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r := s.CheckKeyStick(stickSerial, stickPW); !r.Faulty || !strings.Contains(r.Error, "SSH keys") || !strings.Contains(r.Error, "the passwords of your storage") {
		t.Errorf("without knowing which vault it was: %+v", r)
	}

	// ann copies to ben's vault, which counts from then on.
	s.copy()
	if v := s.sticks()[stickSerial]; v.Fault != "" || !v.Passwords || !slices.Equal(v.Others, []string{"LAPTOP"}) {
		t.Errorf("after a copy of her own: %+v", v)
	}
}

// The check says what is not on a stick any more, and the page goes by that afterwards.
func TestAStickWithoutThePasswords(t *testing.T) {
	s := newStick(t)
	s.twoKeys()
	cfg, _ := s.saved()
	at := vault.USBRepo(s.root)
	snaps, err := vaultRepo(cfg, at, stickPW, false).Snapshots(t.Context(), vault.TagPasswords)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("%d, %v", len(snaps), err)
	}
	for _, snap := range snaps {
		if err := os.Remove(filepath.Join(at, "snapshots", snap.ID)); err != nil {
			t.Fatal(err)
		}
	}
	r := s.CheckKeyStick(stickSerial, stickPW)
	s.says(r.Error, "the passwords of your storage", "not on it any more")
	if v := s.sticks()[stickSerial]; !r.Faulty || v.Passwords || v.Items != 2 {
		t.Errorf("%+v, and the stick is %+v", r, v)
	}
	s.says(s.home(), "The passwords of your storage have no USB copy.")
}

// Storage that comes from another PC's copy has no recovery sheet on this one.
func TestASheetThatIsOnTheOtherPC(t *testing.T) {
	s := newStick(t)
	s.file(s.at("ann", ".ssh", "id_box"), sshKey("ann's"))
	s.pc("ann", "DESK", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "backups"), Backend: "local", Secret: "repo-nas", SheetAmiss: config.SheetHere}}
		c.Keys = &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{{ID: "ssh", Name: "SSH keys", Path: s.at("ann", ".ssh")}}}
	})
	s.password("repo-nas", "ann's")
	s.copy()
	s.pc("ben", "LAPTOP", func(c *config.Config) { c.Repos = nil })
	if r := s.RestoreKeys(config.CopyUSB, s.root, stickPW, nil, []string{"DESK"}, false); r.Error != "" {
		t.Fatal(r.Error)
	}
	cfg, _ := s.saved()
	if r, ok := cfg.Repo("NAS"); !ok || !r.SheetDue || r.SheetAmiss != "" {
		t.Errorf("the storage is %+v", cfg.Repos)
	}
}

// A stick that did not pass its check went on counting as a safe copy, and the advice was to
// copy to it again. That fails every time: restic takes what is damaged for stored.
func TestAStickThatIsDamagedStopsCounting(t *testing.T) {
	s := newStick(t)
	s.twoKeys()
	s.off("recovery", s.root)
	if st := s.KeysSummary(); st.State != vault.StateOK {
		t.Fatalf("before anything is wrong: %q", st.Summary)
	}

	// That a password is another one says nothing about what is on it.
	if r := s.CheckKeyStick(stickSerial, "another password"); r.Faulty || !strings.Contains(r.Error, "does not open KEYS") ||
		s.sticks()[stickSerial].Fault != "" {
		t.Errorf("with a wrong password: %+v, and the stick is %+v", r, s.sticks())
	}
	if r := s.CheckKeyStick(stickSerial, stickPW); r.Error != "" {
		t.Fatal(r.Error)
	}

	goBad(t, largest(t, filepath.Join(vault.USBRepo(s.root), "data")))
	put := "delete its “Spareshelf Keys” folder and copy to it again"
	r := s.CheckKeyStick(stickSerial, stickPW)
	t.Log(r.Error)
	s.says(r.Error, "Some of what is stored on KEYS", "Nothing else has “Recovery key”", put)
	v := s.sticks()[stickSerial]
	if !r.Faulty || v.Fault != config.FaultDamaged || !slices.Equal(v.Lost, []string{"Recovery key"}) || !slices.Equal(v.Bare, []string{"SSH keys"}) || !v.LastPasswords {
		t.Errorf("after a check that found damage: %+v, and the stick is %+v", r, v)
	}
	t.Log(s.home())
	s.says(s.home(), "Missing from this PC: Recovery key.", "The copy on KEYS", "is damaged", "Need a USB copy: SSH keys.",
		"The passwords of your storage have no USB copy.")
	if is := s.item("recovery"); is.State != vault.StateBad || !strings.Contains(strings.Join(is.Problems, " "), "what holds a copy of it is damaged") {
		t.Errorf("the key that only it has: %+v", is)
	}
	if msg := s.RemoveKey("recovery"); msg == "" {
		t.Error("a USB-only key that may still come back from there went off the list")
	}
	r = s.CopyKeysToUSB(s.root, stickPW, stickPW)
	if s.says(r.Error, put); !r.Faulty {
		t.Errorf("copying to it again: %+v", r)
	}

	// The folder goes, as it was told to.
	if err := os.RemoveAll(filepath.Join(s.root, vault.USBFolder)); err != nil {
		t.Fatal(err)
	}
	if v := s.sticks()[stickSerial]; v.Fault != config.FaultGone || len(v.Lost)+len(v.Bare) > 0 || v.LastPasswords {
		t.Errorf("without its folder it is %+v", v)
	}
	s.says(s.home(), "KEYS", "had a copy, and has none any more.")
	if r := s.CheckKeyStick(stickSerial, ""); !r.Faulty || !strings.Contains(r.Error, "there is no copy on KEYS") {
		t.Errorf("checking a stick without a copy: %+v", r)
	}
	if r := s.CopyKeysToUSB(s.root, stickPW, ""); !r.NeedConfirm {
		t.Errorf("a new copy begins with a password that is typed twice: %+v", r)
	}
	s.copy()
	if v := s.sticks()[stickSerial]; v.Fault != "" || v.Items != 1 {
		t.Errorf("copied to again it is %+v", v)
	}
	if is := s.item("recovery"); is.Guarded || is.State != vault.StateBad || !strings.Contains(strings.Join(is.Problems, " "), "there is no copy of it") {
		t.Errorf("the key that is nowhere any more: %+v", is)
	}
	if msg := s.RemoveKey("recovery"); msg != "" {
		t.Errorf("it stays on the list for good: %s", msg)
	}
	if st := s.KeysSummary(); st.State != vault.StateOK {
		t.Errorf("in the end: %q", st.Summary)
	}

	// Without the file that opens the rest, it asked for a new password, twice, and failed.
	if err := os.Remove(filepath.Join(vault.USBRepo(s.root), "config")); err != nil {
		t.Fatal(err)
	}
	if v := s.sticks()[stickSerial]; v.Fault != config.FaultDamaged {
		t.Errorf("with a part of its copy missing it is %+v", v)
	}
	r = s.CopyKeysToUSB(s.root, stickPW, "")
	if s.says(r.Error, put); !r.Faulty || r.NeedConfirm {
		t.Errorf("copying to it: %+v", r)
	}
}

// One damaged key on the stick had a new PC get nothing at all from it, neither the other keys
// nor the settings nor the passwords.
func TestADamagedStickGivesWhatElseIsOnIt(t *testing.T) {
	s := newStick(t)
	was := map[string]string{}
	s.pc("ann", "DESK", func(c *config.Config) {
		c.Repos = []config.Repo{{Name: "NAS", URL: s.at("ann", "backups"), Backend: "local", Secret: "repo-nas"}}
		c.Keys = &config.KeyVault{RepoPasswords: true}
		for _, id := range []string{"one", "two", "three"} {
			path := s.at("ann", "keys", id+".key")
			putNoise(t, filepath.Dir(path), id+".key", 5000)
			was[id] = s.read(path)
			c.Keys.Items = append(c.Keys.Items, config.KeyItem{ID: id, Name: "Key " + id, Path: path, USBOnly: true})
		}
	})
	s.password("repo-nas", "ann's")
	s.copy()
	goBad(t, largest(t, filepath.Join(vault.USBRepo(s.root), "data")))

	msg := s.RemoveKeyFromPC("one", s.root, stickPW)
	s.says(msg, "Some of what is stored on KEYS", "delete its “Spareshelf Keys” folder")
	if s.read(s.at("ann", "keys", "one.key")) != was["one"] || s.sticks()[stickSerial].Fault != config.FaultDamaged {
		t.Errorf("a key was to go off this PC for a stick that is damaged: %s, %+v", msg, s.sticks())
	}

	become(t, s.at("ben"))
	r := s.SetUpFromStick(s.root, stickPW, "DESK", setupReplaces)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	bad := ""
	for id, text := range was {
		switch got := s.read(s.at("ben", "keys", id+".key")); {
		case got == "" && bad == "":
			bad = id
		case got != text:
			t.Errorf("%s came back as %d bytes", id, len(got))
		}
	}
	s.says(r.Message, "Put back 2 key files.", "Not put back: "+s.at("ben", "keys", bad+".key")+". What is stored of that is damaged, so only another copy can bring it back.")
	if strings.Contains(r.Message, "Once that is put right") {
		t.Error("nothing on this PC puts that right")
	}
	if s.opens("NAS") != "ann's" {
		t.Error("the password did not come over")
	}
	s.says(s.home(), "Missing from this PC: Key "+bad+".", "The copy on KEYS", "is damaged")

	c := s.KeyCopyContents(config.CopyUSB, s.root, stickPW)
	var ids []string
	for _, g := range c.Groups {
		if ids = append(ids, g.ID); g.Damaged != 0 != (g.Name == "Key "+bad) {
			t.Errorf("the list has %+v", g)
		}
	}
	if c.Error != "" || len(ids) != 3 {
		t.Fatalf("the stick has %+v", c)
	}
	if r := s.RestoreKeys(config.CopyUSB, s.root, stickPW, ids, nil, false); r.Error != "" || !r.Partly ||
		!strings.Contains(r.Message, "2 files are here already") || !strings.Contains(r.Message, "Not put back") {
		t.Errorf("restoring all of them: %+v", r)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return strings.HasSuffix(id, bad+".key") })
	if r := s.RestoreKeys(config.CopyUSB, s.root, stickPW, ids, nil, false); r.Error != "" || r.Partly {
		t.Errorf("restoring the sound ones: %+v", r)
	}

	// Whoever only looks at what is on it has found that out as well.
	if err := s.updateCfg(func(c *config.Config) error { c.Keys.SetFault(config.CopyUSB, stickSerial, ""); return nil }); err != nil {
		t.Fatal(err)
	}
	if s.KeyCopyContents(config.CopyUSB, s.root, stickPW); s.sticks()[stickSerial].Fault != config.FaultDamaged {
		t.Errorf("after a look at it the stick is %+v", s.sticks()[stickSerial])
	}
}

// A stick that is lost, broken or formatted could not be taken off the list, and counted as a
// safe copy for good.
func TestAStickThatIsLostIsTakenOffTheList(t *testing.T) {
	s := newStick(t)
	s.twoKeys()
	second, plug := s.another("SPARE", "2222-2222")
	if r := s.CopyKeysToUSB(second, stickPW, stickPW); r.Error != "" {
		t.Fatal(r.Error)
	}
	s.off("recovery", second)
	for serial, v := range s.sticks() {
		if len(v.Lost)+len(v.Bare) > 0 || v.LastPasswords {
			t.Errorf("%s is said to be the last to have something, and there are two: %+v", serial, v)
		}
	}
	if msg := s.ForgetKeyStick("0000-0000"); msg == "" {
		t.Error("a stick that nobody knows was forgotten")
	}

	if msg := s.ForgetKeyStick(stickSerial); msg != "" {
		t.Fatal(msg)
	}
	left := s.sticks()
	if v := left["2222-2222"]; len(left) != 1 || !slices.Equal(v.Lost, []string{"Recovery key"}) || !slices.Equal(v.Bare, []string{"SSH keys"}) || !v.LastPasswords {
		t.Errorf("after one is forgotten there are %+v", left)
	}
	if st := s.KeysSummary(); st.State != vault.StateOK {
		t.Errorf("the other one has everything: %q", st.Summary)
	}
	plug(false)
	if msg := s.ForgetKeyStick("2222-2222"); msg != "" {
		t.Fatal(msg)
	}
	s.says(s.home(), "Missing from this PC: Recovery key.", "Need a USB copy: SSH keys.", "The passwords of your storage have no USB copy.")

	// It turns up again. What it has that this PC has not counts again with the next copy.
	plug(true)
	if r := s.CopyKeysToUSB(second, stickPW, ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	if v := s.sticks()["2222-2222"]; v.Items != 2 {
		t.Errorf("it is back as %+v", v)
	}
	if st := s.KeysSummary(); st.State != vault.StateOK {
		t.Errorf("with the one that turned up: %q", st.Summary)
	}

	// Somebody moves its folder out of the way for a while.
	at := filepath.Join(second, vault.USBFolder)
	if err := os.Rename(at, at+" away"); err != nil {
		t.Fatal(err)
	}
	if v := s.sticks()["2222-2222"]; v.Fault != config.FaultGone {
		t.Errorf("with its folder moved it is %+v", v)
	}
	if err := os.Rename(at+" away", at); err != nil {
		t.Fatal(err)
	}
	if v := s.sticks()["2222-2222"]; v.Fault != "" || v.Items != 2 {
		t.Errorf("with its folder back it is %+v", v)
	}
}

// Every copy to a stick went on record as having the keys that only the stick has, with the
// date of that day. Nobody had looked whether they were still there.
func TestAKeyThatIsNotOnItsStickAnyMore(t *testing.T) {
	for name, find := range map[string]func(s *sharedStick) string{
		"a check finds out": func(s *sharedStick) string {
			r := s.CheckKeyStick(stickSerial, stickPW)
			if !r.Faulty {
				s.Errorf("it passed: %+v", r)
			}
			s.says(r.Error, "KEYS", "can be read, but “Recovery key” is not on it any more", "Spareshelf knows of no other copy.")
			return r.Error
		},
		"the next copy finds out": func(s *sharedStick) string {
			said := s.copy()
			s.says(said, "The stick had a copy of “Recovery key” before, and has none any more.")
			return said
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStick(t)
			recovery := s.twoKeys()
			s.off("recovery", s.root)
			s.copy()
			if v := s.sticks()[stickSerial]; v.Items != 2 {
				t.Fatalf("a copy without it forgot the key that is there: %+v", v)
			}
			cfg, _ := s.saved()
			if _, err := vault.Purge(t.Context(), vaultRepo(cfg, vault.USBRepo(s.root), stickPW, false), []string{recovery}); err != nil {
				t.Fatal(err)
			}
			t.Log(find(s))
			if v := s.sticks()[stickSerial]; v.Items != 1 || v.Fault != "" || !v.Passwords {
				t.Errorf("the stick is %+v", v)
			}
			if is := s.item("recovery"); is.State != vault.StateBad || is.USBCurrent != 0 {
				t.Errorf("the key is %+v", is)
			}
		})
	}
}

// The key of a server that was added after the vault was set up was on no stick, and the Keys
// page said that all were safe. One that was marked USB only it offered to take off the PC, and
// every backup to that server would have failed.
func TestAKeyThatStorageSignsInWithIsLookedAfter(t *testing.T) {
	s := newStick(t)
	key, upkeep := s.at("ann", "server", "spareshelf_ed25519"), s.at("ann", "server", "cleanups")
	server := config.Repo{Name: "server", URL: "sftp://ann@127.0.0.1:1/backups", Backend: "sftp", Secret: "repo-server",
		Options: []string{`sftp.args=-o BatchMode=yes -o IdentitiesOnly=yes -i "` + key + `"`}}
	with := func(items ...config.KeyItem) func(c *config.Config) {
		return func(c *config.Config) {
			c.Repos = []config.Repo{server}
			c.Keys = &config.KeyVault{Items: items}
		}
	}
	loose := func() (paths []string) {
		for _, k := range s.KeysSummary().Loose {
			paths = append(paths, k.Path)
		}
		return paths
	}

	s.file(key, sshKey("ann's"))
	s.file(upkeep, sshKey("ann's for cleanups"))
	s.pc("ann", "DESK", with(config.KeyItem{ID: "server", Name: "server", Path: filepath.Dir(key)}))
	if got := loose(); len(got) > 0 {
		t.Errorf("the folder is looked after, and it says that %q are not", got)
	}
	s.pc("ann", "DESK", with())
	if got := loose(); !slices.Equal(got, []string{key}) {
		t.Errorf("no copy has the server's key, and it names %q", got)
	}
	s.says(s.home(), "The key for “server” has no copy")
	if msg := s.LookAfterKey(upkeep); msg == "" {
		t.Error("it looks after a key that nothing signs in with, by a call that is for the others")
	}
	if msg := s.LookAfterKey(key); msg != "" {
		t.Fatal(msg)
	}
	if got := loose(); len(got) > 0 {
		t.Errorf("it is looked after, and it still names %q", got)
	}
	s.pc("ann", "DESK", func(c *config.Config) { with()(c); c.Settings.MaintenanceKey = upkeep })
	if got := loose(); !slices.Equal(got, []string{key, upkeep}) {
		t.Errorf("with one for cleanups it names %q", got)
	}
	s.pc("ann", "DESK", func(c *config.Config) { with()(c); c.Keys = nil })
	if st := s.KeysSummary(); st.State != vault.StateWarn {
		t.Errorf("somebody with a server and no vault is told nothing: %+v", st)
	}
	if msg := s.LookAfterKey(key); msg != "set up the key vault first" {
		t.Errorf("without a vault it says %q", msg)
	}
	if msg := s.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if got := loose(); len(got) > 0 {
		t.Errorf("a vault that is set up leaves out %q", got)
	}

	id := s.Keys().Items[0].ID
	if msg := s.SetKeyUSBOnly(id, true); msg != "" {
		t.Fatal(msg)
	}
	r := s.CopyKeysToUSB(s.root, stickPW, stickPW)
	if r.Error != "" || len(r.Removable) > 0 {
		t.Errorf("after the copy: %+v", r)
	}
	if is := s.item(id); is.Removable || is.State != vault.StateOK || !strings.Contains(strings.Join(is.Problems, " "), "signs in with it for “server”") {
		t.Errorf("the key is %+v", is)
	}
	if msg := s.RemoveKeyFromPC(id, s.root, stickPW); !strings.Contains(msg, "Spareshelf signs in with it for “server”") || s.read(key) == "" {
		t.Errorf("taking it off this PC says %q, and the key is %q", msg, s.read(key))
	}
}

// The logins of spaces that were given to others are on no stick. Nothing said so to whoever
// had set a new PC up from one, before the friend's space was to be looked into.
func TestASetUpNamesTheSpacesThatItHasNoLoginFor(t *testing.T) {
	s := newStick(t)
	s.pc("ann", "OLD-PC", func(c *config.Config) {
		c.Keys = &config.KeyVault{}
		c.Spaces = []config.Space{
			{To: "Sam", From: "Ann", Repo: "server", URL: "s3:https://127.0.0.1:1/sam", LimitBytes: 1 << 30},
			{To: "Kim", From: "Ann", Repo: "NAS", URL: s.at("nas", "kim"), LimitBytes: 1 << 30},
		}
	})
	s.copy()
	become(t, s.at("ann-new"))
	r := s.SetUpFromStick(s.root, stickPW, "OLD-PC", setupReplaces)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	s.says(r.Message, "The login of Sam's space is not on the stick", "that Sam signs in with")
	if strings.Contains(r.Message, "Kim") {
		t.Error("one on a NAS needs no login")
	}
}

// The page on a stick named keys that were not on it, and copies that had gone, and had the
// date of a copy that failed.
func TestThePageOnAStickGoesByWhatIsOnIt(t *testing.T) {
	s := newStick(t)
	ops, recovery := s.at("ann", "keys", "ops.key"), s.at("ann", "keys", "recovery.key")
	newPolicyKey(t, ops)
	newPolicyKey(t, recovery)
	s.pc("ann", "DESK", func(c *config.Config) {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{
			{ID: "ops", Name: "Ops key", Path: ops, Policy: true},
			{ID: "recovery", Name: "Recovery key", Path: recovery, Policy: true, USBOnly: true},
			{ID: "never", Name: "A key of another drive", Path: s.at("ann", "gone", "never.key")},
		}}
	})
	page := func() string { return s.read(filepath.Join(s.root, vault.USBFolder, "HOW TO RESTORE.txt")) }
	// sound has every ID on the page be one of a copy that the stick has.
	sound := func(when string) {
		t.Helper()
		cfg, _ := s.saved()
		snaps, err := vaultRepo(cfg, vault.USBRepo(s.root), stickPW, false).Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for word := range strings.FieldsSeq(page()) {
			id, _, _ := strings.Cut(strings.Trim(word, `"`), ":")
			if len(id) != 8 || strings.Trim(id, "0123456789abcdef") != "" {
				continue
			}
			n++
			if !slices.ContainsFunc(snaps, func(s restic.Snapshot) bool { return strings.HasPrefix(s.ID, id) }) {
				t.Errorf("%s, the page names the copy %s, which is not there", when, id)
			}
		}
		if n < 2 {
			t.Errorf("%s, the page names %d copies:\n%s", when, n, page())
		}
	}

	s.copy()
	s.says(page(), "Ops key", "Recovery key")
	if strings.Contains(page(), "A key of another drive") {
		t.Error("the page has a key that is not on the stick")
	}
	sound("after the first copy")
	was := page()
	if r := s.CopyKeysToUSB(s.root, "another password", ""); r.Error == "" || page() != was {
		t.Errorf("a copy that failed changed the page: %+v", r)
	}

	s.off("recovery", s.root)
	const own = "the key's own password"
	if r := s.ProtectKey("ops", own, own, stickPW); r.Error != "" {
		t.Fatal(r.Error)
	}
	sound("with a password on the key")
	s.says(page(), "Ops key", "Recovery key")
	if r := s.RemoveOldKeyCopies("ops", config.CopyUSB, stickSerial, own, stickPW); r.Error != "" || r.Removed == 0 {
		t.Fatalf("%+v", r)
	}
	if page() == was {
		t.Error("the copies it went through have other IDs now, and the page is as it was")
	}
	sound("with the old copies gone")
	s.says(page(), "Ops key", "Recovery key")
}
