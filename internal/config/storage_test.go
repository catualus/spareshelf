package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// withStorage is the default configuration on a PC that has been given
// somewhere to put its backups, as a new install has not.
func withStorage() *Config {
	c := Default("restic")
	c.Repos = []Repo{
		{Name: "personal", URL: "rclone:", Backend: "rclone", Secret: "docs-archive"},
		{Name: "bulk", URL: "rclone:", Backend: "rclone", Secret: "bulk-archive"},
	}
	c.nameStorage()
	return c
}

// A new install comes with nobody's storage: no repository, no key, and no address
// of any kind.
func TestANewInstallNamesNobodysStorage(t *testing.T) {
	c := Default("restic")
	if len(c.Repos) != 0 || c.Keys != nil {
		t.Errorf("it comes with storage: %+v, keys %+v", c.Repos, c.Keys)
	}
	for _, cat := range c.Categories {
		if cat.Repo != "" {
			t.Errorf("%s goes to %q", cat.Name, cat.Repo)
		}
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if found := regexp.MustCompile(`(?i)storage-?box|hetzner|rclone|sftp|ssh`).Find(data); found != nil {
		t.Errorf("the settings of a new install mention %q", found)
	}
}

// Without storage no folder can be backed up, and each has to say that this is
// why. They are still folders someone expects to be protected.
func TestFoldersWaitForStorage(t *testing.T) {
	c := Default("restic")
	for _, s := range c.Sources {
		if c.Backupable(s) || !strings.Contains(c.BackupBlocker(s), ErrNoStorage.Error()) {
			t.Errorf("%s: %q", s.Name, c.BackupBlocker(s))
		}
		if !c.Resolve(s).Backupable() {
			t.Errorf("%s itself is taken for one that is not meant to be backed up", s.Name)
		}
	}
	if order := c.SourcesInRunOrder(); len(order) != 0 {
		t.Errorf("%d folders would run", len(order))
	}

	// Switched off is a reason of its own, and comes before having nowhere to
	// go: it stays the reason once there is storage.
	c.Sources[0].Enabled = false
	if why := c.BackupBlocker(c.Sources[0]); !strings.Contains(why, "paused") {
		t.Errorf("a folder that is switched off says %q", why)
	}
	if n := len(c.AwaitingStorage()); n != len(c.Sources)-1 {
		t.Errorf("%d folders wait for storage, want every one that is switched on", n)
	}

	// Another machine's storage, which is only looked after here, is not
	// somewhere to put anything.
	c.Repos = []Repo{serversOwn()}
	if len(c.AwaitingStorage()) != len(c.Sources)-1 || c.nameStorage() {
		t.Error("an external repository was taken for somewhere to back up to")
	}

	c.Repos = append(c.Repos, Repo{Name: "mine"})
	if n := len(c.AwaitingStorage()); n != 0 {
		t.Errorf("%d folders still wait for storage", n)
	}
	for _, s := range c.SourcesInRunOrder() {
		if s.Repo != "mine" {
			t.Errorf("%s goes to %q, want the storage that was added", s.Name, s.Repo)
		}
	}
}

// The recovery sheet of one's own storage can wait. That of somebody else's
// cannot: nobody else could ever open what is in it.
func TestNothingGoesToSomebodyElsesStorageBeforeItsSheetIsKept(t *testing.T) {
	c := Default("restic")
	c.Repos = []Repo{{Name: "mine", SheetDue: true}}
	if n := len(c.SourcesInRunOrder()); n != len(c.Sources) || len(c.AwaitingSheet()) != 0 {
		t.Errorf("with storage of one's own, %d folders are backed up and %v waits", n, c.AwaitingSheet())
	}
	c.Repos[0].LentBy = "Ann"
	if why := c.BackupBlocker(c.Sources[0]); !strings.Contains(why, "recovery sheet for “mine” has not been saved") {
		t.Errorf("with Ann's it says %q", why)
	}
	if got := c.AwaitingSheet(); len(c.SourcesInRunOrder()) != 0 || len(got) != 1 || got[0] != "mine" || len(c.SheetsDue()) != 1 {
		t.Errorf("with Ann's, %d folders are backed up and %v waits", len(c.SourcesInRunOrder()), got)
	}
	// Once she has taken it back there is nothing for that sheet to open.
	c.Repos[0].TakenBack = &TakenBack{}
	if c.Repos[0].NeedsSheet() || len(c.SheetsDue()) != 0 {
		t.Errorf("taken back, its sheet is still to be kept: %v", c.SheetsDue())
	}
	c.Repos[0].TakenBack = nil
	// Nothing of this PC's goes there, so nothing waits for it.
	c.Repos = append([]Repo{{Name: "other"}}, c.Repos...)
	for i := range c.Categories {
		c.Categories[i].Repo = "other"
	}
	if got := c.AwaitingSheet(); len(got) != 0 || len(c.SourcesInRunOrder()) != len(c.Sources) {
		t.Errorf("with nothing going there, %v waits", got)
	}
}

// A sheet that is on the PC alone, or from before something on it changed, is a thing to put
// right, and nothing waits for that. One that was on another PC alone went with it.
func TestASheetThatWillNotDo(t *testing.T) {
	c := Default("restic")
	c.Repos = []Repo{{Name: "theirs", LentBy: "Ann", SheetAmiss: SheetHere}, {Name: "new", SheetDue: true}, {Name: "mine"},
		{Name: "gone", LentBy: "Bob", SheetAmiss: SheetOld, TakenBack: &TakenBack{}}}
	for i := range c.Repos[1:3] {
		c.Repos[1+i].OutdateSheet() // "new" has none that could be out of date
	}
	if c.Repos[1].SheetAmiss != "" {
		t.Errorf("a sheet that nobody has kept is %q", c.Repos[1].SheetAmiss)
	}
	if got := c.SheetsAmiss(); !slices.Equal(got, []AmissSheet{{"theirs", SheetHere}, {"mine", SheetOld}}) {
		t.Errorf("what is wrong with them: %+v", got)
	}
	if due := c.SheetsDue(); !slices.Equal(due, []string{"new"}) || len(c.AwaitingSheet()) != 0 || c.BackupBlocker(c.Sources[0]) != "" {
		t.Errorf("those of %q are to be kept, and a backup says %q", due, c.BackupBlocker(c.Sources[0]))
	}
	c.TakeOver()
	if got := c.SheetsAmiss(); !slices.Equal(got, []AmissSheet{{"mine", SheetOld}}) || !slices.Equal(c.SheetsDue(), []string{"theirs", "new"}) {
		t.Errorf("on the next PC: %+v, and those of %q are to be kept", got, c.SheetsDue())
	}
}

func TestTheKindOfStorageIsReadOffItsAddress(t *testing.T) {
	for url, want := range map[string]string{
		`D:\Backups`: "local", "D:/Backups": "local", `\\nas\backups`: "local", "local:D:/Backups": "local",
		"sftp:me@example.com:/backups": "sftp", "rest:https://example.com/": "rest",
		"s3:https://s3.example.com/bucket": "s3", "rclone:": "rclone", "b2:bucket:path": "b2",
	} {
		if got := BackendOf(url); got != want {
			t.Errorf("%s is %q storage, want %q", url, got, want)
		}
	}
}

// Storage is written into the file by hand. Two slips in it were accepted, and
// then nothing was ever found there: a path with single backslashes, half of
// which JSON reads as something else, and an entry with no name, which is how
// everything knows that there is no storage.
func TestSlipsInWrittenStorageArePutRight(t *testing.T) {
	for entry, want := range map[string]Repo{
		`{"name":"usb", "url":"D:\backups"}`:     {Name: "usb", URL: `D:\backups`, Backend: "local", Secret: "repo-usb"},
		`{"name":"usb", "url":"E:\new\files\t"}`: {Name: "usb", URL: `E:\new\files\t`, Backend: "local", Secret: "repo-usb"},
		`{"name":"nas", "url":"\\nas\backups"}`:  {Name: "nas", URL: `\\nas\backups`, Backend: "local", Secret: "repo-nas"},
		`{"url":"sftp:me@example.com:/backups"}`: {Name: "storage", URL: "sftp:me@example.com:/backups", Backend: "sftp", Secret: "repo-storage"},
		// Written as JSON wants them, they are not touched.
		`{"name":"usb", "url":"D:\\backups"}`:       {Name: "usb", URL: `D:\backups`, Backend: "local", Secret: "repo-usb"},
		`{"name":"nas", "url":"\\\\nas\\backups"}`:  {Name: "nas", URL: `\\nas\backups`, Backend: "local", Secret: "repo-nas"},
		`{"name":"nas", "url":"//nas/new/backups"}`: {Name: "nas", URL: "//nas/new/backups", Backend: "local", Secret: "repo-nas"},
	} {
		p := settingsFile(t)
		if err := Default("restic").Save(); err != nil {
			t.Fatal(err)
		}
		put(t, p, strings.Replace(read(t, p), `"repos": []`, `"repos": [`+entry+`]`, 1))
		for range 2 { // as it is read, and as it was then written down
			c, err := Load()
			if err != nil {
				t.Fatalf("%s: %v", entry, err)
			}
			if len(c.Repos) != 1 || !reflect.DeepEqual(c.Repos[0], want) {
				t.Errorf("%s is read as %+v", entry, c.Repos)
			}
			if got := c.FirstBackupRepo(); got != want.Name || c.Categories[0].Repo != want.Name {
				t.Errorf("%s: folders go to %q, %s to %q", entry, got, c.Categories[0].Name, c.Categories[0].Repo)
			}
		}
	}

	// Two with no name are two.
	c := Default("restic")
	c.Repos = []Repo{{URL: "D:/one"}, {Name: "storage", URL: "D:/two"}, {URL: "D:/three"}}
	c.nameStorage()
	names, secrets := map[string]bool{}, map[string]bool{}
	for _, r := range c.Repos {
		names[r.Name], secrets[r.Secret] = true, true
	}
	if len(names) != 3 || len(secrets) != 3 || names[""] {
		t.Errorf("three places are called %v, and their passwords kept as %v", names, secrets)
	}
}

// Where a folder goes is settled by the first storage added, and stays settled.
// Worked out from the order of the list each time, it would change with the
// list, and the folders' history would be left behind in the other one.
func TestTheFirstStorageIsWrittenDown(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	if err := Default("restic").Save(); err != nil {
		t.Fatal(err)
	}
	add := func(r Repo) *Config {
		t.Helper()
		if err := Update(func(c *Config) error { c.Repos = append([]Repo{r}, c.Repos...); return nil }); err != nil {
			t.Fatal(err)
		}
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	secrets := map[string]bool{}
	for _, name := range []string{"first", "The second: D", "the-second-d"} {
		// As someone writes it by hand: what it is called and where it is.
		c := add(Repo{Name: name, URL: "D:/" + name})
		for _, s := range c.Sources {
			if got := c.Resolve(s).Repo; got != "first" {
				t.Errorf("with %q added at the top, %s goes to %q", name, s.Name, got)
			}
		}
		// Its password is kept in a file, so what it is kept under has to be
		// a name one can have.
		r, _ := c.Repo(name)
		if r.Secret == "" || strings.ContainsAny(r.Secret, `/\:*?"<>| `) || secrets[r.Secret] {
			t.Errorf("the password of %q would be kept as %q", name, r.Secret)
		}
		secrets[r.Secret] = true
		if r.Backend != "local" {
			t.Errorf("a folder on this PC was taken for %q storage", r.Backend)
		}
	}
	// It is in the file, not only in what Load made of it.
	if c, err := Load(); err != nil || c.Categories[0].Repo != "first" {
		t.Errorf("the settings file sends %q to %q: %v", c.Categories[0].Name, c.Categories[0].Repo, err)
	}
	if err := Update(func(c *Config) error {
		if c.nameStorage() {
			return errors.New("the settings file did not say where its folders go")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}
