package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// stands is how this PC's folders do, as each page and the monitor have it.
type stands struct {
	copies  string // on Home
	monitor string // a line for each thing it is told of: "!" is an alarm, and nobody is notified of what is in brackets
}

func standsNow(t *testing.T, a *App) stands {
	t.Helper()
	var copies, told []string
	for _, r := range a.buildDashboard(true).Copies {
		copies = append(copies, r.inWords())
	}
	res, _, problems := (&heartbeat{app: a, started: time.Now().Add(-3 * time.Hour)}).assessNow(settings(t, a))
	alarm := false
	for _, p := range problems {
		switch {
		case !p.mild:
			told, alarm = append(told, "!"+p.text), true
		case p.aloud:
			told = append(told, p.text)
		default:
			told = append(told, "("+p.text+")")
		}
	}
	if alarm != (res == health.Fail) {
		t.Errorf("the monitor is told %s, of %+v", resultName(res), problems)
	}
	return stands{strings.Join(copies, "; "), strings.Join(told, "\n")}
}

// someoneDeletes deletes backups of a storage as another PC does that uses it as well: without
// a word of it on this one. keep is one that stays.
func someoneDeletes(t *testing.T, a *App, repoName string, keep ...string) {
	t.Helper()
	repo := opened(t, a, repoName)
	snaps, err := repo.Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range snaps {
		if !slices.Contains(keep, s.ID) {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) == 0 {
		t.Fatalf("there is nothing in %s to delete", repoName)
	}
	if err := repo.ForgetIDs(t.Context(), ids, false, "0"); err != nil {
		t.Fatal(err)
	}
}

func allRuns(t *testing.T) []history.Run {
	t.Helper()
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := logf.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// dueNow is why a folder's turn has come, or "".
func dueNow(t *testing.T, a *App, id, repoName string, now time.Time) string {
	t.Helper()
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	last, err := logf.LastByPlace(history.ActionBackup)
	if err != nil {
		t.Fatal(err)
	}
	cfg := settings(t, a)
	src, _ := cfg.Source(id)
	if d, _ := whenDue(cfg, src.In(repoName), last, now); d.Due {
		return d.Reason
	}
	return ""
}

// Two PCs can use the same storage, and each of them can delete what the other one stored.
// Nothing changes on this one then, so it went on for a week to say that a folder was backed
// up last night, and of an archived one for good.
func TestWhatAnotherPCDeletes(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	drivesHere(t, map[string]string{"NAS": "X:"})
	a, _ := freshPC(t, "Letters", "Photos")
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Schedule = "1h"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	letters, photos := backUp(t, a, "Letters"), configIDFor(t, a, "Photos")
	moveAway(t, a, photos)
	indexNow(t)
	if got := allRuns(t); len(got) != 2 {
		t.Errorf("a backup and an archive are on record as %+v", got)
	}
	is := func(when string, want stands) {
		t.Helper()
		if got := standsNow(t, a); got != want {
			t.Errorf("%s: Home has %q, and the monitor\n%s\nwant %q and\n%s", when, got.copies, got.monitor, want.copies, want.monitor)
		}
	}
	const lostLetters = "!All backups of Letters are gone from “NAS”, and Spareshelf on this PC didn't delete them"
	const lostPhotos = "!The archive of Photos is not in “NAS” any more, and neither is an older backup of it"
	is("as it was left", stands{"Photos (archived): 1 [NAS]; Letters: 2 [NAS]", ""})
	soon := time.Now().Add(40 * time.Minute) // before its next turn
	letter, _ := settings(t, a).Source(letters)
	letter = letter.In("NAS")
	if why := dueNow(t, a, letters, "NAS", soon); why != "" {
		t.Errorf("Letters is due: %s", why)
	}
	if id, why := a.unchanged(letter, soon); id == "" {
		t.Errorf("Letters has changed: %s", why)
	}

	someoneDeletes(t, a, "NAS")
	listNow(t)
	allGone := stands{"Photos (archived): 0 [] NAS gone; Letters: 1 [] NAS gone", lostLetters + "\n" + lostPhotos}
	is("with all of it deleted by another PC", allGone)
	if why := dueNow(t, a, letters, "NAS", soon); why != "its last backup is gone from “NAS”" {
		t.Errorf("Letters is due for %q", why)
	}
	if id, why := a.unchanged(letter, soon); id != "" || why == "" {
		t.Errorf("nothing has changed in Letters since backup %s, so restic would not be run", id)
	}
	if v := sourceView(t, a, letters); !v.NeverRun || !v.Deleted || !v.Copies[0].Vanished || v.Lost != nil {
		t.Errorf("Folders has %+v", v)
	}
	if v := sourceView(t, a, photos); v.Lost == nil || !v.Lost.all() || len(v.Lost.From) != 1 || v.Lost.From[0].Repo != "NAS" {
		t.Errorf("of the archived one, Folders has %+v", v.Lost)
	}
	n := len(allRuns(t))
	if r := allRuns(t)[0]; r.Found.IsZero() || !r.Emptied || r.SourceID != letters || !outcomeIs(r, "problems") {
		t.Errorf("the last record is %+v", r)
	}

	// Known, it is not news the next time, nor after a restart.
	listNow(t)
	m := ownFiles(t, a)
	var err error
	if m.groups, m.asked, err = loadGroups(); err != nil {
		t.Fatal(err)
	}
	is("once Spareshelf has been started again", allGone)
	listNow(t)
	if got := len(allRuns(t)); got != n {
		t.Errorf("reading it again added %d records", got-n)
	}

	// Nothing has changed in it, and it is stored again all the same.
	backUp(t, a, "Letters")
	if r := lastOf(t, history.ActionBackup); r.Unchanged || r.SnapshotID == "" || r.Outcome != history.OutcomeSuccess {
		t.Errorf("the next backup is %+v", r)
	}
	listNow(t)
	is("once it has been backed up again", stands{"Photos (archived): 0 [] NAS gone; Letters: 2 [NAS]", lostPhotos})
	if v := sourceView(t, a, letters); v.NeverRun || v.Copies[0].Vanished {
		t.Errorf("once it has been backed up again, Folders has %+v", v)
	}

	// What nobody finds again goes off the list.
	if msg := a.RemoveSource(photos); msg != "" {
		t.Fatal(msg)
	}
	is("with the archived folder off the list", stands{"Letters: 2 [NAS]", ""})
}

// A check looks for each archive that this PC counts on. It said that one was gone, in a
// record of a check that had gone well, and all pages went on counting it.
func TestAnArchiveThatACheckFindsGone(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos", "Films")
	nas := filepath.Join(t.TempDir(), "nas")
	given(t, a, "NAS", nas)
	photos, films := configIDFor(t, a, "Photos"), configIDFor(t, a, "Films")
	backUp(t, a, "Films") // so there is an older backup of these
	older := lastOf(t, history.ActionBackup).SnapshotID
	putFile(t, filepath.Join(home, "Films"), "new.mp4", 5000)
	moveAway(t, a, photos)
	moveAway(t, a, films)
	check := func(when string, warnings int, want stands) {
		t.Helper()
		if msg := a.StartCheck("NAS"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		if r := lastOf(t, history.ActionCheck); r.Outcome != history.OutcomeSuccess || len(r.Warnings) != warnings {
			t.Errorf("%s, the check is on record as %s with %q", when, r.Outcome, r.Warnings)
		}
		if got := standsNow(t, a); got != want {
			t.Errorf("%s: Home has %q, and the monitor\n%s\nwant %q and\n%s", when, got.copies, got.monitor, want.copies, want.monitor)
		}
	}
	well := stands{"Photos, Films (archived): 1 [NAS]", ""}
	check("as it was left", 0, well)

	aside := t.TempDir()
	if err := os.CopyFS(aside, os.DirFS(filepath.Join(nas, "snapshots"))); err != nil {
		t.Fatal(err)
	}
	someoneDeletes(t, a, "NAS", older)
	check("with both archives deleted", 2, stands{"Photos (archived): 0 [] NAS gone; Films (archived): 1 [NAS]",
		"The archive of Films is not in “NAS” any more. What is left of it is an older backup\n" +
			"!The archive of Photos is not in “NAS” any more, and neither is an older backup of it"})
	for id, left := range map[string]bool{photos: false, films: true} {
		c := a.ArchiveCopy(id)
		if v := sourceView(t, a, id); v.Lost == nil || v.Lost.all() == left || c.Gone == left || c.Fallback != left {
			t.Errorf("of %s, Folders has %+v, and Restore %+v", v.Name, v.Lost, c)
		}
	}

	// The data is still there, and would go with a cleanup.
	const held = "the archives of “Photos” and “Films” are gone from it"
	if msg := a.StartPrune("NAS"); !strings.Contains(msg, held) {
		t.Errorf("a cleanup says %q", msg)
	}
	if m := a.Maintenance(); len(m) != 1 || m[0].CanPrune || !strings.Contains(m[0].Blocker, held) {
		t.Errorf("Settings has %+v", m)
	}
	if p := a.PreviewRemoteDelete(t.Context(), "source", films, "NAS"); !strings.Contains(p.Finishes, "The archive of “Photos” is gone from “NAS”.") {
		t.Errorf("before the rest of Films is deleted: %+v", p)
	}
	st := ScheduleStatus{}
	(&scheduler{app: a}).maintenanceStep(settings(t, a), time.Now().AddDate(0, 0, 40), &st)
	idle(t, runner)
	if slices.ContainsFunc(allRuns(t), func(r history.Run) bool { return r.Action == history.ActionPrune }) {
		t.Error("it was cleaned up when its turn came")
	}

	// A NAS keeps snapshots of its own, from which they come back.
	entries, err := os.ReadDir(aside)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(aside, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if to := filepath.Join(nas, "snapshots", e.Name()); !fileThere(to) {
			if err := os.WriteFile(to, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Whoever restores then gets what is there, whatever the list has.
	if c := a.ArchiveCopy(films); c.Fallback || c.Gone {
		t.Errorf("there again, and not looked for yet, Restore has %+v", c)
	}
	check("with both of them there again", 0, well)
	if v := sourceView(t, a, photos); v.Lost != nil {
		t.Errorf("there again, Folders has it as %+v", v.Lost)
	}

	// Each time that something is taken out of it, it gets another name, and knows the one before.
	repo := opened(t, a, "NAS")
	for n, file := range []string{"new.mp4", "Films.txt"} {
		src, _ := settings(t, a).Source(films)
		was := src.ArchiveIn("NAS")
		if err := repo.RewriteOutOf(t.Context(), []string{was}, []string{restic.SnapshotPath(filepath.Join(home, "Films", file))}); err != nil {
			t.Fatal(err)
		}
		listNow(t)
		src, _ = settings(t, a).Source(films)
		if now := src.ArchiveIn("NAS"); now == was || now == "" {
			t.Errorf("changed %d times, it is still looked for as %q", n+1, now)
		}
		if got := standsNow(t, a); got != well {
			t.Errorf("changed %d times: %+v", n+1, got)
		}
	}
}

// That something is gone is said of storage that has just said so, and of no other: not where
// it can't be opened, nor of what is being deleted here, or was, by whoever uses this PC.
func TestWhatIsNotGone(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	drivesHere(t, map[string]string{"NAS": "X:", "USB": "Y:"})
	a, _ := freshPC(t, "Letters", "Photos")
	nas, usb := filepath.Join(t.TempDir(), "nas"), filepath.Join(t.TempDir(), "usb")
	given(t, a, "NAS", nas)
	given(t, a, "USB", usb)
	goTo(t, a, "NAS", "USB")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Schedule = "1h"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	letters, photos := backUp(t, a, "Letters"), configIDFor(t, a, "Photos")
	moveAway(t, a, photos)
	listNow(t)
	was, n := standsNow(t, a), len(allRuns(t))
	same := func(when string) {
		t.Helper()
		if got := standsNow(t, a); got != was {
			t.Errorf("%s: Home has %q, and the monitor\n%s\nwant %q and\n%s", when, got.copies, got.monitor, was.copies, was.monitor)
		}
		if got := len(allRuns(t)); got != n {
			t.Errorf("%s, there are %d records more", when, got-n)
		}
	}

	// Away altogether, and with nothing where the backups were.
	if err := os.Rename(nas, nas+" away"); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	same("with one that isn't there")
	if err := os.Mkdir(nas, 0o700); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	same("with an empty folder in its place")
	if err := os.Remove(nas); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(nas+" away", nas); err != nil {
		t.Fatal(err)
	}

	// A share that goes away once restic has opened it has nothing in it, says restic.
	snaps, err := opened(t, a, "NAS").Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := settings(t, a)
	for _, c := range []struct {
		when    string
		answers [][]restic.Snapshot
		has     int  // how many it has after that
		fails   bool // the last answer
		asked   int
	}{
		{"it has all of it", [][]restic.Snapshot{snaps}, len(snaps), false, 1},
		{"it was away for a moment", [][]restic.Snapshot{nil, snaps}, len(snaps), false, 2},
		{"it goes away for longer", [][]restic.Snapshot{nil, nil}, 0, true, 2},
		{"it has none any more", [][]restic.Snapshot{nil, nil}, 0, false, 2},
	} {
		// A folder that is backed up is reason enough, and so is one that is archived.
		for who, sources := range map[string][]config.Source{"both": cfg.Sources, "Letters": cfg.Sources[:1], "Photos": cfg.Sources[1:]} {
			asked := 0
			has, err := listing(cfg, "NAS", sources, func() ([]restic.Snapshot, error) {
				asked++
				if c.fails && asked == len(c.answers) {
					return nil, errors.New("it can't be opened")
				}
				return c.answers[asked-1], nil
			})
			found := 0
			for _, g := range has.groups {
				found += len(g.Snaps)
			}
			if asked != c.asked || found != c.has || (err != nil) != c.fails {
				t.Errorf("%s, by %s: asked %d times, it has %d, %v", c.when, who, asked, found, err)
			}
		}
	}
	same("after all of that")

	// Deleted here, on purpose. The archive goes with the folder's other backups there.
	deleted(t, a, letters, "NAS")
	listNow(t)
	for _, r := range allRuns(t) {
		if r.Action == history.ActionDelete && (!r.Found.IsZero() || !r.Emptied) {
			t.Errorf("a deletion here is on record as %+v", r)
		}
	}
	if got := len(allRuns(t)); got != n+1 {
		t.Errorf("deleting them here added %d records", got-n)
	}
	if got := standsNow(t, a); strings.Contains(got.monitor, "gone") || strings.Contains(got.copies, "gone") {
		t.Errorf("deleted here: %+v", got)
	}
	if v := sourceView(t, a, letters); v.Copies[0].Vanished || !v.Copies[0].Deleted || v.Copies[1].NeverRun {
		t.Errorf("deleted here, Folders has %+v", v.Copies)
	}

	// An archive that is only gone from one of them is worth a word, and no alarm.
	someoneDeletes(t, a, "NAS")
	listNow(t)
	want := stands{"Photos (archived): 1 [USB] NAS gone; Letters: 2 [USB] NAS with USB", // they are on one disk here
		"(Letters has had no backup in “NAS” for 0 minutes, since its backups there were deleted)\n" +
			"The archive of Photos is not in “NAS” any more. It is still in “USB”"}
	got := standsNow(t, a)
	if got.monitor = strings.Replace(got.monitor, "for 1 minute,", "for 0 minutes,", 1); got != want {
		t.Errorf("with the archive in one of them: Home has %q, and the monitor\n%s\nwant %q and\n%s", got.copies, got.monitor, want.copies, want.monitor)
	}
	if c := a.ArchiveCopy(photos); c.Repo != "USB" || c.Fallback || c.Gone {
		t.Errorf("it comes back from %+v", c)
	}
	// By the settings it is in both, and the one that has it could be given up without a word.
	if u := a.StorageUse("USB"); !strings.Contains(u.Blocker, "“Photos” is archived in it, and nowhere else") {
		t.Errorf("before the one goes that has it: %+v", u)
	}
	if u := a.StorageUse("NAS"); u.Blocker != "" {
		t.Errorf("before the one goes that has nothing of it: %+v", u)
	}

	// Once that is gone as well it is an alarm of its own. Under the name of the word about the
	// first, nobody was told.
	name := func() (id string) {
		t.Helper()
		_, _, problems := (&heartbeat{app: a, started: time.Now().Add(-3 * time.Hour)}).assessNow(settings(t, a))
		for _, p := range problems {
			if strings.HasPrefix(p.id, archiveID) {
				id = p.id
			}
		}
		return id
	}
	one := name()
	someoneDeletes(t, a, "USB")
	listNow(t)
	if both := name(); one == "" || both == "" || one == both {
		t.Errorf("the monitor has it as %q, and then as %q", one, both)
	}
	// Then nothing of it keeps either of them, and without storage to look in it is not archived.
	for _, storage := range []string{"USB", "NAS"} {
		if u := a.StorageUse(storage); u.Blocker != "" {
			t.Errorf("with nothing left of it, %s is kept: %+v", storage, u)
		}
		if msg := a.RemoveStorage(storage); msg != "" {
			t.Fatal(msg)
		}
	}
	if src, _ := settings(t, a).Source(photos); src.Archived || src.Enabled {
		t.Errorf("with both storages gone it is %+v", src)
	}
}

// Every job has the list of what is stored read again. With nothing but archives there are
// none, so it is read once a day all the same, and where that fails no more than once an hour.
func TestWhatIsStoredIsReadOnceADay(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	sched := &scheduler{app: a, started: time.Now().Add(-time.Hour)}
	reads := func(listed, tried time.Duration) bool {
		t.Helper()
		listNow(t)
		files.mu.Lock()
		ago := func(d time.Duration) time.Time {
			if d < 0 {
				return time.Time{}
			}
			return time.Now().Add(-d)
		}
		files.listedAt, files.triedAt = ago(listed), ago(tried)
		was := files.triedAt
		files.mu.Unlock()
		sched.step(time.Now())
		time.Sleep(50 * time.Millisecond) // it is read beside this
		files.mu.Lock()
		defer files.mu.Unlock()
		return !files.triedAt.Equal(was)
	}
	for _, c := range []struct {
		when          string
		listed, tried time.Duration
		want          bool
	}{
		{"an hour ago", time.Hour, time.Hour, false},
		{"two days ago", 48 * time.Hour, 48 * time.Hour, true},
		{"two days ago, and in vain ten minutes ago", 48 * time.Hour, 10 * time.Minute, false},
		{"two days ago, and in vain two hours ago", 48 * time.Hour, 2 * time.Hour, true},
		{"only in vain, two hours ago", -1, 2 * time.Hour, true},
		{"not at all yet: Spareshelf has just been started", -1, -1, false},
	} {
		if got := reads(c.listed, c.tried); got != c.want {
			t.Errorf("read %s, it is read again: %v", c.when, got)
		}
	}

	// A folder that can't be backed up now is no reason to hear nothing of all the others.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Schedule, c.Settings.CheckEveryDays, c.Settings.PruneEveryDays = "1h", 0, 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unplug(t, a, "NAS")
	waitUntil(t, "the folder is turned away", func() bool { // once it has been looked through
		sched.step(time.Now())
		sched.mu.Lock()
		defer sched.mu.Unlock()
		return sched.status.Holding
	})
	if !reads(48*time.Hour, 48*time.Hour) {
		t.Error("read two days ago, it is not read again while a folder is turned away")
	}
}

// What is being deleted here is gone before that is on record, and a backup that ended after the
// storage was asked is not in its answer.
func TestWhatIsOnItsWayHereIsNotGone(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	letters := backUp(t, a, "Letters")
	listNow(t)
	made := lastOf(t, history.ActionBackup)
	empty := func(asked time.Time) map[string]contents {
		return map[string]contents{"NAS": newContents(asked, nil)}
	}
	if a.takeIn(empty(made.Started.Add(made.Duration / 2))) {
		t.Error("asked in the middle of the backup, the storage has lost it")
	}

	atWork, done := make(chan struct{}), make(chan struct{})
	job := copyJob(sourceKey("NAS", letters), "NAS", "", func(ctx context.Context) {
		close(atWork)
		<-done
		runner.finish(ctx, false, "")
	})
	job.Kind = "delete"
	if msg := runner.add(job); msg != "" {
		t.Fatal(msg)
	}
	<-atWork
	if a.takeIn(empty(time.Now())) {
		t.Error("in the middle of a deletion here, somebody else has deleted it")
	}
	close(done)
	idle(t, runner)
	if !a.takeIn(empty(time.Now())) {
		t.Error("with nothing on its way, nobody says that it is gone")
	}
}

// The command line program deletes beside the app. Until it was through, and had written down that
// it was, the app took what had gone for somebody else's doing.
func TestWhatAnotherProgramHereIsDeleting(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	letters := backUp(t, a, "Letters")
	listNow(t)
	n := len(allRuns(t))
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	// By the program that started this one, which is there for all of it.
	note, err := json.Marshal(map[string]any{"pid": os.Getppid(), "run": history.Run{
		Started: time.Now(), Action: history.ActionDelete, SourceID: letters, SourceName: "Letters", Repo: "NAS"}})
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(logf.Running, "other.json")
	writeText(t, at, string(note))
	someoneDeletes(t, a, "NAS")
	listNow(t)
	if got := len(allRuns(t)); got != n {
		t.Errorf("while it is at it, there are %d records more", got-n)
	}
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	if got := len(allRuns(t)); got != n+1 {
		t.Errorf("with nobody at it, there are %d records more", got-n)
	}
}
