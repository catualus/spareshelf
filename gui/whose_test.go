package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// withFolders goes on as user, on a PC of that name with these folders on its list.
func withFolders(s *sharedStick, user, pc string, folders map[string]string) {
	s.Helper()
	s.pc(user, pc, func(c *config.Config) {
		c.Sources = nil
		for id, path := range folders {
			c.Sources = append(c.Sources, config.Source{ID: id, Name: filepath.Base(path), Kind: config.KindFolder,
				Category: "documents", Paths: []string{path}, Schedule: config.ScheduleManual, Enabled: true})
		}
	})
	ownFiles(s.T, s.App)
}

// backupsKnown is the backups that this PC's history has.
func backupsKnown(t *testing.T) []history.Run {
	t.Helper()
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := logf.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(runs, func(r history.Run) bool { return r.Action != history.ActionBackup })
}

// Two people have an account on one PC, each with a Spareshelf of their own, and one of them
// has given the other the password of their storage. Every install starts with a "documents",
// and both store under the name of the PC. The second one took the first one's backups for
// its own: it called its folder backed up, and would have deleted them along with it.
func TestWhoeverAddsStorageSaysWhoseBackupsAreInIt(t *testing.T) {
	network(t, nil)
	newRunner(t)
	s := newStick(t)
	pc, box := config.ThisPC(), filepath.Join(t.TempDir(), "box")
	d := storage.Draft{Kind: storage.KindFolder, Path: box}
	docs := func(user string) string { return s.at(user, "Documents") }

	s.file(filepath.Join(docs("ann"), "a.txt"), "ann's")
	withFolders(s, "ann", pc, map[string]string{"documents": docs("ann")})
	given(t, s.App, "Box", box)
	backUp(t, s.App, "Documents")
	s.file(filepath.Join(docs("ann"), "b.txt"), "ann's too")
	backUp(t, s.App, "Documents")
	var hers []string
	for _, r := range backupsKnown(t) {
		hers = append(hers, r.SnapshotID)
	}

	s.file(filepath.Join(docs("ben"), "c.txt"), "ben's")
	withFolders(s, "ben", pc, map[string]string{"documents": docs("ben")})
	add := func(which string) AddedStorage {
		t.Helper()
		got := s.AddStorage(d, "Box", storagePassword, false, which)
		if got.Error != "" || len(got.Wrong) != 0 || (got.Ask == nil) != (got.Name == "Box") {
			t.Fatalf("adding it with the answer %q: %+v", which, got)
		}
		return got
	}
	want := WhichPC{PCs: []StoredPC{{Name: pc, Folders: []string{"Documents"}, SameName: true, Account: true, paths: []string{docs("ann")}}},
		Apart: pc + " (ben)", Likely: noneOfThem}
	for _, which := range []string{"", onePC + "TOWER"} { // the second is no PC that has any there
		ask := add(which).Ask
		if ask == nil || time.Since(ask.PCs[0].At) > time.Minute {
			t.Fatalf("it asks %+v", ask)
		}
		ask.PCs[0].At = time.Time{}
		if !reflect.DeepEqual(*ask, want) {
			t.Errorf("it asks\n%+v\nwant\n%+v", *ask, want)
		}
		if cfg := settings(t, s.App); len(cfg.Repos) != 0 {
			t.Errorf("asking added %+v", cfg.Repos)
		}
	}
	add(noneOfThem)
	if r, _ := settings(t, s.App).Repo("Box"); r.PC != pc+" (ben)" {
		t.Errorf("ben's backups go by the name %q there", r.PC)
	}
	listNow(t)
	if runs := backupsKnown(t); len(runs) != 0 {
		t.Errorf("ben's history has ann's backups: %+v", runs)
	}
	if v := sourceView(t, s.App, "documents"); !v.NeverRun {
		t.Errorf("ben's folder is called backed up: %+v", v)
	}
	backUp(t, s.App, "Documents")
	p := s.PreviewRemoteDelete(t.Context(), "source", "documents", "Box")
	if p.Error != "" || len(p.SnapshotIDs) != 1 || slices.Contains(hers, p.SnapshotIDs[0]) {
		t.Errorf("deleting ben's folder would take %v, and these are ann's: %v (%s)", p.SnapshotIDs, hers, p.Error)
	}
	listNow(t)
	var names []string
	for _, g := range files.snapshotGroups() {
		names = append(names, g.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Documents", "Documents on " + pc}) {
		t.Errorf("Files lists %q", names)
	}

	// Removed, and added once more. Its own history says which of the two it is.
	if msg := s.RemoveStorage("Box"); msg != "" {
		t.Fatal(msg)
	}
	add("")
	if r, _ := settings(t, s.App).Repo("Box"); r.PC != pc+" (ben)" {
		t.Errorf("added again, ben's backups go by the name %q", r.PC)
	}

	// Ben's Spareshelf is installed anew, on a PC with one account: his own are the likeliest.
	listNow(t) // which reads his settings until then
	if err := os.RemoveAll(s.at("ben", "AppData")); err != nil {
		t.Fatal(err)
	}
	withFolders(s, "ben", pc, nil)
	if ask := add("").Ask; len(ask.PCs) != 2 || ask.Likely != onePC+pc+" (ben)" || ask.Apart != pc+" (ben 2)" || ask.PCs[0].Account || !ask.PCs[1].Account {
		t.Errorf("after a new install it asks %+v", ask)
	}
}

// A PC that takes the place of another carries on with its backups, whether it was set up
// from a stick or has only been given the storage. A folder that merely has the name of one
// which the other PC had somewhere else is not backed up by that.
func TestAPCCarriesOnWithTheBackupsOfAnother(t *testing.T) {
	network(t, nil)
	newRunner(t)
	s := newStick(t)
	box := filepath.Join(t.TempDir(), "box")
	d := storage.Draft{Kind: storage.KindFolder, Path: box}

	drive := filepath.Join(t.TempDir(), "drive", "Photos")
	s.file(filepath.Join(drive, "a.jpg"), "a picture")
	s.file(s.at("ann", "Documents", "a.txt"), "a letter")
	withFolders(s, "ann", "LAPTOP", map[string]string{"documents": s.at("ann", "Documents"), "photos": drive})
	given(t, s.App, "Box", box)
	backUp(t, s.App, "Documents")
	backUp(t, s.App, "Photos")

	// The next PC, with another user name, and Photos in another place.
	if err := os.RemoveAll(s.at("ann")); err != nil {
		t.Fatal(err)
	}
	s.file(s.at("anna", "Pictures", "Photos", "b.jpg"), "another picture")
	withFolders(s, "anna", "TOWER", map[string]string{"documents": s.at("anna", "Documents"), "photos": s.at("anna", "Pictures", "Photos")})
	ask := s.AddStorage(d, "Box", storagePassword, false, "").Ask
	if ask == nil || len(ask.PCs) != 1 || ask.PCs[0].Name != "LAPTOP" || !slices.Equal(ask.PCs[0].Folders, []string{"Documents", "Photos"}) ||
		ask.PCs[0].SameName || ask.PCs[0].Account || ask.Apart != "TOWER" || ask.Likely != "" {
		t.Fatalf("it asks %+v", ask)
	}
	if got := s.AddStorage(d, "Box", storagePassword, false, onePC+"LAPTOP"); got.Name != "Box" {
		t.Fatalf("%+v", got)
	}
	if cfg := settings(t, s.App); !cfg.Mine("Box", "LAPTOP") || cfg.PC != "TOWER" {
		t.Errorf("its backups go by the name %q there, and by %q elsewhere", cfg.NameIn("Box"), cfg.PC)
	}
	listNow(t)
	if runs := backupsKnown(t); len(runs) != 1 || runs[0].SourceID != "documents" || runs[0].Found.IsZero() {
		t.Errorf("of the backups there the history has %+v, want the one of Documents", runs)
	}
	if v := sourceView(t, s.App, "photos"); !v.NeverRun {
		t.Errorf("Photos, which was never backed up from there: %+v", v)
	}
	// They go on in one line, as on the PC before it.
	s.file(s.at("anna", "Documents", "a.txt"), "a letter")
	backUp(t, s.App, "Documents")
	all, err := opened(t, s.App, "Box").Snapshots(t.Context(), "source=documents")
	if err != nil || len(all) != 2 || slices.ContainsFunc(all, func(x restic.Snapshot) bool { return x.Hostname != "LAPTOP" }) {
		t.Errorf("Documents has these backups there: %+v, %v", all, err)
	}
}
