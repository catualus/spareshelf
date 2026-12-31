package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/restic"
)

// inPieces has checks of “Drive” read each part of it in so many pieces, and gives what each of
// them has been asked to read so far.
func inPieces(t *testing.T, a *App, n int64) (read func() []string) {
	t.Helper()
	real := settings(t, a).ResticBinary
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(t.TempDir(), "asked.txt")
	t.Setenv(resticAsked, notes)
	t.Setenv(resticReal, real)
	if err := a.updateCfg(func(c *config.Config) error {
		c.ResticBinary = self
		c.Settings.CheckEveryDays, c.Settings.PruneEveryDays, c.Settings.ThrottleWhileGaming = 0, 0, false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	wasPiece, wasLong := checkPiece, longPiece
	storageMemory.mu.Lock()
	wasLast, wasLoaded := storageMemory.last, storageMemory.loaded
	storageMemory.mu.Unlock()
	log.SetOutput(io.Discard)
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		checkPiece, longPiece = wasPiece, wasLong
		storageMemory.mu.Lock()
		defer storageMemory.mu.Unlock()
		storageMemory.last, storageMemory.loaded = wasLast, wasLoaded
	})
	checkPiece = 1 << 20
	rememberStorage(report.Dashboard{Repos: []report.RepoUsage{{Name: "Drive", Reachable: true, Bytes: checkParts * n << 20}}})

	subset := regexp.MustCompile(`\bcheck\b.*--read-data-subset (\S+)`)
	return func() (read []string) {
		t.Helper()
		data, err := os.ReadFile(notes)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if m := subset.FindStringSubmatch(line); m != nil {
				// What holds the storage together is read from there with the first piece, and never
				// by what this PC has of it.
				var n int
				if _, err := fmt.Sscanf(m[1], "%d/", &n); err != nil || strings.Contains(line, "--with-cache") && n <= checkParts {
					t.Errorf("restic is asked for %s", strings.TrimSpace(line))
				}
				read = append(read, m[1])
			}
		}
		return read
	}
}

// pieces is what restic is asked for to read these pieces of a part.
func pieces(part, of int, which ...int) (asked []string) {
	for _, i := range which {
		asked = append(asked, restic.Piece(part, checkParts, i, of))
	}
	return asked
}

// checkUntil checks “Drive”, and calls do in the middle of it, once restic has been asked for so many
// pieces and has read all of them.
func checkUntil(t *testing.T, a *App, read func() []string, asked int, do func()) history.Run {
	t.Helper()
	until, done := asked, false
	if _, err := os.Stat(os.Getenv(resticAsked)); err == nil {
		until += len(read())
	}
	if msg := startRepoJob("check", "Drive", history.ActionCheck, func() repoJob {
		job := a.checkJob("Drive")
		password := job.repo.Password
		job.repo.Password = func() (string, error) { // which every restic wants, right before it starts
			if _, err := os.Stat(os.Getenv(resticAsked)); err == nil && !done && len(read()) == until {
				done = true
				do()
			}
			return password()
		}
		return job
	}, a.runCheck); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if !done {
		t.Fatalf("the check never came to its piece %d: %q", asked, read())
	}
	return lastOf(t, history.ActionCheck)
}

// lastOf is the newest run of a kind. Something else can have begun after it.
func lastOf(t *testing.T, kind history.Action) history.Run {
	t.Helper()
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	all, err := runs.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(r history.Run) bool { return r.Action == kind })
	if i < 0 {
		t.Fatalf("there is no record of a %s", kind)
	}
	return all[i]
}

// goOn is what the schedule does by itself once nothing else is to be done.
func goOn(t *testing.T, a *App) {
	t.Helper()
	var st ScheduleStatus
	(&scheduler{app: a}).maintenanceStep(settings(t, a), time.Now(), &st)
	idle(t, runner)
}

// The check of a large storage takes as long as an evening and more. It held up every backup
// for all of it, and where it was cut off before it was through, the next one began with
// nothing again. So such storage was never found to be sound, and never cleaned up either.
func TestACheckGoesOnWhereItStopped(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	read := inPieces(t, a, 4)
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	quitting := func(yes bool) {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		runner.closing = yes
	}
	cancel := func() {
		if msg := a.CancelJob(""); msg != "" {
			t.Error(msg)
		}
	}

	var meanwhile []string // what had been read when the job that waited had its turn
	var log, note []byte   // what was on the disk when the power went
	for _, c := range []struct {
		why   string
		after int // pieces
		do    func()
		then  func()
		want  history.Run
		says  string
		alone bool // whether it goes on by itself
		from  int
		of    int
	}{
		{
			why: "something else waits", after: 1,
			do: func() {
				if msg := runner.add(queued{QueuedJob: QueuedJob{Kind: "backup", Target: "Letters", TargetID: "letters", Repo: "Drive"},
					run: func(ctx context.Context) {
						meanwhile = read()
						runner.finish(ctx, false, "done")
					}}); msg != "" {
					t.Error(msg)
				}
			},
			want: history.Run{Interrupted: true, Read: 2, Pieces: 4, ErrorMessage: "it made way for what was waiting, and goes on by itself afterwards"},
			says: "done", alone: true, from: 2, of: 4,
		},
		{
			why: "somebody cancels it", after: 1, do: cancel,
			want: history.Run{Read: 1, Pieces: 4, ErrorMessage: "cancelled"},
			says: "Check of Drive cancelled. What it has read back is not read again: the next one goes on from there.", from: 1, of: 4,
		},
		{
			why: "Spareshelf quits", after: 3,
			do:    func() { quitting(true); cancel() },
			then:  func() { quitting(false) },
			want:  history.Run{Interrupted: true, Read: 3, Pieces: 4, ErrorMessage: "stopped because Spareshelf was quitting"},
			says:  "Check of Drive cancelled. What it has read back is not read again: the next one goes on from there.",
			alone: true, from: 3, of: 4,
		},
		{
			why: "a piece takes too long for that", after: 3,
			do:   func() { longPiece = 0; cancel() },
			then: func() { longPiece = time.Hour },
			want: history.Run{Read: 6, Pieces: 8, ErrorMessage: "cancelled"},
			says: "Check of Drive cancelled. What it has read back is not read again: the next one goes on from there.", from: 6, of: 8,
		},
		{
			why: "the power goes", after: 2,
			do: func() {
				noted, _ := filepath.Glob(filepath.Join(runs.Running, "*.json"))
				if len(noted) != 1 {
					t.Fatalf("%d notes of what is running", len(noted))
				}
				note, log = readAll(t, noted[0]), readAll(t, runs.Path)
			},
			then: func() {
				var left map[string]any
				if err := json.Unmarshal(note, &left); err != nil {
					t.Fatal(err)
				}
				left["pid"] = 0x7ffffff1
				body, err := json.Marshal(left)
				if err != nil {
					t.Fatal(err)
				}
				writeText(t, runs.Path, string(log))
				writeText(t, filepath.Join(runs.Running, "left.json"), string(body))
				if err := runs.PickUp(); err != nil {
					t.Fatal(err)
				}
			},
			want: history.Run{Interrupted: true, Read: 2, Pieces: 4,
				ErrorMessage: "stopped because the PC was turned off, or Spareshelf was ended by force"},
			alone: true, from: 2, of: 4,
		},
	} {
		part, err := partToCheck("Drive")
		if err != nil {
			t.Fatal(err)
		}
		run := checkUntil(t, a, read, c.after, c.do)
		end := runner.snapshot()
		if c.then != nil {
			c.then()
			run = lastRun(t)
		}
		c.want.Outcome, c.want.Part = history.OutcomeCancelled, part
		got := history.Run{Outcome: run.Outcome, Interrupted: run.Interrupted, Unfinished: run.Unfinished, Part: run.Part,
			Read: run.Read, Pieces: run.Pieces, ErrorMessage: run.ErrorMessage}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", c.want) {
			t.Errorf("%s: it is recorded as %+v, want %+v", c.why, got, c.want)
		}
		if c.says != "" && end.Message != c.says {
			t.Errorf("%s: it says %q", c.why, end.Message)
		}
		if left, err := os.ReadDir(runs.Running); err != nil || len(left) != 0 {
			t.Errorf("%s: %d notes are left (%v)", c.why, len(left), err)
		}

		before := len(read())
		goOn(t, a)
		if on := len(read()) > before; on != c.alone {
			t.Errorf("%s: it goes on by itself: %v", c.why, on)
		}
		if !c.alone {
			if msg := a.StartCheck("Drive"); msg != "" {
				t.Fatal(msg)
			}
			idle(t, runner)
		}
		var rest []int
		for i := c.from; i < c.of; i++ {
			rest = append(rest, i)
		}
		if got, want := read()[before:], pieces(part, c.of, rest...); !slices.Equal(got, want) {
			t.Errorf("%s: it goes on with %q, want %q", c.why, got, want)
		}
		if run := lastRun(t); run.Outcome != history.OutcomeSuccess || run.Part != part || run.Read != 0 || run.Pieces != 0 {
			t.Errorf("%s: in the end it is recorded as %+v", c.why, run)
		}
		if end := runner.snapshot(); end.Message != "Drive checked — no damage found" {
			t.Errorf("%s: in the end it says %q", c.why, end.Message)
		}
		goOn(t, a)
		if len(read()) != before+len(rest) {
			t.Errorf("%s: it was through, and goes on all the same", c.why)
		}
	}
	if want := pieces(2, 4, 0, 1); !slices.Equal(meanwhile, want) {
		t.Errorf("the job that waited had its turn after %q, want it after %q", meanwhile, want)
	}
}

// A backup that comes due in the middle of a check is found out about, and the check makes way
// for it, but only if it would start then. The check goes on after it.
func TestABackupThatComesDueDuringACheck(t *testing.T) {
	network(t, nil)
	a, home := freshPC(t, "Letters", "Photos")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	backUp(t, a, "Photos")
	indexNow(t)
	read := inPieces(t, a, 4)
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			c.Sources[i].Schedule = "1h"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wasSched, wasScanned := sched, gaps.when
	s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now().Add(-time.Hour)}
	sched, gaps.when = s, time.Now()
	t.Cleanup(func() { idle(t, runner); sched, gaps.when = wasSched, wasScanned })

	putFile(t, filepath.Join(home, "Letters"), "new.txt", 50)
	later := time.Now().Add(time.Hour) // when what was found just now still stands: see changedFor
	run := checkUntil(t, a, read, 1, func() {
		cfg, err := a.cfg()
		for try := 0; err == nil && try < 300 && !s.heldBack(cfg); try++ { // this is the check's own goroutine, which has to come to its end
			s.step(later)
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil || !s.heldBack(cfg) {
			t.Errorf("a backup is due, and nothing says so (%v)", err)
		}
	})
	if !run.Interrupted || run.Read != 2 || run.ErrorMessage != "it made way for a backup that was due, and goes on by itself afterwards" {
		t.Errorf("the check is recorded as %+v", run)
	}
	if end := runner.snapshot(); end.Failed || end.Message != "The check of “Drive” made way for a backup that was due. It goes on by itself afterwards." {
		t.Errorf("it says %q", end.Message)
	}
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	last, err := runs.LastBySource(history.ActionBackup)
	if err != nil {
		t.Fatal(err)
	}
	if photos := last[configIDFor(t, a, "Photos")]; !photos.Unchanged {
		t.Errorf("the folder that nothing had changed in was not looked at during the check: %+v", photos)
	}

	s.step(later)
	idle(t, runner)
	if run := lastRun(t); run.Action != history.ActionBackup || run.SourceName != "Letters" || run.Unchanged || run.Outcome != history.OutcomeSuccess {
		t.Errorf("after it comes %+v, and not the backup", run)
	}
	s.step(time.Now())
	idle(t, runner)
	if run := lastRun(t); run.Action != history.ActionCheck || run.Outcome != history.OutcomeSuccess {
		t.Errorf("after the backup comes %+v, and not the rest of the check", run)
	}
	if got, want := read(), pieces(2, 4, 0, 1, 2, 3); !slices.Equal(got, want) {
		t.Errorf("it read %q, want %q", got, want)
	}
}

// What a check makes way for between two pieces.
func TestWhatACheckMakesWayFor(t *testing.T) {
	network(t, nil)
	a, _ := freshPC(t, "Letters")
	drive := given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	change := func(fn func(*config.Config)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { fn(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	change(func(c *config.Config) { c.Settings.ThrottleWhileGaming = false })
	wasSched := sched
	sched = &scheduler{app: a}
	t.Cleanup(func() { sched = wasSched })
	is := func(when string, r config.Repo, want string) {
		t.Helper()
		if got := a.wayFor(r, false); got != want {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}

	is("nothing is to be done", drive, "")
	sched.waiting = []candidate{{src: config.Source{ID: "letters", Name: "Letters", Repo: "USB"}}}
	is("a backup is due", drive, "a backup that was due")
	change(func(c *config.Config) { c.Settings.SchedulePaused = true })
	is("a backup is due, and the schedule is paused", drive, "")
	change(func(c *config.Config) {
		c.Settings.SchedulePaused = false
		c.Repos[1].Drive = &config.Volume{Serial: "no such drive", Label: "BACKUP"}
	})
	is("a backup is due to a drive that is not plugged in", drive, "")
	sched.waiting = nil

	release := make(chan struct{})
	for _, id := range []string{"one", "two"} {
		if msg := runner.add(queued{QueuedJob: QueuedJob{Kind: "restore", Target: id, TargetID: id, Repo: "Drive"},
			run: func(ctx context.Context) { <-release; runner.finish(ctx, false, "done") }}); msg != "" {
			t.Fatal(msg)
		}
	}
	is("a job waits", drive, "what was waiting")
	close(release)
	idle(t, runner)

	theirs := drive
	theirs.External = true
	now := time.Now()
	theirs.QuietHours = now.Add(-time.Hour).Format("15:04") + "-" + now.Add(time.Hour).Format("15:04")
	is("the other PC has its hours", theirs, "the PC that backs up there")
	theirs.QuietHours = now.Add(2*time.Hour).Format("15:04") + "-" + now.Add(3*time.Hour).Format("15:04")
	is("the other PC has its hours later", theirs, "")
}

// Damage is found in whatever piece it is, and once it is mended the whole part is read again:
// a restore or another check may have found some more of it.
func TestDamageInALaterPiece(t *testing.T) {
	a, home := freshPC(t, "Letters")
	folder := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", folder)
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}

	// What a file in storage is called, and so in which piece it is, is anybody's guess.
	var pack string
	var part, piece int
	for try := 0; pack == ""; try++ {
		if try == 20 {
			t.Fatal("no backup went into any piece but the first")
		}
		putNoise(t, filepath.Join(home, "Letters"), fmt.Sprintf("scan %d.jpg", try), 1<<18)
		backUp(t, a, "Letters")
		if err := filepath.WalkDir(filepath.Join(folder, "data"), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			// What the folders have in them is all read with the first piece, whatever it is called.
			if info, err := d.Info(); err != nil || info.Size() < 1<<18 {
				return err
			}
			var first int
			if _, err := fmt.Sscanf(d.Name()[:2], "%02x", &first); err != nil {
				return err
			}
			in := first%checkParts + 1
			if i := slices.Index(pieces(in, 4, 0, 1, 2, 3), fmt.Sprintf("%d/%d", first%(4*checkParts)+1, 4*checkParts)); i > 0 {
				pack, part, piece = p, in, i
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for p := 1; p <= checkParts; p++ { // so that it is the turn of that one
		if p != part {
			if err := runs.Append(history.Run{Started: time.Now(), Action: history.ActionCheck, SourceID: "repo:Drive", Repo: "Drive",
				Part: p, Outcome: history.OutcomeSuccess}); err != nil {
				t.Fatal(err)
			}
		}
	}
	read := inPieces(t, a, 4)
	sound := readAll(t, pack)
	bad := slices.Clone(sound)
	bad[len(bad)/2] ^= 1
	if err := os.Chmod(pack, 0o600); err != nil {
		t.Fatal(err)
	}
	writeText(t, pack, string(bad))

	check := func() history.Run {
		t.Helper()
		if msg := a.StartCheck("Drive"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return lastRun(t)
	}
	run := check()
	if !run.Damaged || run.Outcome != history.OutcomeFailed || run.Part != part || run.ErrorCount == 0 {
		t.Errorf("damage in piece %d of part %d: %+v", piece, part, run)
	}
	var until []int
	for i := range piece + 1 {
		until = append(until, i)
	}
	if got, want := read(), pieces(part, 4, until...); !slices.Equal(got, want) {
		t.Errorf("it had read %q, want %q", got, want)
	}

	writeText(t, pack, string(sound))
	before := len(read())
	if run := check(); run.Outcome != history.OutcomeSuccess || run.Part != part {
		t.Errorf("once that is mended: %+v", run)
	}
	if got, want := read()[before:], pieces(part, 4, 0, 1, 2, 3); !slices.Equal(got, want) {
		t.Errorf("once that is mended it reads %q, want %q", got, want)
	}
}

// Storage was cleaned up only where the last check of it had passed. With checks switched off
// there never was one, and after one that was cancelled none came before the next: it filled up
// without a word. Now a cleanup looks for itself whether anything is missing. In storage where
// something is, it deletes nothing.
func TestACleanupLooksFirst(t *testing.T) {
	a, home := freshPC(t, "Letters")
	folder := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", folder)
	putNoise(t, filepath.Join(home, "Letters"), "scan.jpg", 1<<18)
	backUp(t, a, "Letters")
	inPieces(t, a, 1)
	if err := a.updateCfg(func(c *config.Config) error { c.Settings.PruneEveryDays = 30; return nil }); err != nil {
		t.Fatal(err)
	}
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	checked := func(daysAgo int, run history.Run) {
		t.Helper()
		run.Started, run.Action, run.Repo, run.SourceID = time.Now().AddDate(0, 0, -daysAgo), history.ActionCheck, "Drive", "repo:Drive"
		if err := runs.Append(run); err != nil {
			t.Fatal(err)
		}
	}
	// step is what restic has to do for what the schedule does next, a month after the last cleanup.
	step := func() (did string, st ScheduleStatus) {
		t.Helper()
		before, _ := os.ReadFile(os.Getenv(resticAsked))
		(&scheduler{app: a}).maintenanceStep(settings(t, a), time.Now().AddDate(0, 0, 31), &st)
		idle(t, runner)
		var verbs []string
		after, _ := os.ReadFile(os.Getenv(resticAsked))
		for line := range strings.Lines(string(after[len(before):])) {
			for _, word := range strings.Fields(line) {
				if slices.Contains([]string{"check", "forget", "prune"}, word) {
					verbs = append(verbs, word)
				}
			}
		}
		return strings.Join(verbs, ", "), st
	}
	is := func(when, want string) {
		t.Helper()
		did, st := step()
		run := lastRun(t)
		if did != want || run.Action != history.ActionPrune || run.Outcome != history.OutcomeSuccess {
			t.Errorf("%s: restic does %q, want %q: %+v, %q", when, did, want, run, st.Reason)
		}
	}

	is("where nothing was ever checked", "check, prune")
	is("a month after that", "check, prune")
	checked(40, history.Run{Outcome: history.OutcomeSuccess})
	is("where a check passed long ago", "check, prune")
	checked(3, history.Run{Outcome: history.OutcomeSuccess})
	is("where one has just passed", "prune")
	moved := func(at time.Time) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].MovedAt = at; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	moved(time.Now().AddDate(0, 0, -4))
	is("where the storage had moved before that", "prune")
	moved(time.Time{})
	checked(2, history.Run{Outcome: history.OutcomeCancelled, ErrorMessage: "cancelled"})
	is("where the one after that was cancelled", "prune")
	checked(1, history.Run{Outcome: history.OutcomeFailed, ErrorMessage: "the connection was lost"})
	is("where the last one lost its connection", "check, prune")

	pack := largest(t, filepath.Join(folder, "data"))
	if err := os.Rename(pack, pack+".away"); err != nil {
		t.Fatal(err)
	}
	did, _ := step()
	run, end := lastOf(t, history.ActionPrune), runner.snapshot()
	const says = "Nothing was deleted, as that could do more harm: Some of what is stored there is damaged, "
	if did != "check" || run.Outcome != history.OutcomeFailed || run.Removed != 0 || !end.Failed || !strings.HasPrefix(end.Message, says) {
		t.Errorf("where something is missing: restic does %q: %+v, %q", did, run, end.Message)
	}
	broken, err := damaged(settings(t, a))
	if err != nil || len(broken) != 1 || broken[0].Name != "Drive" {
		t.Errorf("what is known to be damaged is %+v (%v)", broken, err)
	}
	if did, st := step(); did != "" || !st.Holding ||
		!strings.HasPrefix(st.Reason, "“Drive” was not cleaned up: damage was found in it on ") {
		t.Errorf("the time after: restic does %q, and it says %q", did, st.Reason)
	}

	if err := os.Rename(pack+".away", pack); err != nil {
		t.Fatal(err)
	}
	if msg := a.StartCheck("Drive"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	is("once that is mended, and a check has said so", "prune")

	// That was of where the storage was then. Whether all of it has arrived is looked at first of
	// all, and with checks switched off as well.
	moved(time.Now())
	if did, _ := step(); did != "check" {
		t.Errorf("where it is somewhere else now: restic does %q", did)
	}
	is("once that was found to be all there", "prune")
}

// The machine that backs up to storage of its own goes first, also where a cleanup only wants to
// look yet.
func TestLookingFirstMakesWayForTheOtherMachine(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	theirs := given(t, a, "Theirs", filepath.Join(t.TempDir(), "theirs"))
	if err := a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Theirs" })
		c.Repos[i].External, c.Repos[i].SnapshotHost, c.Repos[i].KeepWithin = true, "server", "30d"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clean := func() (history.Run, JobState) {
		t.Helper()
		if msg := startRepoJob("prune", "Theirs", history.ActionPrune, func() repoJob {
			job := a.pruneJob("Theirs")
			job.repo.RetryLock = 0 // it waits for minutes
			return job
		}, a.runExternalPrune); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return lastRun(t), runner.snapshot()
	}

	// This has its lock until nothing more comes in.
	backup := exec.Command(settings(t, a).ResticBinary, "-r", theirs.URL, "--cache-dir", t.TempDir(),
		"backup", "--stdin", "--stdin-filename", "dump.sql", "--host", "server")
	backup.Env = append(os.Environ(), "RESTIC_PASSWORD="+storagePassword)
	dump, err := backup.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backup.Process.Kill(); _ = backup.Wait() })
	waitUntil(t, "the other machine's lock", func() bool {
		locks, _ := os.ReadDir(filepath.Join(theirs.URL, "locks"))
		return len(locks) > 0
	})
	if run, end := clean(); run.Action != history.ActionPrune || run.Outcome != history.OutcomeSkipped || end.Failed ||
		!strings.HasPrefix(end.Message, "Theirs was locked by the machine that writes to it") {
		t.Errorf("beside the other machine: %+v, %q", run, end.Message)
	}

	if _, err := dump.Write([]byte("all of it")); err != nil {
		t.Fatal(err)
	}
	if err := dump.Close(); err != nil {
		t.Fatal(err)
	}
	if err := backup.Wait(); err != nil {
		t.Fatal(err)
	}
	if run, end := clean(); run.Action != history.ActionPrune || run.Outcome != history.OutcomeSuccess || run.Snapshots != 1 || end.Failed {
		t.Errorf("after the other machine: %+v, %q", run, end.Message)
	}

	// And there as well nothing goes where something is missing.
	pack := largest(t, filepath.Join(theirs.URL, "data"))
	if err := os.Rename(pack, pack+".away"); err != nil {
		t.Fatal(err)
	}
	if _, end := clean(); !end.Failed || !strings.HasPrefix(end.Message, "Nothing was deleted, as that could do more harm") {
		t.Errorf("where something is missing: %+v", end)
	}
	if run := lastOf(t, history.ActionPrune); run.Outcome != history.OutcomeFailed {
		t.Errorf("where something is missing: %+v", run)
	}
	if msg := a.StartPrune("Theirs"); !strings.HasPrefix(msg, "“Theirs” was not cleaned up: damage was found in it on ") {
		t.Errorf("once that is known: %q", msg)
	}
}

// Storage without room takes no backups, and waited for the check of another one to be through,
// which can take a week of evenings.
func TestFullStorageDoesNotWaitForAnothersCheck(t *testing.T) {
	a, _ := freshPC(t, "Letters", "Photos")
	given(t, a, "Box", filepath.Join(t.TempDir(), "box"))
	given(t, a, "Drive", filepath.Join(t.TempDir(), "drive"))
	photos := configIDFor(t, a, "Photos")
	if msg := a.SetSourceStorage(photos, []string{"Drive"}); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, a, "Letters")
	backUp(t, a, "Photos")
	inPieces(t, a, 4)
	if err := a.updateCfg(func(c *config.Config) error { c.Settings.PruneEveryDays = 30; return nil }); err != nil {
		t.Fatal(err)
	}
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	part, err := partToCheck("Drive")
	if err != nil {
		t.Fatal(err)
	}
	add := func(ago time.Duration, repo string, run history.Run) {
		t.Helper()
		run.Started, run.Repo, run.SourceID = time.Now().Add(-ago), repo, history.RepoID(repo)
		if err := runs.Append(run); err != nil {
			t.Fatal(err)
		}
	}
	const day = 24 * time.Hour
	for _, repo := range []string{"Box", "Drive"} {
		add(10*day, repo, history.Run{Action: history.ActionPrune, Outcome: history.OutcomeSuccess})
	}
	add(2*day, "Drive", history.Run{Action: history.ActionCheck, Part: part, Read: 2, Pieces: 4, Outcome: history.OutcomeCancelled, Interrupted: true})
	next := func(when string, kind history.Action, repo string) {
		t.Helper()
		goOn(t, a)
		if run := lastRun(t); run.Action != kind || run.Repo != repo || run.Outcome != history.OutcomeSuccess {
			t.Errorf("%s comes %+v, want a %s of %s", when, run, kind, repo)
		}
	}
	add(day, "Box", history.Run{Action: history.ActionBackup, Outcome: history.OutcomeFailed, NoRoom: true})
	next("first", history.ActionPrune, "Box")
	next("then", history.ActionCheck, "Drive")
}

// That no check of some storage ever got to its end was to be seen in Settings, where nobody
// looks who has no reason to.
func TestStorageThatNoCheckGetsThrough(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	change := func(fn func(*config.Config)) {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { fn(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	change(func(c *config.Config) { c.Settings.CheckEveryDays, c.Sources[0].Schedule = 7, "04:00" })
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	record := func(daysAgo int, run history.Run) {
		t.Helper()
		run.Started, run.Repo, run.SourceID = time.Now().AddDate(0, 0, -daysAgo), "Drive", "repo:Drive"
		if err := runs.Append(run); err != nil {
			t.Fatal(err)
		}
	}
	checked := func(daysAgo int, run history.Run) {
		t.Helper()
		run.Action = history.ActionCheck
		record(daysAgo, run)
	}
	says := func(cfg *config.Config) (said string) {
		t.Helper()
		got, err := unchecked(cfg, time.Now())
		if err != nil || len(got) > 1 {
			t.Fatalf("%+v (%v)", got, err)
		}
		for _, u := range got {
			if said = u.Name; u.Last != nil {
				said += fmt.Sprintf(", for %.0f days", time.Since(*u.Last).Hours()/24)
			}
			said += ": " + u.Why
		}
		return said
	}
	is := func(when, want string) {
		t.Helper()
		if got := says(settings(t, a)); got != want {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}

	record(40, history.Run{Action: history.ActionBackup, Outcome: history.OutcomeSuccess, SnapshotID: "long gone"})
	is("nobody has tried", "")
	checked(5, history.Run{Outcome: history.OutcomeFailed, ErrorMessage: "the connection was lost"})
	is("it was tried for a few days, after a long holiday", "")
	checked(10, history.Run{Outcome: history.OutcomeCancelled, Interrupted: true, ErrorMessage: "off for the night"})
	is("it was tried for longer", "Drive: the connection was lost")
	checked(1, history.Run{Outcome: history.OutcomeCancelled, Interrupted: true, ErrorMessage: "off for the night"})
	is("once more", "Drive: off for the night")

	// It is news for whoever looks, and for the monitor, and nothing that has to be put right.
	const word = "No check of “Drive” has got to its end yet"
	res, msg, h := switchedOn(t, a, filepath.Join(t.TempDir(), "heartbeat.json"), 3*time.Hour)
	if res != health.Success || !strings.HasSuffix(msg, "\n"+word) {
		t.Errorf("the monitor is told %v, %q", res, msg)
	}
	_, _, problems := h.assessNow(settings(t, a))
	if well, tray := trayVerdict(settings(t, a), res, problems); !well || tray != word {
		t.Errorf("the tray says %q (%v)", tray, well)
	}
	var home DashboardView
	if home.fromHere(settings(t, a)); len(home.Unchecked) != 1 {
		t.Errorf("Home says %+v", home.Unchecked)
	}

	for when, fn := range map[string]func(*config.Config, *config.Repo){
		"nobody wants any checks":     func(c *config.Config, _ *config.Repo) { c.Settings.CheckEveryDays = 0 },
		"they come every two weeks":   func(c *config.Config, _ *config.Repo) { c.Settings.CheckEveryDays = 14 },
		"the schedule is paused":      func(c *config.Config, _ *config.Repo) { c.Settings.SchedulePaused = true },
		"this PC can't open it":       func(_ *config.Config, r *config.Repo) { r.Secret = "never given" },
		"the drive is not plugged in": func(_ *config.Config, r *config.Repo) { r.Drive = &config.Volume{Serial: "no such drive"} },
		"it was taken back":           func(_ *config.Config, r *config.Repo) { r.TakenBack = &config.TakenBack{} },
	} {
		cfg := settings(t, a)
		if fn(cfg, &cfg.Repos[0]); says(cfg) != "" {
			t.Errorf("%s: %q", when, says(cfg))
		}
	}

	checked(30, history.Run{Outcome: history.OutcomeSuccess})
	is("one got to its end a month ago", "Drive, for 30 days: off for the night")
	last := time.Now().AddDate(0, 0, -30).Format("2 January")
	if _, msg, _ := switchedOn(t, a, filepath.Join(t.TempDir(), "heartbeat.json"), 3*time.Hour); !strings.HasSuffix(msg,
		"\nNo check of “Drive” has got to its end since "+last) {
		t.Errorf("the monitor is told %q", msg)
	}
	checked(20, history.Run{Outcome: history.OutcomeSuccess})
	is("one got to its end less than three weeks ago", "")
}

func readAll(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// One that goes on another evening looks once more at what holds the storage together. It went by
// what this PC had kept of that, and took back what an earlier check had found there.
func TestACheckThatGoesOnReadsTheIndexAnew(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	at := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", at)
	backUp(t, a, "Letters")
	read := inPieces(t, a, 4)
	cutOff := func() {
		t.Helper()
		if run := checkUntil(t, a, read, 1, func() {
			if msg := a.CancelJob(""); msg != "" {
				t.Error(msg)
			}
		}); run.Read != 1 || run.Damaged {
			t.Fatalf("it was cut off as %+v", run)
		}
	}
	goesOn := func() (kept []bool) {
		t.Helper()
		before := len(readAll(t, os.Getenv(resticAsked)))
		if msg := a.StartCheck("Drive"); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		for line := range strings.Lines(string(readAll(t, os.Getenv(resticAsked))[before:])) {
			if strings.Contains(line, "--read-data-subset") {
				kept = append(kept, strings.Contains(line, "--with-cache"))
			}
		}
		return kept
	}
	cutOff()
	if kept := goesOn(); !slices.Equal(kept, []bool{false, true, true}) { // once is enough
		t.Errorf("the other three go by what this PC has: %v", kept)
	}
	cutOff()
	goBad(t, largest(t, filepath.Join(at, "index")))
	goesOn()
	if run := lastOf(t, history.ActionCheck); !run.Damaged {
		t.Errorf("with a damaged index the rest of it went as %+v", run)
	}
}

func TestHowManyPiecesAPartIsReadIn(t *testing.T) {
	const gb = 1 << 30
	for _, c := range []struct {
		stored       int64
		last         history.Run
		read, pieces int
	}{
		{0, history.Run{}, 0, 1}, // nobody knows
		{32 * gb, history.Run{}, 0, 1},
		{33 * gb, history.Run{}, 0, 2},
		{94 * gb, history.Run{}, 0, 4},
		{1000 * gb, history.Run{}, 0, 32},
		{20000 * gb, history.Run{}, 0, 32}, // restic divides it no further
		{94 * gb, history.Run{Read: 3, Pieces: 4}, 3, 4},
		{94 * gb, history.Run{Read: 3, Pieces: 8}, 3, 8}, // the line is slow
		{200 * gb, history.Run{Read: 3, Pieces: 4}, 6, 8},
		{33 * gb, history.Run{Read: 1, Pieces: 2}, 1, 2},
		{0, history.Run{Read: 5, Pieces: 16}, 5, 16},
	} {
		if read, pieces := piecesOf(c.stored, c.last); read != c.read || pieces != c.pieces {
			t.Errorf("%d GB after %d of %d: %d of %d, want %d of %d",
				c.stored/gb, c.last.Read, c.last.Pieces, read, pieces, c.read, c.pieces)
		}
	}
}

// A check says nothing for hours, and neither does one that hangs. What restic reads tells the
// two apart: over a slow line a check was cancelled after four hours, however well it went.
func TestWhatPassesThroughCountsAsProgress(t *testing.T) {
	began := time.Date(2026, 12, 14, 4, 0, 0, 0, time.Local)
	l := &lane{state: JobState{Kind: "check"}, moved: began}
	at := func(after time.Duration, more int64, want time.Duration) {
		t.Helper()
		l.through += more
		if got := l.still(began.Add(after)); got != want {
			t.Errorf("%s: after %s, with %d bytes more, it has stood still for %s, want %s", l.state.Kind, after, more, got, want)
		}
	}
	at(time.Hour, 0, time.Hour)
	at(2*time.Hour, 5<<20, 0)
	at(3*time.Hour, 0, time.Hour)
	at(4*time.Hour, 200<<10, 2*time.Hour) // it only sees to its lock
	at(5*time.Hour, 900<<10, 0)

	// Several packs on their way at once over a slow line take longer than a backup may
	// stand still, and until they have arrived restic counts none of it.
	l = &lane{state: JobState{Kind: "backup"}, moved: began}
	at(10*time.Minute, 5<<20, 0)
	at(24*time.Minute, 5<<20, 0)
	at(30*time.Minute, 0, 6*time.Minute)
	l.state.BytesDone = 1
	at(40*time.Minute, 0, 0)
	at(55*time.Minute, 200<<10, 15*time.Minute)

	// Only what is done for the job counts, and not a page that is being filled.
	j := newRunner(t)
	j.lanes = []*lane{{busy: true, state: JobState{Kind: "check", Running: true}}}
	j.moving(t.Context(), 1<<20)
	if j.lanes[0].through != 0 {
		t.Error("what a page reads counts for the job that is running")
	}
	j.moving(context.WithValue(t.Context(), laneKey{}, j.lanes[0]), 1<<20)
	if j.lanes[0].through != 1<<20 {
		t.Error("what restic reads for a job does not count for it")
	}
}

// Each piece is on record before it is read, for when the PC is turned off in the middle of it.
// The first was not. So a check that was longer than the PC was on in the evening left no trace,
// and began with the same piece in the same size each time.
func TestEachPieceOfACheckIsNoted(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	backUp(t, a, "Letters")
	read := inPieces(t, a, 4)
	job, l := a.checkJob("Drive"), &lane{busy: true, state: JobState{Kind: "check", Running: true}}
	ctx := context.WithValue(t.Context(), laneKey{}, l)
	run, noted := history.Run{Started: time.Now(), Action: history.ActionCheck, Part: 2}, []string{}
	if way, err := a.readBack(ctx, job, &run, func(restic.Event) {}, func() {
		noted = append(noted, fmt.Sprintf("%d/%d", run.Read, run.Pieces))
	}); err != nil || way != "" {
		t.Fatalf("%v, %q", err, way)
	}
	if got := strings.Join(noted, " "); got != "0/8 1/4 2/4 3/4" { // cut off in the first, the next has less to read
		t.Errorf("it notes %s", got)
	}
	if got, want := read(), pieces(2, 4, 0, 1, 2, 3); !slices.Equal(got, want) {
		t.Errorf("it reads %q, want %q", got, want)
	}
	if l.through == 0 {
		t.Error("what a check reads does not count for it, and after four hours it is cancelled")
	}

	// So does what a cleanup reads and writes.
	cleanup := &lane{busy: true, state: JobState{Kind: "prune", Running: true}}
	job.repo.Moving(context.WithValue(t.Context(), laneKey{}, cleanup), 1<<20)
	if cleanup.through != 1<<20 {
		t.Error("what a cleanup reads and writes does not count for it")
	}
}
