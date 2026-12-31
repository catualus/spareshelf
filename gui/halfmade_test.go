package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// Spareshelf writes the config of a lent space itself, straight to its name, and where the line
// dropped in the middle of that there is one with nothing in it. It was looked at with the
// password of that try each time that somebody began again, and restic complained of the file.
// Of one's own storage restic has left its key as well.
func TestStorageThatIsCutOffAtItsConfig(t *testing.T) {
	for _, owner := range []string{"Cat", ""} {
		t.Run("of "+owner, func(t *testing.T) {
			a, _ := freshPC(t)
			d := storage.Draft{Kind: storage.KindFolder, Path: filepath.Join(t.TempDir(), "space")}
			if owner != "" {
				if err := d.Give(t.Context(), storage.Terms{Version: 1, ID: "x", Owner: owner, LimitBytes: storage.MinSpace}); err != nil {
					t.Fatal(err)
				}
			}
			first := storage.NewPassword()
			r, err := makeStorage(t.Context(), settings(t, a).ResticBinary, d, first)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(r.Folder(), "config")); err != nil { // restic has it be read only
				t.Fatal(err)
			}
			writeText(t, filepath.Join(r.Folder(), "config"), "")
			if was, err := begunWith(r); err != nil || was != first {
				t.Fatalf("it was begun with %q, %v", was, err)
			}
			if c := a.CheckStorage(t.Context(), d); c.Error != "" || c.Found {
				t.Errorf("looking there again: %+v", c)
			}
			if got := a.AddStorage(d, "Mine", storage.NewPassword(), true, ""); got.Error != "" || got.Name != "Mine" {
				t.Errorf("begun again: %+v", got)
			}
		})
	}
}

// halfMade is storage that was made and never got into the settings, which another program
// had open just then.
func halfMade(t *testing.T, a *App, d storage.Draft) {
	t.Helper()
	file, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	unlock := heldOpen(t, file, syscall.FILE_SHARE_READ)
	got := a.AddStorage(d, "Mine", storagePassword, true, "")
	unlock()
	if !strings.HasPrefix(got.Error, "The storage is ready, but") || len(settings(t, a).Repos) != 0 || len(pending(t)) != 1 {
		t.Fatalf("while the settings could not be written: %+v, with %q kept", got, pending(t))
	}
}

// anotherPCStores backs a folder up as another PC does that uses the same storage.
func anotherPCStores(t *testing.T, repo *restic.Repo, folder string, tags ...string) {
	t.Helper()
	repo.Host = "ANOTHER-PC"
	if _, err := repo.Backup(t.Context(), []string{folder}, restic.BackupOptions{Tags: tags}, func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
}

// Storage whose making was cut off is not somebody's backups that want a password from a sheet
// that never was. It goes on being made, with the password it was begun with.
func TestStorageThatWasBegunGoesOn(t *testing.T) {
	a, _ := freshPC(t)
	d := storage.Draft{Kind: storage.KindFolder, Path: filepath.Join(t.TempDir(), "new")}
	halfMade(t, a, d)

	c := a.CheckStorage(t.Context(), d)
	if c.Error != "" || c.Found || c.Unused || c.Password != storagePassword || c.Name == "" {
		t.Fatalf("looking there again: %+v", c)
	}
	// The page still has the form of the first try, and another password in it.
	if got := a.AddStorage(d, "Mine", "another password altogether", true, ""); !strings.Contains(got.Error, "with another password. Check again") {
		t.Errorf("with another password: %+v", got)
	}
	if c := a.CheckStorage(t.Context(), d); c.Password != storagePassword {
		t.Errorf("after that it goes on with %+v", c)
	}
	if got := a.AddStorage(d, c.Name, c.Password, true, ""); got.Error != "" || got.Name != c.Name {
		t.Fatalf("going on with it: %+v", got)
	}
	r, _ := settings(t, a).Repo(c.Name)
	if stored(t, r.Secret) != storagePassword || !r.SheetDue || r.ID == "" {
		t.Errorf("in the settings: %+v", r)
	}
	if n := pending(t); len(n) != 0 {
		t.Errorf("still among the passwords: %q", n)
	}
}

// restic has made it, and the line drops when it is looked at once more, or when it is asked for
// its ID. Then it is there, and what opens it is known to nobody but this PC.
func TestALineThatDropsAtTheEndOfTheMaking(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"1", "2"} {
		a, _ := freshPC(t)
		top := filepath.Join(t.TempDir(), "new")
		d := storage.Draft{Kind: storage.KindFolder, Path: top}
		t.Setenv(resticReal, settings(t, a).ResticBinary)
		t.Setenv(resticAsked, filepath.Join(t.TempDir(), "asked.txt"))
		t.Setenv(resticDrops, at)
		if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = self; return nil }); err != nil {
			t.Fatal(err)
		}
		got := a.AddStorage(d, "Mine", storagePassword, true, "")
		if got.Error == "" {
			t.Errorf("run %s after it was made: %+v", at, got)
		}
		if _, err := os.Stat(filepath.Join(top, "config")); err != nil {
			asked, _ := os.ReadFile(os.Getenv(resticAsked))
			t.Fatalf("run %s: it was not made: %v, and it said %+v, after\n%s", at, err, got, asked)
		}
		if n := pending(t); len(n) != 1 {
			t.Errorf("run %s: what opens it is kept as %q", at, n)
		}
		t.Setenv(resticDrops, "")
		c := a.CheckStorage(t.Context(), d)
		if c.Error != "" || c.Password != storagePassword {
			t.Errorf("run %s: looking there again: %+v", at, c)
		}
		if got := a.AddStorage(d, c.Name, c.Password, true, ""); got.Error != "" {
			t.Errorf("run %s: going on with it: %+v", at, got)
		}
	}
}

// Meanwhile somebody has used it: whoever had copied the password off the page.
func TestStorageThatWasBegunAndIsInUse(t *testing.T) {
	a, home := freshPC(t, "Letters")
	dir := filepath.Join(t.TempDir(), "new")
	d := storage.Draft{Kind: storage.KindFolder, Path: dir}
	halfMade(t, a, d)
	in := a.AddStorage(d, "Mine", storagePassword, true, "")
	if in.Error != "" {
		t.Fatal(in.Error)
	}
	anotherPCStores(t, opened(t, a, "Mine"), filepath.Join(home, "Letters"))
	if msg := a.RemoveStorage("Mine"); msg != "" {
		t.Fatal(msg)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(begunAs(r), storagePassword); err != nil {
		t.Fatal(err)
	}

	c := a.CheckStorage(t.Context(), d)
	if c.Error != "" || !c.Found || c.Unused || c.Password != storagePassword {
		t.Fatalf("with a backup in it: %+v", c)
	}
	if got := a.AddStorage(d, "Mine", c.Password, false, noneOfThem); got.Error != "" || got.Name != "Mine" {
		t.Fatalf("adding it: %+v", got)
	}
	if n := pending(t); len(n) != 0 {
		t.Errorf("still among the passwords: %q", n)
	}
}

// What another PC made and nobody ever used has no backups that a password could be on a
// sheet for. And what nothing was begun of here leaves no password behind.
func TestStorageThatNobodyHasUsed(t *testing.T) {
	a, home := freshPC(t, "Letters")
	d := storage.Draft{Kind: storage.KindFolder, Path: filepath.Join(t.TempDir(), "theirs")}
	r, err := d.Make(t.Context(), settings(t, a).ResticBinary, "a password of somebody else", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || !c.Found || !c.Unused || c.Password != "" {
		t.Errorf("nothing was stored in it yet: %+v", c)
	}
	if got := a.AddStorage(d, "Mine", storagePassword, true, ""); !strings.Contains(got.Error, "There are backups there already") {
		t.Errorf("made over it: %+v", got)
	}
	if n := pending(t); len(n) != 0 {
		t.Errorf("a password of nothing is kept: %q", n)
	}

	if got := a.AddStorage(d, "Mine", "a password of somebody else", false, ""); got.Error != "" {
		t.Fatalf("with its password: %+v", got)
	}
	anotherPCStores(t, opened(t, a, "Mine"), filepath.Join(home, "Letters"))
	if msg := a.RemoveStorage("Mine"); msg != "" {
		t.Fatal(msg)
	}
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || !c.Found || c.Unused {
		t.Errorf("with a backup in %s: %+v", r.URL, c)
	}

	// A password that was kept for what is gone by now stands in nobody's way.
	if err := os.RemoveAll(d.Path); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(begunAs(r), "what it was to get once"); err != nil {
		t.Fatal(err)
	}
	if c := a.CheckStorage(t.Context(), d); c.Error != "" || c.Found || c.Password != "" {
		t.Errorf("where nothing is any more: %+v", c)
	}
	if r := given(t, a, "Mine", d.Path); stored(t, r.Secret) != storagePassword || len(pending(t)) != 0 {
		t.Errorf("made anew: %+v, and %q is kept", r, pending(t))
	}
}

// Quitting waits for storage that is being made, and lets none be begun after that.
func TestQuittingWaitsForStorageThatIsBeingMade(t *testing.T) {
	was := trayStatus
	trayStatus = &trayState{wake: make(chan struct{}, 1)}
	t.Cleanup(func() { trayStatus = was })

	addingStorage.Lock()
	if storageMade(300 * time.Millisecond) {
		t.Error("it did not wait")
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		addingStorage.Unlock()
	}()
	if !storageMade(20 * time.Second) {
		t.Fatal("it gave up before the storage was made")
	}
	defer addingStorage.Unlock()
	if tip, _ := trayStatus.wantedLocked(); !strings.Contains(tip, "before quitting") {
		t.Errorf("meanwhile the tray says %q", tip)
	}
	if got := (&App{}).AddStorage(storage.Draft{}, "Mine", storagePassword, true, ""); !strings.Contains(got.Error, "Wait until that is done") {
		t.Errorf("then it begins another: %+v", got)
	}
}
