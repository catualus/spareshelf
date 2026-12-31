package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/storage"
)

// saidThere is what Cat, whose storage it is, writes down in a space that is in folder.
func saidThere(t *testing.T, folder string, terms storage.Terms) {
	t.Helper()
	terms.Version, terms.Owner, terms.LimitBytes = 1, "Cat", storage.MinSpace
	b, err := json.Marshal(terms)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, storage.TermsFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// listed waits until the list of what is stored has been read.
func listed(t *testing.T) {
	t.Helper()
	waitUntil(t, "the list of files", func() bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return !files.listing && !files.again
	})
}

// during starts a job that stores something in a folder, and does then once some of it is
// there.
func during(t *testing.T, folder string, start func() string, then func()) {
	t.Helper()
	arrived := func() (n int) {
		_ = filepath.WalkDir(filepath.Join(folder, "data"), func(_ string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	before := arrived()
	if msg := start(); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "some of it to arrive", func() bool { return arrived() > before })
	then()
	idle(t, runner)
}

// theirs is a PC with folders that are backed up every hour, and with storage that Cat gave
// it in a folder.
func theirs(t *testing.T, terms storage.Terms, folders ...string) (a *App, home, folder string) {
	t.Helper()
	onAnotherDrive(t)
	a, home = freshPC(t, folders...)
	folder = t.TempDir()
	saidThere(t, folder, terms)
	givenWith(t, a, "Theirs", folder, a.SuggestPassword())
	if msg := a.StorageSheetKept("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			c.Sources[i].Schedule = "1h"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, home, folder
}

// emptied is what is left of a space once all the backups in it are deleted.
func emptied(t *testing.T, folder string) {
	t.Helper()
	for _, name := range []string{"config", "keys", "data", "index", "snapshots", "locks"} {
		if err := os.RemoveAll(filepath.Join(folder, name)); err != nil {
			t.Error(err)
		}
	}
}

// tells is what the monitor and the tray say.
func tells(t *testing.T, a *App) string {
	t.Helper()
	cfg := settings(t, a)
	res, msg, failing := beat.assessNow(cfg)
	well, says := trayVerdict(cfg, res, failing)
	if well != (res == health.Success) {
		t.Errorf("the tray says %q, and the monitor %q", says, msg)
	}
	if well {
		return "all is well"
	}
	return msg
}

// Nothing is sent for a folder that is as it was, for up to a week. That the backups of it
// were deleted would be found out by the next one that is, and until then all was well.
func TestTheirStorageIsTakenBackWhileNothingChanges(t *testing.T) {
	a, _, folder := theirs(t, storage.Terms{}, "Photos")
	photos := backUp(t, a, "Photos")
	files.relist()
	for more := true; more; { // so that there is something to compare the folder with
		files.run(files.next())
		files.mu.Lock()
		more = len(files.queue) > 0
		files.mu.Unlock()
	}
	saidThere(t, folder, storage.Terms{TakenBack: true})
	emptied(t, folder)

	// Which is a day later.
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	stored := lastRun(t)
	stored.Started = stored.Started.AddDate(0, 0, -1)
	if err := os.Remove(log.Path); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(stored); err != nil {
		t.Fatal(err)
	}
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	s.step(time.Now()) // which has it compared, and that asks for another step
	<-s.kicks
	idle(t, runner)
	if run := lastRun(t); run.SourceID != photos || !run.Unchanged || run.Outcome != history.OutcomeSuccess {
		t.Fatalf("it was to be found unchanged: %+v", run)
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("nobody can know yet, and it says %s", says)
	}
	files.relist() // as it comes by itself after every run
	listed(t)
	if r, _ := settings(t, a).Repo("Theirs"); r.TakenBack == nil {
		t.Error("the settings do not know about it")
	}
	// It is told that without the name of a person.
	if says := tells(t, a); !strings.HasSuffix(says, "“Theirs” was taken back by its owner, so its folders are no longer backed up") {
		t.Errorf("the monitor: %s", says)
	}
	waitUntil(t, "Files without it", func() bool { // the storage is asked again after that
		v := a.FilesRoots()
		return len(v.Roots) == 0 && v.Error == "" && len(v.Lost) == 1
	})
}

// Cat takes the space back and gives it away anew, in the same place, before this PC is on
// again. The note that says so was about the old one, and is gone.
func TestTheirStorageIsGivenAwayAgain(t *testing.T) {
	a, _, folder := theirs(t, storage.Terms{ID: "first"}, "Photos", "Films")
	photos, films := backUp(t, a, "Photos"), configIDFor(t, a, "Films")
	if msg := a.StartArchiveSource(films, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	emptied(t, folder)
	saidThere(t, folder, storage.Terms{ID: "second"})
	if msg := a.StartBackup(photos); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "Cat has taken back the space they gave you, and the backups in it are deleted.") {
		t.Errorf("a backup by then: %+v", s)
	}
	if r, _ := settings(t, a).Repo("Theirs"); r.TakenBack == nil || !slices.Equal(r.TakenBack.Archived, []string{"Films"}) {
		t.Errorf("the settings: %+v", r)
	}

	// It is this PC's again once the old one is off the list, as that says.
	there := storage.Draft{Kind: storage.KindFolder, Path: folder}
	if got := a.AddStorage(there, "Again", a.SuggestPassword(), true, ""); !strings.Contains(got.Error, "remove “Theirs” in Settings first") {
		t.Errorf("the same place again: %+v", got)
	}
	if msg := a.RemoveStorage("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	if r := givenWith(t, a, "Again", folder, a.SuggestPassword()); r.LentBy != "Cat" || r.LentID != "second" {
		t.Errorf("the settings have %+v", r)
	}
	if msg := a.StorageSheetKept("Again"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	// Until it is backed up there it has no backup. That the last one failed was about the
	// old space, and so was what to do about it.
	for _, s := range a.Sources().Sources {
		if s.ID == photos && (!s.Deleted || !s.NeverRun || s.LastError != "") {
			t.Errorf("Folders, before its first backup there: %+v", s)
		}
	}
	for _, p := range a.buildDashboard(true).Protection {
		if p.SourceID == photos && (!p.Deleted || !p.NeverRun || p.LastError != "") {
			t.Errorf("Home, before its first backup there: %+v", p)
		}
	}
	backUp(t, a, "Photos")
	if run := lastRun(t); run.Repo != "Again" || run.Outcome != history.OutcomeSuccess {
		t.Errorf("the next backup: %+v", run)
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("with everything in the new one: %s", says)
	}
}

// Of a folder that was only there nothing is left to back up, and no storage helps. It was
// late for good, and said so every day. One of which something is still here is backed up
// like any other.
func TestAFolderWhoseArchiveIsLost(t *testing.T) {
	a, home, folder := theirs(t, storage.Terms{}, "Photos", "Films", "Tapes")
	backUp(t, a, "Photos")
	for _, name := range []string{"Films", "Tapes"} {
		if msg := a.StartArchiveSource(configIDFor(t, a, name), nil); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
	}
	if says := tells(t, a); says != "all is well" {
		t.Fatalf("with everything archived: %s", says)
	}
	putFile(t, filepath.Join(home, "Tapes"), "since.txt", 10)
	recordRun(history.Run{Started: time.Now(), Action: history.ActionCheck, SourceID: history.RepoID("Theirs"), Repo: "Theirs",
		Outcome: history.OutcomeFailed, Damaged: true, ErrorMessage: "some of it is damaged"})
	if v := a.buildDashboard(true); len(v.Damaged) != 1 {
		t.Fatalf("after a check that found damage: %+v", v.Damaged)
	}
	saidThere(t, folder, storage.Terms{TakenBack: true})
	emptied(t, folder)
	a.buildDashboard(false) // finds out
	if v := a.buildDashboard(true); len(v.Lost) != 1 || !slices.Equal(v.Lost[0].Archived, []string{"Films", "Tapes"}) || len(v.Damaged) != 0 {
		t.Fatalf("Home: %+v, damaged %+v", v.Lost, v.Damaged)
	}
	cfg := settings(t, a)
	for name, on := range map[string]bool{"Photos": true, "Films": false, "Tapes": true} {
		if s, _ := cfg.Source(configIDFor(t, a, name)); s.Enabled != on || s.Archived {
			t.Errorf("%s: %+v", name, s)
		}
	}
	if says := tells(t, a); !strings.HasSuffix(says, "2 of 2 scheduled folders need attention\n"+
		"“Theirs” was taken back by its owner, so its folders are no longer backed up. What was archived there is lost: Films and Tapes") {
		t.Errorf("once it is taken back: %s", says)
	}

	// They do what Home says: other storage, and off the list with that one.
	given(t, a, "Mine", filepath.Join(t.TempDir(), "mine"))
	if msg := a.StorageSheetKept("Mine"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	backUp(t, a, "Photos")
	backUp(t, a, "Tapes")
	if msg := a.RemoveStorage("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("with that done: %s", says)
	}
	v, onDisks := a.buildDashboard(true), 0
	for _, p := range v.Protection {
		if p.Name == "Films" && p.Enabled || p.Name != "Films" && (p.Overdue || p.NeverRun) {
			t.Errorf("Home: %+v", p)
		}
	}
	for _, d := range v.LocalDisks {
		onDisks += d.Sources
	}
	if onDisks != 2 {
		t.Errorf("Home counts %d folders on this PC's disks: %+v", onDisks, v.LocalDisks)
	}
}

// It can also end before anything of this PC's is in it. Then the steps to begin with are
// those of a PC without storage.
func TestTheirStorageIsTakenBackAtOnce(t *testing.T) {
	a, _, folder := theirs(t, storage.Terms{}, "Photos")
	if s := a.Setup(); s == nil || s.NoStorage || len(s.Repos) != 1 {
		t.Errorf("at first: %+v", s)
	}
	saidThere(t, folder, storage.Terms{TakenBack: true})
	emptied(t, folder)
	a.buildDashboard(false) // finds out
	if s := a.Setup(); s == nil || !s.NoStorage || len(s.Repos) != 0 || len(s.SheetsDue) != 0 {
		t.Errorf("once it is taken back: %+v", s)
	}
}

// Cat empties the folder by hand while a backup goes into it, the note with the rest. To
// restic that is a backup like any other.
func TestTheirStorageIsDeletedByHand(t *testing.T) {
	a, home, folder := theirs(t, storage.Terms{}, "Photos")
	photos := backUp(t, a, "Photos")
	putNoise(t, filepath.Join(home, "Photos"), "new.raw", 100<<20)
	during(t, folder, func() string { return a.StartBackup(photos) }, func() {
		for _, name := range []string{storage.TermsFile, "config", "keys", "snapshots", "index"} {
			if err := os.RemoveAll(filepath.Join(folder, name)); err != nil {
				t.Error(err)
			}
		}
	})
	if run := lastRun(t); run.Outcome != history.OutcomeFailed || run.SnapshotID != "" || run.Stopped ||
		!strings.HasPrefix(run.ErrorMessage, "Everything that was kept there was deleted while this backup ran, and this backup with it.") {
		t.Errorf("%+v", run)
	}
	if r, _ := settings(t, a).Repo("Theirs"); r.TakenBack != nil {
		t.Error("it counts as taken back, and Cat never said so")
	}
}

// Only a folder that is archived there is left, and nothing is ever stored for one. That Cat had
// stopped the space came out when a backup was turned away, so nobody heard of it, and the next
// thing that they did was that the archive was lost.
func TestWhatIsArchivedInAStoppedSpace(t *testing.T) {
	a, _, folder := theirs(t, storage.Terms{}, "Films", "Photos")
	films, photos := configIDFor(t, a, "Films"), configIDFor(t, a, "Photos")
	if msg := a.StartArchiveSource(films, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	backUp(t, a, "Photos")
	given(t, a, "Mine", t.TempDir())
	if msg := a.SetSourceStorage(photos, []string{"Mine"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	backUp(t, a, "Photos")
	hears := func(terms storage.Terms) StorageView {
		t.Helper()
		b, err := json.Marshal(terms)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, storage.TermsFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		files.relist() // as it comes by itself once a day, where there is nothing to do
		listed(t)
		for _, s := range a.Settings().Storage {
			if s.Name == "Theirs" {
				return s
			}
		}
		t.Fatal("it is not in Settings any more")
		return StorageView{}
	}
	open := storage.Terms{Version: 1, Owner: "Cat", LimitBytes: 5 * storage.MinSpace}
	if v := hears(open); v.LimitBytes != open.LimitBytes || v.Stopped {
		t.Errorf("made larger, Settings have %+v", v)
	}
	if sheet := a.StorageSheet("Theirs"); !strings.Contains(sheet.Text, "Cat, who gave you 5.0 GiB of it") {
		t.Errorf("and the recovery sheet says:\n%s", sheet.Text)
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("before it is stopped: %s", says)
	}

	shut := open
	shut.Stopped = true
	if v := hears(shut); !v.Stopped || v.LimitBytes != open.LimitBytes {
		t.Errorf("stopped, Settings have %+v", v)
	}
	const says = "The storage needs attention\n“Theirs” was stopped by its owner. Archived only there: Films. Bring it back while you can"
	if got := tells(t, a); got != says {
		t.Errorf("the monitor: %s", got)
	}
	want := []StoppedStorage{{Name: "Theirs", LentBy: "Cat", Archived: []OnlyThere{{ID: films, Name: "Films"}}}}
	if v := a.buildDashboard(true); !reflect.DeepEqual(v.Stopped, want) || len(v.Repos) != 2 || !v.Repos[0].Stopped {
		t.Errorf("Home: %+v, %+v", v.Stopped, v.Repos)
	}

	// A copy of it somewhere else, and it is not all that urgent any more.
	other := config.ArchivedTo{Repo: "Mine", Snapshot: "0123456789"}
	if err := a.updateCfg(func(c *config.Config) error {
		s, _ := c.Source(films)
		return c.SetArchived(films, config.ArchivedTo{Repo: "Theirs", Snapshot: s.ArchiveSnapshot}, other)
	}); err != nil {
		t.Fatal(err)
	}
	cfg := settings(t, a)
	if got := stoppedStorage(cfg, nil); len(got) != 1 || len(got[0].Archived) != 0 {
		t.Errorf("with another copy of it: %+v", got)
	}
	// Which turns out to be gone again.
	if got := stoppedStorage(cfg, []LostArchive{{ID: films, From: []LostFrom{{Repo: "Mine"}}, In: []string{"Theirs"}}}); len(got) != 1 ||
		!reflect.DeepEqual(got[0].Archived, want[0].Archived) {
		t.Errorf("with that copy gone: %+v", got)
	}
	// And with nothing left of it anywhere there is nothing to bring back.
	if got := stoppedStorage(cfg, []LostArchive{{ID: films, From: []LostFrom{{Repo: "Mine"}, {Repo: "Theirs"}}}}); len(got) != 1 ||
		len(got[0].Archived) != 0 {
		t.Errorf("with both gone: %+v", got)
	}

	if v := hears(open); v.Stopped {
		t.Errorf("open again, Settings have %+v", v)
	}
	if got := tells(t, a); strings.Contains(got, "Theirs” was stopped") {
		t.Errorf("open again, the monitor says: %s", got)
	}
}

// Cat opens the space again. What was turned away meanwhile had its turn, and the next one could
// be a day away.
func TestTheirStorageIsOpenAgain(t *testing.T) {
	a, _, folder := theirs(t, storage.Terms{}, "Photos")
	saidThere(t, folder, storage.Terms{Stopped: true})
	photos := configIDFor(t, a, "Photos")
	if msg := a.SetSourceSchedule(photos, "24h"); msg != "" {
		t.Fatal(msg)
	}
	due := func() bool {
		t.Helper()
		cfg := settings(t, a)
		src, _ := cfg.Source(photos)
		run := lastRun(t)
		d, _ := whenDue(cfg, src, history.ByPlace{{Source: photos, Repo: "Theirs"}: run}, run.Started.Add(2*schedule.RetryAfter))
		return d.Due
	}
	if msg := a.StartBackup(photos); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if run := lastRun(t); !run.Stopped {
		t.Fatalf("it was to be turned away: %+v", run)
	}
	if r, _ := settings(t, a).Repo("Theirs"); !r.Stopped {
		t.Error("the settings do not know of it")
	}
	if due() {
		t.Error("it is tried again before its turn, and nothing has changed")
	}
	// Whoever chooses where a folder goes, or what may leave this PC, hears of it before.
	const says = "Cat has stopped “Theirs”, so nothing more can be stored there for now"
	if v := sourceView(t, a, photos); v.CanArchive || v.Blocker != says || !v.Stopped || !v.Copies[0].Stopped {
		t.Errorf("its row: %v, %q, %+v", v.CanArchive, v.Blocker, v.Copies)
	}
	if v := a.Sources(); !v.Targets[0].Stopped || !v.Categories[0].To[0].Stopped || reclaimable(settings(t, a), nil) != 0 {
		t.Errorf("where a folder can go: %+v, and those of %s to %+v", v.Targets, v.Categories[0].Name, v.Categories[0].To)
	}
	saidThere(t, folder, storage.Terms{})
	a.buildDashboard(false) // finds out
	if r, _ := settings(t, a).Repo("Theirs"); r.Stopped {
		t.Error("the settings do not know that it is open again")
	}
	if !due() {
		t.Error("it is not due yet, though it was turned away for no reason of its own")
	}
	if v := sourceView(t, a, photos); !v.CanArchive || v.Stopped || v.Copies[0].Stopped || a.Sources().Targets[0].Stopped {
		t.Errorf("open again, its row: %v, %q, %+v", v.CanArchive, v.Blocker, v.Copies)
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("while it is about to be backed up: %s", says)
	}
}

// Whoever lent the storage stops it, and later takes it back. However this PC finds out,
// nothing in it is called backed up after that, and that is said instead of what restic
// makes of it: that a repository does not exist.
func TestTheirStorageIsStoppedAndTakenBack(t *testing.T) {
	const deleted = "Cat has taken back the space they gave you, and the backups in it are deleted."
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos", "Films", "Clips")
	folder := t.TempDir()
	saidThere(t, folder, storage.Terms{})
	if r := givenWith(t, a, "Theirs", folder, a.SuggestPassword()); r.Folder() != folder {
		t.Fatalf("it is in %s", r.Folder())
	}
	if msg := a.StorageSheetKept("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	old := putNoise(t, filepath.Join(home, "Clips"), "old.mkv", 1000)
	if err := os.Chtimes(old, time.Now().AddDate(0, -1, 0), time.Now().AddDate(0, -1, 0)); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			switch s := &c.Sources[i]; s.Name {
			case "Photos":
				s.Schedule = "04:00"
			case "Clips":
				s.AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	photos, films := backUp(t, a, "Photos"), configIDFor(t, a, "Films")
	backUp(t, a, "Clips")
	if msg := a.StartArchiveSource(films, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	files.relist()
	if s, _ := settings(t, a).Source(films); !s.Archived {
		t.Fatalf("Films were not archived: %+v", runner.snapshot())
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the old recording was not archived: %v", err)
	}
	const recordings = "Clips — archived recordings"
	groups := files.snapshotGroups()
	if !slices.ContainsFunc(groups, func(g *filesGroup) bool { return g.Name == recordings }) {
		t.Fatalf("Files has no %q", recordings)
	}

	// ---- stopped in the middle of an archive: it is stored, and stays here as well, for
	// mostly the next thing is that it is taken back
	picture := putNoise(t, filepath.Join(home, "Photos"), "new.raw", 100<<20)
	during(t, folder, func() string { return a.StartArchiveSource(photos, nil) },
		func() { saidThere(t, folder, storage.Terms{Stopped: true}) })
	if run := lastRun(t); run.Action != history.ActionOffload || run.Outcome != history.OutcomeFailed || run.BytesFreed != 0 ||
		!strings.HasPrefix(run.ErrorMessage, "Nothing was deleted here: Cat has stopped the space they gave you") {
		t.Errorf("an archive by then: %+v", run)
	}
	if s, _ := settings(t, a).Source(photos); s.Archived {
		t.Error("Photos count as archived")
	}
	if _, err := os.Stat(picture); err != nil {
		t.Errorf("a picture is only in a space that ends: %v", err)
	}

	// ---- from then on nothing goes in, and what is there is as good as before
	if msg := a.StartBackup(photos); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	shut := lastRun(t)
	if shut.Outcome != history.OutcomeFailed || shut.NoRoom || !shut.Stopped ||
		!strings.HasPrefix(shut.ErrorMessage, "Cat has stopped the space they gave you, so nothing more can be stored in it.") {
		t.Errorf("a backup into a stopped space: %+v", shut)
	}
	// Asking again every half hour changes nothing about that. So it is known the first time.
	now := settings(t, a)
	src, _ := now.Source(photos)
	src = now.Resolve(src)
	last := history.ByPlace{{Source: photos, Repo: "Theirs"}: shut}
	for schedule, again := range map[string]bool{"6h": false, "30m": true} {
		src.Schedule = schedule
		if d, _ := whenDue(now, src, last, shut.Started.Add(time.Hour)); d.Due != again {
			t.Errorf("an hour later, with a backup every %s: %+v", schedule, d)
		}
	}
	const means = ", so its folders are no longer backed up. " +
		"Archived only there: Films and " + recordings + ". Bring them back while you can"
	verdict, msg, failing := beat.assessNow(now)
	if verdict != health.Fail || !strings.HasSuffix(msg, "1 of 1 scheduled folder needs attention\n“Theirs” was stopped by its owner"+means) {
		t.Errorf("the monitor of a stopped space: %v, %s", verdict, msg)
	}
	if well, says := trayVerdict(now, verdict, failing); well || says != "Cat has stopped “Theirs”"+means {
		t.Errorf("the tray of a stopped space: %v, %q", well, says)
	}
	if v := a.buildDashboard(false); len(v.Repos) != 1 || !v.Repos[0].Reachable || !v.Repos[0].Stopped || v.Repos[0].LentBy != "Cat" || len(v.Lost) != 0 {
		t.Errorf("Home: %+v, lost %+v", v.Repos, v.Lost)
	}
	if u := a.StorageUse("Theirs"); !strings.Contains(u.Blocker, "“Films” is archived in it") {
		t.Errorf("removing it: %+v", u)
	}
	there := storage.Draft{Kind: storage.KindFolder, Path: folder}
	if check := a.CheckStorage(t.Context(), there); !strings.Contains(check.Error, "set up here already, as “Theirs”") {
		t.Errorf("adding it once more: %+v", check)
	}
	stopped := storage.Terms{Owner: "Cat", Stopped: true}
	if says := lentCautions(stopped, true, false); len(says) != 2 || !strings.Contains(says[0], "belongs to Cat, who has stopped it") {
		t.Errorf("before adding it on another PC: %q", says)
	}
	if says := lentCautions(stopped, true, true); len(says) != 1 {
		t.Errorf("where it is known whose backups those are: %q", says)
	}

	// ---- the note is there, and the backups are not deleted yet
	saidThere(t, folder, storage.Terms{TakenBack: true})
	if msg := a.StartBackup(photos); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if run := lastRun(t); run.Outcome != history.OutcomeFailed || !strings.HasPrefix(run.ErrorMessage, deleted) {
		t.Errorf("a backup by then: %+v", run)
	}
	if v := a.buildDashboard(false); len(v.Repos) != 1 || !v.Repos[0].Reachable || !v.Repos[0].Stopped || len(v.Lost) != 0 {
		t.Errorf("Home by then: %+v, lost %+v", v.Repos, v.Lost)
	}
	if r, _ := settings(t, a).Repo("Theirs"); r.TakenBack != nil {
		t.Error("the backups still open, and count as deleted")
	}

	// ---- and now they are, which a PC can find out in more ways than one
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	past, err := os.ReadFile(log.Path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(settings(t, a))
	if err != nil {
		t.Fatal(err)
	}
	take := func(names ...string) {
		for _, e := range names {
			if err := os.RemoveAll(filepath.Join(folder, e)); err != nil {
				t.Error(err)
			}
		}
	}
	// A backup that is on its way goes on to the end, and to restic it is one like any other.
	// That the PC also slept in the middle of it is not why it came to nothing.
	saidThere(t, folder, storage.Terms{})
	putNoise(t, filepath.Join(home, "Photos"), "newer.raw", 100<<20)
	awake := wake
	wake = &wakeTracker{resumed: time.Now().Add(time.Hour)}
	during(t, folder, func() string { return a.StartBackup(photos) }, func() {
		saidThere(t, folder, storage.Terms{TakenBack: true})
		take("config", "keys")
	})
	wake = awake
	runs, err := log.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	under := runs[slices.IndexFunc(runs, func(r history.Run) bool { return r.SourceID == photos })]
	if under.Action != history.ActionBackup || under.Outcome != history.OutcomeFailed || under.Unfinished || under.Interrupted || under.Stopped ||
		!strings.HasPrefix(under.ErrorMessage, deleted) || strings.Contains(under.ErrorMessage, "slept") {
		t.Errorf("a backup into what was emptied under it: %+v", under)
	}
	if r, _ := settings(t, a).Repo("Theirs"); r.TakenBack == nil {
		t.Error("the settings do not know about it yet")
	}
	take("data", "index", "snapshots", "locks")
	old = putNoise(t, filepath.Join(home, "Clips"), "older.mkv", 1000)
	if err := os.Chtimes(old, time.Now().AddDate(0, -2, 0), time.Now().AddDate(0, -2, 0)); err != nil {
		t.Fatal(err)
	}
	for what, find := range map[string]func() string{
		"Home": func() string {
			if v := a.buildDashboard(false); len(v.Repos) != 0 {
				t.Errorf("Home still has %+v", v.Repos)
			}
			return ""
		},
		"the list of backups": func() string { a.loadSnapshots(); return "" },
		"a check":             func() string { return a.StartCheck("Theirs") },
		"archiving":           func() string { return a.StartArchiveSource(photos, nil) },
		"a backup":            func() string { return a.StartBackup(photos) },
		"moving an old recording there": func() string {
			a.queueAgeOut(configIDFor(t, a, "Clips"))
			return ""
		},
	} {
		listed(t)
		if err := os.WriteFile(log.Path, past, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := a.updateCfg(func(c *config.Config) error {
			var was config.Config
			err := json.Unmarshal(before, &was)
			*c = was
			return err
		}); err != nil {
			t.Fatal(err)
		}
		files.mu.Lock()
		files.groups = groups
		files.mu.Unlock()

		if msg := find(); msg != "" {
			t.Fatalf("%s: %s", what, msg)
		}
		idle(t, runner)
		if s := runner.snapshot(); what != "Home" && what != "the list of backups" && (!s.Failed || !strings.Contains(s.Message, deleted)) {
			t.Errorf("%s: %+v", what, s)
		}
		r, _ := settings(t, a).Repo("Theirs")
		if r.TakenBack == nil || time.Since(r.TakenBack.At) > time.Minute || !slices.Equal(r.TakenBack.Archived, []string{recordings, "Films"}) {
			t.Fatalf("the settings after %s: %+v", what, r.TakenBack)
		}
		runs, err := log.Recent(0)
		if err != nil {
			t.Fatal(err)
		}
		runs = slices.DeleteFunc(runs, func(r history.Run) bool { return r.Action != history.ActionDelete })
		if len(runs) != 1 || runs[0].SourceID != history.RepoID("Theirs") || !runs[0].Emptied || runs[0].Outcome != history.OutcomeSuccess ||
			!strings.HasPrefix(runs[0].ErrorMessage, "Cat has taken back “Theirs” and deleted the backups in it.") {
			t.Errorf("the history after %s: %+v", what, runs)
		}
	}
	for _, only := range []string{filepath.Join(home, "Photos", "Photos.txt"), old} {
		if _, err := os.Stat(only); err != nil {
			t.Errorf("what is stored nowhere is gone here too: %v", err)
		}
	}
	if !a.tookBack("Theirs") {
		t.Error("asked about it once more, it was not taken back")
	}

	// ---- what every screen makes of it
	cfg := settings(t, a)
	if s, _ := cfg.Source(films); s.Archived || s.ArchiveSnapshot != "" || !s.ArchivedAt.IsZero() {
		t.Errorf("Films still count as archived: %+v", s)
	}
	v := a.buildDashboard(false)
	if len(v.Repos) != 0 || v.ProtectedCount != 0 || !v.NoStorage {
		t.Errorf("Home: %+v, %d protected", v.Repos, v.ProtectedCount)
	}
	for _, p := range v.Protection {
		if p.Name == "Photos" && (!p.Deleted || !p.Overdue || !p.LastGood.IsZero() || p.Repo != "Theirs") {
			t.Errorf("Photos on Home: %+v", p)
		}
	}
	for want, n := range map[string]int{"problems": 1, "success": 0} {
		got := a.Activity(ActivityQuery{Source: history.RepoID("Theirs"), Action: string(history.ActionDelete), Outcome: want})
		if len(got.Runs) != n {
			t.Errorf("Activity has %d of it under %q", len(got.Runs), want)
		}
	}
	if len(v.Lost) != 1 || v.Lost[0].Name != "Theirs" || v.Lost[0].LentBy != "Cat" || !v.Lost[0].Waiting || len(v.Lost[0].Archived) != 2 {
		t.Errorf("what Home says was lost: %+v", v.Lost)
	}
	const wait = "Cat has taken back “Theirs”, so its folders are no longer backed up"
	if well, says := trayVerdict(cfg, health.Success, nil); well || says != wait {
		t.Errorf("the tray: %v, %q", well, says)
	}
	if got, msg, _ := beat.assessNow(cfg); got != health.Fail || !strings.Contains(msg, "1 of 1 scheduled folder needs attention\n"+
		"“Theirs” was taken back by its owner, so its folders are no longer backed up. "+
		"What was archived there is lost: Clips — archived recordings and Films") {
		t.Errorf("the monitor: %v, %s", got, msg)
	}
	for what, msg := range map[string]string{
		"backing up": a.StartBackup(photos), "backing up what is due": a.RunDueNow(),
		"archiving": a.StartArchiveSource(photos, nil), "checking": a.StartCheck("Theirs"),
	} {
		if !strings.Contains(msg, "Cat has taken back") {
			t.Errorf("%s: %q", what, msg)
		}
	}
	for _, s := range a.Sources().Sources {
		if !s.TakenBack || s.CanDelete || s.CanArchive || s.NextRun != "" {
			t.Errorf("the row of %s: %+v", s.Name, s)
		}
	}
	if s := a.Settings(); s.Storage[0].TakenBack == nil || s.Storage[0].SheetDue || !s.NoStorage {
		t.Errorf("Settings: %+v", s.Storage)
	}
	if m := a.Maintenance(); len(m) != 0 {
		t.Errorf("the upkeep of what is gone: %+v", m)
	}
	if ok, why := upkeepAllowed(cfg.Repos[0], time.Now()); ok || why != "Cat has taken back “Theirs”" {
		t.Errorf("the schedule would go on with it: %v, %q", ok, why)
	}
	if l := a.loadSnapshots(); len(l.snaps) != 0 || len(l.errors) != 0 {
		t.Errorf("Backups: %+v", l)
	}
	if p := a.PreviewSourcePriority(photos, string(config.PriorityBulk)); !p.Known || p.Removes != 0 || len(p.Fewer) != 1 {
		t.Errorf("keeping fewer backups of what has none: %+v", p)
	}
	listed(t)
	files.relist()
	if v := a.FilesRoots(); len(v.Roots) != 0 || len(v.Lost) != 1 || v.Lost[0].Name != "Theirs" || v.Error != "" {
		t.Errorf("Files has %d folder(s), and says %q about %+v", len(v.Roots), v.Error, v.Lost)
	}

	// ---- somewhere else to go
	if got := a.AddStorage(there, "Again", a.SuggestPassword(), true, ""); !strings.Contains(got.Error,
		"Cat has taken back “Theirs”. If they gave you that space again, remove “Theirs” in Settings first.") {
		t.Errorf("the same place again: %+v", got)
	}
	given(t, a, "Mine", filepath.Join(t.TempDir(), "mine"))
	if why := nowhere(settings(t, a)); why != "" {
		t.Errorf("with other storage: %s", why)
	}
	if can := a.Spaces().CanGive; !slices.Equal(can, []string{"Mine"}) {
		t.Errorf("parts can be given of %q", can)
	}
	if msg := a.SetCategoryStorage(settings(t, a).Categories[0].ID, []string{"Mine", "Theirs"}); msg != "Cat has taken back “Theirs”, so nothing can be backed up to it." {
		t.Errorf("sending folders there: %q", msg)
	}
	backUp(t, a, "Photos")
	if run := lastRun(t); run.Repo != "Mine" || run.Outcome != history.OutcomeSuccess {
		t.Errorf("the next backup: %+v", run)
	}
	if u := a.StorageUse("Theirs"); u.Blocker != "" || u.Sheet || u.Text != "Spareshelf forgets this storage. Cat has taken back “Theirs”, "+
		"and the backups that were in it are deleted." {
		t.Errorf("removing it: %+v", u)
	}
	if v := a.buildDashboard(true); len(v.Lost) != 1 || v.Lost[0].Waiting || v.NoStorage || v.ProtectedCount != 1 {
		t.Errorf("Home by then: lost %+v, %d protected", v.Lost, v.ProtectedCount)
	}
	if msg := a.RemoveStorage("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	if v := a.buildDashboard(true); len(v.Lost) != 0 {
		t.Errorf("and removed: %+v", v.Lost)
	}
	if check := a.CheckStorage(t.Context(), there); !strings.Contains(check.Error, "Cat has taken this space back. Ask them for another one.") {
		t.Errorf("adding it anew: %+v", check)
	}
}
