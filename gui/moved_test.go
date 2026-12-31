package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/invite"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// folderAt is what somebody types who has their storage in a folder.
func folderAt(path string) storage.Draft { return storage.Draft{Kind: storage.KindFolder, Path: path} }

// movedAs renames a folder with storage in it, once nothing is reading it.
func movedAs(t *testing.T, from, to string) {
	t.Helper()
	idle(t, runner)
	listNow(t)
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// copiedTo copies what is in a folder and not in the other yet, as whoever moves their storage
// by hand does.
func copiedTo(t *testing.T, from, to string) {
	t.Helper()
	idle(t, runner)
	listNow(t)
	if err := filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		at := filepath.Join(to, rel)
		if e.IsDir() {
			return os.MkdirAll(at, 0o755)
		}
		if fileThere(at) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(at, b, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
}

// goesOn has Spareshelf go on with storage somewhere else, and waits for the check that follows.
func goesOn(t *testing.T, a *App, d storage.Draft, name, password string, without ...string) config.Repo {
	t.Helper()
	if got := a.MoveStorage(d, name, password, without); got.Error != "" || len(got.Wrong) != 0 || got.Moved != nil || got.Name != name {
		t.Fatalf("%s did not move: %+v", name, got)
	}
	idle(t, runner)
	if r := lastOf(t, history.ActionCheck); r.Repo != name || r.Outcome != history.OutcomeSuccess {
		t.Errorf("the check after that is %+v", r)
	}
	listNow(t)
	r, ok := settings(t, a).Repo(name)
	if !ok || r.MovedAt.IsZero() {
		t.Fatalf("in the settings it is %+v", r)
	}
	return r
}

// leftBehind is what the history has of backups that did not come along: whose, and whether
// any of that folder's did.
func leftBehind(t *testing.T) (of []string) {
	t.Helper()
	for _, r := range allRuns(t) {
		if r.Action != history.ActionDelete {
			continue
		}
		if !r.LeftBehind || !r.Found.IsZero() || r.Emptied != r.Left.IsZero() || !strings.Contains(r.ErrorMessage, "is somewhere else now") {
			t.Errorf("a deletion is on record: %+v", r)
		}
		if !outcomeIs(r, "problems") || outcomeIs(r, string(history.OutcomeSuccess)) {
			t.Errorf("Activity has this among what went well: %+v", r)
		}
		how := r.SourceName + " some"
		if r.Emptied {
			how = r.SourceName + " all"
		}
		of = append(of, how)
	}
	slices.Sort(of)
	return of
}

// Somebody whose space was stopped copies it to a drive of their own, note and all. The drive
// counted as the owner's, and every backup to it was refused in their name.
func TestACopyOfALentSpaceOnADriveOfOnesOwn(t *testing.T) {
	network(t, nil)
	a, _, folder := theirs(t, storage.Terms{ID: "one"}, "Letters")
	backUp(t, a, "Letters")
	saidThere(t, folder, storage.Terms{ID: "one", Stopped: true})
	mine := filepath.Join(t.TempDir(), "mine")
	copiedTo(t, folder, mine)
	defer func(is func(string) bool) { storage.OwnDrive = is }(storage.OwnDrive)
	storage.OwnDrive = func(at string) bool { return at == mine }

	d := storage.Draft{Kind: storage.KindFolder, Path: mine}
	if l, err := d.Look(t.Context(), settings(t, a).ResticBinary); err != nil || l.Terms != nil {
		t.Errorf("looking there, it says %+v, %v", l.Terms, err)
	}
	if r := goesOn(t, a, d, "Theirs", ""); r.LentBy != "" || r.LentID != "" || r.LimitBytes != 0 || r.Stopped {
		t.Errorf("in the settings it is %+v", r)
	}
	backUp(t, a, "Letters")
	if r := lastOf(t, history.ActionBackup); r.Outcome != history.OutcomeSuccess {
		t.Errorf("the backup to it is %+v", r)
	}
}

// Settings had the check of the old place in green while the first one of the new place was on
// its way, and the page said that the old place can go once that has gone well. Nor was one that
// was cut off begun again before its turn came, or ever where checks are off.
func TestACheckOfTheOldPlaceIsNoneOfTheNewOne(t *testing.T) {
	network(t, nil)
	a, _ := freshPC(t, "Letters")
	given(t, a, "BACKUP", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	if msg := a.StartCheck("BACKUP"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	is := func(when string, checked bool) {
		t.Helper()
		if m := a.Maintenance(); len(m) != 1 || m[0].CheckOK != checked || (m[0].LastCheck != "") != checked {
			t.Errorf("%s, Settings has %+v", when, m)
		}
	}
	is("where it was", true)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos[0].MovedAt, c.Settings.CheckEveryDays = time.Now(), 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	is("where it is now", false)
	checks := func() (n int) {
		t.Helper()
		var st ScheduleStatus
		(&scheduler{app: a}).maintenanceStep(settings(t, a), time.Now(), &st)
		idle(t, runner)
		for _, r := range allRuns(t) {
			if r.Action == history.ActionCheck {
				n++
			}
		}
		return n
	}
	if n := checks(); n != 2 {
		t.Errorf("there have been %d checks", n)
	}
	is("once that is checked", true)
	if n := checks(); n != 2 {
		t.Errorf("with checks switched off there have been %d", n)
	}
}

// Storage that is somewhere else now could not be added there, for being on the list. Nor could
// it be taken off the list with a folder archived in it and nowhere else: that was to be restored
// first, and from the place that was no more.
func TestStorageThatHasMoved(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	drivesHere(t, map[string]string{"BACKUP": "X:"})
	a, home := freshPC(t, "Letters", "Attic")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	given(t, a, "BACKUP", old)
	letters, attic := backUp(t, a, "Letters"), configIDFor(t, a, "Attic")
	moveAway(t, a, attic)
	if msg := a.StorageSheetKept("BACKUP"); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.RemoveStorage("BACKUP"); !strings.Contains(msg, "“Attic” is archived in it, and nowhere else") ||
		!strings.Contains(msg, "choose its new place under Add storage") {
		t.Errorf("taking it off the list: %q", msg)
	}
	if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].Kept = config.KeptAway; return nil }); err != nil {
		t.Fatal(err)
	}
	movedAs(t, old, now)
	before, stood := settings(t, a), standsNow(t, a)

	// Something can have begun while the new place was being opened.
	atWork, done := make(chan struct{}), make(chan struct{})
	if msg := runner.add(copyJob(letters, "BACKUP", "X:", func(ctx context.Context) {
		close(atWork)
		<-done
		runner.finish(ctx, false, "")
	})); msg != "" {
		t.Fatal(msg)
	}
	<-atWork
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveMoved(store, before.Repos[0], config.Repo{URL: now, Backend: "local", ID: before.Repos[0].ID, MovedAt: time.Now()}, storagePassword, restic.Account{}); err == nil {
		t.Error("it is somewhere else in the middle of a backup")
	}
	close(done)
	idle(t, runner)

	check := a.CheckStorage(t.Context(), folderAt(now))
	if check.Error != "" || !check.Found || check.Where != now || check.Moved == nil {
		t.Fatalf("where it is now: %+v", check)
	}
	if m := *check.Moved; m.Name != "BACKUP" || m.From != old || m.Missing != 0 || len(m.Archives)+len(m.Cautions) != 0 {
		t.Errorf("it is known as %+v", m)
	}
	// As somebody comes to that who has typed the password from the recovery sheet.
	if got := a.AddStorage(folderAt(now), "Another", storagePassword, false, ""); got.Moved == nil || got.Moved.Name != "BACKUP" || got.Name+got.Error != "" {
		t.Errorf("added once more: %+v", got)
	}
	if got := settings(t, a); !reflect.DeepEqual(got, before) {
		t.Errorf("before anybody said so, the settings were\n%+v\nand are\n%+v", before, got)
	}

	r := goesOn(t, a, folderAt(now), "BACKUP", "")
	was, cfg := before.Repos[0], settings(t, a)
	if len(cfg.Repos) != 1 || r.URL != now || r.ID != was.ID || r.Secret != was.Secret || r.SheetDue || r.SheetAmiss != config.SheetOld {
		t.Errorf("in the settings it is %+v", r)
	}
	if r.Kept != "" {
		t.Errorf("nobody has said where it is kept now, and it is %q", r.Kept)
	}
	if want := []config.OldPlace{{URL: old, Drive: was.Drive}}; !reflect.DeepEqual(r.Was, want) {
		t.Errorf("it was in %+v, want %+v", r.Was, want)
	}
	if !reflect.DeepEqual(cfg.Sources, before.Sources) || !reflect.DeepEqual(cfg.Categories, before.Categories) {
		t.Errorf("the folders were %+v, and are %+v", before.Sources, cfg.Sources)
	}
	if at := repoPasswordTimes(cfg)["BACKUP"]; !at.Equal(r.MovedAt) {
		t.Errorf("a stick is good enough from %v on, and it moved at %v", at, r.MovedAt)
	}
	if got := leftBehind(t); len(got) != 0 {
		t.Errorf("nothing is missing, and the history has %q", got)
	}
	stood.copies = strings.ReplaceAll(stood.copies, "*", "") // which says that it is kept away
	if got := standsNow(t, a); got != stood || got.monitor != "" || !strings.Contains(got.copies, "Attic (archived): 1 [BACKUP]") {
		t.Errorf("it stood at %+v, and stands at %+v", stood, got)
	}

	broughtBack(t, a, attic, filepath.Join(home, "Attic", "Attic.txt"))
	putFile(t, filepath.Join(home, "Letters"), "new.txt", 300)
	backUp(t, a, "Letters")
	if got := storedFiles(t, opened(t, a, "BACKUP"), letters, filepath.Join(home, "Letters")); !slices.Contains(got, "new.txt") {
		t.Errorf("the next backup has %q", got)
	}
	if _, err := os.Stat(old); err == nil {
		t.Errorf("there is something in %s again", old)
	}

	// Back to where it was, that is no longer a place it has left.
	movedAs(t, now, old)
	if r := goesOn(t, a, folderAt(old), "BACKUP", ""); r.URL != old || len(r.Was) != 1 || r.Was[0].URL != now {
		t.Errorf("moved back, it is %+v", r)
	}
}

// A copy has nothing of what was backed up after it was made. That is where the storage was, and
// may be the only one there is.
func TestStorageThatMovedWithoutSomeOfIt(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	drivesHere(t, map[string]string{"BACKUP": "X:"})
	a, home := freshPC(t, "Letters", "Films", "Attic")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	given(t, a, "BACKUP", old)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Schedule, c.Sources[1].Schedule = "1h", "1h"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	letters := backUp(t, a, "Letters")
	first := lastOf(t, history.ActionBackup)
	copiedTo(t, old, now)

	putFile(t, filepath.Join(home, "Letters"), "new.txt", 300)
	backUp(t, a, "Letters")
	films, attic := backUp(t, a, "Films"), configIDFor(t, a, "Attic")
	moveAway(t, a, attic)
	listNow(t)
	before, stood := settings(t, a), standsNow(t, a)
	soon := time.Now().Add(40 * time.Minute) // before the next turn of either
	if why := dueNow(t, a, letters, "BACKUP", soon) + dueNow(t, a, films, "BACKUP", soon); why != "" {
		t.Errorf("before it moved, a folder is due: %s", why)
	}

	want := []LeftArchive{{ID: attic, Name: "Attic"}}
	is := func(how string, m *Moved) {
		t.Helper()
		if m == nil || m.Name != "BACKUP" || m.Missing != 3 || !slices.Equal(m.Archives, want) {
			t.Errorf("%s: %+v", how, m)
		}
	}
	is("looked at", a.CheckStorage(t.Context(), folderAt(now)).Moved)
	got := a.MoveStorage(folderAt(now), "BACKUP", "", nil)
	is("by whoever has not been told of the archive", got.Moved)
	if got.Name+got.Error != "" || !reflect.DeepEqual(settings(t, a), before) {
		t.Fatalf("without a word about the archive: %+v", got)
	}
	got = a.MoveStorage(folderAt(now), "BACKUP", "", []string{letters})
	is("by whoever was told of something else", got.Moved)
	if got.Name+got.Error != "" || !reflect.DeepEqual(settings(t, a), before) {
		t.Fatalf("with a word about something else: %+v", got)
	}

	// What is where it was may just be being read, and has nothing to say any more.
	go files.relist()
	r := goesOn(t, a, folderAt(now), "BACKUP", "", attic)
	if got := leftBehind(t); !slices.Equal(got, []string{"Films all", "Letters some"}) {
		t.Errorf("the history has %q", got)
	}
	for _, r := range allRuns(t) {
		if r.LeftBehind && r.SourceID == letters && !r.Left.Equal(first.Started) {
			t.Errorf("the last backup of Letters there is from %v, and the history says %v", first.Started, r.Left)
		}
	}
	if v := sourceView(t, a, letters); v.Deleted || v.LeftBehind || v.Vanished || v.NeverRun {
		t.Errorf("Letters is %+v", v)
	}
	if v := sourceView(t, a, films); !v.Deleted || !v.LeftBehind || !v.Copies[0].LeftBehind || v.Vanished {
		t.Errorf("Films is %+v", v)
	}
	if v := sourceView(t, a, attic); v.Lost == nil || len(v.Lost.From) != 1 || !v.Lost.From[0].Moved {
		t.Errorf("Attic is lost as %+v", v.Lost)
	}
	for _, id := range []string{letters, films} {
		if why := dueNow(t, a, id, "BACKUP", soon); why != "its last backup is gone from “BACKUP”" {
			t.Errorf("%s is due for %q", id, why)
		}
	}
	// Whoever has moved it knows that. Only the archive is not made again by itself.
	if got := standsNow(t, a); got.monitor != "(Films has had no backup for 0 minutes, since “BACKUP” moved without its older ones)\n"+
		"!The archive of Attic is not in “BACKUP” any more, and neither is an older backup of it" {
		t.Errorf("the monitor is told\n%s", got.monitor)
	}

	// Nor does it say anything of the new place that an answer from the old one was late.
	late := newContents(time.Now(), nil)
	if n := len(allRuns(t)); a.takeIn(map[string]contents{"BACKUP": late}) || len(allRuns(t)) != n {
		t.Error("what was asked where it was is news")
	}
	late.movedAt = r.MovedAt
	if !late.elsewhere(before, "BACKUP") || late.elsewhere(settings(t, a), "BACKUP") {
		t.Error("where something was asked is not told from where the storage is")
	}

	// A folder's next backup is a whole one, though nothing has changed in it.
	backUp(t, a, "Films")
	if r := lastOf(t, history.ActionBackup); r.Unchanged || r.SnapshotID == "" {
		t.Errorf("the next backup of Films is %+v", r)
	}

	copiedTo(t, old, now)
	listNow(t)
	if got := standsNow(t, a); got != stood {
		t.Errorf("with the rest copied after it, it stands at %+v, and stood at %+v", got, stood)
	}
	if why := dueNow(t, a, letters, "BACKUP", soon); why != "" {
		t.Errorf("then Letters is due: %s", why)
	}
	broughtBack(t, a, attic, filepath.Join(home, "Attic", "Attic.txt"))
}

// An archive that was deleted on purpose isn't missing where the storage is now, as long as the
// older backup is there that the folder comes back from.
func TestStorageThatMovedWithoutADeletedArchive(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	drivesHere(t, map[string]string{"BACKUP": "X:"})
	a, home := freshPC(t, "Letters", "Attic")
	top := t.TempDir()
	old, bare, now := filepath.Join(top, "old"), filepath.Join(top, "bare"), filepath.Join(top, "now")
	given(t, a, "BACKUP", old)
	backUp(t, a, "Letters")
	copiedTo(t, old, bare)
	attic := backUp(t, a, "Attic")
	putFile(t, filepath.Join(home, "Attic"), "later.txt", 40)
	moveAway(t, a, attic)
	listNow(t)
	as := sourceIn(t, a, attic).ArchiveIn("BACKUP")
	if msg := a.StartDeleteRemote("source", attic, "BACKUP", []string{as}, as, true); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if !sourceIn(t, a, attic).ArchiveDropped("BACKUP") {
		t.Fatalf("it was not deleted: %+v", runner.snapshot())
	}
	copiedTo(t, old, now)
	if m := a.CheckStorage(t.Context(), folderAt(now)).Moved; m == nil || len(m.Archives) > 0 {
		t.Errorf("with the older backup there: %+v", m)
	}
	if m := a.CheckStorage(t.Context(), folderAt(bare)).Moved; m == nil || len(m.Archives) != 1 || m.Archives[0].ID != attic {
		t.Errorf("with nothing of it there: %+v", m)
	}
}

// Someone made another copy of their storage and works on, or had the settings from before
// Spareshelf wrote down which storage is which. Where it was can't be asked for that any more.
func TestMovedStorageThatIsKnownByWhatIsInIt(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	id := given(t, a, "BACKUP", old).ID
	backUp(t, a, "Letters")
	if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].ID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	movedAs(t, old, now)
	if c := a.CheckStorage(t.Context(), folderAt(now)); c.Moved == nil || c.Moved.Name != "BACKUP" || c.Moved.Missing != 0 {
		t.Fatalf("where it is now: %+v, %+v", c, c.Moved)
	}
	if r := goesOn(t, a, folderAt(now), "BACKUP", ""); id == "" || r.ID != id {
		t.Errorf("its ID was %q, and is %q", id, r.ID)
	}
}

// Whoever moves their storage may give it another password, or this PC may have none.
func TestMovedStorageWithAnotherPassword(t *testing.T) {
	a, home := freshPC(t, "Letters")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	was := given(t, a, "BACKUP", old)
	backUp(t, a, "Letters")
	movedAs(t, old, now)
	const another = "a very different horse battery"
	change := exec.Command(settings(t, a).ResticBinary, "-r", now, "key", "passwd", "--new-password-file",
		writeText(t, filepath.Join(home, "new.txt"), another))
	change.Env = append(os.Environ(), "RESTIC_PASSWORD="+storagePassword)
	if out, err := change.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	if c := a.CheckStorage(t.Context(), folderAt(now)); c.Error != "" || !c.Found || c.Moved != nil {
		t.Errorf("before anybody has typed it: %+v", c)
	}
	if got := a.MoveStorage(folderAt(now), "BACKUP", "", nil); wrongIn(got.Wrong) != "password" || got.Name != "" {
		t.Errorf("with the one from before: %+v", got)
	}
	if got := a.AddStorage(folderAt(now), "Another", another, false, ""); got.Moved == nil || got.Moved.Name != "BACKUP" {
		t.Errorf("with the new one: %+v", got)
	}

	// While another program has the settings open, all of it stays as it is.
	file, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	before := settings(t, a)
	unlock := heldOpen(t, file, syscall.FILE_SHARE_READ)
	got := a.MoveStorage(folderAt(now), "BACKUP", another, nil)
	unlock()
	if !strings.HasPrefix(got.Error, "Spareshelf goes on with “BACKUP” where it was, because its settings could not be saved: ") {
		t.Errorf("while its settings can't be saved: %+v", got)
	}
	if !reflect.DeepEqual(settings(t, a), before) || stored(t, was.Secret) != storagePassword {
		t.Errorf("then its password is %q, and the settings are %+v", stored(t, was.Secret), settings(t, a))
	}

	if r := goesOn(t, a, folderAt(now), "BACKUP", " "+another+"\r\n"); r.Secret != was.Secret || stored(t, r.Secret) != another {
		t.Errorf("then it is %+v, with the password %q", r, stored(t, r.Secret))
	}
	backUp(t, a, "Letters")
}

// Storage moves from one kind of place to another as well, and with it goes what signs in there.
func TestMovedStorageThatIsSignedInToOtherwise(t *testing.T) {
	top := t.TempDir()
	mine := filepath.Join(top, "mine")
	if err := os.Mkdir(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	newProfile(t) // before the PC, so that the server is there until that has stopped reading it
	port := storagetest.Serve(t, "s3", "--auth-key", "ONE,first-secret", "--auth-key", "TWO,second-secret", "--no-cleanup", top)
	a, home := freshPC(t, "Letters")
	bucket := func(key, secret string) storage.Draft {
		return storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: key, Secret: secret}
	}
	if got := a.AddStorage(bucket("ONE", "first-secret"), "Box", storagePassword, true, ""); got.Error != "" || got.Name == "" {
		t.Fatalf("%+v", got)
	}
	letters := backUp(t, a, "Letters")
	was, _ := settings(t, a).Repo("Box")
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if stored(t, was.AccountSecret()) != "first-secret" {
		t.Fatalf("it is signed in to with %+v", was)
	}

	mine = filepath.Join(mine, "spareshelf") // which it has a folder of its own for in a bucket
	r := goesOn(t, a, folderAt(mine), "Box", "")
	if r.Backend != "local" || r.Account != "" || len(r.Was) != 1 || r.Was[0].URL != was.URL || store.Has(was.AccountSecret()) {
		t.Errorf("in a folder it is %+v, and what signed in is still there: %v", r, store.Has(was.AccountSecret()))
	}
	r = goesOn(t, a, bucket("TWO", "second-secret"), "Box", "")
	if r.Backend != "s3" || r.Account != "TWO" || r.Drive != nil || stored(t, r.AccountSecret()) != "second-secret" ||
		len(r.Was) != 1 || r.Was[0].URL != mine {
		t.Errorf("in a bucket again it is %+v", r)
	}
	putFile(t, filepath.Join(home, "Letters"), "new.txt", 300)
	backUp(t, a, "Letters")
	if got := storedFiles(t, opened(t, a, "Box"), letters, filepath.Join(home, "Letters")); !slices.Contains(got, "new.txt") {
		t.Errorf("the next backup has %q", got)
	}
}

// Whoever has a part of somebody else's storage gets another invitation when that has moved.
func TestAnInvitationToWhereASpaceHasMoved(t *testing.T) {
	network(t, nil)
	emptyDesk(t)
	a, _, old := theirs(t, storage.Terms{ID: "the space"}, "Letters")
	backUp(t, a, "Letters")
	was, _ := settings(t, a).Repo("Theirs")
	now := filepath.Join(t.TempDir(), "now")
	copiedTo(t, old, now)
	if err := os.Remove(filepath.Join(now, storage.TermsFile)); err != nil {
		t.Fatal(err)
	}
	desk.opened = &openedFile{id: "new", Invitation: invite.Invitation{From: "Cat", To: "Ann", LimitBytes: 2 * storage.MinSpace,
		Until: time.Now().Add(time.Hour), Login: folderAt(now)}}

	got := a.AcceptInvitation("new", "Another", "", "")
	if got.Moved == nil || got.Moved.Name != "Theirs" || got.Moved.LentBy != "Cat" || got.Found || got.Name+got.Error != "" || len(pending(t)) != 0 {
		t.Fatalf("accepting it: %+v, waiting %q", got, pending(t))
	}
	if got := a.AcceptInvitation("new", "Another", stored(t, was.Secret), ""); got.Moved == nil || got.Moved.Name != "Theirs" {
		t.Errorf("with the password: %+v", got)
	}
	if got := a.MoveInvited("another", "Theirs", "", nil); !strings.Contains(got.Error, "Open the invitation again") {
		t.Errorf("one that was not opened: %+v", got)
	}
	if len(settings(t, a).Repos) != 1 || desk.opened == nil {
		t.Fatalf("before anybody said so: %+v", settings(t, a).Repos)
	}
	if got := a.MoveInvited("new", "Theirs", "", nil); got.Error != "" || got.Name != "Theirs" {
		t.Fatalf("%+v", got)
	}
	idle(t, runner)
	r, _ := settings(t, a).Repo("Theirs")
	if r.URL != now || r.LentBy != "Cat" || r.LimitBytes != 2*storage.MinSpace || r.SheetDue || r.SheetAmiss != config.SheetOld || desk.opened != nil {
		t.Errorf("then it is %+v", r)
	}
	putFile(t, settings(t, a).Sources[0].Paths[0], "new.txt", 300)
	backUp(t, a, "Letters")
}

func TestWhatSpareshelfCannotGoOnWithSomewhereElse(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	is := given(t, a, "BACKUP", old)
	backUp(t, a, "Letters")
	copiedTo(t, old, now)
	other := filepath.Join(top, "other")
	if _, err := folderAt(other).Make(t.Context(), settings(t, a).ResticBinary, storagePassword, nil); err != nil {
		t.Fatal(err)
	}
	refused := func(why string, change func(r *config.Repo), d storage.Draft, name, says string) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error {
			c.Repos[0] = is
			change(&c.Repos[0])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		before := settings(t, a)
		got := a.MoveStorage(d, name, storagePassword, nil)
		if !strings.Contains(got.Error, says) || got.Name != "" || !reflect.DeepEqual(settings(t, a), before) {
			t.Errorf("%s: %+v, want %q", why, got, says)
		}
	}
	as := func(*config.Repo) {}
	refused("where it is already", as, folderAt(old), "BACKUP", "That is set up here already, as “BACKUP”.")
	refused("other storage", as, folderAt(other), "BACKUP", "What is there now is not “BACKUP”. Check again.")
	refused("one that has gone off the list", as, folderAt(now), "Attic", "“Attic”")
	refused("one that somebody wrote into the settings", func(r *config.Repo) { r.URL, r.Backend = "rclone:", "rclone" }, folderAt(now), "BACKUP",
		"How to get there was written into Spareshelf's settings file by hand.")
	refused("one that another machine backs up to", func(r *config.Repo) { r.External = true }, folderAt(now), "BACKUP", "settings file by hand")
	refused("one that was taken back", func(r *config.Repo) { r.LentBy, r.TakenBack = "Cat", &config.TakenBack{At: time.Now()} }, folderAt(now), "BACKUP",
		"remove “BACKUP” in Settings first")

	// While something runs, that is on its way to where the storage was.
	release := make(chan struct{})
	if msg := runner.add(copyJob("docs", "BACKUP", "BACKUP", func(ctx context.Context) { <-release; runner.finish(ctx, false, "done") })); msg != "" {
		t.Fatal(msg)
	}
	refused("while something runs", as, folderAt(now), "BACKUP", somethingRuns)
	close(release)
	idle(t, runner)

	for _, c := range []struct {
		r  config.Repo
		is bool
	}{
		{config.Repo{URL: `E:\Backups`}, true}, {config.Repo{URL: `\\nas\backups`}, true},
		{config.Repo{URL: "sftp://ann@nas:22/backups"}, true}, {config.Repo{URL: "s3:https://s3.example.com/a"}, true},
		{config.Repo{URL: "rclone:"}, false}, {config.Repo{URL: "rest:https://example.com"}, false},
		{config.Repo{URL: `E:\Backups`, External: true}, false}, {config.Repo{URL: `E:\Backups`, TakenBack: &config.TakenBack{}}, false},
	} {
		if got := movable(c.r); got != c.is {
			t.Errorf("%+v can move: %v", c.r, got)
		}
	}
}

// What was given away of storage that has moved, and who else uses it, is said before that.
func TestWhoElseUsesStorageThatHasMoved(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	top := t.TempDir()
	old, now := filepath.Join(top, "old"), filepath.Join(top, "now")
	given(t, a, "BACKUP", old)
	backUp(t, a, "Letters")
	anotherPCStores(t, opened(t, a, "BACKUP"), t.TempDir(), "source=theirs")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Give(config.Space{ID: "one", To: "Ben", Repo: "BACKUP", URL: "sftp://ben@nas:22/spareshelf"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	movedAs(t, old, now)
	c := a.CheckStorage(t.Context(), folderAt(now))
	if c.Moved == nil || c.Moved.Missing != 0 || len(c.Moved.Cautions) != 2 ||
		!strings.Contains(c.Moved.Cautions[0], "“ANOTHER-PC” has backups in it as well. If it still stores there, choose the new place on that PC too.") ||
		!strings.Contains(c.Moved.Cautions[1], "You gave Ben space there, which stays on your list with its old address.") {
		t.Errorf("%+v, %+v", c, c.Moved)
	}
	goesOn(t, a, folderAt(now), "BACKUP", "")
	if cfg := settings(t, a); len(cfg.Given("BACKUP")) != 1 {
		t.Errorf("what is given of it is %+v", cfg.Spaces)
	}
}

// A key stick from before the storage moved has where it was. Whoever gets something back from it
// already has that storage, and where it is now.
func TestAStickFromBeforeTheStorageMoved(t *testing.T) {
	was := config.Repo{Name: "BACKUP", URL: `E:\Old`, Backend: "local", Secret: "repo-backup", ID: "the one", Drive: &config.Volume{Serial: "1234-ABCD"}}
	is := was
	is.URL, is.Drive, is.MovedAt = `F:\New`, &config.Volume{Serial: "0000-FFFF"}, time.Now().Add(-time.Hour)
	is.Was = []config.OldPlace{{URL: was.URL, Drive: was.Drive}}
	unknown, another, other := was, was, is
	unknown.ID, another.ID = "", "another"
	other.Name, other.URL, other.ID, other.Was = "Other", `F:\Other`, "a third", nil
	for _, c := range []struct {
		why   string
		repos []config.Repo
		r     config.Repo
		at    int
	}{
		{"with its ID", []config.Repo{other, is}, was, 1},
		{"with its ID, though another one is where it was", []config.Repo{another, is}, was, 1},
		{"without an ID", []config.Repo{other, is}, unknown, 1},
		{"this PC's, where the stick's has no ID", []config.Repo{other, unknown}, is, 1},
		{"another one, that is where it was", []config.Repo{other, is}, another, -1},
	} {
		if at := entryOf(c.repos, c.r); at != c.at {
			t.Errorf("%s: it is taken for the storage %d, want %d", c.why, at, c.at)
		}
	}

	next := &config.Config{Repos: []config.Repo{was}}
	names, both, kept := keepStorage(next, &config.Config{Repos: []config.Repo{is}}, false)
	if len(next.Repos) != 1 || len(kept) != 0 || !both[0] || names["BACKUP"] != "BACKUP" {
		t.Fatalf("set up from it there is %+v, kept %q", next.Repos, kept)
	}
	if r := next.Repos[0]; r.URL != is.URL || r.Drive != is.Drive || time.Since(r.MovedAt) > time.Minute || !slices.Equal(r.Was, is.Was) {
		t.Errorf("set up from it, the storage is %+v", r)
	}
	next = &config.Config{Repos: []config.Repo{was}}
	if keepStorage(next, &config.Config{Repos: []config.Repo{was}}, false); !next.Repos[0].MovedAt.IsZero() {
		t.Errorf("one that is where it was moved at %v", next.Repos[0].MovedAt)
	}
}

// The scheduler's check goes on where it was cut off, and what that had read was read where the
// storage was.
func TestACheckStartsOverWhereStorageHasMoved(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	read := inPieces(t, a, 4)
	run := checkUntil(t, a, read, 1, func() {
		if msg := a.CancelJob(""); msg != "" {
			t.Error(msg)
		}
	})
	if run.Read != 1 || run.Pieces != 4 {
		t.Fatalf("it was cut off as %+v", run)
	}
	if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].MovedAt = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	before := len(read())
	if msg := a.StartCheck("Drive"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if got, want := read()[before:], pieces(run.Part, 4, 0, 1, 2, 3); !slices.Equal(got, want) {
		t.Errorf("it reads %q, want %q", got, want)
	}
}
