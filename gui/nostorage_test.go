package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// A new install has nowhere to put a backup, and every part of Spareshelf that
// says how things stand has to say so. None of them may take the folders it
// cannot back up for folders with nothing to do.
func TestAPCWithNoStorageSaysSoEverywhere(t *testing.T) {
	home := newProfile(t)
	j := newRunner(t)
	a := &App{}
	// Two of the folders a new install starts with; its Pictures are elsewhere.
	putFile(t, filepath.Join(home, "Documents"), "a.txt", 10)
	putFile(t, filepath.Join(home, "Desktop"), "b.txt", 10)
	putFile(t, filepath.Join(home, "Work"), "c.txt", 10)
	putFile(t, filepath.Join(home, "Films"), "d.mp4", 10)
	missing := config.ErrNoStorage.Error()

	if s := a.Setup(); s == nil || !s.NoStorage || len(s.Repos) != 0 || !slices.Equal(s.Folders, []string{"Documents", "Desktop"}) {
		t.Fatalf("the checklist of a new install: %+v", s)
	}

	// Folders can be chosen before there is anywhere for them to go. They are
	// added, and what is said about it is not that they are being backed up.
	for _, add := range []func() string{
		func() string {
			return a.AddFolder(filepath.Join(home, "Work"), FolderChoices{Category: "documents", Schedule: "1h"})
		},
		func() string {
			return a.AddFolderAndFree(filepath.Join(home, "Films"), FolderChoices{Category: "documents", Schedule: "1h"}, nil)
		},
	} {
		if msg := add(); !strings.HasPrefix(msg, "Added, but") || !strings.Contains(msg, missing) {
			t.Errorf("adding a folder says %q", msg)
		}
	}
	work := configIDFor(t, a, "Work")

	for what, msg := range map[string]string{
		"Back up":            a.StartBackup(work),
		"Back up what's due": a.RunDueNow(),
		"Free up space":      a.StartArchiveSource(work, nil),
	} {
		if !strings.Contains(msg, missing) {
			t.Errorf("%s says %q", what, msg)
		}
	}
	if j.busy() {
		t.Errorf("something was started: %+v", j.snapshot())
	}

	// The list of folders: every one behind, and none about to be backed up.
	v := a.Sources()
	if !v.NoStorage || len(v.Sources) != 5 {
		t.Fatalf("the list of folders: no storage %v, %d folders", v.NoStorage, len(v.Sources))
	}
	for _, s := range v.Sources {
		if !s.Overdue || s.NextRun != "" || s.DueNow || s.CanDelete || s.CanArchive || !strings.Contains(s.Blocker, missing) {
			t.Errorf("%s: overdue %v, next %q, due %v, can delete %v, can archive %v, %q",
				s.Name, s.Overdue, s.NextRun, s.DueNow, s.CanDelete, s.CanArchive, s.Blocker)
		}
		if s.Missing != (s.Name == "Pictures") {
			t.Errorf("%s: missing %v", s.Name, s.Missing)
		}
	}
	d := a.buildDashboard(true)
	if !d.NoStorage || d.ProtectedCount != 0 || d.OverdueCount != 5 {
		t.Errorf("Home: no storage %v, %d protected, %d overdue", d.NoStorage, d.ProtectedCount, d.OverdueCount)
	}
	if v := a.Settings(); !v.NoStorage || v.NeedsMaintenanceKey || len(v.Storage) != 0 {
		t.Errorf("Settings: no storage %v, asks for a maintenance key %v, lists %+v", v.NoStorage, v.NeedsMaintenanceKey, v.Storage)
	}

	// Nothing is stored, so that a prune would remove nothing is known without
	// reading any storage.
	if p := a.PreviewSourcePriority(work, "bulk"); !p.Known || p.Removes != 0 || !slices.Equal(p.Fewer, []string{"Work"}) {
		t.Errorf("before Work is made bulk: %+v", p)
	}

	// The schedule is held, and gives the reason. Its folders would otherwise
	// be left out of it, and nothing due reads as all of them up to date.
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	s.step(time.Now())
	if st := s.status; !st.Holding || st.Reason != missing || st.DueCount != 5 || st.NextRun != "" {
		t.Errorf("the schedule: %+v", st)
	}

	// Nobody is alerted about a PC they are still setting up, though the tray
	// does not call it healthy meanwhile. After two hours it is one problem,
	// not one for every folder.
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	h := &heartbeat{app: a, started: time.Now()}
	res, msg, failing := h.assessNow(cfg)
	if res != health.Wait || len(failing) != 1 || !failing[0].waits {
		t.Errorf("just installed: %s %q %+v", resultName(res), msg, failing)
	}
	if healthy, why := trayVerdict(cfg, res, failing); healthy || why != missing {
		t.Errorf("the tray, just installed: healthy %v, %q", healthy, why)
	}
	h.started = time.Now().Add(-3 * time.Hour)
	res, msg, failing = h.assessNow(cfg)
	if res != health.Fail || len(failing) != 1 || failing[0].id != noStorageID || !strings.HasPrefix(msg, "5 of 5 ") {
		t.Errorf("three hours later: %s %q %+v", resultName(res), msg, failing)
	}
}

// Storage of a kind the page for adding it does not know, such as restic's own
// server, is written into the settings file. Its name and its address have to be
// enough.
func TestStorageWrittenIntoTheSettingsFileWorks(t *testing.T) {
	bin := installedRestic(t)
	home := newProfile(t)
	j := newRunner(t)
	a := &App{}
	docs := filepath.Join(home, "Documents")
	putFile(t, docs, "letter.txt", 100)
	for _, name := range []string{"Desktop", "Pictures"} {
		putFile(t, filepath.Join(home, name), "a.txt", 10)
	}
	if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = bin; return nil }); err != nil {
		t.Fatal(err)
	}

	file, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "My backups")
	const none = `"repos": []`
	if !strings.Contains(string(b), none) {
		t.Fatalf("a new install's settings have no empty list to write storage into:\n%s", b)
	}
	write := func(url string) {
		t.Helper()
		entry := `"repos": [{"name": "mine", "url": "` + url + `"}]`
		if err := os.WriteFile(file, []byte(strings.Replace(string(b), none, entry, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A backslash is the slip to expect in a Windows path. The file is put back
	// as it was, and the page people come back to says why.
	write(`D:\Backups`)
	if v := a.Settings(); !v.NoStorage || !strings.Contains(v.ConfigNote, `\B`) {
		t.Errorf("after a slip in the settings file: no storage %v, %q", v.NoStorage, v.ConfigNote)
	}

	// With no address it is nowhere, which restic has its own words for.
	write("")
	if msg := a.SetRepoPassword("mine", "test"); !strings.Contains(msg, `"mine" has no address`) {
		t.Errorf("the password of storage with no address: %q", msg)
	}

	write(filepath.ToSlash(dir))
	if v := a.Settings(); v.NoStorage || len(v.Storage) != 1 || v.Storage[0].Name != "mine" || v.ConfigNote != "" {
		t.Fatalf("Settings lists %+v and says %q", v.Storage, v.ConfigNote)
	}

	// Its password is only taken once it opens the repository, which has to be
	// there first: only the page for adding storage makes one.
	if msg := a.SetRepoPassword("mine", "test"); !strings.Contains(msg, "no backups at "+dir) || !strings.Contains(msg, "Add storage") {
		t.Errorf("the password of a repository that is not there: %q", msg)
	}
	repo := &restic.Repo{Binary: bin, URL: dir, Backend: "local", Connections: 2, Password: restic.StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetRepoPassword("mine", "wrong"); !strings.Contains(msg, "does not open") {
		t.Errorf("a wrong password: %q", msg)
	}
	if msg := a.SetRepoPassword("mine", "test"); msg != "" {
		t.Fatalf("the right password: %s", msg)
	}

	// Somebody gives it another one, on another PC or by hand. A recovery sheet from before
	// opens nothing any more.
	outdated := func() bool { return a.Settings().Storage[0].SheetAmiss == config.SheetOld }
	if outdated() {
		t.Error("with the first password that it has here, its sheet is out of date")
	}
	if msg := a.SetRepoPassword("mine", "test"); msg != "" || outdated() {
		t.Errorf("the same password once more: %q, and its sheet is out of date: %v", msg, outdated())
	}
	change := exec.Command(bin, "-r", dir, "key", "passwd", "--new-password-file", writeText(t, filepath.Join(home, "new.txt"), "another"))
	change.Env = append(os.Environ(), "RESTIC_PASSWORD=test")
	if out, err := change.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if msg := a.SetRepoPassword("mine", "test"); !strings.Contains(msg, "does not open") || outdated() {
		t.Errorf("the password from before: %q, and its sheet is out of date: %v", msg, outdated())
	}
	if msg := a.SetRepoPassword("mine", "another"); msg != "" || !outdated() {
		t.Errorf("the new password: %q, and its sheet is out of date: %v", msg, outdated())
	}
	repo.Password = restic.StaticPassword("another")

	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cfg.Categories {
		if c.Repo != "mine" {
			t.Errorf("%s goes to %q", c.Name, c.Repo)
		}
	}
	if v := a.Sources(); v.NoStorage || len(v.Sources) != 3 || !v.Sources[0].DueNow || !v.Sources[0].CanDelete {
		t.Errorf("the folders still have nowhere to go: %+v", v)
	}
	id := configIDFor(t, a, "Documents")
	if msg := a.StartBackup(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, j)
	if got := storedFiles(t, repo, id, docs); !slices.Equal(got, []string{"letter.txt"}) {
		t.Errorf("the backup holds %v", got)
	}
}

// A new install keeps its keys on USB sticks alone. Its vault names no online
// copy, and is not called unsafe for the want of it.
func TestAKeyVaultNamesNobodysStorage(t *testing.T) {
	bin := installedRestic(t)
	const pw = "correct horse battery staple"
	stick := t.TempDir()
	checkStick = func(string) error { return nil }
	listDrives = func() []vault.Drive { return nil }
	defer func() { checkStick, listDrives = vault.CheckStick, vault.Drives }()
	useRestic := func(a *App) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = bin; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	keyFile := func(home string) string { return filepath.Join(home, ".ssh", "id_dummy") }

	home, a := newProfile(t), &App{}
	useRestic(a)
	writeText(t, keyFile(home), sshKey("mine"))
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	v := a.Keys()
	if v.URL != "" || v.Online != nil || len(v.Items) != 1 {
		t.Fatalf("a new vault: address %q, online %+v, %d keys", v.URL, v.Online, len(v.Items))
	}
	if r := a.BackUpKeys(pw, pw); r.Error != errNoOnlineVault.Error() {
		t.Errorf("backing the keys up online: %+v", r)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if v := a.Keys(); v.State != vault.StateOK {
		t.Errorf("with every key on a stick: %s %v", v.State, v.Summary)
	}

	// Another PC of someone's, who does keep a copy online. Then that PC and
	// every stick are gone, and all that is left of it is an address and a
	// password: enough to get the keys back on a new install.
	online := filepath.Join(t.TempDir(), "key-vault")
	if err := a.updateCfg(func(c *config.Config) error { c.Keys.URL = online; return nil }); err != nil {
		t.Fatal(err)
	}
	if r := a.BackUpKeys(pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}

	home = newProfile(t)
	useRestic(a)
	if c := a.KeyCopyContents(config.CopyOnline, "", pw); c.Error != errNoOnlineVault.Error() {
		t.Errorf("a PC that knows of no online copy: %+v", c)
	}
	c := a.KeyCopyContents(config.CopyOnline, " "+online+" ", pw)
	if c.Error != "" || len(c.Groups) != 1 {
		t.Fatalf("the online copy at the address given: %+v", c)
	}
	if r := a.RestoreKeys(config.CopyOnline, online, pw, []string{c.Groups[0].ID}, nil, false); r.Error != "" {
		t.Fatal(r.Error)
	}
	if b, err := os.ReadFile(keyFile(home)); err != nil || string(b) != sshKey("mine") {
		t.Errorf("the key did not come back into this user's folder: %d bytes, %v", len(b), err)
	}
	// It was asked for to get keys back, not to keep copies there from now on.
	if cfg, err := a.cfg(); err != nil || cfg.Keys != nil {
		t.Errorf("restoring set up a key vault: %+v %v", cfg.Keys, err)
	}
}

// The passwords on a stick bring the storage they open with them. One that
// another machine backs up to comes back as that, and not as somewhere for
// this PC to put its own backups.
func TestPasswordsFromAStickBringTheirStorage(t *testing.T) {
	bin := installedRestic(t)
	const pw = "correct horse battery staple"
	stick := t.TempDir()
	checkStick = func(string) error { return nil }
	listDrives = func() []vault.Drive { return nil }
	defer func() { checkStick, listDrives = vault.CheckStick, vault.Drives }()

	home, a := newProfile(t), &App{}
	writeText(t, filepath.Join(home, ".ssh", "id_dummy"), sshKey("mine"))
	server := serversOwn()
	cfg := withStorage(bin)
	cfg.Repos = append([]config.Repo{server}, cfg.Repos...)
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.Repos {
		if err := store.Set(r.Secret, "the password of "+r.Name); err != nil {
			t.Fatal(err)
		}
	}
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}

	newProfile(t)
	if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = bin; return nil }); err != nil {
		t.Fatal(err)
	}
	r := a.RestoreKeys(config.CopyUSB, stick, pw, nil, []string{""}, false)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	if cfg, err = a.cfg(); err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Repo(server.Name); !ok || !got.External || got.SnapshotHost != server.SnapshotHost ||
		got.KeepWithin != server.KeepWithin || got.QuietHours != server.QuietHours {
		t.Errorf("the repository another machine backs up to came back as %+v", got)
	}
	for _, s := range cfg.Sources {
		if got := cfg.Resolve(s).Repo; got != "personal" {
			t.Errorf("%s goes to %q", s.Name, got)
		}
	}
	if store, err = secrets.DefaultStore(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 3 {
		t.Errorf("the stick had the passwords of 3 repositories, and this PC now has %+v", cfg.Repos)
	}
	for _, r := range cfg.Repos {
		if got, err := store.Get(r.Secret); err != nil || got != "the password of "+r.Name {
			t.Errorf("the password of %s came back as %q: %v", r.Name, got, err)
		}
	}
}
