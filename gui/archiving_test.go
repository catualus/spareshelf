package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// archived is the history's runs of archiving a source, the oldest first.
func archived(t *testing.T, id string) []history.Run {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := log.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	runs = slices.DeleteFunc(runs, func(r history.Run) bool { return r.Action != history.ActionOffload || r.SourceID != id })
	slices.SortFunc(runs, func(a, b history.Run) int { return a.Started.Compare(b.Started) })
	return runs
}

// notes is how many runs are written down as under way.
func notes(t *testing.T) int {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	left, err := filepath.Glob(filepath.Join(log.Running, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(left)
}

// heldUp has every job wait until let is called.
func heldUp(t *testing.T) (let func()) {
	t.Helper()
	release := make(chan struct{})
	if msg := runner.enqueue("check", "Here", "repo:Here", func(ctx context.Context) {
		<-release
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	return func() { close(release) }
}

// Freeing a folder's space is one job, and it deletes nothing before every storage that the
// folder goes to has all of it. Any of them brings it back.
func TestAFolderIsArchivedToEachOfItsStorages(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	for _, name := range []string{"Here", "USB"} {
		given(t, a, name, filepath.Join(t.TempDir(), "backups"))
	}
	goTo(t, a, "Here", "USB")
	letters, file := configIDFor(t, a, "Letters"), filepath.Join(home, "Letters", "Letters.txt")

	if p := a.PreviewArchive(letters); !slices.Equal(p.To, []GoesTo{{Repo: "Here"}, {Repo: "USB", With: "Here"}}) {
		t.Errorf("the question about it says that it goes to %+v", p.To)
	}
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || s.Message != "Letters archived to “Here” and “USB” — 100 B freed" {
		t.Errorf("at the end it says %q, failed: %v", s.Message, s.Failed)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("it was to go: %v", err)
	}
	src, _ := settings(t, a).Source(letters)
	if !src.Archived || !slices.Equal(src.ArchivedIn(), []string{"Here", "USB"}) || src.ArchiveIn("Here") == src.ArchiveIn("USB") {
		t.Errorf("the settings: %+v", src)
	}
	runs := archived(t, letters)
	if len(runs) != 2 || runs[0].Repo != "Here" || runs[1].Repo != "USB" || notes(t) != 0 {
		t.Fatalf("the history has %+v, and %d under way", runs, notes(t))
	}
	for i, run := range runs {
		if run.Outcome != history.OutcomeSuccess || run.SnapshotID != src.ArchiveIn(run.Repo) || run.Files != 1 || run.BytesTotal != 100 ||
			run.BytesFreed != int64(100*i) { // it was deleted once, after the last of them
			t.Errorf("the run in %s: %+v", run.Repo, run)
		}
		if got := storedFiles(t, opened(t, a, run.Repo), letters, filepath.Dir(file)); !slices.Equal(got, []string{"Letters.txt"}) {
			t.Errorf("in %s there is %q", run.Repo, got)
		}
	}
	if end := runs[0].Started.Add(runs[0].Duration); end.After(runs[1].Started.Add(time.Millisecond)) {
		t.Errorf("the first ran until %s, and the second began at %s", end, runs[1].Started)
	}

	// Which of them it comes back from can be chosen. Then it is archived again, for what follows.
	if msg := a.StartRestoreSource(letters, "USB", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if run := lastRun(t); run.Action != history.ActionRestore || run.Repo != "USB" || run.Outcome != history.OutcomeSuccess {
		t.Errorf("asked for from the drive: %+v", run)
	}
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	src, _ = settings(t, a).Source(letters)

	// Either has it, so one that is away is not missed, nor is it asked for.
	unplug(t, a, "Here")
	if c := a.ArchiveCopy(letters); c.Repo != "USB" || c.Snapshot != src.ArchiveIn("USB") || c.Gone || c.Fallback {
		t.Errorf("with the first one away it comes back from %+v", c)
	}
	for repo, says := range map[string]string{"NAS": "Letters was not archived to “NAS”", "Here": "The drive BACKUP is not plugged in."} {
		if msg := a.StartRestoreSource(letters, repo, "newer", 0); !strings.HasPrefix(msg, says) {
			t.Errorf("back from %s: %q", repo, msg)
		}
	}
	if msg := a.StartRestoreSource(letters, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if run := lastRun(t); run.Action != history.ActionRestore || run.Repo != "USB" || run.Outcome != history.OutcomeSuccess {
		t.Errorf("bringing it back: %+v", run)
	}
	if _, err := os.Stat(file); err != nil {
		t.Error(err)
	}
	if src, _ := settings(t, a).Source(letters); src.Archived || len(src.ArchivedIn()) != 0 || src.ArchivedAlso != nil ||
		!slices.Equal(src.Storages(), []string{"Here", "USB"}) {
		t.Errorf("once it is back: %+v", src)
	}
}

// One storage that is missing keeps the folder here, whenever it turns out. Wherever it can
// be told beforehand it is, for sending the other one everything can take a night.
func TestAFolderStaysUntilAllOfItsStoragesHaveIt(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	usb := filepath.Join(t.TempDir(), "usb")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", usb)
	goTo(t, a, "Here", "USB")
	letters, file := configIDFor(t, a, "Letters"), filepath.Join(home, "Letters", "Letters.txt")
	stays := func(when string) {
		t.Helper()
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		if src, _ := settings(t, a).Source(letters); src.Archived {
			t.Errorf("%s it counts as archived", when)
		}
	}
	const need = "Letters was not archived: it has to be in “USB” as well before anything is deleted here"

	// What keeps it out of any of them keeps it here.
	for says, is := range map[string]func(*config.Repo){
		"its backups in “USB” are on the same drive, so that would free next to nothing": func(*config.Repo) {
			keptBeside = func(_ *config.Config, src config.Source) bool { return src.Repo == "USB" }
		},
		"the recovery sheet for “USB” has not been saved yet": func(r *config.Repo) { r.LentBy, r.SheetDue = "Cat", true },
		"Cat has taken back “USB”": func(r *config.Repo) {
			r.LentBy, r.TakenBack = "Cat", &config.TakenBack{At: time.Now()}
		},
	} {
		var was config.Repo
		change := func(to func(*config.Repo)) {
			t.Helper()
			if err := a.updateCfg(func(c *config.Config) error {
				to(&c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "USB" })])
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		change(func(r *config.Repo) { was = *r; is(r) })
		msg, p := a.StartArchiveSource(letters, nil), a.PreviewArchive(letters)
		if want := "Letters was not archived: " + says + "."; msg != want || p.Blocker != want || p.StoredFiles != 0 {
			t.Errorf("it says %q, and the question about it %+v, want %q", msg, p, want)
		}
		change(func(r *config.Repo) { *r = was })
		onAnotherDrive(t)
	}

	// It is told before anything is asked about it, and before the folder is measured.
	plugIn := unplug(t, a, "USB")
	msg := a.StartArchiveSource(letters, nil)
	if !strings.HasPrefix(msg, need+". The drive BACKUP is not plugged in. ") {
		t.Errorf("with the drive away: %q", msg)
	}
	if p := a.PreviewArchive(letters); p.Blocker != msg || p.StoredFiles != 0 {
		t.Errorf("the question about it, with the drive away: %+v", p)
	}
	plugIn()
	if p := a.PreviewArchive(letters); p.Blocker != "" || p.StoredFiles != 1 {
		t.Errorf("the question about it, with the drive back: %+v", p)
	}

	// It is pulled out while the archive waits behind something else.
	let := heldUp(t)
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	plugIn = unplug(t, a, "USB")
	let()
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, need) || !strings.Contains(s.Message, "rive BACKUP is not plugged in") {
		t.Errorf("pulled out while it waited: %q", s.Message)
	}
	if runs := archived(t, letters); len(runs) != 1 || runs[0].Repo != "USB" || runs[0].Outcome != history.OutcomeFailed {
		t.Errorf("the history of that: %+v", runs)
	}
	if snaps, err := opened(t, a, "Here").Snapshots(t.Context()); err != nil || len(snaps) != 0 {
		t.Errorf("the other storage was sent %d backup(s) for nothing, %v", len(snaps), err)
	}
	stays("with the drive pulled out")
	plugIn()

	// The drive is there, and what was on it is not.
	if err := os.Rename(usb, usb+" of someone else"); err != nil {
		t.Fatal(err)
	}
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, "Letters was not archived, because of “USB”. The ") {
		t.Errorf("with nothing on the drive: %q", s.Message)
	}
	runs := archived(t, letters)[1:]
	if len(runs) != 2 || notes(t) != 0 {
		t.Fatalf("the history of that: %+v, and %d under way", runs, notes(t))
	}
	if r := runs[0]; r.Repo != "Here" || r.Outcome != history.OutcomeCancelled || r.SnapshotID == "" || r.BytesFreed != 0 ||
		r.ErrorMessage != "Nothing was deleted here, because it did not work out with “USB”." {
		t.Errorf("the one that has it: %+v", r)
	}
	if r := runs[1]; r.Repo != "USB" || r.Outcome != history.OutcomeFailed || r.SnapshotID != "" || r.ErrorMessage == "" {
		t.Errorf("the one that does not: %+v", r)
	}
	stays("with nothing on the drive")
}

// Whether a server is there to be asked takes a while to find out, so it is the job that does,
// and before it sends the storage in front of it anything.
func TestAnArchiveWaitsForNoServer(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "Box", filepath.Join(t.TempDir(), "box"))
	goTo(t, a, "Here", "Box")
	if err := a.updateCfg(func(c *config.Config) error {
		r := &c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Box" })]
		r.URL, r.Backend, r.Drive = "sftp:box:backups", "", nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	letters := configIDFor(t, a, "Letters")

	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	const says = "Letters was not archived: it has to be in “Box” as well before anything is deleted here, and box cannot be looked up."
	if s := runner.snapshot(); !s.Failed || s.Message != says {
		t.Errorf("it says %q, failed: %v", s.Message, s.Failed)
	}
	if runs := archived(t, letters); len(runs) != 1 || runs[0].Repo != "Box" || runs[0].Outcome != history.OutcomeFailed || runs[0].ErrorMessage != says {
		t.Errorf("the history: %+v", runs)
	}
	if snaps, err := opened(t, a, "Here").Snapshots(t.Context()); err != nil || len(snaps) != 0 {
		t.Errorf("the storage in front of it was sent %d backup(s) for nothing, %v", len(snaps), err)
	}
	if _, err := os.Stat(filepath.Join(home, "Letters", "Letters.txt")); err != nil {
		t.Error(err)
	}
}

// What a storage has of an archive is written down for that one, and what went wrong for the
// one that it went wrong with.
func TestHowAnArchiveIsWrittenDown(t *testing.T) {
	newProfile(t)
	newRunner(t)
	a := &App{}
	broken, lost := errors.New("it broke"), &archive.LostError{Found: errors.New("a pack is missing")}
	gone := &archive.GoneError{Path: `E:\Quota`, Err: os.ErrNotExist} // which is no word of restic's about how full it is
	has := func(n int, freed, deleted int64) *archive.Result {
		all := []archive.Stored{{Storage: "Here", SnapshotID: "aa", Files: 3, Bytes: 30}, {Storage: "USB", SnapshotID: "bb", Files: 4, Bytes: 40}}
		return &archive.Result{In: all[:n], FreedBytes: freed, Deleted: deleted, Warnings: []string{"a warning"}}
	}
	for i, x := range []struct {
		name  string
		steps []int // what it is told to come next, one after the other
		res   *archive.Result
		err   error
		says  string // at the end of the job
		want  string // storage: outcome, backup, what was freed
	}{
		{"it went well", []int{0, 1, 0, 1, archive.ThisPC}, has(2, 30, 3), nil, "",
			"Here: success aa 0, USB: success bb 30 a warning"},
		{"nothing even began", nil, nil, broken, "Letters was not archived, because of “Here”. It broke",
			"Here: failed  0 it broke"},
		{"the first did not take it", []int{0}, has(0, 0, 0), broken, "Letters was not archived, because of “Here”. It broke",
			"Here: failed  0 it broke a warning"},
		{"the second did not take it", []int{0, 1}, has(1, 0, 0), broken, "Letters was not archived, because of “USB”. It broke",
			"Here: cancelled aa 0 Nothing was deleted here, because it did not work out with “USB”., USB: failed  0 it broke a warning"},
		{"the first has lost it since", []int{0, 1, 0}, has(2, 0, 0), broken, "Letters was not archived, because of “Here”. It broke",
			"Here: failed aa 0 it broke, USB: cancelled bb 0 Nothing was deleted here, because it did not work out with “Here”. a warning"},
		{"the second has lost something", []int{0, 1}, has(2, 0, 0), lost, "Letters was not archived, because of “USB”. " + lost.Error(),
			"Here: cancelled aa 0 Nothing was deleted here, because it did not work out with “USB”., USB: failed bb 0 " + lost.Error() + " a warning"},
		{"one of its folders has gone, which is no storage's fault", []int{0, 1}, has(1, 0, 0), gone, gone.Error(),
			"Here: failed aa 0 " + gone.Error() + ", USB: failed  0 " + gone.Error() + " a warning"},
		{"somebody stopped it", []int{0, 1}, has(1, 0, 0), errCancelled, "cancelled",
			"Here: cancelled aa 0 cancelled, USB: cancelled  0 cancelled a warning"},
		{"the settings could not be written", []int{0, 1, 0, 1, archive.ThisPC}, has(2, 0, 0), broken, "it broke",
			"Here: failed aa 0 it broke, USB: failed bb 0 it broke a warning"},
		{"a file could not be deleted", []int{0, 1, 0, 1, archive.ThisPC}, has(2, 20, 2), broken, "it broke",
			"Here: partial aa 0 it broke, USB: partial bb 20 it broke a warning"},
	} {
		w := &archiving{cfg: &config.Config{}, src: config.Source{ID: config.NewID("src", x.name), Name: "Letters"}, start: time.Now(),
			to: []archive.Storage{{Name: "Here"}, {Name: "USB"}}, label: "Letters", not: "Letters was not archived"}
		next := w.next(t.Context())
		for _, at := range x.steps {
			next(at)
			time.Sleep(time.Millisecond) // each run is told from the others by when it began
		}
		err := w.over(a, x.res, x.err)
		if (err != nil) != (x.err != nil) {
			t.Errorf("%s: %v", x.name, err)
		}
		if err != nil {
			if says := w.told(err); says != x.says {
				t.Errorf("%s: the job says %q, want %q", x.name, says, x.says)
			}
		}
		var got []string
		for _, r := range archived(t, w.src.ID) {
			got = append(got, strings.TrimSpace(strings.Join([]string{r.Repo + ":", string(r.Outcome), r.SnapshotID,
				strings.TrimSuffix(humanBytes(r.BytesFreed), " B"), strings.TrimSpace(r.ErrorMessage + " " + strings.Join(r.Warnings, ""))}, " ")))
		}
		if says := strings.Join(got, ", "); says != x.want {
			t.Errorf("%d, %s:\n%q, want\n%q", i, x.name, says, x.want)
		}
		if n := notes(t); n != 0 {
			t.Errorf("%s: %d runs are still under way", x.name, n)
		}
	}

	// Storage that has lost something is damaged, and only that one.
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if damaged, err := log.LastDamaged(); err != nil || len(damaged) != 1 || damaged["USB"].Parts == nil {
		t.Errorf("what counts as damaged is %v, %v", damaged, err)
	}
}

// Old recordings are moved off the disk after a backup, and into every storage that their
// folder goes to. While one of those is away they stay, without a word about it each time.
func TestOldRecordingsAreMovedToEachStorage(t *testing.T) {
	a, home := freshPC(t, "Clips")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	goTo(t, a, "Here", "USB")
	old := putFile(t, filepath.Join(home, "Clips"), "old.mkv", 1000)
	month := time.Now().AddDate(0, -1, 0)
	if err := os.Chtimes(old, month, month); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clips := configIDFor(t, a, "Clips")
	const does = "Videos over 7 days old are archived after each backup, then removed from disk"
	if v := sourceView(t, a, clips); v.AgeOut != does {
		t.Errorf("the folder's row says %q", v.AgeOut)
	}

	plugIn := unplug(t, a, "USB")
	backUp(t, a, "Clips")
	if _, err := os.Stat(old); err != nil || len(archived(t, clips)) != 0 || madeIn(t, clips)["Here"] != 1 {
		t.Errorf("with a storage away it was moved: %v, %+v", err, archived(t, clips))
	}
	if v := sourceView(t, a, clips); v.AgeOut != does+". That waits until the drive BACKUP is plugged in" {
		t.Errorf("with a storage away the folder's row says %q", v.AgeOut)
	}
	plugIn()

	// It is pulled out again after the backup, before their turn comes.
	let := heldUp(t)
	a.queueAgeOut(clips)
	plugIn = unplug(t, a, "USB")
	let()
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || s.Message != "The old recordings in Clips stay here for now: the drive BACKUP is not plugged in." {
		t.Errorf("pulled out while they waited: %q, failed: %v", s.Message, s.Failed)
	}
	if _, err := os.Stat(old); err != nil || len(archived(t, clips)) != 0 {
		t.Errorf("pulled out while they waited, one was moved: %v, %+v", err, archived(t, clips))
	}
	plugIn()

	backUp(t, a, "Clips")
	if s := runner.snapshot(); s.Failed || s.Message != "1 old recording from Clips archived to “Here” and “USB” — 1000 B freed" {
		t.Errorf("with both there: %q, failed: %v", s.Message, s.Failed)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("with both there it was to go: %v", err)
	}
	runs := archived(t, clips)
	if len(runs) != 2 || runs[0].Repo != "Here" || runs[1].Repo != "USB" {
		t.Fatalf("the history: %+v", runs)
	}
	for _, run := range runs {
		got, _, err := opened(t, a, run.Repo).ReadFile(t.Context(), run.SnapshotID, old, 1<<20)
		if err != nil || len(got) != 1000 || run.Outcome != history.OutcomeSuccess {
			t.Errorf("%s has %d bytes of it, %v; %+v", run.Repo, len(got), err, run)
		}
	}
	if src, _ := settings(t, a).Source(clips); src.Archived {
		t.Error("the folder itself counts as archived")
	}

	// Nothing of them is left by the time that their turn comes.
	again := putFile(t, filepath.Join(home, "Clips"), "again.mkv", 1000)
	if err := os.Chtimes(again, month, month); err != nil {
		t.Fatal(err)
	}
	let = heldUp(t)
	a.queueAgeOut(clips)
	if err := os.Remove(again); err != nil {
		t.Fatal(err)
	}
	let()
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || s.Message != "There are no old recordings in Clips any more, so nothing was archived." {
		t.Errorf("with none left: %q, failed: %v", s.Message, s.Failed)
	}
}

// An archive looks which files the storage has on its list, and reads none of them back.
// Where a check found damage, some on the list are not there any more, and freeing a folder's
// space would delete the last good copy of them.
func TestNothingIsFreedForDamagedStorage(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Clips", "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	old := putFile(t, filepath.Join(home, "Clips"), "old.mkv", 1000)
	month := time.Now().AddDate(0, -1, 0)
	if err := os.Chtimes(old, month, month); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clips, letters, file := configIDFor(t, a, "Clips"), configIDFor(t, a, "Letters"), filepath.Join(home, "Letters", "Letters.txt")
	const (
		why  = "some of what is in “USB” is damaged, so what is only there might not come back"
		does = "Videos over 7 days old are archived after each backup, then removed from disk"
	)
	for _, to := range [][]string{{"USB"}, {"USB", "Here"}} {
		goTo(t, a, to...)
		spoiled("USB")
		backUp(t, a, "Letters")
		msg := a.StartArchiveSource(letters, nil)
		if p := a.PreviewArchive(letters); msg != "Letters was not archived: "+why+"." || p.Blocker != msg || p.StoredFiles != 0 {
			t.Errorf("to %s: %q, and the question about it says %+v", to, msg, p)
		}
		v := sourceView(t, a, letters)
		if v.CanArchive || v.Blocker != why {
			t.Errorf("to %s, its row says %v, %q", to, v.CanArchive, v.Blocker)
		}
		for _, c := range v.Copies {
			if c.Damaged != (c.Repo == "USB") {
				t.Errorf("to %s, its page says of its backup in %s that it is damaged: %v", to, c.Repo, c.Damaged)
			}
		}
		if n := reclaimable(settings(t, a), nil); n != 0 {
			t.Errorf("to %s, Home would free %d bytes", to, n)
		}
		backUp(t, a, "Clips")
		if _, err := os.Stat(old); err != nil || len(archived(t, clips)) != 0 {
			t.Errorf("to %s, an old recording was moved: %v, %+v", to, err, archived(t, clips))
		}
		if v := sourceView(t, a, clips); v.AgeOut != does+". That waits until a check finds “USB” sound again" {
			t.Errorf("to %s, the row of the recordings says %q", to, v.AgeOut)
		}
		mended("USB")
		if v, n := sourceView(t, a, letters), reclaimable(settings(t, a), nil); !v.CanArchive || n < 100 {
			t.Errorf("to %s, with a check that found it sound: %q, and Home would free %d bytes", to, v.Blocker, n)
		}
	}

	// The check is over while the archive waits, and so is one of what it was to move.
	let := heldUp(t)
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	a.queueAgeOut(clips)
	spoiled("USB")
	let()
	idle(t, runner)
	if runs := archived(t, letters); len(runs) != 1 || runs[0].Outcome != history.OutcomeFailed || runs[0].Repo != "USB" ||
		runs[0].ErrorMessage != "Letters was not archived: "+why+"." {
		t.Errorf("the history of that: %+v", runs)
	}
	if s := runner.snapshot(); s.Failed || s.Message != "The old recordings in Clips stay here for now: "+why+"." {
		t.Errorf("of the recordings it says %q, failed: %v", s.Message, s.Failed)
	}
	for _, f := range []string{file, old} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	mended("USB")
	moveAway(t, a, letters)
}

// The list of what is stored is read again some seconds after a run. Whoever pressed Restore
// before that was told that the archive is no longer in storage, and was offered the backup
// from before it; and with the storage switched off right after it, it went on being gone.
func TestAnArchiveIsFoundRightAfterItIsMade(t *testing.T) {
	onAnotherDrive(t)
	network(t, nil, "127.0.0.1")
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Before the PC, so that it is there until the PC has stopped reading it.
	newProfile(t)
	port := storagetest.Serve(t, "s3", "--auth-key", "OWN,own-secret", "--no-cleanup", top)
	a, _ := freshPC(t, "Letters", "Attic")
	here := given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, attic := backUp(t, a, "Letters"), configIDFor(t, a, "Attic")
	listNow(t)
	old := files.snapshotGroups()
	if len(old) != 1 || time.Since(old[0].Read) > time.Minute {
		t.Fatalf("the list is %+v", old)
	}
	// One that was read when Spareshelf last ran says when, too.
	if saved, _, err := loadGroups(); err != nil || len(saved) != 1 || !saved[0].Read.Equal(old[0].Read) {
		t.Errorf("the saved list is %+v, %v", saved, err)
	}
	asBefore := func() {
		files.mu.Lock()
		files.groups = old
		files.mu.Unlock()
	}

	moveAway(t, a, letters)
	src, _ := settings(t, a).Source(letters)
	if g := files.group(sourceKey("Here", letters)); len(g.Snaps) != 1 {
		t.Fatalf("the list was to be the one from before it was archived: %+v", g)
	}
	made := func(c ArchiveCopyView, repo string) bool {
		s, _ := settings(t, a).Source(letters)
		return c.Repo == repo && c.Snapshot == s.ArchiveIn(repo) && !c.Fallback && !c.Gone && c.Away == ""
	}
	// Files has it from then on, which compares it with what is on disk.
	if c := a.ArchiveCopy(letters); !made(c, "Here") || c.Key != sourceKey("Here", letters) || a.FilesLocate("Here", src.ArchiveSnapshot).Key != c.Key {
		t.Errorf("right after it was archived it comes back from %+v", c)
	}

	// With the storage switched off, nobody can tell. That is not to say that it is gone.
	asBefore()
	speak := silence(t, a, "Here")
	if c := a.ArchiveCopy(letters); !made(c, "Here") || c.Key != "" {
		t.Errorf("with the storage switched off it comes back from %+v", c)
	}
	speak()

	// Another that has it is taken instead, though it is as far away. That the first one gives
	// no answer shows only once it is asked, whatever the list has of it.
	broughtBack(t, a, letters, src.Paths[0]+`\Letters.txt`)
	bucket := storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "OWN", Secret: "own-secret"}
	if got := a.AddStorage(bucket, "Bucket", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	goTo(t, a, "Here", "Bucket")
	moveAway(t, a, letters)
	listNow(t)
	asBefore()
	if c := a.ArchiveCopy(letters); !made(c, "Here") {
		t.Errorf("of two that have it, it comes back from %+v", c)
	}
	speak = silence(t, a, "Here")
	for _, list := range []string{"what both of them said", "one from before it was archived"} {
		if c := a.ArchiveCopy(letters); !made(c, "Bucket") || c.Key != sourceKey("Bucket", letters) || c.Instead != nil {
			t.Errorf("with the first one switched off, and %s on the list, it comes back from %+v", list, c)
		}
		asBefore()
	}
	speak()

	// Storage that was emptied by hand says that it has nothing, and the other has it still.
	if err := os.RemoveAll(filepath.Join(here.Folder(), "snapshots")); err != nil {
		t.Fatal(err)
	}
	asBefore()
	if c := a.ArchiveCopy(letters); !made(c, "Bucket") {
		t.Errorf("with nothing left in the first one it comes back from %+v", c)
	}
	if g := files.group(sourceKey("Here", letters)); g != nil {
		t.Errorf("Files still lists %+v", g)
	}
	// Were it in no other, it would be gone, and not just out of reach.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Also, c.Sources[0].ArchivedAlso = nil, nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c := a.ArchiveCopy(letters); c.Repo != "Here" || !c.Gone {
		t.Errorf("emptied, and the only one that had it, it brings back %+v", c)
	}

	// What was never archived has nothing to come back from.
	if c := a.ArchiveCopy(attic); c.Repo != "" || c.Snapshot != "" {
		t.Errorf("a folder that is not archived comes back from %+v", c)
	}
}

// An archived folder comes back from the storage that has all of it, and of several from
// whichever has it back the soonest. Where that can't be asked just now, it says why, and
// what there is instead: an older backup lacks what was changed after it, and nobody would
// notice; and of one in damaged storage some files may not come back.
func TestAnArchiveComesBackFromTheNearestStorage(t *testing.T) {
	newProfile(t)
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("test-repo", "test"); err != nil {
		t.Fatal(err)
	}
	network(t, nil, "box")
	wasAsked := askShare
	t.Cleanup(func() { askShare = wasAsked })
	off := errors.New("switched off")
	asked := error(nil)
	askShare = func(context.Context, string) error { return asked }

	at := time.Date(2026, 9, 1, 20, 0, 0, 0, time.Local)
	usb := t.TempDir()
	cfg := &config.Config{
		Repos: []config.Repo{{Name: "Box", URL: "sftp:box:backups", Kept: config.KeptAway, Secret: "test-repo"},
			{Name: "NAS", URL: `\\192.168.1.20\backups`, Backend: "local", Secret: "test-repo"},
			{Name: "USB", URL: usb, Backend: "local", Secret: "test-repo"}},
		Sources: []config.Source{{ID: "letters", Name: "Letters", Repo: "Box", Also: []string{"NAS", "USB"}, Paths: []string{`C:\Letters`},
			Archived: true, ArchivedAt: at, ArchiveSnapshot: "aaaaaaaa", ArchivedAlso: map[string]string{"NAS": "bbbbbbbb", "USB": "cccccccc"}}},
	}
	src, _ := cfg.Source("letters")
	t.Cleanup(func() {
		files.mu.Lock()
		files.groups = nil
		files.mu.Unlock()
	})
	const there, before, none, unread = "the archive", "one from before it", "nothing of it", "not read yet"
	why := map[string]string{"Box": "nowhere cannot be looked up", "NAS": "192.168.1.20 gives no answer", "USB": "the drive BACKUP is not plugged in"}
	for _, x := range []struct {
		box, nas, usb string // what each of them has
		away, damaged string
		want, instead string
	}{
		{there, there, there, "", "", "USB cccccccc", ""},
		{there, there, there, "USB", "", "NAS bbbbbbbb", ""},
		{there, there, there, "USB NAS", "", "Box aaaaaaaa", ""},
		{there, there, there, "USB NAS Box", "", "USB cccccccc", ""},
		{there, there, none, "", "", "NAS bbbbbbbb", ""},
		{there, before, before, "", "", "Box aaaaaaaa", ""},
		{there, before, before, "Box", "", "Box aaaaaaaa", "USB older"},
		{none, there, before, "NAS", "", "NAS bbbbbbbb", "USB older"},
		{before, there, before, "NAS USB", "", "NAS bbbbbbbb", "Box older"},
		{there, unread, before, "", "", "Box aaaaaaaa", ""},
		{there, unread, before, "NAS", "", "Box aaaaaaaa", ""},
		{unread, unread, before, "", "", "NAS bbbbbbbb", ""},
		{none, none, before, "", "", "USB older", ""},
		{none, none, before, "USB", "", "USB older", ""},
		{none, there, none, "NAS", "", "NAS bbbbbbbb", ""},
		{none, none, none, "", "", "gone", ""},
		{none, none, none, "USB NAS Box", "USB NAS Box", "gone", ""},

		{there, there, there, "", "USB", "NAS bbbbbbbb", ""},
		{there, there, there, "", "USB NAS Box", "USB cccccccc", ""},
		{there, there, there, "NAS Box", "USB", "NAS bbbbbbbb", "USB cccccccc"},
		{there, before, before, "", "Box", "Box aaaaaaaa", ""},
		{there, before, before, "Box", "USB", "Box aaaaaaaa", "NAS older"},
	} {
		away := func(name string) bool { return slices.Contains(strings.Fields(x.away), name) }
		cfg.Repos[2].Drive = nil
		if away("USB") {
			cfg.Repos[2].Drive = &config.Volume{Serial: "no such drive", Label: "BACKUP"}
		}
		if asked = nil; away("NAS") {
			asked = off
		}
		if cfg.Repos[0].URL = "sftp:box:backups"; away("Box") {
			cfg.Repos[0].URL = "sftp:nowhere:backups"
		}
		var groups []*filesGroup
		for name, has := range map[string]string{"Box": x.box, "NAS": x.nas, "USB": x.usb} {
			g := &filesGroup{Key: name + "/source:letters", Kind: "source", Repo: name, Read: at.Add(2 * time.Hour)}
			switch has {
			case there:
				g.Snaps = []groupSnap{{ID: src.ArchiveIn(name), Time: at, Paths: src.Paths, Files: 1}}
			case before:
				g.Snaps = []groupSnap{{ID: "older", Time: at.Add(-time.Hour), Paths: src.Paths, Files: 1}}
			case none:
				g.Snaps = []groupSnap{{ID: "newer", Time: at.Add(time.Hour), Paths: src.Paths, Files: 1}}
			case unread:
				continue
			}
			groups = append(groups, g)
		}
		files.mu.Lock()
		files.groups = groups
		files.mu.Unlock()

		spoiled(strings.Fields(x.damaged)...)
		c := bestCopy(cfg, src, nil)
		mended(strings.Fields(x.damaged)...)
		inWords := func(c *ArchiveCopyView) string {
			switch {
			case c == nil:
				return ""
			case c.Gone && c.Away == "": // to plug in a drive that has nothing is of no use
				return "gone"
			}
			s := c.Repo + " " + c.Snapshot
			if c.Fallback != strings.HasSuffix(s, "older") || c.Damaged != slices.Contains(strings.Fields(x.damaged), c.Repo) ||
				away(c.Repo) != (c.Away != "") || c.Away != "" && c.Away != why[c.Repo] {
				t.Errorf("Box has %s, NAS %s, USB %s, %q are away and %q damaged: %+v", x.box, x.nas, x.usb, x.away, x.damaged, c)
			}
			return s
		}
		if got, instead := inWords(&c), inWords(c.Instead); got != x.want || instead != x.instead {
			t.Errorf("Box has %s, NAS %s, USB %s, %q are away and %q damaged: %s, or else %q, want %s, or else %q",
				x.box, x.nas, x.usb, x.away, x.damaged, got, instead, x.want, x.instead)
		}
	}

	// With only one there is nothing to choose, and something to say all the same.
	cfg.Repos[2].Drive = &config.Volume{Serial: "no such drive", Label: "BACKUP"}
	one := src
	one.ArchiveSnapshot, one.ArchivedAlso = "", map[string]string{"USB": "cccccccc"}
	if c := bestCopy(cfg, one, nil); c.Repo != "USB" || c.Away != why["USB"] || c.Instead != nil {
		t.Errorf("of the one that is away it says %+v", c)
	}
	cfg.Repos[2].Drive, cfg.Repos[2].Secret = nil, "nobody gave it"
	if c := bestCopy(cfg, one, nil); c.Repo != "USB" || c.Away != "it needs its password, which is set in Settings" {
		t.Errorf("of the one that has no password it says %+v", c)
	}

	// Once they are asked, what each of them says goes, and not the list: here that is from
	// before the folder was archived. Of the one that is silent nobody knows whether the
	// archive is still there, and it is worth a try as long as no other has it.
	files.mu.Lock()
	files.groups = nil
	for _, name := range []string{"Box", "NAS", "USB"} {
		files.groups = append(files.groups, &filesGroup{Key: name + "/source:letters", Kind: "source", Repo: name, Read: at.Add(-time.Minute),
			Snaps: []groupSnap{{ID: "older", Time: at.Add(-time.Hour), Paths: src.Paths, Files: 1}}})
	}
	files.mu.Unlock()
	const silent, away = "silent", "in a drawer"
	for _, x := range []struct {
		box, nas, usb string
		want, away    string
		instead       string
	}{
		{there, there, there, "USB cccccccc", "", ""},
		{there, there, silent, "NAS bbbbbbbb", "", ""},
		{there, silent, silent, "Box aaaaaaaa", "", ""},
		{silent, there, before, "NAS bbbbbbbb", "", ""},
		{silent, before, none, "Box aaaaaaaa, unread", noWord, "NAS older"},
		{silent, silent, silent, "USB cccccccc, unread", "", ""},
		{silent, none, none, "Box aaaaaaaa, unread", "", ""},
		{away, silent, none, "NAS bbbbbbbb, unread", "", ""},
		{away, none, none, "Box aaaaaaaa, unread", away, ""},
		{none, none, before, "USB older", "", ""},
		{none, none, none, "gone", "", ""},
	} {
		said := map[string]answer{}
		for name, has := range map[string]string{"Box": x.box, "NAS": x.nas, "USB": x.usb} {
			g := &filesGroup{Key: name + "/source:letters", Kind: "source", Repo: name, Read: at.Add(2 * time.Hour)}
			switch has {
			case there:
				g.Snaps = []groupSnap{{ID: src.ArchiveIn(name), Time: at, Paths: src.Paths, Files: 1}}
			case before:
				g.Snaps = []groupSnap{{ID: "older", Time: at.Add(-time.Hour), Paths: src.Paths, Files: 1}}
			}
			said[name] = answer{has: g}
			if has == silent {
				said[name] = answer{why: noWord}
			} else if has == away {
				said[name] = answer{why: away}
			}
		}
		c := bestCopy(cfg, src, said)
		inWords := func(c *ArchiveCopyView) string {
			switch {
			case c == nil:
				return ""
			case c.Gone:
				return "gone"
			case c.Key == "":
				return c.Repo + " " + c.Snapshot + ", unread"
			}
			return c.Repo + " " + c.Snapshot
		}
		if got, instead := inWords(&c), inWords(c.Instead); got != x.want || instead != x.instead || c.Away != x.away {
			t.Errorf("Box has %s, NAS %s, USB %s: %s, away: %q, or else %q, want %s, away: %q, or else %q",
				x.box, x.nas, x.usb, got, c.Away, instead, x.want, x.away, x.instead)
		}
	}

	// A check of one of them says where else it is.
	got := missingArchives(cfg, "NAS", saying(cfg, "NAS", restic.Snapshot{ID: "cccccccc"}))
	if len(got) != 1 || got[0] != "the archive of Letters (backup bbbbbbbb) is no longer in it; it was archived to "+
		"“Box” and “USB” as well, and Restore brings it back from there" {
		t.Errorf("a check of the NAS says %q", got)
	}
	// Box has only an older backup by now. To name it would send somebody there in vain.
	files.mu.Lock()
	for _, g := range files.groups {
		if g.Repo == "Box" {
			g.Read = at.Add(2 * time.Hour)
		}
	}
	files.mu.Unlock()
	if got := missingArchives(cfg, "NAS", saying(cfg, "NAS", restic.Snapshot{ID: "cccccccc"})); len(got) != 1 || !strings.Contains(got[0], "to “USB” as well") {
		t.Errorf("with the archive gone from Box as well, a check of the NAS says %q", got)
	}
	if got := missingArchives(cfg, "USB", saying(cfg, "USB", restic.Snapshot{ID: "cccccccc"})); len(got) != 0 {
		t.Errorf("a check of the drive that has it says %q", got)
	}
}
