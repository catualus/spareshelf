package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// A whole new PC set up from a stick: the old PC, under one user name, copies
// its keys to a stick; its user folder then goes, as it would on another PC;
// and a fresh install under another name is set up from that stick alone.
// Everything is a throwaway folder, every key a dummy, the stick a folder.
func TestANewPCIsSetUpFromTheStickAlone(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		p, err := exec.LookPath("restic")
		if err != nil {
			t.Skip("restic not installed")
		}
		bin = p
	}
	users := t.TempDir()
	become := func(name string) string { return become(t, filepath.Join(users, name)) }
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkStick = func(string) error { return nil }
	defer func() { checkStick = vault.CheckStick }()
	const pw = "correct horse battery staple"
	a := &App{}
	stick := t.TempDir()

	// Another PC copies its keys to the same stick, one of them at the same
	// place in its own user folder.
	spare := become("spareuser")
	put(filepath.Join(spare, ".ssh", "id_dummy"), sshKey("SPARE-PC's"))
	sc := config.Default(bin)
	sc.PC = "SPARE-PC"
	if err := sc.Save(); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}

	// The old PC.
	old := become("olduser")
	put(filepath.Join(old, ".ssh", "id_dummy"), sshKey("OLD-PC's"))
	put(filepath.Join(old, ".ssh", "maintenance_ed25519"), "DUMMY MAINT\n")
	put(filepath.Join(old, "Work", "notes.txt"), "work\n")
	c := withStorage(filepath.Join(old, "restic.exe"))
	c.PC = "OLD-PC"
	reach := func(home string) []string {
		return []string{"rclone.program=ssh -p23 -i " + filepath.ToSlash(home) + "/.ssh/id_dummy -o BatchMode=yes u1@box"}
	}
	c.Repos[0].Options = reach(old)
	// Two of the folders Spareshelf starts out with had been taken off its list.
	c.Sources = append(c.Sources[:1],
		config.Source{ID: "work", Name: "Work", Kind: config.KindFolder, Category: c.Categories[0].ID,
			Paths: []string{filepath.Join(old, "Work")}, Excludes: []string{"**/node_modules", filepath.Join(old, "Work", "Renders")}},
		config.Source{ID: "attic", Name: "Attic", Kind: config.KindFolder, Category: c.Categories[0].ID,
			Paths: []string{filepath.Join(old, "Attic")}, Archived: true, ArchiveSnapshot: strings.Repeat("a", 64)})
	c.Settings.HealthchecksURL = "https://hc-ping.com/dummy"
	c.Settings.MaintenanceKey = filepath.Join(old, ".ssh", "maintenance_ed25519")
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	store, _ := secrets.DefaultStore()
	if err := store.Set("docs-archive", "dummy repository password"); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	for _, gone := range []string{spare, old} {
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
	}

	// The new PC: a first run writes the defaults.
	home := become("newuser")
	if _, err := a.cfg(); err != nil {
		t.Fatal(err)
	}
	if s := a.Setup(); s == nil {
		t.Fatal("a fresh install has no setup checklist")
	} else if s.KeyVault || s.Monitoring || len(s.Repos) != 0 {
		t.Errorf("a fresh install reads as already set up: %+v", s)
	}

	if r := a.SetUpFromStick(stick, "not the password", "", ""); !strings.Contains(r.Error, "does not open") {
		t.Errorf("a wrong password: %+v", r)
	}

	// The stick is of two others, so it asks whose settings to take and what this PC is
	// to that one, and until both are answered nothing here has changed.
	for _, answer := range [][2]string{{"", ""}, {"OLD-PC", ""}, {"", setupReplaces}, {"NO-SUCH-PC", setupBeside}} {
		r := a.SetUpFromStick(stick, pw, answer[0], answer[1])
		if len(r.Ask) != 2 || r.Error != "" || r.Message != "" {
			t.Fatalf("with only %q answered: %+v, want it to ask about both PCs", answer, r)
		}
		for i, want := range []StickPC{{Name: "OLD-PC", Folders: []string{"Documents", "Work", "Attic"}},
			{Name: "SPARE-PC", Folders: []string{"Documents", "Desktop", "Pictures"}}} {
			got := r.Ask[i]
			want.At, want.Apart = got.At, config.ThisPC()
			if !reflect.DeepEqual(got, want) || time.Since(got.At) > time.Hour {
				t.Errorf("it asks about %+v, want %+v", got, want)
			}
		}
	}
	if c, err := config.Load(); err != nil || c.Keys != nil || !c.Mine("", config.ThisPC()) {
		t.Errorf("asking changed the settings: %+v %v", c, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh")); err == nil {
		t.Error("asking put keys back already")
	}

	r := a.SetUpFromStick(stick, pw, "OLD-PC", setupReplaces)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	if when := time.Now().Format("2 January 2006"); !strings.Contains(r.Message, when) {
		t.Errorf("it does not say that the settings are of %s: %s", when, r.Message)
	}
	// It has just read every key and password from that stick.
	if s := a.KeysSummary(); s.State != vault.StateOK || len(s.Summary) != 0 {
		t.Errorf("straight after it the keys are %s: %q", s.State, s.Summary)
	}

	got, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var work *config.Source
	for i := range got.Sources {
		if got.Sources[i].ID == "work" {
			work = &got.Sources[i]
		}
	}
	if work == nil {
		t.Fatalf("the old PC's own folder did not come over: %+v", got.Sources)
	}
	// In its place, this PC goes on under its name: that is what its backups
	// are found by, and its archives.
	if got.PC != "OLD-PC" {
		t.Errorf("a PC that replaces OLD-PC stores its backups as %q", got.PC)
	}
	if s, ok := got.Source("attic"); !ok || !s.Archived {
		t.Error("the folder the old PC had archived did not come over")
	}
	if want := filepath.Join(home, "Work"); work.Paths[0] != want {
		t.Errorf("the folder points at %s, not this user's %s", work.Paths[0], want)
	}
	if want := []string{"**/node_modules", filepath.Join(home, "Work", "Renders")}; !slices.Equal(work.Excludes, want) {
		t.Errorf("it skips %q, want %q", work.Excludes, want)
	}
	if want := reach(home); !slices.Equal(got.Repos[0].Options, want) {
		t.Errorf("the storage is reached with %q, want %q", got.Repos[0].Options, want)
	}
	if strings.Contains(r.Message, "stays") {
		t.Errorf("nothing had been added on this PC: %s", r.Message)
	}
	if len(r.Missing) == 0 || !contains(r.Missing, "Work") {
		t.Errorf("a folder this PC lacks is not reported missing: %v", r.Missing)
	}
	if got.Keys == nil || len(got.Keys.Items) == 0 {
		t.Fatal("the key vault did not come over")
	}
	// The stick is how a PC with no storage of its own comes by some.
	if got.FirstBackupRepo() != "personal" || got.Resolve(*work).Repo != "personal" {
		t.Errorf("the old PC's storage did not come over: %+v", got.Repos)
	}
	if got.Settings.HealthchecksURL != "https://hc-ping.com/dummy" {
		t.Errorf("monitoring did not come over: %q", got.Settings.HealthchecksURL)
	}
	if want := filepath.Join(home, ".ssh", "maintenance_ed25519"); got.Settings.MaintenanceKey != want {
		t.Errorf("the maintenance key is %s, want %s", got.Settings.MaintenanceKey, want)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".ssh", "id_dummy")); err != nil || string(b) != sshKey("OLD-PC's") {
		t.Errorf("the SSH key did not come back into this user's folder: %q %v", b, err)
	}
	if strings.Contains(r.Message, "in the way") {
		t.Errorf("the spare PC's key was put back as well: %s", r.Message)
	}
	store, _ = secrets.DefaultStore()
	if p, err := store.Get("docs-archive"); err != nil || p != "dummy repository password" {
		t.Errorf("the repository password did not come back: %q %v", p, err)
	}
	// Where the old PC had restic says nothing about this one, which finds its
	// own.
	if got.ResticBinary != "" {
		t.Errorf("restic is at %s, as on the old PC", got.ResticBinary)
	}

	// Done once, it is refused: this PC has its own key vault now.
	if r := a.SetUpFromStick(stick, pw, "OLD-PC", setupReplaces); r.Error == "" {
		t.Error("a PC that is set up was set up again over its own settings")
	}
	if list := a.Setup(); list == nil || !list.KeysCopied || len(list.Sticks) > 0 {
		t.Errorf("until its first backup there is the checklist, without the stick: %+v", list)
	}

	// Another PC, used beside the old one: the same folders and keys, but its
	// backups are its own, what the old one archived stays with that, and the
	// old one's monitoring is not told that all is well by this one.
	//
	// By now this one has storage of its own, under the old one's name for its
	// storage and for the password, folders on its list that go there, and some
	// more storage whose address is still to be filled in.
	home = become("thirduser")
	if _, err := a.cfg(); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{{Name: "personal", URL: filepath.Join(home, "nas"), Backend: "local", Secret: "docs-archive"},
			{Name: "bulk"}}
		for i := range c.Categories {
			c.Categories[i].Repo = "personal"
		}
		c.Sources[2].Priority = config.PriorityCritical // Pictures, no longer as it was given
		for _, name := range []string{"Work", "Camera"} {
			c.Upsert(config.Source{ID: "src-" + name, Name: name + " here", Kind: config.KindFolder,
				Category: "documents", Paths: []string{filepath.Join(home, name)}, Enabled: true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, _ = secrets.DefaultStore()
	if err := store.Set("docs-archive", "this PC's own"); err != nil {
		t.Fatal(err)
	}
	if r = a.SetUpFromStick(stick, pw, "OLD-PC", setupBeside); r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	if got, err = config.Load(); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(got.PC, config.ThisPC()) {
		t.Errorf("a PC beside OLD-PC stores its backups as %q, not under its own name", got.PC)
	}
	if s, ok := got.Source("work"); !ok || s.Paths[0] != filepath.Join(home, "Work") {
		t.Errorf("the folder did not come over: %+v", s)
	}
	if _, ok := got.Source("attic"); ok || !strings.Contains(r.Message, "Attic") {
		t.Errorf("the old PC's archived folder is listed here too, or nothing says it stayed: %s", r.Message)
	}
	if got.Settings.HealthchecksURL != "" || !strings.Contains(r.Message, "Monitoring is off") {
		t.Errorf("two PCs answer to one check, or nothing says monitoring is off: %q %s", got.Settings.HealthchecksURL, r.Message)
	}
	if got.Keys == nil {
		t.Error("the key vault did not come over")
	}
	if want := "stays: the storage personal (now personal-2), the storage bulk (now bulk-2), Pictures, Camera here."; !strings.Contains(r.Message, want) {
		t.Errorf("it says %q, want %q in it", r.Message, want)
	}
	goes := map[string]string{}
	for _, s := range got.Sources {
		goes[s.Name] = got.Resolve(s).Repo
	}
	if want := map[string]string{"Documents": "personal", "Work": "personal", "Pictures": "personal-2", "Camera here": "personal-2"}; !maps.Equal(goes, want) {
		t.Errorf("the folders go to %v, want %v", goes, want)
	}
	for name, want := range map[string]string{"personal": "dummy repository password", "personal-2": "this PC's own"} {
		repo, _ := got.Repo(name)
		if pw, err := store.Get(repo.Secret); err != nil || pw != want {
			t.Errorf("the password of %s, under %s, is %q, want %q: %v", name, repo.Secret, pw, want, err)
		}
	}

	// And one in the place of the PC that copied to the stick before that one. With only
	// the last of them asked about, there was no way back for the other.
	home = become("fourthuser")
	if r = a.SetUpFromStick(stick, pw, "SPARE-PC", setupReplaces); r.Error != "" {
		t.Fatal(r.Error)
	}
	t.Log(r.Message)
	if got, err = config.Load(); err != nil {
		t.Fatal(err)
	}
	if got.PC != "SPARE-PC" || len(got.Repos) != 0 || len(got.Sources) != 3 {
		t.Errorf("a PC in the place of SPARE-PC is %q, with the storage %+v and %d folders", got.PC, got.Repos, len(got.Sources))
	}
	if b, err := os.ReadFile(filepath.Join(home, ".ssh", "id_dummy")); err != nil || string(b) != sshKey("SPARE-PC's") {
		t.Errorf("it has the key %q: %v", b, err)
	}
	if store, _ = secrets.DefaultStore(); store.Has("docs-archive") {
		t.Error("it has the password of the other PC's storage")
	}
	if strings.Contains(r.Message, "password") {
		t.Errorf("SPARE-PC had no storage, and it says %q", r.Message)
	}
}

// A USB drive is the same storage under whichever letter it has here. Another
// one is not, though it has the letter that one had.
func TestADriveTheStickKnowsIsNotAddedTwice(t *testing.T) {
	usb := config.Repo{Name: "BACKUP", URL: `E:\Spareshelf backups`, Backend: "local", Secret: "repo-backup",
		Drive: &config.Volume{Serial: "1234-ABCD", Label: "BACKUP"}}
	same, other := usb, usb
	same.Name, same.URL, same.Secret = "My drive", `F:\Spareshelf backups`, "repo-my-drive"
	other.Drive = &config.Volume{Serial: "0000-FFFF", Label: "BACKUP"}

	next := &config.Config{Repos: []config.Repo{usb}}
	names, both, kept := keepStorage(next, &config.Config{Repos: []config.Repo{same, other}}, false)
	if want := map[string]string{"My drive": "BACKUP", "BACKUP": "BACKUP-2"}; !maps.Equal(names, want) {
		t.Errorf("this PC's are called %v now, want %v", names, want)
	}
	if !slices.Equal(kept, []string{"the storage BACKUP (now BACKUP-2)"}) || len(next.Repos) != 2 || !both[0] {
		t.Fatalf("kept %q, and there are %d, both having %v", kept, len(next.Repos), both)
	}
	// This PC has the passwords of both already, and got into the one that both know.
	if r := next.Repos[0]; r.Secret != "repo-my-drive" || r.URL != `F:\Spareshelf backups` {
		t.Errorf("the one that both know is at %s, its password under %q", r.URL, r.Secret)
	}
	if mine := next.Repos[1].Secret; mine != "repo-backup" {
		t.Errorf("this PC's own password is under %q now", mine)
	}
}

// A PC that is set up beside another goes by a name of its own, everywhere. Under the other's, each
// would take the backups of both for its own, and clean them up.
func TestAPCBesideAnotherGoesByItsOwnName(t *testing.T) {
	box := config.Repo{Name: "Box", URL: `X:\box`, Backend: "local", Secret: "repo-box", ID: "b0", PC: "LAPTOP-2"}
	nas := config.Repo{Name: "NAS", URL: `Y:\nas`, Backend: "local", Secret: "repo-nas", ID: "a5"}
	key := config.KeyItem{ID: "sign-in", Name: "sign-in", Path: `C:\Users\u\.ssh\sign-in`, USBOnly: true}
	next := &config.Config{PC: "LAPTOP", Repos: []config.Repo{box, nas}, Keys: &config.KeyVault{Items: []config.KeyItem{key}}}
	keepApart(next, "LAPTOP", "DESK")
	for _, r := range next.Repos {
		if next.PC != "DESK" || r.PC != "" {
			t.Errorf("in %s it goes by %q, and elsewhere by %q", r.Name, r.PC, next.PC)
		}
	}
	// There this PC had settled on another name before.
	here := nas
	here.PC = "DESK-2"
	keepStorage(next, &config.Config{PC: "DESK", Repos: []config.Repo{here}}, true)
	if len(next.Repos) != 2 || next.Repos[1].PC != "DESK-2" {
		t.Errorf("the storage of both is %+v", next.Repos)
	}

	// Its key of that name is another one, which was to be on no disk either.
	const now = `C:\Users\u\.ssh\sign-in from LAPTOP`
	useBeside(next, []vault.File{{From: key.Path, To: now}}, 0, nil)
	if items := next.Keys.Items; len(items) != 2 || items[1].Path != now || !items[1].USBOnly {
		t.Errorf("the keys are %+v", items)
	}
}

// Both PCs have the same storage, so a recovery sheet that was kept on either will do. Which
// one is the better of the two is what counts.
func TestTheSheetOfStorageThatTheStickKnows(t *testing.T) {
	const due = "due"
	for _, c := range []struct{ there, here, want string }{
		{due, due, due}, {due, "", ""}, {"", due, ""}, {"", "", ""},
		{due, config.SheetHere, config.SheetHere}, {"", config.SheetHere, ""}, {config.SheetOld, config.SheetHere, config.SheetHere},
		{"", config.SheetOld, config.SheetOld}, {config.SheetOld, "", ""}, {config.SheetOld, due, config.SheetOld},
	} {
		of := func(is string) config.Repo {
			r := config.Repo{Name: "BACKUP", URL: `E:\Backups`, Backend: "local"}
			if r.SheetDue = is == due; !r.SheetDue {
				r.SheetAmiss = is
			}
			return r
		}
		next := &config.Config{Repos: []config.Repo{of(c.there)}}
		if keepStorage(next, &config.Config{Repos: []config.Repo{of(c.here)}}, false); len(next.Repos) != 1 {
			t.Fatalf("there are %d", len(next.Repos))
		}
		if got, want := next.Repos[0], of(c.want); got.SheetDue != want.SheetDue || got.SheetAmiss != want.SheetAmiss {
			t.Errorf("%q there and %q here: due %v, amiss %q; want %q", c.there, c.here, got.SheetDue, got.SheetAmiss, c.want)
		}
	}
}

// A folder that somebody had already added here and sent to two storages goes on to both,
// whatever they are called on the stick, and what it was archived to is looked for there.
func TestAFolderFromBeforeTheStickGoesOnToBothStorages(t *testing.T) {
	newProfile(t)
	ownFiles(t, &App{})
	drive := func(name, serial string) config.Repo {
		return config.Repo{Name: name, URL: `E:\` + serial, Backend: "local", Secret: "repo-" + name, Drive: &config.Volume{Serial: serial}}
	}
	folder := func(name string) config.Source {
		return config.Source{ID: "src-" + name, Name: name, Kind: config.KindFolder, Category: "docs", Paths: []string{`C:\` + name}, Enabled: true}
	}
	attic := folder("Attic")
	attic.Archived, attic.ArchiveSnapshot, attic.ArchivedAlso = true, "first", map[string]string{"USB": "second"}
	here := &config.Config{Repos: []config.Repo{drive("Box", "1111-1111"), drive("USB", "2222-2222")},
		Categories: []config.Category{{ID: "docs", Repo: "Box", Also: []string{"USB"}}},
		Sources:    []config.Source{folder("Letters"), attic}}
	for what, c := range map[string]struct {
		repos      []config.Repo
		cat        config.Category
		to         []string
		byCategory bool
	}{
		"called otherwise": {[]config.Repo{drive("Drive", "2222-2222"), drive("Box", "3333-3333")},
			config.Category{ID: "docs", Repo: "Drive"}, []string{"Box-2", "Drive"}, false},
		"the same, where its category goes": {[]config.Repo{drive("Box", "1111-1111"), drive("USB", "2222-2222")},
			config.Category{ID: "docs", Repo: "Box", Also: []string{"USB"}}, []string{"Box", "USB"}, true},
		"the same, the other way round": {[]config.Repo{drive("Box", "1111-1111"), drive("USB", "2222-2222")},
			config.Category{ID: "docs", Repo: "USB", Also: []string{"Box"}}, []string{"Box", "USB"}, false},
	} {
		next := &config.Config{Repos: c.repos, Categories: []config.Category{c.cat}}
		names, _, _ := keepStorage(next, here, false)
		if kept := keepFolders(next, here, names); !slices.Equal(kept, []string{"Letters", "Attic"}) {
			t.Fatalf("%s: kept %q", what, kept)
		}
		for _, s := range next.Sources {
			if to := next.Resolve(s).Storages(); !slices.Equal(to, c.to) || (s.Repo == "") != c.byCategory {
				t.Errorf("%s: %s goes to %q, with %q written on it", what, s.Name, to, s.Repo)
			}
			if rs := next.Resolve(s); s.Archived && (rs.ArchiveIn(c.to[0]) != "first" || rs.ArchiveIn(c.to[1]) != "second") {
				t.Errorf("%s: the archive is in %q, and %v", what, s.ArchiveSnapshot, s.ArchivedAlso)
			}
		}
	}
	if s := here.Sources[1]; s.ArchivedAlso["USB"] != "second" || len(s.ArchivedAlso) != 1 {
		t.Errorf("the settings that were here have %v now", s.ArchivedAlso)
	}
}

// The first backup a PC makes in another's place does not push that one's out.
// A new PC has nothing in Pictures until the old ones are put back, and a folder
// that keeps one backup kept that one; with a single screenshot in it, it did
// not even look empty.
func TestAPCInAnothersPlaceKeepsItsBackups(t *testing.T) {
	bin := installedRestic(t)
	newRunner(t)
	checkStick = func(string) error { return nil }
	defer func() { checkStick = vault.CheckStick }()
	const pw = "correct horse battery staple"
	home, stick, a := filepath.Join(t.TempDir(), "sam"), t.TempDir(), &App{}
	pics := filepath.Join(home, "Pictures")

	become(t, home)
	putFile(t, home, `.ssh\id_dummy`, 20)
	putFile(t, pics, `2019\holiday.jpg`, 5000)
	cfg := config.Default(bin)
	cfg.PC = "OLD-PC"
	cfg.Repos = []config.Repo{{Name: "personal", URL: filepath.Join(t.TempDir(), "repo"), Backend: "local", Secret: "test-repo"}}
	for i := range cfg.Categories {
		cfg.Categories[i].Repo = "personal"
	}
	cfg.Sources = []config.Source{{ID: "pictures", Name: "Pictures", Kind: config.KindFolder, Category: "documents",
		Priority: config.PriorityBulk, Paths: []string{pics}, Schedule: config.ScheduleManual, Enabled: true}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("test-repo", "test"); err != nil {
		t.Fatal(err)
	}
	repo, err := openRepo(cfg, "personal")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2026-12-01", "2026-12-08", "2026-12-15"} {
		backUpAt(t, repo, "OLD-PC", day+" 09:00:00", pics, "source=pictures")
	}
	if msg := a.SetUpKeys(); msg != "" {
		t.Fatal(msg)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}

	// The new PC, whose user has the same name. Windows made its Pictures.
	become(t, home)
	if err := os.MkdirAll(pics, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := a.SetUpFromStick(stick, pw, "OLD-PC", setupReplaces); r.Error != "" {
		t.Fatal(r.Error)
	}
	for _, with := range []string{"nothing", "one screenshot"} {
		if msg := a.StartBackup("pictures"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		if r := lastRun(t); r.Outcome != history.OutcomeSuccess {
			t.Fatalf("the backup with %s in Pictures: %+v", with, r)
		}
		cleanUp(t, a)
		if n := holding(t, repo, "pictures", "holiday.jpg"); n != 3 {
			t.Errorf("after a backup with %s in Pictures, %d of the old PC's 3 backups are left", with, n)
		}
		putFile(t, pics, "screenshot.png", 100)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// A first backup that had failed was still announced as one that would start by itself, and so was
// one with the schedule paused. Why was only to be found in Folders.
func TestTheChecklistSaysWhyThereIsNoBackupYet(t *testing.T) {
	home := newProfile(t)
	a := &App{}
	cfg := config.Default("restic")
	for _, id := range []string{"docs", "music", "films"} {
		cfg.Sources = append(cfg.Sources, config.Source{ID: id, Name: "My " + id, Kind: config.KindFolder, Category: "documents",
			Paths: []string{home}, Enabled: true})
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if s := a.Setup(); s == nil || s.Failed != nil || s.Paused {
		t.Fatalf("before anything was tried: %+v", s)
	}
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	for i, r := range []history.Run{
		{SourceID: "docs", Outcome: history.OutcomeFailed, ErrorMessage: "no room"},
		{SourceID: "music", Outcome: history.OutcomeFailed, ErrorMessage: "no answer"},
		{SourceID: "films", Outcome: history.OutcomeCancelled},
		{SourceID: "gone since", Outcome: history.OutcomeFailed, ErrorMessage: "another"},
	} {
		r.Action, r.Started = history.ActionBackup, at.Add(time.Duration(i)*time.Minute)
		if err := logf.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if s := a.Setup(); s == nil || s.Failed == nil || s.Failed.Folder != "My music" || s.Failed.Reason != "no answer" || !s.Failed.At.Equal(at.Add(time.Minute)) {
		t.Errorf("after two failed: %+v", s)
	}
	if msg := a.SetSchedulePaused(true); msg != "" {
		t.Fatal(msg)
	}
	if s := a.Setup(); s == nil || !s.Paused {
		t.Errorf("while the schedule is paused: %+v", s)
	}
}
