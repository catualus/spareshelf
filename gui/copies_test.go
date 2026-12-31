package main

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
)

// goTo has every folder go to these storages.
func goTo(t *testing.T, a *App, names ...string) {
	t.Helper()
	if err := a.updateCfg(func(c *config.Config) error { return c.SendCategory(c.Categories[0].ID, names) }); err != nil {
		t.Fatal(err)
	}
}

// unplug takes the drive away that storage is on, and what it returns brings it back. The
// folder stays where it is: what is looked at is the number of the drive.
func unplug(t *testing.T, a *App, name string) (plugIn func()) {
	t.Helper()
	change := func(to *config.Volume) (was *config.Volume) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error {
			i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == name })
			was, c.Repos[i].Drive = c.Repos[i].Drive, to
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return was
	}
	drive := change(&config.Volume{Serial: "no such drive", Label: "BACKUP"})
	return func() { t.Helper(); change(drive) }
}

// silence has storage be on a server that is switched off, and what it returns puts it back
// where it is.
func silence(t *testing.T, a *App, name string) (speak func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	change := func(to config.Repo) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error {
			c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == name })] = to
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	is, _ := settings(t, a).Repo(name)
	change(config.Repo{Name: name, URL: "sftp://me@127.0.0.1:" + port + "/spareshelf", Backend: "sftp", Secret: is.Secret})
	return func() { t.Helper(); change(is) }
}

// listNow reads what is stored, once whatever has begun to read it is done. That would be
// from before what was stored last.
func listNow(t *testing.T) {
	t.Helper()
	waitUntil(t, "the list to have been read", func() bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return !files.listing && !files.again
	})
	files.relist()
}

// indexNow is what goes on in the background once a backup was made: what is in it is listed,
// for its folder to be compared with it.
func indexNow(t *testing.T) {
	t.Helper()
	listNow(t)
	for {
		files.mu.Lock()
		left := len(files.queue)
		files.mu.Unlock()
		if left == 0 {
			return
		}
		files.run(files.next())
	}
}

// spoiled has a check find damage in each of these storages, and mended has one find that
// all of it is sound. Which one was last is told by the time that it began.
func spoiled(names ...string) {
	checked(history.Run{Outcome: history.OutcomeFailed, Damaged: true, ErrorMessage: "some of it is damaged"}, names)
}

func mended(names ...string) { checked(history.Run{Outcome: history.OutcomeSuccess}, names) }

var lastChecked time.Time

func checked(run history.Run, names []string) {
	for _, name := range names {
		if now := time.Now(); now.After(lastChecked) {
			lastChecked = now
		}
		lastChecked = lastChecked.Add(time.Millisecond)
		run.Started, run.Action, run.SourceID, run.SourceName, run.Repo = lastChecked, history.ActionCheck, history.RepoID(name), name, name
		recordRun(run)
	}
}

// madeIn is how many backups that worked the history has of a source in each storage.
func madeIn(t *testing.T, id string) map[string]int {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := log.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]int{}
	for _, r := range runs {
		if r.SourceID == id && r.Action == history.ActionBackup && r.Worked() {
			made[r.Repo]++
		}
	}
	return made
}

// sourceView is a folder as the Folders screen has it.
func sourceView(t *testing.T, a *App, id string) SourceView {
	t.Helper()
	v := a.Sources()
	i := slices.IndexFunc(v.Sources, func(s SourceView) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("%s is not in %+v", id, v)
	}
	return v.Sources[i]
}

// One press of Back up is a backup in each of the folder's storages. Whatever keeps one of
// them from being used keeps none of the others waiting, and is told on its own.
func TestAFolderIsBackedUpToEachOfItsStorages(t *testing.T) {
	a, home := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	goTo(t, a, "Here", "USB")
	letters := configIDFor(t, a, "Letters")

	// They run side by side, and the message of the one that is done says which it was.
	release := make(chan struct{})
	if msg := runner.enqueue("check", "Here", "repo:Here", func(ctx context.Context) {
		<-release
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.StartBackup(letters); msg != "" {
		t.Fatal(msg)
	}
	var waiting []string
	for _, q := range runner.snapshot().Waiting {
		waiting = append(waiting, q.Kind+" "+q.Target+" to "+q.Repo)
	}
	if want := []string{"backup Letters (Here) to Here", "backup Letters (USB) to USB"}; !slices.Equal(waiting, want) {
		t.Errorf("waiting are %q, want %q", waiting, want)
	}
	close(release)
	idle(t, runner)
	done := map[string]bool{}
	for _, l := range runner.snapshot().Lanes {
		if l.Failed {
			t.Error(l.Message)
		}
		done[l.Repo] = strings.HasPrefix(l.Message, "Letters backed up to “"+l.Repo+"” — ")
	}
	if !done["Here"] && !done["USB"] {
		t.Errorf("at the end it says %+v", runner.snapshot().Lanes)
	}
	for _, name := range []string{"Here", "USB"} {
		if got := storedFiles(t, opened(t, a, name), letters, filepath.Join(home, "Letters")); !slices.Equal(got, []string{"Letters.txt"}) {
			t.Errorf("in %s there is %q", name, got)
		}
	}
	if v := sourceView(t, a, letters); len(v.Copies) != 2 || v.Copies[0].Repo != "Here" || v.Copies[1].Repo != "USB" ||
		v.NeverRun || v.Copies[0].NeverRun || v.Copies[1].NeverRun || v.OwnStorage {
		t.Errorf("the folder's row: %+v", v)
	}

	// The drive is in a drawer: the other one is made all the same, and nobody is asked for it.
	plugIn := unplug(t, a, "USB")
	if msg := a.StartBackup(letters); msg != "" {
		t.Errorf("with the drive away: %s", msg)
	}
	idle(t, runner)
	if got := madeIn(t, letters); got["Here"] != 2 || got["USB"] != 1 {
		t.Errorf("with the drive away there are %v", got)
	}
	if v := sourceView(t, a, letters); v.Absent != "" || v.Copies[1].Absent != "the drive BACKUP" || v.Overdue || v.Copies[1].Overdue {
		t.Errorf("the folder's row with the drive away: %+v", v)
	}
	// It is asked for where there is nothing else to back up to.
	goTo(t, a, "USB")
	if msg := a.StartBackup(letters); !strings.Contains(msg, "drive BACKUP is not plugged in") {
		t.Errorf("with the only storage away: %q", msg)
	}
	plugIn()

	// Nor does a password that is missing for one of them hold up the other.
	goTo(t, a, "Here", "USB")
	if err := a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Here" })
		c.Repos[i].Secret = "repo-never-given"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if msg := a.StartBackup(letters); msg != "" {
		t.Errorf("with a password missing for the other: %s", msg)
	}
	idle(t, runner)
	if got := madeIn(t, letters); got["Here"] != 2 || got["USB"] != 2 {
		t.Errorf("with a password missing for the other there are %v", got)
	}
	if msg := a.startCopy(letters, "Here"); msg != "Here needs its password — set it on its row in Settings" {
		t.Errorf("asked for that one alone: %q", msg)
	}
}

// While its backups waited, the folder was sent to other storage. What it does not go to any
// more gets nothing, and what it goes to now gets its backup without being asked again.
func TestAFolderIsSentElsewhereWhileItWaits(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	for _, name := range []string{"Here", "USB", "NAS"} {
		given(t, a, name, filepath.Join(t.TempDir(), "one"))
	}
	goTo(t, a, "Here", "USB")
	letters := configIDFor(t, a, "Letters")
	release := make(chan struct{})
	if msg := runner.enqueue("check", "Here", "repo:Here", func(ctx context.Context) {
		<-release
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.StartBackup(letters); msg != "" {
		t.Fatal(msg)
	}
	goTo(t, a, "USB", "NAS")
	close(release)
	idle(t, runner)
	if got := madeIn(t, letters); got["Here"] != 0 || got["USB"] != 1 || got["NAS"] != 1 {
		t.Errorf("it was backed up to %v", got)
	}
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if runs, err := log.Recent(0); err != nil || len(runs) != 2 {
		t.Errorf("that is no failure of a backup, and the history has %d runs, %v: %+v", len(runs), err, runs)
	}
	if msg := a.startCopy(letters, "Here"); msg != "Letters is not backed up to “Here” any more." {
		t.Errorf("asked for one there by itself: %q", msg)
	}
}

// The schedule looks at each storage by itself. A backup in one of them had counted for
// both: the drive that was plugged in again got nothing until the folder's next turn, and
// one that turned it away kept the folder from being backed up to the other for as long.
func TestEachStorageHasItsOwnTurn(t *testing.T) {
	network(t, nil)
	wasScanned := gaps.when
	t.Cleanup(func() { gaps.when = wasScanned })
	gaps.when = time.Now() // links in the folders are not what this is about
	a, home := freshPC(t, "Letters", "Photos")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	given(t, a, "Locked", filepath.Join(t.TempDir(), "locked"))
	letters, photos := configIDFor(t, a, "Letters"), configIDFor(t, a, "Photos")
	secret := ""
	change := func(fn func(*config.Config)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { fn(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	locked := func(c *config.Config) *config.Repo {
		return &c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Locked" })]
	}
	change(func(c *config.Config) {
		c.Settings.CheckEveryDays, c.Settings.PruneEveryDays, c.Settings.ThrottleWhileGaming = 0, 0, false
		for i := range c.Sources {
			c.Sources[i].Schedule = "4h"
		}
	})

	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	walking := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, w := range s.walks {
			if w.running {
				return true
			}
		}
		return false
	}
	// steps goes on until nothing is left to compare or to back up, and is what the schedule
	// said at first.
	steps := func() (first ScheduleStatus) {
		t.Helper()
		for i := range 4 {
			s.step(time.Now())
			s.mu.Lock()
			if i == 0 {
				first = s.status
			}
			s.mu.Unlock()
			waitUntil(t, "the comparisons", func() bool { return !walking() })
			idle(t, runner)
		}
		return first
	}
	made := func(when, want string) {
		t.Helper()
		var got []string
		for name, id := range map[string]string{"letters": letters, "photos": photos} {
			for repo, n := range madeIn(t, id) {
				for range n {
					got = append(got, name+" in "+repo)
				}
			}
		}
		slices.Sort(got)
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", when, strings.Join(got, ", "), want)
		}
	}

	// A folder that is nowhere yet is missing in none of them in particular.
	if v := sourceView(t, a, letters); !v.DueNow || v.DueReason != "never backed up" {
		t.Errorf("before its first backup the folder's row says %v, %q", v.DueNow, v.DueReason)
	}
	steps()
	made("with one storage", "letters in Here, photos in Here")
	if st := steps(); st.DueCount != 0 {
		t.Errorf("straight after that: %+v", st)
	}

	// A second one is given to them, which has nothing yet. That is due now, in each folder once.
	goTo(t, a, "Here", "USB")
	if v := sourceView(t, a, letters); !v.DueNow || v.DueReason != "not in “USB” yet" {
		t.Errorf("the folder's row says %v, %q", v.DueNow, v.DueReason)
	}
	if st := steps(); st.DueCount != 2 {
		t.Errorf("with a second storage: %+v", st)
	}
	made("with a second storage", "letters in Here, letters in USB, photos in Here, photos in USB")
	if v := sourceView(t, a, letters); v.DueNow || v.DueReason != "up to date" {
		t.Errorf("then the folder's row says %v, %q", v.DueNow, v.DueReason)
	}

	// The drive goes into a drawer, and another storage takes its place that nobody has the
	// password of. That is asked for once and waits its half hour, and the drive for nothing.
	unplugged := unplug(t, a, "USB")
	goTo(t, a, "Here", "USB", "Locked")
	change(func(c *config.Config) { secret, locked(c).Secret = locked(c).Secret, "repo-never-given" })
	putFile(t, filepath.Join(home, "Letters"), "new.txt", 50)
	in := func(repo string) candidate {
		return candidate{src: config.Source{ID: letters, Repo: repo}}
	}
	steps()
	made("with one away and one locked", "letters in Here, letters in USB, photos in Here, photos in USB")
	if why, waits := s.backingOff(in("Locked").key(), time.Now()); !waits || !strings.HasPrefix(why, "Locked needs its password") {
		t.Errorf("the locked one: %v, %q", waits, why)
	}
	for _, repo := range []string{"Here", "USB"} {
		if why, waits := s.backingOff(in(repo).key(), time.Now()); waits {
			t.Errorf("%s waits as well, for %q", repo, why)
		}
	}

	// It is back, and gets what is new, though the folder's own turn is hours away.
	unplugged()
	change(func(c *config.Config) { locked(c).Secret = secret })
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(history.Run{Started: time.Now(), Action: history.ActionBackup, SourceID: letters, SourceName: "Letters",
		Repo: "USB", Outcome: history.OutcomeFailed, ErrorMessage: "it was pulled out"}); err != nil {
		t.Fatal(err)
	}
	s.retry()
	steps()
	made("with both back", "letters in Here, letters in Locked, letters in USB, photos in Here, photos in Locked, photos in USB")

	// What Home offers is a backup of whatever is not well, and only there.
	if msg := a.RunDueNow(); msg != "" {
		t.Errorf("back up what is not well: %s", msg)
	}
	idle(t, runner)
	made("asked for by hand", "letters in Here, letters in Locked, letters in USB, letters in USB, photos in Here, photos in Locked, photos in USB")
	if msg := a.RunDueNow(); msg != "nothing is due" {
		t.Errorf("and once more: %q", msg)
	}
	if got := storedFiles(t, opened(t, a, "USB"), letters, filepath.Join(home, "Letters")); !slices.Equal(got, []string{"Letters.txt", "new.txt"}) {
		t.Errorf("on the drive there is %q", got)
	}
}

// How the monitor sees them goes by the storage as well: what it was told about one is not
// the other's, and what is on its way to one is no backup in the other.
func TestTheMonitorKnowsWhichStorageItWas(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	goTo(t, a, "Here", "USB")
	letters := backUp(t, a, "Letters")
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "4h"; return nil }); err != nil {
		t.Fatal(err)
	}
	h := &heartbeat{started: time.Now().Add(-24 * time.Hour)}
	var res health.Result
	verdict := func() string {
		var msg string
		res, msg, _ = h.assessNow(settings(t, a))
		_, after, _ := strings.Cut(msg, "\n")
		return after
	}
	if says := verdict(); says != "" {
		t.Errorf("with both made just now: %s", says)
	}
	usb := history.Place{Source: letters, Repo: "USB"}
	h.noteRefusal(usb, "USB needs its password")
	h.refused[usb] = refusal{at: time.Now().Add(-2 * time.Hour), why: h.refused[usb].why}
	if says := verdict(); says != "Letters's backup to “USB” has not been able to start for 2 hours" {
		t.Errorf("with one refused: %q", says)
	}
	h.accepted(history.Place{Source: letters, Repo: "Here"})
	if says := verdict(); says == "" {
		t.Error("a backup to the other storage settled it")
	}
	h.accepted(usb)
	if says := verdict(); says != "" {
		t.Errorf("once it was taken: %s", says)
	}

	// The first backup to new storage is on its way. In the storage it goes to it is not late.
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	goTo(t, a, "Here", "NAS")
	if says := verdict(); says != "Letters has never been backed up to “NAS”" || res != health.Fail {
		t.Errorf("with nothing there, and nothing on its way: %s, %q", resultName(res), says)
	}
	// It may be that somebody has their laptop with them, and the NAS is at home.
	away := settings(t, a)
	i := slices.IndexFunc(away.Repos, func(r config.Repo) bool { return r.Name == "NAS" })
	away.Repos[i] = config.Repo{Name: "NAS", URL: `\\192.0.2.1\backups`, Backend: "local"} // only a name here
	offline.Lock()
	offline.since[needs(away.Repos[i])] = time.Now()
	offline.Unlock()
	res, msg, _ := h.assessNow(away)
	offline.Lock()
	clear(offline.since)
	offline.Unlock()
	if res != health.Success || !strings.HasSuffix(msg, "Letters has never been backed up to “NAS”: “NAS” gives no answer") {
		t.Errorf("with a NAS that gives no answer: %s, %q", resultName(res), msg)
	}
	release := make(chan struct{})
	if msg := runner.add(queued{QueuedJob: QueuedJob{Kind: "backup", Target: "Letters", TargetID: letters, Repo: "NAS"}, device: "nas",
		run: func(ctx context.Context) { <-release; runner.finish(ctx, true, "") }}); msg != "" {
		t.Fatal(msg)
	}
	if says := verdict(); says != "Letters is being backed up to “NAS”, and has no complete backup there yet" || res != health.Success {
		t.Errorf("with the first one on its way: %s, %s", resultName(res), says)
	}
	close(release)
	idle(t, runner)
}
