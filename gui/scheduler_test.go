package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/secrets"
)

// hooks is a dispatch whose sources all need restic, with free lanes.
func hooks(free int, start func(candidate) string) dispatchHooks {
	return dispatchHooks{
		ready:    func(candidate) walkState { return walkReady },
		laneFree: func(candidate) bool { return free > 0 },
		short:    func(candidate) sizing { return sizeLong },
		start: func(c candidate) string {
			msg := start(c)
			if msg == "" {
				free--
			}
			return msg
		},
	}
}

// A source that refuses to start used to stay first in line: every minute the
// scheduler asked it again and never reached the sources after it. The next
// one must start in the same step, and the refused one wait out its backoff.
func TestARefusedSourceDoesNotHoldUpTheOthers(t *testing.T) {
	s := &scheduler{}
	src := func(id string, p config.Priority) candidate {
		return candidate{src: config.Source{ID: id, Name: id, Priority: p}}
	}
	waiting := []candidate{src("broken", config.PriorityCritical), src("docs", config.PriorityCritical),
		src("games", config.PriorityBulk)}
	var asked []string
	start := func(c candidate) string {
		asked = append(asked, c.src.ID)
		if c.src.ID == "broken" {
			return noSuchStorage("gone")
		}
		return ""
	}
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.Local)

	if d := s.dispatch(waiting, false, now, hooks(1, start)); d.started != 1 || len(asked) != 2 || asked[1] != "docs" {
		t.Fatalf("first step: %+v, asked %v", d, asked)
	}

	// The next minute, the refused source is not asked again.
	asked = nil
	if d := s.dispatch(waiting, false, now.Add(time.Minute), hooks(1, start)); d.started != 1 || asked[0] != "docs" {
		t.Fatalf("a minute later: %+v, asked %v", d, asked)
	}

	// With only the refused source due, nothing starts and the refusal is
	// why; with a game holding the bulk one, the game is.
	asked = nil
	d := s.dispatch(waiting[:1:1], false, now.Add(2*time.Minute), hooks(1, start))
	if d.started != 0 || d.refused == "" || len(asked) != 0 {
		t.Errorf("only the refused source due: %+v, asked %v", d, asked)
	}
	d = s.dispatch([]candidate{waiting[0], waiting[2]}, true, now.Add(2*time.Minute), hooks(1, start))
	if d.started != 0 || !d.gameHeld || len(asked) != 0 {
		t.Errorf("refused and bulk during a game: %+v, asked %v", d, asked)
	}

	// After the backoff it is tried again.
	asked = nil
	s.dispatch(waiting, false, now.Add(schedule.RetryAfter), hooks(1, start))
	if len(asked) == 0 || asked[0] != "broken" {
		t.Errorf("after the backoff, asked %v", asked)
	}
}

// One step fills every free lane, rather than starting one source a minute;
// every due source is compared with its last backup whether or not a lane is
// free, since that needs none; and a source that needs restic does not take a
// lane while one before it in run order is still being compared.
func TestDispatchFillsTheLanesAndComparesEverySource(t *testing.T) {
	now := time.Date(2026, 12, 14, 4, 0, 0, 0, time.Local)
	var waiting []candidate
	for _, id := range []string{"a", "b", "c", "d"} {
		waiting = append(waiting, candidate{src: config.Source{ID: id, Name: id}})
	}
	run := func(states map[string]walkState, free int) (dispatched, []string, []string) {
		var compared, started []string
		h := hooks(free, func(c candidate) string {
			started = append(started, c.src.ID)
			return ""
		})
		h.ready = func(c candidate) walkState {
			compared = append(compared, c.src.ID)
			if st, ok := states[c.src.ID]; ok {
				return st
			}
			return walkReady
		}
		return (&scheduler{}).dispatch(waiting, false, now, h), compared, started
	}

	// Two lanes, four sources needing restic: two start now, two wait.
	d, _, started := run(nil, 2)
	if d.started != 2 || len(d.waiting) != 2 || d.waiting[0].src.ID != "c" || !slices.Equal(started, []string{"a", "b"}) {
		t.Errorf("two lanes free: %+v, started %v", d, started)
	}

	// No lane at all: nothing starts, but every source is still compared.
	d, compared, started := run(nil, 0)
	if d.started != 0 || len(d.waiting) != 4 || len(started) != 0 || len(compared) != 4 {
		t.Errorf("no lane free: %+v, compared %v, started %v", d, compared, started)
	}

	// The first is still being compared: the rest wait for it rather than
	// taking the lanes ahead of it, and are compared meanwhile.
	d, compared, started = run(map[string]walkState{"a": walkPending}, 2)
	if d.started != 0 || d.walking != 1 || len(d.waiting) != 0 || len(compared) != 4 || len(started) != 0 {
		t.Errorf("first still comparing: %+v, compared %v, started %v", d, compared, started)
	}

	// The first was unchanged, and is done with: the next two take the lanes.
	d, _, started = run(map[string]walkState{"a": walkSettled}, 2)
	if d.started != 2 || len(started) != 2 || started[0] != "b" || started[1] != "c" {
		t.Errorf("first unchanged: %+v, started %v", d, started)
	}

	// All unchanged: nothing to start, and nothing held.
	all := map[string]walkState{"a": walkSettled, "b": walkSettled, "c": walkSettled, "d": walkSettled}
	if d, _, started = run(all, 2); d.started != 0 || len(d.waiting) != 0 || d.walking != 0 || len(started) != 0 {
		t.Errorf("all unchanged: %+v, started %v", d, started)
	}

	// Uploads take up every lane there is to the box. One to a drive is free, and what goes
	// there does not wait behind those that go to the box as well.
	waiting = waiting[:0]
	for _, at := range []string{"a Box", "b Box", "a USB", "b USB"} {
		id, repo, _ := strings.Cut(at, " ")
		waiting = append(waiting, candidate{src: config.Source{ID: id, Name: id, Repo: repo}})
	}
	started = nil
	h := hooks(1, func(c candidate) string {
		started = append(started, c.src.ID+" "+c.src.Repo)
		return ""
	})
	free := h.laneFree
	h.laneFree = func(c candidate) bool { return c.src.Repo == "USB" && free(c) }
	if d := (&scheduler{}).dispatch(waiting, false, now, h); d.started != 1 || len(d.waiting) != 3 || !slices.Equal(started, []string{"a USB"}) {
		t.Errorf("no lane to the box, and one to the drive: %+v, started %q", d, started)
	}
}

// One that is soon done has a place beside the two uploads. Whether it is that takes a look
// through its folder, for one after another: the first in the order may be about to take it.
func TestDispatchLetsTheShortOnesPast(t *testing.T) {
	now := time.Date(2026, 12, 14, 4, 0, 0, 0, time.Local)
	var waiting []candidate
	for _, at := range []string{"a Box", "b Box", "c Box", "d Box", "e USB"} {
		id, repo, _ := strings.Cut(at, " ")
		waiting = append(waiting, candidate{src: config.Source{ID: id, Name: id, Repo: repo}})
	}
	for _, c := range []struct {
		name  string
		sizes map[string]sizing
		asks  string // of which it wants to know, in this order
		runs  string // and which it starts, a "+" being one that is soon done
	}{
		{"nobody knows yet", map[string]sizing{"a": sizeAsked, "b": sizeShort}, "a", "e"},
		{"the first is a long one, and the next is being looked at", map[string]sizing{"a": sizeLong, "b": sizeAsked, "c": sizeShort}, "ab", "e"},
		{"the second is short", map[string]sizing{"a": sizeLong, "b": sizeShort, "c": sizeShort}, "abcd", "b+e"},
		{"there is no such place", nil, "abcd", "e"},
	} {
		var asked, started string
		h := hooks(1, func(it candidate) string {
			started += it.src.ID
			if it.short {
				started += "+"
			}
			return ""
		})
		h.laneFree = func(it candidate) bool { return it.src.Repo == "USB" }
		taken := false
		h.short = func(it candidate) sizing {
			asked += it.src.ID
			if taken {
				return sizeUnasked
			}
			taken = c.sizes[it.src.ID] == sizeShort
			return c.sizes[it.src.ID]
		}
		d := (&scheduler{}).dispatch(waiting, false, now, h)
		if asked != c.asks || started != c.runs || d.started+len(d.waiting) != len(waiting) {
			t.Errorf("%s: it asked for %q, want %q, and started %q, want %q: %+v", c.name, asked, c.asks, started, c.runs, d)
		}
	}
}

// Letters has a backup, and one letter is new. Two others are uploading, and will be for days.
func TestWhatChangedIsBackedUpBesideTheUploads(t *testing.T) {
	network(t, nil)
	was := shortUpTo
	shortUpTo = 300 << 10
	t.Cleanup(func() { shortUpTo = was })
	a, home := freshPC(t, "Letters", "Music", "Diary")
	r := given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			c.Sources[i].Schedule = "1h"
			c.Sources[i].Excludes = []string{"**/films/**"}
			if c.Sources[i].Name == "Diary" {
				c.Sources[i].Schedule = "manual"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Letters has a lot, all but one of which is stored. Music has a lot that is not.
	putNoise(t, filepath.Join(home, "Letters"), "all of last year.bin", 900<<10)
	backUp(t, a, "Letters")
	backUp(t, a, "Diary")
	indexNow(t)
	putNoise(t, filepath.Join(home, "Letters"), "new.txt", 5000)
	putNoise(t, filepath.Join(home, "Letters"), `films\left out.bin`, 900<<10)
	putNoise(t, filepath.Join(home, "Music"), "new.bin", 900<<10)
	wasSched, wasScanned := sched, gaps.when
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	sched, gaps.when = s, time.Now()
	uploaded := make(chan struct{})
	release := sync.OnceFunc(func() { close(uploaded) })
	t.Cleanup(func() { release(); idle(t, runner); sched, gaps.when = wasSched, wasScanned })
	for _, name := range []string{"Films", "Pictures"} {
		if msg := runner.add(copyJob(name, "Here", deviceOf(r), func(ctx context.Context) {
			<-uploaded
			runner.finish(ctx, false, name+" done")
		})); msg != "" {
			t.Fatal(msg)
		}
	}
	// An hour from now the letters are due, until they are stored, and what was found out
	// just now still stands: see changedFor.
	later := time.Now().Add(time.Hour)
	until := func(what string, done func() bool) {
		t.Helper()
		s.kick()
		deadline := time.After(time.Minute)
		for !done() {
			select {
			case <-s.kicks:
				s.step(later)
			case <-time.After(50 * time.Millisecond):
			case <-deadline:
				t.Fatalf("no %s: %+v, waiting %+v", what, runner.snapshot(), s.waits())
			}
		}
	}
	letters, music := configIDFor(t, a, "Letters"), configIDFor(t, a, "Music")
	until("backup of the new letter", func() bool {
		run := lastRun(t)
		return run.SourceID == letters && run.FilesNew == 1 && !runner.holds("backup", letters)
	})
	until("word that Music waits for the two", func() bool {
		st := a.ScheduleStatus()
		return st.Holding && st.Reason == "waiting for the backups of Films and Pictures to finish"
	})
	if len(s.waits()) != 1 || !s.waits()[history.Place{Source: music, Repo: "Here"}] || runner.holds("backup", music) {
		t.Errorf("waiting are %+v", s.waits())
	}
	// Nor is it an alarm, and once it is one, it is told what the backup waits for.
	told := func(want string) {
		t.Helper()
		_, msg, _ := (&heartbeat{app: a, started: time.Now().Add(-3 * time.Hour)}).assessNow(settings(t, a))
		if !strings.Contains(msg, want) {
			t.Errorf("the monitor is told %q, want %q", msg, want)
		}
	}
	told("Music has not been backed up yet, and waits for the backups of Films and Pictures to finish")
	runs, err := history.Default()
	if err == nil {
		err = runs.Append(history.Run{Started: time.Now().Add(-73 * time.Hour), Action: history.ActionBackup, SourceID: music, Repo: "Here",
			SnapshotID: "before", Outcome: history.OutcomeSuccess})
	}
	if err != nil {
		t.Fatal(err)
	}
	told("Music has not been backed up for 3 days: it waits for the backups of Films and Pictures to finish")

	// Somebody who asks for it by hand is not told to wait for days either.
	putNoise(t, filepath.Join(home, "Diary"), "new.txt", 5000)
	for _, id := range []string{music, configIDFor(t, a, "Diary")} {
		if msg := a.StartBackup(id); msg != "" {
			t.Fatal(msg)
		}
	}
	waitUntil(t, "a backup of the diary", func() bool {
		run := lastRun(t)
		return run.SourceName == "Diary" && run.FilesNew == 1
	})
	if !runner.waits(QueuedJob{Kind: "backup", TargetID: music, Repo: "Here"}) {
		t.Error("Music does not wait any more")
	}
	release()
	waitUntil(t, "Music to be stored in its turn", func() bool { return lastRun(t).SourceID == music })
}

// "Already running" means a click got there first, and the source is being
// backed up — not a refusal to report or back off.
func TestAlreadyRunningIsNotARefusal(t *testing.T) {
	j := newRunner(t)
	release := make(chan struct{})
	if msg := j.add(queued{QueuedJob: QueuedJob{Kind: "backup", Target: "docs", TargetID: "docs", Repo: "Here"},
		run: func(ctx context.Context) {
			<-release
			j.finish(ctx, false, "done")
		}}); msg != "" {
		t.Fatal(msg)
	}
	defer close(release)
	waitUntil(t, "it to start", func() bool { return j.snapshot().Running })

	docs := config.Source{ID: "docs", Repo: "Here"}
	if refusedBackup(docs, "docs is already running") {
		t.Error("a source being backed up was taken as refused")
	}
	if !refusedBackup(config.Source{ID: "other", Repo: "Here"}, noSuchStorage("gone")) {
		t.Error("a real refusal was not taken as one")
	}
	if refusedBackup(config.Source{ID: "other", Repo: "Here"}, "") {
		t.Error("a start was taken as a refusal")
	}
	// It is on its way to one of its storages, and the other turned it away.
	docs.Repo = "There"
	if !refusedBackup(docs, `There needs its password`) {
		t.Error("a refusal there was missed for the backup that runs to other storage")
	}
}

// A check that failed is not retried half an hour later, as a backup is, but a
// day later. One deferred because the repository's other writer held it is
// not a failure, and keeps the short retry.
func TestAFailedCheckWaitsADay(t *testing.T) {
	end := time.Date(2026, 12, 14, 4, 15, 0, 0, time.Local)
	failed := history.Run{Started: end.Add(-15 * time.Minute), Duration: 15 * time.Minute,
		Action: history.ActionCheck, Repo: "personal", Outcome: history.OutcomeFailed}
	for _, after := range []time.Duration{schedule.RetryAfter, 12 * time.Hour, failedCheckRetry - time.Minute} {
		if !checkFailedRecently(failed, end.Add(after)) {
			t.Errorf("%s after a failed check, it would run again", after)
		}
	}
	if checkFailedRecently(failed, end.Add(failedCheckRetry)) {
		t.Error("a day after a failed check, it is still held")
	}
	if !schedule.Due(every(7), stateOf(failed), end.Add(failedCheckRetry)).Due {
		t.Error("a day after a failed check, it is not due")
	}

	deferred := failed
	deferred.Outcome = history.OutcomeSkipped
	if checkFailedRecently(deferred, end.Add(schedule.RetryAfter)) {
		t.Error("a check deferred for the other writer's lock waits a day")
	}
	passed := failed
	passed.Outcome = history.OutcomeSuccess
	if checkFailedRecently(passed, end.Add(time.Hour)) {
		t.Error("a passed check is held as failed")
	}
	if checkFailedRecently(failed, end.AddDate(-1, 0, 0)) {
		t.Error("a failure dated a year ahead holds the check until the clock catches up")
	}
}

// Whether a backup is soon done goes by the storage that it is for, and by a file as long as
// before that has changed: the disk of a PC in a window has the same length every day.
func TestWhatIsSoonDone(t *testing.T) {
	was := shortUpTo
	shortUpTo = 300 << 10
	t.Cleanup(func() { shortUpTo = was })
	a, home := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	there := given(t, a, "There", filepath.Join(t.TempDir(), "there"))
	scans := putNoise(t, filepath.Join(home, "Letters"), "scans.bin", 900<<10)
	letters := backUp(t, a, "Letters")
	indexNow(t)
	src, _ := settings(t, a).Source(letters)
	if !a.short(src.In("Here")) {
		t.Error("nothing has changed, and it counts as a large one")
	}

	goTo(t, a, "Here", "There")
	release := make(chan struct{})
	for _, name := range []string{"Films", "Pictures"} {
		if msg := runner.add(copyJob(name, "There", deviceOf(there), func(ctx context.Context) {
			<-release
			runner.finish(ctx, false, "")
		})); msg != "" {
			t.Fatal(msg)
		}
	}
	if msg := a.startCopy(letters, "There"); msg != "" {
		t.Fatal(msg)
	}
	time.Sleep(time.Second) // it is found out in the background
	if !runner.waits(QueuedJob{Kind: "backup", TargetID: letters, Repo: "There"}) {
		t.Error("all of it is new there, and it went past the uploads")
	}
	close(release)
	idle(t, runner)

	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(scans, at, at); err != nil {
		t.Fatal(err)
	}
	if a.short(src.In("Here")) {
		t.Error("a large file that changed and is as long as before counts for nothing")
	}
}

// The first cleanup of a storage comes a whole period after this PC began to
// use it. One it had never cleaned was due at once, so a PC set up from the
// stick of the one it replaced went through that one's years of backups minutes
// after its own first, by settings nobody had looked at yet.
func TestTheFirstCleanupWaitsAWholePeriod(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Settings.PruneEveryDays, c.Settings.CheckEveryDays, c.Settings.ThrottleWhileGaming = 30, 0, false
		// Reached in a way that has no maintenance window, so that a cleanup is
		// refused rather than run, and the days here are not today's.
		c.Repos[0].Options = []string{"rclone.program=plink box"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder,
		Category: "documents", Paths: []string{`C:\Docs`}, Enabled: true})
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now().AddDate(0, 0, -100)
	add := func(day int, run history.Run) {
		t.Helper()
		run.Started, run.Repo, run.SourceID = began.AddDate(0, 0, day), "personal", "repo:personal"
		if err := log.Append(run); err != nil {
			t.Fatal(err)
		}
	}
	record := func(day int, action history.Action) {
		t.Helper()
		add(day, history.Run{Action: action, Outcome: history.OutcomeSuccess})
	}
	tooFull := func(day int) {
		t.Helper()
		add(day, history.Run{Action: history.ActionBackup, Outcome: history.OutcomeFailed, NoRoom: true})
	}
	due := func(day int, want bool) {
		t.Helper()
		var st ScheduleStatus
		(&scheduler{app: a}).maintenanceStep(cfg, began.AddDate(0, 0, day), &st)
		if got := strings.HasPrefix(st.Reason, "“personal” was not cleaned up: "); got != want {
			t.Errorf("day %d: a cleanup is asked for: %v (%q), want %v", day, got, st.Reason, want)
		}
	}

	record(0, history.ActionBackup)
	record(1, history.ActionCheck)
	due(2, false)
	due(29, false)
	due(31, true)
	// Storage that a backup did not fit into is not left like that for a month,
	// though it still gets a week before the first time.
	tooFull(3)
	due(5, false)
	due(8, true)
	// From then on it goes by the last one.
	record(31, history.ActionPrune)
	due(60, false)
	due(62, true)
	tooFull(40)
	due(41, true)
	record(41, history.ActionPrune)
	due(43, false)
	tooFull(42)
	due(43, true)

	// What a backup had sent when it was cut off is in no snapshot, and the next
	// try goes on from there. It is not thrown away the same day to make room.
	photos := func(day int, run history.Run) {
		t.Helper()
		run.Started, run.Repo, run.SourceID, run.Action = began.AddDate(0, 0, day), "personal", "src-photos", history.ActionBackup
		if err := log.Append(run); err != nil {
			t.Fatal(err)
		}
	}
	cut := history.Run{Outcome: history.OutcomeFailed, ErrorMessage: "the connection was lost", Unfinished: true}
	photos(43, cut)
	due(44, false)
	due(72, true) // and not kept for good either
	photos(44, history.Run{Outcome: history.OutcomeSuccess, SnapshotID: "aa"})
	due(45, true)
	record(45, history.ActionPrune)

	// Nor is it in storage with room to spare, by a cleanup that comes round in
	// the middle of an upload of many evenings.
	cut.Interrupted = true
	photos(74, cut)
	due(76, false)
	due(134, false)
	due(136, true)
	photos(75, history.Run{Outcome: history.OutcomeFailed, ErrorMessage: "nobody there"}) // which changes nothing
	due(76, false)
	photos(76, history.Run{Outcome: history.OutcomeSuccess, SnapshotID: "bb"})
	due(77, true)

	// Nor when it was the power that went, and nobody was there to write it down.
	left := fmt.Sprintf(`{"pid":%d,"run":{"started":%q,"action":"backup","sourceId":"src-photos","repo":"personal"}}`,
		0x7ffffff1, began.AddDate(0, 0, 76).Add(time.Hour).Format(time.RFC3339Nano))
	putFile(t, log.Running, "a.json", 0)
	if err := os.WriteFile(filepath.Join(log.Running, "a.json"), []byte(left), 0o600); err != nil {
		t.Fatal(err)
	}
	due(77, false)
	if run := lastRun(t); !run.Unfinished || !run.Interrupted || run.SourceID != "src-photos" {
		t.Errorf("written down: %+v", run)
	}
}

// What stores something is noted for as long as it does, so that the next launch
// knows of one that the power cut off.
func TestWhatStoresSomethingIsNoted(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	putNoise(t, filepath.Join(home, "Films"), "one.mkv", 3<<20)
	films := configIDFor(t, a, "Films")
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct {
		action history.Action
		start  func() string
	}{
		{history.ActionBackup, func() string { return a.StartBackup(films) }},
		{history.ActionOffload, func() string { return a.StartArchiveSource(films, nil) }},
	} {
		if msg := run.start(); msg != "" {
			t.Fatal(msg)
		}
		var noted struct{ Run history.Run }
		for runner.busy() {
			files, _ := filepath.Glob(filepath.Join(log.Running, "*.json"))
			if len(files) == 1 && noted.Run.Repo == "" {
				// Once: a file that is open at the end of the run would stay.
				if data, err := os.ReadFile(files[0]); err == nil {
					_ = json.Unmarshal(data, &noted)
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		if s := runner.snapshot(); s.Failed {
			t.Fatal(s.Message)
		}
		if n := noted.Run; n.Action != run.action || n.SourceID != films || n.Repo != "Drive" || n.Started.IsZero() {
			t.Errorf("%s: noted as %+v", run.action, n)
		}
		if left, err := os.ReadDir(log.Running); err != nil || len(left) != 0 {
			t.Errorf("%s: %d notes are left, %v", run.action, len(left), err)
		}
	}
}

// A drive is in a drawer for weeks, a NAS is off for the night, and a password
// is missing for as long as it takes someone to find it. What goes there waits
// without a line in Activity, and all else goes on: the folders that go
// elsewhere, and the checks of the storage that is there.
func TestStorageThatIsAwayHoldsUpNothingElse(t *testing.T) {
	network(t, nil)
	wasAsked, wasScanned, asked := askShare, gaps.when, 0
	t.Cleanup(func() { askShare, gaps.when = wasAsked, wasScanned })
	gaps.when = time.Now() // links in the folders are not what this is about
	askShare = func(context.Context, string) error { asked++; return errors.New("no route to host") }

	a, _ := freshPC(t, "Letters", "Photos", "Scans", "Diary", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	drive := given(t, a, "USB", filepath.Join(t.TempDir(), "usb")).Drive
	given(t, a, "Locked", filepath.Join(t.TempDir(), "locked"))
	const missing = "repo-never-given"
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("repo-nas", "a password"); err != nil {
		t.Fatal(err)
	}
	change := func(fn func(*config.Config)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { fn(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(c *config.Config, name string) *config.Repo {
		return &c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == name })]
	}
	plug := func(d *config.Volume) {
		t.Helper()
		change(func(c *config.Config) { entry(c, "USB").Drive = d })
	}
	goes := map[string]string{"Letters": "NAS", "Photos": "NAS", "Scans": "USB", "Diary": "Locked", "Work": "Here"}
	plug(&config.Volume{Serial: "no such drive", Label: "BACKUP"})
	change(func(c *config.Config) {
		entry(c, "Locked").Secret = missing
		c.Settings.CheckEveryDays, c.Settings.ThrottleWhileGaming = 7, false
		c.Repos = append(c.Repos, config.Repo{Name: "NAS", URL: `\\192.0.2.1\backups`, Backend: "local", Secret: "repo-nas"})
		for i := range c.Sources {
			s := &c.Sources[i]
			s.Repo, s.Schedule = goes[s.Name], "1h"
		}
	})
	backUp(t, a, "Work") // so it is not due

	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	walks := func() map[history.Place]walk {
		s.mu.Lock()
		defer s.mu.Unlock()
		return maps.Clone(s.walks)
	}
	of := func(name string) candidate {
		return candidate{src: config.Source{ID: configIDFor(t, a, name), Name: name, Repo: goes[name]}}
	}
	step := func() ScheduleStatus {
		s.step(time.Now())
		idle(t, runner)
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.status
	}
	runs := func(of history.Action) map[string]history.Run {
		t.Helper()
		log, err := history.Default()
		if err != nil {
			t.Fatal(err)
		}
		last, err := log.LastBySource(of)
		if err != nil {
			t.Fatal(err)
		}
		return last
	}
	step() // compares each with its last backup, which none of them has
	waitUntil(t, "the comparisons", func() bool {
		found := walks()
		for _, w := range found {
			if w.running {
				return false
			}
		}
		return len(found) == 4
	})
	compared := walks()

	asked = 0 // by the first step too, where a comparison was over before that was
	if st := step(); !st.Holding || !held(st.Reason) || st.DueCount != 4 {
		t.Errorf("with everything away: %+v", st)
	}
	if asked != 1 {
		t.Errorf("the NAS was asked %d times for the two folders that go there", asked)
	}
	if run := runs(history.ActionCheck)["repo:Here"]; run.Outcome != history.OutcomeSuccess {
		t.Errorf("the storage that is there was not checked: %+v", run)
	}
	step()
	step()
	for name, where := range goes {
		c := of(name)
		if run, ok := runs(history.ActionBackup)[c.src.ID]; ok != (name == "Work") {
			t.Errorf("%s: %+v", name, run)
		}
		if run, ok := runs(history.ActionCheck)["repo:"+where]; ok != (where == "Here") {
			t.Errorf("%s: %+v", where, run)
		}
		// Those that wait go the minute it is back. For a password someone has
		// to do something, and that is said rather than asked every minute.
		why, waits := s.backingOff(c.key(), time.Now())
		if waits != (name == "Diary") || waits && why != "Locked needs its password — set it on its row in Settings" {
			t.Errorf("%s waits for another try: %v, %q", name, waits, why)
		}
		if at := c.place(); name != "Diary" && walks()[at] != compared[at] {
			t.Errorf("%s was compared again: %+v, was %+v", name, walks()[at], compared[at])
		}
	}

	plug(drive)
	step()
	if err := store.Set(missing, storagePassword); err != nil {
		t.Fatal(err)
	}
	s.retry()
	step() // compares it again, since a refused one is forgotten
	waitUntil(t, "another comparison", func() bool { return walks()[of("Diary").place()].changed })
	step()
	for _, name := range []string{"Scans", "Diary"} {
		if run := runs(history.ActionBackup)[configIDFor(t, a, name)]; run.Outcome != history.OutcomeSuccess {
			t.Errorf("%s was not backed up once its storage was there: %+v", name, run)
		}
	}
}

// What a comparison found stands for a while, and no more than maxWalks run
// at once: a fifth waits its turn rather than starting another walk.
func TestReadyRemembersComparisonsAndBoundsThem(t *testing.T) {
	now := time.Date(2026, 12, 14, 4, 0, 0, 0, time.Local)
	c := func(id string) candidate { return candidate{src: config.Source{ID: id, Name: id, Repo: "Here"}} }
	at := func(id string) history.Place { return c(id).place() }
	s := &scheduler{walks: map[history.Place]walk{
		at("walking"):   {running: true, at: now},
		at("changed"):   {changed: true, at: now.Add(-time.Minute)},
		at("unchanged"): {at: now.Add(-time.Minute)},
	}}
	for id, want := range map[string]walkState{"walking": walkPending, "changed": walkReady, "unchanged": walkSettled} {
		if got := s.ready(c(id), now); got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
	for _, id := range []string{"w2", "w3", "w4"} {
		s.walks[at(id)] = walk{running: true, at: now}
	}
	if got := s.ready(c("fifth"), now); got != walkPending {
		t.Errorf("a fifth comparison: %v, want to wait", got)
	}
	if _, started := s.walks[at("fifth")]; started {
		t.Error("a fifth comparison was started beside four others")
	}
	// What was found out about the backup in one storage says nothing about the one in
	// another, which can be weeks older.
	elsewhere := c("unchanged")
	elsewhere.src.Repo = "There"
	if got := s.ready(elsewhere, now); got == walkSettled {
		t.Error("unchanged since its backup here, and so it is not backed up there")
	}
	s.handedOver(c("changed"), false)
	if _, ok := s.walks[at("changed")]; ok {
		t.Error("a source that restic was refused for kept its comparison")
	}
	// The end of its own job asks for a step. Had the job left no record, the
	// source would be started again right then, for as long as that went on.
	s.walks[at("changed")] = walk{changed: true, at: now}
	s.handedOver(c("changed"), true)
	if got := s.ready(c("changed"), time.Now()); got != walkSettled {
		t.Errorf("a source that was just started: %v, want %v", got, walkSettled)
	}
}

// More folders are due than can be backed up at once, as on a PC that was just
// set up. Each goes as soon as there is room for it. The next look at the
// schedule can be a minute away, and until then Home said that the folder isn't
// protected, with nothing going on.
func TestTheNextFolderGoesAsSoonAsThereIsRoom(t *testing.T) {
	network(t, nil)
	a, home := freshPC(t, "Letters", "Photos", "Scans", "Diary", "Work", "Attic", "Old")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	if err := os.RemoveAll(filepath.Join(home, "Attic")); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			if c.Sources[i].Name != "Old" {
				c.Sources[i].Schedule = "1h"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wasSched, wasScanned := sched, gaps.when
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	sched, gaps.when = s, time.Now()
	t.Cleanup(func() { idle(t, runner); sched, gaps.when = wasSched, wasScanned })

	// waiting is the folders Home says are still to come, and undone those that
	// have no backup at all.
	seen := func() (waiting, undone []string) {
		for _, p := range a.buildDashboard(true).Protection {
			if p.Waiting {
				waiting = append(waiting, p.Name)
			}
			if p.NeverRun {
				undone = append(undone, p.Name)
			}
		}
		return waiting, undone
	}
	five := []string{"Letters", "Photos", "Scans", "Diary", "Work"}
	if waiting, _ := seen(); !slices.Equal(waiting, five) {
		t.Errorf("at first %q wait for their backup, want %q", waiting, five)
	}

	s.kick()
	deadline := time.After(time.Minute)
	for waiting, undone := seen(); len(waiting) > 0; waiting, undone = seen() {
		select {
		case <-s.kicks:
			s.step(time.Now())
		case <-deadline:
			t.Fatalf("nothing asked for another step with %q still to be backed up", undone)
		}
	}
	idle(t, runner)
	// One is not on this PC, and the other is backed up only when asked.
	if _, undone := seen(); !slices.Equal(undone, []string{"Attic", "Old"}) {
		t.Errorf("%q were not backed up", undone)
	}
}

// Stopped before restic had begun, while it was looked up which links lead out of
// the folder, a backup left no record. The folder stayed due, and began again
// by itself.
func TestABackupStoppedEarlyStaysStopped(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	id := configIDFor(t, a, "Letters")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errCancelled)
	a.runBackup(ctx, a.backupJob(id, "Here"))

	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	last, err := log.LastByPlace(history.ActionBackup)
	if err != nil {
		t.Fatal(err)
	}
	if run := last.In(id, "Here"); run.Outcome != history.OutcomeCancelled || run.SnapshotID != "" {
		t.Errorf("recorded as %+v", run)
	}
	src := config.Source{ID: id, Repo: "Here", Schedule: "1h"}
	if d, _ := whenDue(&config.Config{}, src, last, time.Now()); d.Due {
		t.Errorf("it is due again at once: %s", d.Reason)
	}
}
