package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

const storagePassword = "correct horse battery staple"

// freshPC is Spareshelf the moment it has been installed, with folders to back up
// and nowhere to put them. Each is under its own name in home, and is backed up
// when it is asked for.
func freshPC(t *testing.T, folders ...string) (a *App, home string) {
	t.Helper()
	bin := installedRestic(t)
	home = newProfile(t)
	newRunner(t)
	a = &App{}
	ownFiles(t, a)
	if err := a.updateCfg(func(c *config.Config) error {
		c.ResticBinary, c.Sources = bin, nil
		for _, name := range folders {
			c.Sources = append(c.Sources, config.Source{ID: config.NewID("src", name), Name: name, Kind: config.KindFolder,
				Category: c.Categories[0].ID, Paths: []string{filepath.Join(home, name)}, Schedule: config.ScheduleManual, Enabled: true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range folders {
		putFile(t, filepath.Join(home, name), name+".txt", 100)
	}
	return a, home
}

// given adds storage in a folder and returns what the settings have of it.
func given(t *testing.T, a *App, name, folder string) config.Repo {
	t.Helper()
	return givenWith(t, a, name, folder, storagePassword)
}

// givenWith is for storage of somebody else's, which takes no password of one's own.
func givenWith(t *testing.T, a *App, name, folder, password string) config.Repo {
	t.Helper()
	was := makeNew
	makeNew = takeReady
	defer func() { makeNew = was }()
	got := a.AddStorage(storage.Draft{Kind: storage.KindFolder, Path: folder}, name, password, true, "")
	if got.Error != "" {
		t.Fatalf("%s: %+v", name, got)
	}
	r, ok := settings(t, a).Repo(name)
	if !ok {
		t.Fatalf("%s is not in the settings", name)
	}
	return r
}

func settings(t *testing.T, a *App) *config.Config {
	t.Helper()
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func backUp(t *testing.T, a *App, name string) (id string) {
	t.Helper()
	id = configIDFor(t, a, name)
	if msg := a.StartBackup(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	return id
}

// wrongIn names the fields that something is said to be wrong with.
func wrongIn(fields map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(fields)), " ")
}

func opened(t *testing.T, a *App, name string) *restic.Repo {
	t.Helper()
	repo, err := openRepo(settings(t, a), name)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// Someone who has just installed Spareshelf and has a drive, all the way to
// getting the backups back on the PC after it.
func TestAddingStorageOnANewPC(t *testing.T) {
	a, home := freshPC(t, "Letters")
	drive := t.TempDir()
	putFile(t, drive, "holiday.jpg", 10)
	d := storage.Draft{Kind: storage.KindFolder, Path: drive}

	c := a.CheckStorage(t.Context(), d)
	if c.Error != "" || c.Found || c.Name == "" || c.Where != filepath.Join(drive, storage.OwnFolder) || c.FreeBytes <= 0 {
		t.Fatalf("before: %+v", c)
	}
	if storage.WithWindows(drive) != strings.Contains(strings.Join(c.Cautions, " "), "same disk as Windows") {
		t.Errorf("cautions: %q", c.Cautions)
	}
	for _, w := range []struct{ name, password, fields string }{
		{" ", storagePassword, "name"}, {"a/b", storagePassword, "name"},
		{"Mine", " ", "password"}, {"Mine", "too short", "password"}, {"", "", "name password"},
	} {
		if got := a.AddStorage(d, w.name, w.password, true, ""); got.Error != "" || wrongIn(got.Wrong) != w.fields {
			t.Errorf("called %q with the password %q: %+v", w.name, w.password, got)
		}
	}
	nowhere := storage.Draft{Kind: storage.KindFolder}
	if got := a.AddStorage(nowhere, "Mine", storagePassword, true, ""); wrongIn(got.Wrong) != "path" {
		t.Errorf("nowhere: %+v", got)
	}
	if got := a.CheckStorage(t.Context(), nowhere); got.Error != "" || got.Where != "" || wrongIn(got.Wrong) != "path" {
		t.Errorf("checking nowhere: %+v", got)
	}
	if n := len(settings(t, a).Repos); n != 0 {
		t.Fatalf("%d storages came of what was refused", n)
	}

	if got := a.AddStorage(d, "  My  drive ", " "+storagePassword+"\r\n", true, ""); got.Error != "" || got.Name != "My drive" {
		t.Fatalf("adding it: %+v", got)
	}
	cfg := settings(t, a)
	for _, c := range cfg.Categories {
		if c.Repo != "My drive" {
			t.Errorf("%s goes to %q", c.Name, c.Repo)
		}
	}
	file, _ := config.Path()
	if b, err := os.ReadFile(file); err != nil || strings.Contains(string(b), storagePassword) {
		t.Errorf("the password is in the settings file, or that cannot be read: %v", err)
	}
	if s := a.Setup(); s == nil || s.NoStorage || s.NeedsMaintenanceKey || len(s.Repos) != 1 || !s.Repos[0].Password || len(s.SheetsDue) != 1 {
		t.Errorf("the checklist: %+v", s)
	}
	if m := a.Maintenance(); len(m) != 1 || m[0].Needs != "" || !m[0].CanPrune {
		t.Errorf("its upkeep: %+v", m)
	}
	if v := a.Settings(); len(v.Storage) != 1 || v.Storage[0].Where != c.Where || v.Storage[0].SignIn != "" || v.NeedsMaintenanceKey {
		t.Errorf("Settings: %+v", v.Storage)
	}

	id := backUp(t, a, "Letters")
	if got := storedFiles(t, opened(t, a, "My drive"), id, filepath.Join(home, "Letters")); !slices.Equal(got, []string{"Letters.txt"}) {
		t.Errorf("the backup holds %v", got)
	}
	for what, msg := range map[string]string{
		"checking it again": a.CheckStorage(t.Context(), d).Error,
		"adding it again":   a.AddStorage(d, "Other", storagePassword, false, "").Error,
	} {
		if !strings.Contains(msg, "set up here already, as “My drive”") {
			t.Errorf("%s: %q", what, msg)
		}
	}
	sheet := a.StorageSheet("My drive")
	if sheet.Error != "" || !strings.Contains(sheet.Text, storagePassword) || !strings.Contains(sheet.Text, c.Where) {
		t.Errorf("the recovery sheet: %+v", sheet)
	}
	// Until someone has kept it, whichever screen they are on. Home has not
	// read anything since before there was storage.
	read := dashboardCache
	dashboardCache = &cache[DashboardView]{load: func() DashboardView { return DashboardView{NoStorage: true} }}
	t.Cleanup(func() { dashboardCache = read })
	due := func() []string {
		home := a.Dashboard()
		if v := a.Settings().Storage; home.NoStorage || v[0].SheetDue != (len(home.SheetsDue) == 1) {
			t.Errorf("Home: no storage %v, sheets %q; Settings: %+v", home.NoStorage, home.SheetsDue, v)
		}
		return home.SheetsDue
	}
	if got := due(); !slices.Equal(got, []string{"My drive"}) {
		t.Errorf("sheets to be kept: %q", got)
	}
	if msg := a.StorageSheetKept("My drive"); msg != "" || len(due()) != 0 {
		t.Errorf("after it was kept: %q, %q", msg, due())
	}

	// The PC is gone. What is left is the drive, and the sheet.
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	newProfile(t)
	if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = cfg.ResticBinary; return nil }); err != nil {
		t.Fatal(err)
	}
	if c = a.CheckStorage(t.Context(), d); c.Error != "" || !c.Found {
		t.Fatalf("on the next PC: %+v", c)
	}
	if got := a.AddStorage(d, "My drive", "another password altogether", false, ""); wrongIn(got.Wrong) != "password" {
		t.Errorf("with another password: %+v", got)
	}
	if got := a.AddStorage(d, "My drive", "another password altogether", true, ""); got.Error == "" {
		t.Error("a second repository was made over the first")
	}
	if store, err := secrets.DefaultStore(); err != nil || len(settings(t, a).Repos) != 0 || store.Has("repo-my-drive") {
		t.Errorf("something was kept of what was refused: %v", err)
	}
	// The backups there are of a PC that is called what this one is called. Whether it is the
	// same one is asked before any of it is taken for this PC's.
	asked := a.AddStorage(d, "My drive", storagePassword, false, "")
	if asked.Error != "" || asked.Name != "" || asked.Ask == nil || len(asked.Ask.PCs) != 1 || asked.Ask.Likely != onePC+config.ThisPC() ||
		!slices.Equal(asked.Ask.PCs[0].Folders, []string{"Letters"}) || len(settings(t, a).Repos) != 0 {
		t.Fatalf("with its password it asks %+v", asked.Ask)
	}
	if got := a.AddStorage(d, "My drive", storagePassword, false, asked.Ask.Likely); got.Error != "" || got.Name != "My drive" {
		t.Fatalf("with its password, and the answer: %+v", got)
	}
	if s := a.Setup(); s == nil || s.NoStorage || len(s.SheetsDue) != 0 {
		t.Errorf("the checklist there: %+v", s)
	}
	waitUntil(t, "Files lists what is in it", func() bool {
		g := files.snapshotGroups()
		return len(g) == 1 && g[0].Repo == "My drive"
	})
}

func TestStorageNames(t *testing.T) {
	newProfile(t)
	recordRun(history.Run{Started: time.Now(), Action: history.ActionBackup, Repo: "Old drive", Outcome: history.OutcomeSuccess})
	cfg := &config.Config{Repos: []config.Repo{{Name: "BACKUP"}}}
	for _, c := range []struct {
		name   string
		create bool
		want   string // or "" where it cannot be called that
	}{
		{"NAS", true, "NAS"},
		{" my \t NAS ", true, "my NAS"},
		{strings.Repeat("ü", 40), true, strings.Repeat("ü", 40)},
		{strings.Repeat("ü", 41), true, ""},
		{"", true, ""},
		{`a\b`, false, ""},
		{"a/b", false, ""},
		{"a\x00b", false, ""},
		{"backup", false, ""},
		// What Spareshelf remembers of the one before, it would take for this one's.
		{"old drive", true, ""},
		{"old drive", false, "old drive"},
	} {
		got, err := storageName(cfg, c.name, c.create)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: %q, %v", c.name, got, err)
		}
		if err != nil {
			if msg, wrong := told(err); msg != "" || wrongIn(wrong) != "name" {
				t.Errorf("%q: %q, about %v", c.name, msg, wrong)
			}
		}
	}
	for want, name := range map[string]string{
		"NAS":                    "NAS",
		"BACKUP":                 "BACKUP 2",
		"Old drive":              "Old drive 2",
		"pc/one":                 "pc-one",
		" ":                      "Storage",
		strings.Repeat("ab", 40): strings.Repeat("ab", 40)[:37],
	} {
		if got := suggestedName(cfg, want, true); got != name {
			t.Errorf("for %q it suggests %q, want %q", want, got, name)
		}
	}
}

// Where backups can go depends on what they are backups of.
func TestWhereTheBackupsGoBesideTheFolders(t *testing.T) {
	was := withWindows
	withWindows = func(folder string) bool { return strings.HasPrefix(folder, "C:") }
	t.Cleanup(func() { withWindows = was })
	at := func(name, path string) config.Source { return config.Source{Name: name, Paths: []string{path}} }
	gone := at("Attic", `E:\Attic`)
	gone.Archived = true
	cfg := &config.Config{
		Repos: []config.Repo{{Name: "NAS", URL: `\\nas\backups`}},
		Sources: []config.Source{at("Photos", `D:\Media\Photos`), at("Music", `D:\Media\Music`), at("Code", `D:\Code`),
			at("Films", `D:\Films`), at("Documents", `C:\Users\Ann\Documents`), gone},
	}
	on := func(url string) config.Repo { return config.Repo{URL: url, Backend: config.BackendOf(url)} }

	for url, says := range map[string]string{
		`\\NAS\backups\`:              "already, as “NAS”",
		`D:\Media`:                    "“Photos” is backed up from there",
		`D:\Code`:                     "“Code” is backed up from there",
		`E:\Attic`:                    "“Attic” is backed up from there", // or restoring it would write among the backups
		`D:\Media\Photos\Backups`:     "",
		`D:\Backups`:                  "",
		`\\nas\backups\another`:       "",
		"s3:https://s3.example.com/b": "",
	} {
		if err := fits(cfg, on(url)); (err == nil) != (says == "") || err != nil && !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", url, err)
		}
	}
	for url, says := range map[string][]string{
		`D:\Backups`:                    {"“Photos”, “Music”, “Code” and 1 more are on the same drive."},
		`D:\Media\Photos\Backups`:       {"It is inside “Photos”, which is backed up.", "are on the same drive."},
		`C:\Backups`:                    nil, // the look at it has a caution about that disk
		`C:\Users\Ann\Documents\Backup`: {"It is inside “Documents”"},
		`E:\Backups`:                    nil, // the only folder from there is gone from the disk
		"s3:https://s3.example.com/b":   nil,
	} {
		got := besides(cfg, storage.Look{Repo: on(url), Free: 1 << 40, Total: 1 << 41})
		ok := len(got) == len(says)
		for i := 0; ok && i < len(says); i++ {
			ok = strings.Contains(got[i], says[i])
		}
		if !ok {
			t.Errorf("%s: %q, want %q", url, got, says)
		}
	}
	if got := besides(cfg, storage.Look{Repo: on(`E:\Backups`), Free: 1 << 30, Total: 1 << 41}); len(got) != 1 || !strings.Contains(got[0], "Only 1.0 GiB is free") {
		t.Errorf("a full drive: %q", got)
	}
}

// Whoever has one drive with everything on it puts the backups there too, and
// the folder around them is backed up. Its backups may not hold the backups
// before them, and nothing may take them for files of the folder's.
func TestStorageInsideAFolderThatIsBackedUp(t *testing.T) {
	a, home := freshPC(t, "Everything")
	top := filepath.Join(home, "Everything")
	putFile(t, top, `Work\plan.txt`, 200)
	inside := filepath.Join(top, storage.OwnFolder)

	c := a.CheckStorage(t.Context(), storage.Draft{Kind: storage.KindFolder, Path: top})
	if c.Error != "" || c.Where != inside || !strings.Contains(strings.Join(c.Cautions, " "), "It is inside “Everything”") {
		t.Fatalf("before: %+v", c)
	}
	given(t, a, "Mine", top)
	for _, dir := range []string{inside, filepath.Join(inside, "data")} {
		as := FolderChoices{Category: settings(t, a).Categories[0].ID}
		if msg := a.AddFolder(dir, as); !strings.Contains(msg, "keeps the backups themselves") {
			t.Errorf("backing up %s says %q", dir, msg)
		}
		// Which is said before anything is asked about it.
		if p := a.pickedFolder(dir); !strings.Contains(p.Refused, "keeps the backups themselves") {
			t.Errorf("having picked %s: %+v", dir, p)
		}
	}

	mine := []string{"Everything.txt", "Work/plan.txt"}
	id := backUp(t, a, "Everything")
	repo := opened(t, a, "Mine")
	if got := storedFiles(t, repo, id, top); !slices.Equal(got, mine) {
		t.Fatalf("the backup holds %v", got)
	}
	// The storage has grown by that backup, and nothing else has changed.
	files.relist()
	files.run(files.next())
	src, _ := settings(t, a).Source(id)
	if _, why := a.unchanged(settings(t, a).Resolve(src), time.Now()); why != "" {
		t.Errorf("straight after its backup, the folder has changed: %s", why)
	}

	if msg := a.StartArchiveSource(id, nil); !strings.Contains(msg, "same drive") {
		t.Fatalf("freeing up its space: %q", msg)
	}
	// It would be on a drive of its own if another one was mounted there.
	onAnotherDrive(t)
	if p := a.PreviewArchive(id); p.StoredFiles != 2 || p.StoredBytes != 300 || p.ExcludedFiles != 0 || len(p.LeftOut) != 0 {
		t.Errorf("freeing up its space would take %+v", p)
	}
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	for _, f := range mine {
		if _, err := os.Stat(filepath.Join(top, filepath.FromSlash(f))); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", f, err)
		}
	}
	if err := repo.Check(t.Context(), "100%", func(restic.Event) {}); err != nil {
		t.Errorf("the storage did not survive it: %v", err)
	}
	if got := storedFiles(t, repo, id, top); !slices.Equal(got, mine) {
		t.Errorf("the only copy holds %v", got)
	}
}

// A second storage is of use once something goes to it, and one can be let go
// of again. No backup is lost by either.
func TestChangingAndRemovingStorage(t *testing.T) {
	a, home := freshPC(t, "Work", "Attic")
	docs := settings(t, a).Categories[0].ID
	first := given(t, a, "First", filepath.Join(t.TempDir(), "one"))
	attic := backUp(t, a, "Attic")
	work := backUp(t, a, "Work")
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			switch s := &c.Sources[i]; s.ID {
			case attic:
				s.Archived = true
			case work:
				s.Schedule = "24h"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// What the scheduler asks before it has restic run.
	unchanged := func() (id, why string) {
		src, _ := settings(t, a).Source(work)
		return a.unchanged(src, time.Now())
	}
	indexNow(t)
	if id, why := unchanged(); id == "" {
		t.Errorf("straight after its backup, the folder has changed: %s", why)
	}
	due := func() string {
		for _, s := range a.Sources().Sources {
			if s.ID == work && s.DueNow {
				return s.DueReason
			}
		}
		return ""
	}
	if why := due(); why != "" {
		t.Errorf("straight after its backup, the folder is due: %s", why)
	}

	second := given(t, a, "Second", filepath.Join(t.TempDir(), "two"))
	if got := settings(t, a).Categories[0].Repo; got != "First" {
		t.Errorf("adding another storage moved the folders to %q", got)
	}
	for says, names := range map[string][]string{"no storage called “Third”": {"First", "Third"}, "Choose at least one storage.": nil} {
		if msg := a.SetCategoryStorage(docs, names); !strings.Contains(msg, says) {
			t.Errorf("sent to %q: %q", names, msg)
		}
	}
	if msg := a.SetCategoryStorage(docs, []string{"Second"}); msg != "" {
		t.Fatal(msg)
	}
	cfg := settings(t, a)
	for id, want := range map[string]string{work: "Second", attic: "First"} {
		if s, _ := cfg.Source(id); cfg.Resolve(s).Repo != want {
			t.Errorf("%s is looked for in %q, want %q", s.Name, cfg.Resolve(s).Repo, want)
		}
	}
	// Nothing in it changed since the last backup, but that one is elsewhere.
	if id, why := unchanged(); id != "" || why != "never backed up there" {
		t.Errorf("after moving it is unchanged since %q: %q", id, why)
	}
	// Nor does it wait for its next time to come round.
	if why := due(); why != "not in “Second” yet" {
		t.Errorf("after moving, the folder is due because %q", why)
	}
	backUp(t, a, "Work")
	if run := lastRun(t); run.Unchanged || run.Repo != "Second" {
		t.Errorf("after moving: %+v", run)
	}
	if why := due(); why != "" {
		t.Errorf("once it is in the new storage, the folder is due: %s", why)
	}
	if got := storedFiles(t, opened(t, a, "Second"), work, filepath.Join(home, "Work")); !slices.Equal(got, []string{"Work.txt"}) {
		t.Errorf("the new storage holds %v", got)
	}

	// One that has the only copy of something stays.
	if u, msg := a.StorageUse("First"), a.RemoveStorage("First"); u.Blocker != msg || !strings.Contains(msg, "“Attic” is archived in it") {
		t.Errorf("removing the storage that Attic is in: %+v, %q", u, msg)
	}
	u := a.StorageUse("Second")
	if u.Blocker != "" || !u.Sheet || !strings.Contains(u.Text, "“Work” goes to “First” from the next backup on.") || !strings.Contains(u.Text, second.URL) {
		t.Errorf("before removing the other: %+v", u)
	}
	if msg := a.RemoveStorage("Second"); msg != "" {
		t.Fatal(msg)
	}
	cfg = settings(t, a)
	if len(cfg.Repos) != 1 || !storage.Same(cfg.Repos[0], first) || cfg.Categories[0].Repo != "First" {
		t.Errorf("afterwards: %+v, %q", cfg.Repos, cfg.Categories[0].Repo)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(second.Secret); err != nil || got != storagePassword {
		t.Errorf("what may be the only copy of its password is gone: %q %v", got, err)
	}

	// Its backups are as they were, and so is its name.
	if got := a.AddStorage(storage.Draft{Kind: storage.KindFolder, Path: t.TempDir()}, "second", storagePassword, true, ""); wrongIn(got.Wrong) != "name" {
		t.Errorf("other storage was given its name: %+v", got)
	}
	if got := a.AddStorage(storage.Draft{Kind: storage.KindFolder, Path: second.URL}, "Second", storagePassword, false, ""); got.Error != "" {
		t.Fatalf("adding it again: %+v", got)
	}
	if r, _ := settings(t, a).Repo("Second"); r.Secret == second.Secret {
		t.Error("the password it was removed with was written over")
	}
	if got := storedFiles(t, opened(t, a, "Second"), work, filepath.Join(home, "Work")); !slices.Equal(got, []string{"Work.txt"}) {
		t.Errorf("it holds %v", got)
	}

	// The last one.
	if err := a.updateCfg(func(c *config.Config) error { c.Remove(attic); return nil }); err != nil {
		t.Fatal(err)
	}
	if msg := a.RemoveStorage("Second"); msg != "" {
		t.Fatal(msg)
	}
	if u := a.StorageUse("First"); !strings.Contains(u.Text, "“Work” is then backed up nowhere") {
		t.Errorf("before removing the last one: %+v", u)
	}
	if msg := a.RemoveStorage("First"); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.StartBackup(work); !strings.Contains(msg, config.ErrNoStorage.Error()) {
		t.Errorf("without any: %q", msg)
	}
}

// A folder on a NAS has an address by name, one by number and the letter of a
// drive. Set up twice it would look like a second copy of everything, until
// someone deletes the one they can do without.
func TestTheSameStorageByAnotherWay(t *testing.T) {
	a, _ := freshPC(t)
	top := t.TempDir()
	given(t, a, "First", filepath.Join(top, "one"))
	link := filepath.Join(t.TempDir(), "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, top).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d := storage.Draft{Kind: storage.KindFolder, Path: filepath.Join(link, "one")}
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || !c.Found {
		t.Fatalf("by the other way: %+v", c)
	}
	knownAgain := func(when string) {
		t.Helper()
		if c := a.CheckStorage(t.Context(), d); c.Moved == nil || c.Moved.Name != "First" {
			t.Errorf("%s, a look at it says %+v", when, c)
		}
		if got := a.AddStorage(d, "Second", storagePassword, false, ""); got.Moved == nil || got.Moved.Name != "First" || got.Name+got.Error != "" {
			t.Errorf("%s: %+v", when, got)
		}
		if n := len(settings(t, a).Repos); n != 1 {
			t.Fatalf("%s: %d storages", when, n)
		}
	}
	knownAgain("added just now")
	change := func(do func(r *config.Repo)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { do(&c.Repos[0]); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	change(func(r *config.Repo) { r.ID = "" })
	knownAgain("in the settings since before its ID was written down")

	// What another machine backs up to goes on where that has it.
	change(func(r *config.Repo) { r.External = true })
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || !c.Found || c.Moved != nil {
		t.Errorf("another machine's: %+v", c)
	}
	if got := a.AddStorage(d, "Second", storagePassword, false, ""); got.Moved != nil || len(settings(t, a).Repos) != 1 ||
		!strings.Contains(got.Error, "Those are the backups in “First”, which is set up here already. How to get there was written into") {
		t.Errorf("another machine's, added: %+v", got)
	}
	change(func(r *config.Repo) { r.External = false })

	if msg := a.RemoveStorage("First"); msg != "" {
		t.Fatal(msg)
	}
	if got := a.AddStorage(d, "Second", storagePassword, false, ""); got.Error != "" {
		t.Errorf("in place of the first: %+v", got)
	}
}

// Somebody sets a PC up again and leaves the folder in their bucket open, as they did the first
// time. Then it was FileSync that chose it.
func TestBackupsWhereFileSyncPutThem(t *testing.T) {
	top := t.TempDir()
	for _, bucket := range []string{"mine", "other"} {
		if err := os.Mkdir(filepath.Join(top, bucket), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	newProfile(t)
	port := storagetest.Serve(t, "s3", "--auth-key", "OWN,own-secret", "--no-cleanup", top)
	d := storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "OWN", Secret: "own-secret"}
	before := d
	before.Folder = "filesync"
	a, _ := freshPC(t)
	if got := a.AddStorage(before, "Bucket", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}

	a, _ = freshPC(t)
	c := a.CheckStorage(t.Context(), d)
	if c.Error != "" || !c.Found || c.Folder != "filesync" || !strings.Contains(c.Where, "filesync") {
		t.Fatalf("looking there: %+v", c)
	}
	d.Folder = c.Folder
	if got := a.AddStorage(d, "Bucket", storagePassword, false, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	if r, _ := settings(t, a).Repo("Bucket"); !strings.HasSuffix(r.URL, "/mine/filesync") {
		t.Errorf("it is at %s", r.URL)
	}

	// Where there is nothing, and where somebody has named the folder, that is where it goes.
	d.Folder, d.Bucket = "", "other"
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || c.Found || c.Folder != "" || !strings.Contains(c.Where, "spareshelf") {
		t.Errorf("a new bucket: %+v", c)
	}
	d.Folder, d.Bucket = "pc", "mine"
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || c.Found || c.Folder != "" {
		t.Errorf("another folder: %+v", c)
	}

	// A key can open that one folder and no other, and then it is refused where nothing is.
	d.Folder = ""
	bin, nothing, refused := settings(t, a).ResticBinary, storage.Look{Found: restic.FoundNothing}, errors.New("refused")
	if was, err := asBefore(t.Context(), bin, d, storage.Look{}, refused); err != nil || was == nil || was.draft.Folder != "filesync" {
		t.Errorf("with a key for the one folder: %+v, %v", was, err)
	}
	d.Bucket = "other"
	if was, err := asBefore(t.Context(), bin, d, storage.Look{}, refused); err != refused || was != nil {
		t.Errorf("with a key that opens nothing: %+v, %v", was, err)
	}
	// Where nobody can say, it is not taken for new storage.
	late, cancel := context.WithCancel(t.Context())
	cancel()
	if was, err := asBefore(late, bin, d, nothing, nil); err == nil || was != nil {
		t.Errorf("without an answer: %+v, %v", was, err)
	} else if says, _ := told(err); !strings.Contains(says, "type spareshelf as the folder") {
		t.Errorf("without an answer the page says %q", says)
	}
	// Nor is a space that its owner has taken back.
	there := filepath.Join(top, "other", "filesync")
	if err := os.MkdirAll(there, 0o755); err != nil {
		t.Fatal(err)
	}
	saidThere(t, there, storage.Terms{ID: "one", TakenBack: true})
	if c := a.CheckStorage(t.Context(), d); !strings.Contains(c.Error, "has taken this space back") || c.Found {
		t.Errorf("in a space that was taken back: %+v", c)
	}
}

// Whoever runs the storage gives out another key, or the one here was never
// stored.
func TestAStoragesNewSecret(t *testing.T) {
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Before the PC, so that it is there until the PC has stopped reading it.
	newProfile(t)
	port := storagetest.Serve(t, "s3", "--auth-key", "OLD,old-secret", "--auth-key", "NEW,new-secret", "--no-cleanup", top)
	a, _ := freshPC(t)
	d := storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "OLD", Secret: "old-secret"}
	if got := a.AddStorage(d, "Bucket", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	account := func() string {
		r, _ := settings(t, a).Repo("Bucket")
		store, err := secrets.DefaultStore()
		if err != nil {
			t.Fatal(err)
		}
		secret, _ := store.Get(r.AccountSecret())
		return r.Account + " " + secret
	}
	if v := a.Settings(); len(v.Storage) != 1 || v.Storage[0].SignIn != "secret access key" || v.Storage[0].KeyID != "OLD" {
		t.Errorf("Settings: %+v", v.Storage)
	}
	if msg := a.SetStorageAccount("Bucket", "NEW", "a slip"); !strings.HasPrefix(msg, "Not stored") || account() != "OLD old-secret" {
		t.Errorf("a wrong secret: %q, and now it is %s", msg, account())
	}
	if msg := a.SetStorageAccount("Bucket", " NEW ", " new-secret\r\n"); msg != "" || account() != "NEW new-secret" {
		t.Errorf("the right one: %q, and now it is %s", msg, account())
	}
	if _, err := opened(t, a, "Bucket").Snapshots(t.Context()); err != nil {
		t.Errorf("with the new key: %v", err)
	}

	// Settings that came without their secrets ask for the one that the
	// storage wants first.
	r, _ := settings(t, a).Repo("Bucket")
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{r.Secret, r.AccountSecret()} {
		if err := store.Delete(name); err != nil {
			t.Fatal(err)
		}
	}
	needs := func() string { return a.Maintenance()[0].Needs }
	if needs() != "secret access key" || a.Setup().Repos[0].Password || a.StorageSheet("Bucket").Error == "" || a.StorageUse("Bucket").Sheet {
		t.Errorf("with neither secret it needs %q", needs())
	}
	if msg := a.SetStorageAccount("Bucket", "", "new-secret"); msg != "" || needs() != "password" {
		t.Errorf("signing in: %q, and now it needs %q", msg, needs())
	}
	if msg := a.SetRepoPassword("Bucket", storagePassword); msg != "" || needs() != "" {
		t.Errorf("opening it: %q, and now it needs %q", msg, needs())
	}
}

// The dialog begins in a folder of this PC, so that is where most people save the sheet, and
// think no more of it. When the PC is gone, so is the only thing that opens the backups.
func TestASheetThatIsOnlyOnThisPC(t *testing.T) {
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	newProfile(t) // before the PC, as above
	port := storagetest.Serve(t, "s3", "--auth-key", "OLD,old-secret", "--auth-key", "NEW,new-secret", "--no-cleanup", top)
	a, here := freshPC(t, "Letters")
	elsewhere := t.TempDir()
	t.Setenv("OneDrive", elsewhere)
	d := storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "OLD", Secret: "old-secret"}
	if got := a.AddStorage(d, "Bucket", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	// It is somebody else's, which takes nothing as long as there is no sheet at all.
	if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].LentBy = "Ann"; return nil }); err != nil {
		t.Fatal(err)
	}
	stands := func(when, want string) {
		t.Helper()
		cfg := settings(t, a)
		var home DashboardView
		home.fromHere(cfg)
		is := ""
		if len(home.SheetsDue) > 0 {
			is = "due"
		}
		for _, s := range home.SheetsAmiss {
			is += s.Why
		}
		if is != want {
			t.Errorf("%s: Home says %q, want %q", when, is, want)
		}
		if why := cfg.BackupBlocker(cfg.Sources[0]); (why != "") != (want == "due") {
			t.Errorf("%s: a backup says %q", when, why)
		}
		row, page := a.Settings().Storage[0], a.StorageSheet("Bucket")
		if row.SheetDue != (want == "due") || !row.SheetDue && (row.SheetAmiss != want || page.Amiss != want) {
			t.Errorf("%s: Settings says %+v, and its page %q", when, row, page.Amiss)
		}
		if (page.Note != "") != (want == config.SheetHere || want == config.SheetOld) {
			t.Errorf("%s: its page notes %q", when, page.Note)
		}
	}
	save := func(folder string) (amiss string) {
		t.Helper()
		text, r, err := a.sheet("Bucket")
		if err != nil {
			t.Fatal(err)
		}
		got := a.saveSheet(r, text, filepath.Join(folder, "sheet.txt"))
		if got.Error != "" || strings.Contains(got.Note, "only on this PC") != (folder == here) {
			t.Fatalf("in %s: %+v", folder, got)
		}
		return got.Amiss
	}

	stands("made just now", "due")
	if text, r, err := a.sheet("Bucket"); err != nil {
		t.Fatal(err)
	} else if got := a.saveSheet(r, text, filepath.Join(t.TempDir(), "not there", "sheet.txt")); got.Error == "" || got.Path != "" {
		t.Errorf("a sheet that could not be written: %+v", got)
	}
	stands("could not be saved", "due")
	if got := save(here); got != config.SheetHere {
		t.Errorf("saved here it is %q", got)
	}
	stands("saved on this PC", config.SheetHere)
	if msg := a.StorageSheetKept("Bucket"); msg != "" {
		t.Error(msg)
	}
	stands("printed", "")
	if got := save(here); got != "" {
		t.Errorf("saved here as well it is %q", got)
	}
	stands("one more on this PC", "")

	// What it says about getting in is not so any more.
	if msg := a.SetStorageAccount("Bucket", "NEW", "new-secret"); msg != "" {
		t.Fatal(msg)
	}
	stands("with another key", config.SheetOld)
	if got := save(here); got != config.SheetHere {
		t.Errorf("the new one saved here is %q", got)
	}
	if got := save(elsewhere); got != "" {
		t.Errorf("the new one saved elsewhere is %q", got)
	}
	stands("saved elsewhere", "")
	if msg := a.SetStorageAccount("Bucket", "NEW", "new-secret"); msg != "" {
		t.Fatal(msg)
	}
	stands("with the same key once more", "")

	// A PC that did not have it yet, as after setting it up, has only caught up.
	r, _ := settings(t, a).Repo("Bucket")
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(r.AccountSecret()); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetStorageAccount("Bucket", "", "new-secret"); msg != "" {
		t.Fatal(msg)
	}
	stands("with the key that was missing", "")
	if use := a.StorageUse("Bucket"); strings.Contains(use.Text, "sheet") {
		t.Errorf("before it is removed: %s", use.Text)
	}

	// With another key in its place it is not the one on the sheet.
	if err := store.Delete(r.AccountSecret()); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetStorageAccount("Bucket", "OLD", "old-secret"); msg != "" {
		t.Fatal(msg)
	}
	stands("with another key where the one before was gone", config.SheetOld)
	if use := a.StorageUse("Bucket"); !strings.Contains(use.Text, "The recovery sheet that you kept is out of date") {
		t.Errorf("before it is removed: %s", use.Text)
	}
}

// A server's user name is in its address, so only the password is new, and that
// is taken as it was typed.
func TestAServersNewPassword(t *testing.T) {
	top := t.TempDir()
	newProfile(t) // before the PC, as above
	port := storagetest.Serve(t, "sftp", "--user", "ann", "--pass", "the new one ", top)
	a, _ := freshPC(t)
	r, err := storage.Draft{Kind: storage.KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "the old one"}.Repo()
	if err != nil {
		t.Fatal(err)
	}
	r.Name = "Server"
	// Or the server would be among those that whoever runs the tests knows.
	r.Options[0] += " -o UserKnownHostsFile=" + restic.Quoted(filepath.Join(t.TempDir(), "known_hosts"))
	if err := a.saveStorage(r, storagePassword, restic.Account{Name: "ann", Secret: "the old one"}); err != nil {
		t.Fatal(err)
	}
	account := func() string {
		r, _ := settings(t, a).Repo("Server")
		store, err := secrets.DefaultStore()
		if err != nil {
			t.Fatal(err)
		}
		secret, _ := store.Get(r.AccountSecret())
		return r.Account + ":" + secret
	}
	for _, c := range []struct{ typed, says string }{
		{"\r\n", "Nothing was typed."},
		{"a slip", "Not stored. The server refused the sign-in."},
		{"the new one", "Not stored. The server refused the sign-in."}, // there is a space at its end
		{"the new one ", "Not stored. It gets in, but there are no backups at spareshelf on ann@127.0.0.1, port " + port + "."},
	} {
		if msg := a.SetStorageAccount("Server", "", c.typed); !strings.HasPrefix(msg, c.says) || account() != "ann:the old one" {
			t.Errorf("with %q: %q, and now it is %q", c.typed, msg, account())
		}
	}
	there := &restic.Repo{Binary: installedRestic(t), URL: filepath.Join(top, "spareshelf"), Backend: "local",
		Password: restic.StaticPassword(storagePassword)}
	if err := there.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetStorageAccount("Server", "bob", "the new one \r\n"); msg != "" || account() != "ann:the new one " {
		t.Errorf("with the right one: %q, and now it is %q", msg, account())
	}
	if _, err := opened(t, a, "Server").Snapshots(t.Context()); err != nil {
		t.Errorf("with the new password: %v", err)
	}
	if r, _ := settings(t, a).Repo("Server"); r.SheetAmiss != config.SheetOld {
		t.Errorf("the password on its recovery sheet is another one, and the sheet is %q", r.SheetAmiss)
	}
}

// Where a folder's backups go decides what is offered for it.
func TestThePagesKnowWhereEachFolderGoes(t *testing.T) {
	home := newProfile(t)
	newRunner(t)
	a := &App{}
	work := filepath.Join(home, "Work")
	putFile(t, work, "plan.txt", 100)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{
			{Name: "Box", URL: "rclone:", Backend: "rclone", Options: []string{"rclone.program=ssh -p23 ann@box.example"}},
			{Name: "Here", URL: filepath.Join(t.TempDir(), "repo"), Backend: "local"},
			{Name: "Theirs", URL: "sftp:box:server", Backend: "sftp", External: true},
		}
		c.Categories = []config.Category{{ID: "one", Name: "One", Repo: "Box"}, {ID: "two", Name: "Two", Repo: "Here"},
			{ID: "three", Name: "Three"}, // which was given none, and goes to the first
			{ID: "both", Name: "Both", Repo: "Box", Also: []string{"Here"}}}
		c.Sources = []config.Source{{ID: "work", Name: "Work", Kind: config.KindFolder, Category: "two",
			Paths: []string{work}, Schedule: config.ScheduleManual, Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	list, set := a.Sources(), a.Settings()
	onList, inSettings, guarded := map[string]string{}, map[string]string{}, map[string]bool{}
	for _, c := range list.Categories {
		for _, to := range c.To {
			onList[c.ID] += to.Repo
		}
	}
	for _, c := range set.Categories {
		inSettings[c.ID] = strings.Join(c.Storage, "")
	}
	if want := map[string]string{"one": "Box", "two": "Here", "three": "Box", "both": "BoxHere"}; !maps.Equal(onList, want) || !maps.Equal(inSettings, want) {
		t.Errorf("the categories go to %v under Folders and to %v in Settings, want %v", onList, inSettings, want)
	}
	for _, s := range set.Storage {
		guarded[s.Name] = s.Guarded
	}
	if want := map[string]bool{"Box": true, "Here": false, "Theirs": false}; !maps.Equal(guarded, want) || !set.NeedsMaintenanceKey {
		t.Errorf("only the maintenance key deletes from %v, want %v; asked for: %v", guarded, want, set.NeedsMaintenanceKey)
	}

	// Moving files into the folder beside them frees nothing.
	const onSameDrive = "its backups are on the same drive, so that would free next to nothing"
	if s := list.Sources[0]; s.CanArchive || s.Blocker != onSameDrive {
		t.Errorf("freeing its space: %v, %q", s.CanArchive, s.Blocker)
	}
	if got := a.pickedFolder(filepath.Join(home, "Play")).Beside; !slices.Equal(got, []string{"Here"}) {
		t.Errorf("a folder there would be on the drive of its backups in %v", got)
	}
	if p := a.PreviewArchive("work"); !slices.Equal(p.To, []GoesTo{{Repo: "Here"}}) || p.Blocker != "Work was not archived: "+onSameDrive+"." {
		t.Errorf("before freeing its space: %+v", p)
	}
}

// restic goes on for minutes with storage that says nothing. The drive in this
// PC was read after it, in what was left of the same time, and storage added
// meanwhile was not read at all.
func TestOneStorageHoldsUpNoOther(t *testing.T) {
	answer := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-answer
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(slow.Close)
	letGo := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(letGo)

	a, _ := freshPC(t, "Letters")
	drive := filepath.Join(t.TempDir(), "drive")
	given(t, a, "Drive", drive)
	backUp(t, a, "Letters")
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"slow", "slow.account"} {
		if err := store.Set(name, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.updateCfg(func(c *config.Config) error {
		at := config.Repo{Name: "Slow", URL: "s3:" + slow.URL + "/mine", Backend: "s3", Secret: "slow", Account: "x",
			Options: []string{"s3.region=us-east-1"}} // or restic would ask for it, and not take "not found" for an answer
		c.Repos = append([]config.Repo{at}, c.Repos...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	byRepo, failed, err := a.discoverFiles(ctx)
	if err != nil || len(byRepo["Drive"].groups) != 1 || failed["Slow"] == "" {
		t.Errorf("with one that says nothing: %d in the drive, %v, %v", len(byRepo["Drive"].groups), failed, err)
	}

	go files.relist()
	waitUntil(t, "the list is being read", func() bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return files.listing
	})
	given(t, a, "Another", filepath.Join(t.TempDir(), "another"))
	letGo()
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if _, listed := files.listedNow(); listed["Another"] {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the storage added meanwhile was never read")
		}
	}
}

// Storage that could not be written into the settings leaves nothing behind
// that the next try would trip over.
func TestStorageThatCouldNotBeSaved(t *testing.T) {
	a, _ := freshPC(t)
	dir := filepath.Join(t.TempDir(), "new")
	file, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	// As a program does that is reading it, and lets nobody change it meanwhile.
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := storage.Draft{Kind: storage.KindFolder, Path: dir}
	got := a.AddStorage(d, "Mine", storagePassword, true, "")
	syscall.CloseHandle(h)
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Error, "The storage is ready, but") || len(settings(t, a).Repos) != 0 || store.Has("repo-mine") {
		t.Fatalf("while the settings could not be written: %+v", got)
	}
	if r := given(t, a, "Mine", dir); r.Secret != "repo-mine" {
		t.Errorf("the second time its password is under %q", r.Secret)
	}
}

// A recovery sheet counts as kept once it is on the clipboard, which another program can have
// open.
func TestCopyingSaysWhetherItIsOnTheClipboard(t *testing.T) {
	was := toClipboard
	t.Cleanup(func() { toClipboard = was })
	on, held := "", true
	toClipboard = func(text string) bool {
		if !held {
			on = text
		}
		return !held
	}
	if msg := (&App{}).CopyText("the sheet"); msg == "" || on != "" {
		t.Errorf("while it is held it says %q, and %q is on it", msg, on)
	}
	held = false
	if msg := (&App{}).CopyText("the sheet"); msg != "" || on != "the sheet" {
		t.Errorf("then it says %q, and %q is on it", msg, on)
	}
}

func TestWhereARecoverySheetIsSaved(t *testing.T) {
	was, inside := withWindows, inThisPC
	withWindows = func(p string) bool { return strings.HasPrefix(p, "C:") }
	inThisPC = func(root string) bool { return strings.EqualFold(root, `D:\`) }
	t.Cleanup(func() { withWindows, inThisPC = was, inside })
	t.Setenv("OneDrive", `C:\Users\Ann\OneDrive`)
	box, usb := config.Repo{URL: "sftp://ann@nas:22/a", Backend: "sftp"}, config.Repo{URL: "E:/Backups", Backend: "local"}
	nas := config.Repo{URL: `\\NAS\backups`, Backend: "local"}
	for _, c := range []struct {
		r          config.Repo
		path, says string
	}{
		{box, `C:\Users\Ann\Documents\sheet.txt`, "only on this PC"},
		{box, `D:\sheet.txt`, "only on this PC"}, // another disk, in the same PC
		{box, `C:\Users\Ann\OneDrive\sheet.txt`, ""},
		{box, `\\nas\ann\sheet.txt`, ""},
		{usb, `e:\sheet.txt`, "same drive as the backups"},
		{nas, `\\nas\ann\sheet.txt`, "same computer as the backups"}, // in another of its folders
		{nas, `C:\Users\Ann\Documents\sheet.txt`, "only on this PC"},
	} {
		got, here := sheetNote(c.r, c.path)
		if (got == "") != (c.says == "") || !strings.Contains(got, c.says) || here != (c.says == "only on this PC") {
			t.Errorf("%s in %s: %q, and that it is only here is %v", c.r.URL, c.path, got, here)
		}
	}
	if got := sheetFile(`Ann's "NAS": 1`); got != "Spareshelf recovery sheet - Ann's -NAS-- 1.txt" {
		t.Errorf("it is called %q", got)
	}
	file := filepath.Join(t.TempDir(), "sheet.txt")
	if err := writeSheet(file, []byte("“x”")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "\ufeff“x”" {
		t.Errorf("it holds %q", b)
	}
}
