package history

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// begunIn is a log in dir that keeps notes, and notes is how many there are.
func begunIn(dir string) *Log {
	return &Log{Path: filepath.Join(dir, "history.jsonl"), Running: filepath.Join(dir, "running")}
}

func notesIn(t *testing.T, l *Log) int {
	t.Helper()
	entries, err := os.ReadDir(l.Running)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func runsIn(t *testing.T, l *Log) []Run {
	t.Helper()
	if err := l.PickUp(); err != nil {
		t.Fatal(err)
	}
	runs, err := l.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// A PC that is turned off ends a backup without a word. What it had sent by then is
// still known the next time, and nothing is made of a backup that goes on.
func TestABackupThatThePowerCutOff(t *testing.T) {
	const child = "HISTORY_TEST_BEGINS_IN"
	if dir := os.Getenv(child); dir != "" { // this is the Spareshelf that gets killed
		run := Run{Started: time.Now(), Action: ActionBackup, SourceID: "photos", SourceName: "Photos", Repo: "r"}
		if _, err := begunIn(dir).Begin(run); err != nil {
			t.Fatal(err)
		}
		fmt.Println("begun")
		time.Sleep(time.Minute)
		return
	}

	dir := t.TempDir()
	l := begunIn(dir)
	other := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	other.Env = append(os.Environ(), child+"="+dir)
	out, err := other.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	if line, err := bufio.NewReader(out).ReadString('\n'); strings.TrimSpace(line) != "begun" {
		t.Fatalf("the other one said %q: %v", line, err)
	}
	if runs := runsIn(t, l); len(runs) != 0 || notesIn(t, l) != 1 {
		t.Errorf("while it goes on: %+v", runs)
	}
	// What is on its way in another program is nobody else's doing, and what this one is at
	// is known here anyway.
	end, err := l.Begin(Run{Started: time.Now(), Action: ActionDelete, SourceID: "films", Repo: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if at := l.Elsewhere(); len(at) != 1 || at[0].SourceID != "photos" || at[0].Action != ActionBackup {
		t.Errorf("another program is at %+v", at)
	}
	end()

	if err := other.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = other.Wait()
	for range 2 { // and once is enough
		runs := runsIn(t, l)
		if len(runs) != 1 || !runs[0].Interrupted || !runs[0].Unfinished || runs[0].Outcome != OutcomeCancelled ||
			runs[0].SourceName != "Photos" || !strings.Contains(runs[0].ErrorMessage, "turned off") {
			t.Fatalf("once it was killed: %+v", runs)
		}
		if n := notesIn(t, l); n != 0 {
			t.Errorf("%d notes are left", n)
		}
	}
	runs, _ := l.Recent(0)
	if at, err := l.LastUnfinished(); err != nil || !at["r"].Equal(runs[0].Started) {
		t.Errorf("on its way to r: %v, %v", at, err)
	}
	// It is due as if it had never begun.
	if last, err := l.LastBySource(ActionBackup); err != nil || len(last) != 0 {
		t.Errorf("the last backup: %+v, %v", last, err)
	}
}

// Cleaning up waits for what had begun to be sent, and a restore sends nothing.
func TestWhatWasCutOffHadSentSomething(t *testing.T) {
	for action, sends := range map[Action]bool{
		ActionBackup: true, ActionOffload: true, ActionRestore: false, ActionCheck: false, ActionDelete: false,
	} {
		l := begunIn(t.TempDir())
		if err := l.cutOff(Run{Started: time.Now(), Action: action, SourceID: "photos", Repo: "r"}); err != nil {
			t.Fatal(err)
		}
		if runs := runsIn(t, l); len(runs) != 1 || !runs[0].Interrupted || runs[0].Unfinished != sends {
			t.Errorf("%s: %+v", action, runs)
		}
	}
}

// A run that ends takes its note with it, whatever comes of it.
func TestANoteGoesWithItsRun(t *testing.T) {
	l := begunIn(t.TempDir())
	run := Run{Started: time.Now(), Action: ActionBackup, SourceID: "photos", Repo: "r"}
	end, err := l.Begin(run)
	if err != nil {
		t.Fatal(err)
	}
	also, err := l.Begin(run) // two at once have one each
	if err != nil || notesIn(t, l) != 2 {
		t.Fatalf("%d notes, %v", notesIn(t, l), err)
	}
	also()
	run.Outcome, run.SnapshotID = OutcomeSuccess, "aa"
	if err := l.Append(run); err != nil {
		t.Fatal(err)
	}
	end()
	if runs := runsIn(t, l); len(runs) != 1 || runs[0].Interrupted || notesIn(t, l) != 0 {
		t.Errorf("%+v, and %d notes", runs, notesIn(t, l))
	}

	// The power goes between the two: the log is right, and the note is not.
	left := func(name, body string, age time.Duration) {
		t.Helper()
		path := filepath.Join(l.Running, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, time.Time{}, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(note{PID: 0x7ffffff1, Run: run})
	if err != nil {
		t.Fatal(err)
	}
	left("ended.json", string(body), 0)
	// Half a note says nothing, and one can be on its way to being whole.
	left("torn.json", string(body[:40]), time.Hour)
	left("new.json", "", 0)
	if runs := runsIn(t, l); len(runs) != 1 || runs[0].Interrupted || notesIn(t, l) != 1 {
		t.Errorf("%+v, and %d notes", runs, notesIn(t, l))
	}

	// And a log without a place for them does without.
	bare := &Log{Path: l.Path}
	if end, err := bare.Begin(run); err != nil || end == nil {
		t.Errorf("a log without notes: %v", err)
	}
	if err := bare.PickUp(); err != nil {
		t.Errorf("a log without notes: %v", err)
	}
	if err := begunIn(t.TempDir()).PickUp(); err != nil {
		t.Errorf("before the first note: %v", err)
	}
}

// What is on its way somewhere and not all there yet: of each folder, the last run
// that changed anything about it.
func TestWhatIsNotAllThereYet(t *testing.T) {
	base := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	run := func(hours int, source, repo string, r Run) Run {
		r.Started, r.SourceID, r.Repo = at(hours), source, repo
		if r.Action == "" {
			r.Action = ActionBackup
		}
		return r
	}
	var (
		cut    = Run{Outcome: OutcomeFailed, Unfinished: true}
		slept  = Run{Outcome: OutcomeFailed, Unfinished: true, Interrupted: true}
		moving = Run{Outcome: OutcomeCancelled, Unfinished: true, Action: ActionOffload}
		stored = Run{Outcome: OutcomeSuccess, SnapshotID: "aa"}
		partly = Run{Outcome: OutcomePartial, SnapshotID: "bb"}
		nobody = Run{Outcome: OutcomeFailed}
		noRoom = Run{Outcome: OutcomeFailed, NoRoom: true}
		pruned = Run{Outcome: OutcomeSuccess, Action: ActionPrune}
	)
	for name, tc := range map[string]struct {
		runs []Run
		want map[string]time.Time
	}{
		"all is there":                  {[]Run{run(1, "a", "r", stored), run(2, "b", "r", nobody), run(3, "c", "r", noRoom)}, nil},
		"one was cut off":               {[]Run{run(1, "a", "r", stored), run(2, "a", "r", cut)}, map[string]time.Time{"r": at(2)}},
		"by the PC sleeping":            {[]Run{run(2, "a", "r", slept)}, map[string]time.Time{"r": at(2)}},
		"and the next got nowhere":      {[]Run{run(1, "a", "r", cut), run(2, "a", "r", nobody)}, map[string]time.Time{"r": at(1)}},
		"and the next was cut off too":  {[]Run{run(1, "a", "r", cut), run(2, "a", "r", slept)}, map[string]time.Time{"r": at(2)}},
		"it was stored since":           {[]Run{run(1, "a", "r", cut), run(2, "a", "r", stored)}, nil},
		"most of it was":                {[]Run{run(1, "a", "r", cut), run(2, "a", "r", partly)}, nil},
		"there is no room for the rest": {[]Run{run(1, "a", "r", cut), run(2, "a", "r", noRoom)}, nil},
		"an archive was cut off":        {[]Run{run(1, "a", "r", moving)}, map[string]time.Time{"r": at(1)}},
		"and backed up instead":         {[]Run{run(1, "a", "r", moving), run(2, "a", "r", stored)}, nil},
		"another folder was stored":     {[]Run{run(1, "a", "r", cut), run(2, "b", "r", stored)}, map[string]time.Time{"r": at(1)}},
		"two are on their way":          {[]Run{run(1, "a", "r", cut), run(2, "b", "r", cut), run(3, "c", "s", cut)}, map[string]time.Time{"r": at(2), "s": at(3)}},
		"it was stored somewhere else":  {[]Run{run(1, "a", "r", cut), run(2, "a", "s", stored)}, map[string]time.Time{"r": at(1)}},
		"a cleanup is no backup":        {[]Run{run(1, "a", "r", cut), run(2, "repo:r", "r", pruned)}, map[string]time.Time{"r": at(1)}},
	} {
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		for _, r := range tc.runs {
			if err := l.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		got, err := l.LastUnfinished()
		if err != nil || !maps.EqualFunc(got, tc.want, time.Time.Equal) {
			t.Errorf("%s: %v, want %v (%v)", name, got, tc.want, err)
		}
	}
}
