package history

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The parse is reused while the file is unchanged, but a run appended since
// must show up at once, and a caller editing what it got back must not change
// what the next caller gets.
func TestRecentIsCachedButNeverStale(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 10, 17, 4, 0, 0, 0, time.UTC)
	if err := l.Append(Run{Started: t0, SourceID: "a", Outcome: OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	runs, _ := l.Recent(0)
	if len(runs) != 1 {
		t.Fatalf("got %d runs", len(runs))
	}
	runs[0].SourceID = "edited by a caller"

	if err := l.Append(Run{Started: t0.Add(time.Hour), SourceID: "b", Outcome: OutcomeFailed}); err != nil {
		t.Fatal(err)
	}
	runs, _ = l.Recent(0)
	if len(runs) != 2 || runs[0].SourceID != "b" || runs[1].SourceID != "a" {
		t.Errorf("after an append: %+v", runs)
	}
	if one, _ := l.Recent(1); len(one) != 1 || one[0].SourceID != "b" {
		t.Errorf("limit: %+v", one)
	}
}

// inOneGo is what a history says to somebody who reads all of it now.
func inOneGo(t *testing.T, l *Log) []Run {
	t.Helper()
	raw, err := os.ReadFile(l.Path)
	if err != nil {
		t.Fatal(err)
	}
	again := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	if err := os.WriteFile(again.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	runs, err := again.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// A line is added every few minutes on a PC with many folders, to a file that is never made
// shorter. Reading that line has to say the same as reading them all.
func TestOnlyWhatWasAddedIsRead(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(r Run) {
		t.Helper()
		r.Outcome = cmp.Or(r.Outcome, OutcomeSuccess)
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	torn := func(half string) {
		t.Helper()
		f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(half); err != nil {
			t.Fatal(err)
		}
	}
	same := func(when string) {
		t.Helper()
		got, err := l.Recent(0)
		if want := inOneGo(t, l); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s, piece by piece it says\n%+v, %v, and in one go\n%+v", when, got, err, want)
		}
	}
	for h := range 60 {
		at := t0.Add(time.Duration(h) * time.Hour)
		if h%20 == 0 {
			add(Run{Started: at, Action: ActionBackup, SourceID: "a", Repo: "nas", SnapshotID: fmt.Sprint("s", h/20), Files: int64(h + 1), BytesTotal: 100})
		}
		add(Run{Started: at, Action: ActionBackup, SourceID: "a", Repo: "nas", SnapshotID: fmt.Sprint("s", h/20), Unchanged: true})
		if h%25 == 24 { // it took a day, and is written down when it is done
			add(Run{Started: at.Add(-24 * time.Hour), Duration: 24 * time.Hour, Action: ActionBackup, SourceID: "b", Repo: "usb", SnapshotID: fmt.Sprint("b", h)})
		}
		if h%30 == 29 {
			add(Run{Started: at.Add(time.Minute), Action: ActionCheck, SourceID: RepoID("nas"), Repo: "nas", Part: 1 + h/30, Damaged: h > 30, Outcome: OutcomeFailed})
		}
		same(fmt.Sprintf("after %d hours", h))
	}
	if stand, err := l.Standings(); err != nil || stand.In("a", "nas").Good.Files != 41 {
		t.Errorf("a stands at %+v, %v", stand.In("a", "nas"), err)
	}
	if damaged, err := l.LastDamaged(); err != nil || len(damaged) != 1 {
		t.Errorf("damaged are %v, %v", damaged, err)
	}

	// Where a crash left half a line, or all of one but its end, what comes next is read right.
	for _, half := range []string{
		`{"started":"2026-02-01T05:00:00Z","dura`,
		`{"started":"2026-02-01T05:00:00Z","duration":0,"action":"backup","sourceId":"whole","repo":"nas","outcome":"success"}`,
		"\n",
	} {
		torn(half)
		same("after a crash")
		add(Run{Started: t0.AddDate(0, 1, 0), Action: ActionBackup, SourceID: "a", Repo: "nas", SnapshotID: "s9"})
		same("once more was written")
		add(Run{Started: t0.AddDate(0, 1, 0), Action: ActionBackup, SourceID: "a", Repo: "usb", SnapshotID: "s9", Unchanged: true})
		same("and more again")
	}

	// What was read once is not read again: a line that somebody spoils is still known.
	before, err := l.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(l.Path)
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.IndexByte(raw, '\n')
	if err := os.WriteFile(l.Path, append(bytes.Repeat([]byte("-"), first), raw[first:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	add(Run{Started: t0.AddDate(1, 0, 0), Action: ActionBackup, SourceID: "last", Repo: "nas"})
	if after, err := l.Recent(0); err != nil || len(after) != len(before)+1 || after[0].SourceID != "last" || !reflect.DeepEqual(after[1:], before) {
		t.Errorf("of %d runs and one more it knows %d, %v", len(before), len(after), err)
	}
}

// The file is another one after somebody put back an older one, or the one of another PC, and
// what was known of the one before says nothing about it.
func TestAnotherHistoryInItsPlace(t *testing.T) {
	t0 := time.Date(2026, 10, 17, 4, 0, 0, 0, time.UTC)
	of := func(source string, runs int) []byte {
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		for i := range runs {
			if err := l.Append(Run{Started: t0.Add(time.Duration(i) * time.Hour), SourceID: source, Outcome: OutcomeSuccess}); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := os.ReadFile(l.Path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, runs := range []int{2, 4, 9} { // shorter, as long, and longer
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		if err := os.WriteFile(l.Path, of("mine", 4), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := l.Recent(0); err != nil || len(got) != 4 {
			t.Fatalf("it says %+v, %v", got, err)
		}
		if err := os.WriteFile(l.Path, of("your", runs), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(l.Path, time.Time{}, t0); err != nil {
			t.Fatal(err)
		}
		got, err := l.Recent(0)
		if err != nil || len(got) != runs || slices.ContainsFunc(got, func(r Run) bool { return r.SourceID != "your" }) {
			t.Errorf("of the other one with %d runs it says %+v, %v", runs, got, err)
		}
	}
}

// Twenty-four hourly "unchanged" checks are one row, but a real backup between
// them breaks the streak, and other sources are untouched.
func TestQuietFoldsUnchangedStreaks(t *testing.T) {
	t0 := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	runs := []Run{ // newest first
		{Started: at(9), Action: ActionBackup, SourceID: "a", Unchanged: true},
		{Started: at(8), Action: ActionBackup, SourceID: "a", Unchanged: true},
		{Started: at(8), Action: ActionBackup, SourceID: "b"},
		{Started: at(7), Action: ActionBackup, SourceID: "a", Unchanged: true},
		{Started: at(6), Action: ActionBackup, SourceID: "a"},
		{Started: at(5), Action: ActionBackup, SourceID: "a", Unchanged: true},
		{Started: at(4), Action: ActionCheck},
	}
	// The same folder in two storages is two streaks: one of them ends without the other.
	inTwo := []Run{
		{Started: at(9), Action: ActionBackup, SourceID: "a", Repo: "nas", Unchanged: true},
		{Started: at(8), Action: ActionBackup, SourceID: "a", Repo: "usb"},
		{Started: at(7), Action: ActionBackup, SourceID: "a", Repo: "nas", Unchanged: true},
		{Started: at(6), Action: ActionBackup, SourceID: "a", Repo: "usb", Unchanged: true},
		{Started: at(5), Action: ActionBackup, SourceID: "a", Repo: "nas"},
	}
	if got := Quiet(inTwo, 0); len(got) != 4 || got[1].Repo != "usb" || got[2].Repo != "usb" || got[3].Repo != "nas" {
		t.Errorf("of two storages it kept %+v", got)
	}
	got := Quiet(runs, 0)
	var hours []int
	for _, r := range got {
		hours = append(hours, int(r.Started.Sub(t0).Hours()))
	}
	if fmt.Sprint(hours) != "[9 8 6 5 4]" {
		t.Errorf("kept hours %v", hours)
	}
	if len(Quiet(runs, 2)) != 2 {
		t.Error("limit ignored")
	}
}

// The check of large storage makes way for a backup after each piece that it has read. That is
// one check, and one row.
func TestQuietKeepsOneRowOfACheckInPieces(t *testing.T) {
	t0 := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	check := func(hour int, repo string, r Run) Run {
		r.Started, r.Action, r.Repo, r.Pieces = t0.Add(time.Duration(hour)*time.Hour), ActionCheck, repo, 8
		return r
	}
	cut := func(part, read int) Run { return Run{Part: part, Read: read, Interrupted: true} }
	var kept []int
	for _, r := range Quiet([]Run{ // newest first
		check(12, "nas", cut(4, 1)), // the last there is of this one
		check(11, "nas", Run{Part: 3, Outcome: OutcomeSuccess}),
		check(10, "usb", Run{Part: 5, Outcome: OutcomeSuccess}),
		{Started: t0.Add(9 * time.Hour), Action: ActionBackup, SourceID: "a", Repo: "nas"},
		check(8, "nas", cut(3, 6)),
		check(7, "nas", Run{Part: 3, Read: 4, Outcome: OutcomeFailed}), // which has something to say
		check(6, "nas", cut(3, 2)),
		check(5, "usb", cut(7, 2)), // another part than the one after it
		check(4, "nas", cut(3, 0)), // nothing came of it
	}, 0) {
		kept = append(kept, int(r.Started.Sub(t0).Hours()))
	}
	if fmt.Sprint(kept) != "[12 11 10 9 7 5 4]" {
		t.Errorf("kept hours %v", kept)
	}
}

// Large storage takes a check longer than somebody has their PC on. The next one goes on where
// the last one stopped, as long as nothing was found to be wrong with that part since.
func TestACheckGoesOnWhereItWasCutOff(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	defer func() { clock = time.Now }()
	check := func(daysAgo int, r Run) Run {
		r.Started, r.Action, r.Repo = now.AddDate(0, 0, -daysAgo), ActionCheck, "nas"
		return r
	}
	quit := Run{Part: 3, Read: 2, Pieces: 8, Outcome: OutcomeCancelled, Interrupted: true}
	stopped, failed := quit, quit
	stopped.Interrupted = false
	failed.Interrupted, failed.Outcome = false, OutcomeFailed
	another := Run{Part: 5, Outcome: OutcomeSuccess}
	for name, c := range map[string]struct {
		runs []Run // the oldest first
		read int   // that the next check of part 3 need not read again, or -1
		half bool  // and that it is due by itself
	}{
		"nothing yet":                             {nil, -1, false},
		"Spareshelf quit in the middle":           {[]Run{check(1, quit)}, 2, true},
		"somebody stopped it":                     {[]Run{check(1, stopped)}, 2, false},
		"the connection broke off":                {[]Run{check(1, failed)}, 2, false},
		"that was a long time ago":                {[]Run{check(40, quit)}, -1, false},
		"then it was read to the end":             {[]Run{check(2, quit), check(1, Run{Part: 3, Outcome: OutcomeSuccess})}, -1, false},
		"then all of it was":                      {[]Run{check(2, quit), check(1, Run{Whole: true, Outcome: OutcomeSuccess})}, -1, false},
		"then another part was read":              {[]Run{check(2, quit), check(1, another)}, 2, false},
		"then a restore came upon damage":         {[]Run{check(2, quit), check(1, Run{Part: 3, Damaged: true, Outcome: OutcomeFailed})}, -1, false},
		"there, and in another part first":        {[]Run{check(2, quit), check(1, Run{Part: 1, Also: []int{3}, Damaged: true, Outcome: OutcomeFailed})}, -1, false},
		"then it was cut off further on":          {[]Run{check(2, quit), check(1, Run{Part: 3, Read: 5, Pieces: 8, Interrupted: true})}, 5, true},
		"then it did not get anywhere":            {[]Run{check(2, quit), check(1, Run{Part: 3, Pieces: 8, Interrupted: true})}, 0, false},
		"then one could not even begin":           {[]Run{check(2, quit), check(1, Run{Part: 3, Outcome: OutcomeFailed})}, 2, false},
		"then what holds it together was damaged": {[]Run{check(2, quit), check(1, Run{Damaged: true, Outcome: OutcomeFailed})}, -1, false},
		"that, and a part as well":                {[]Run{check(2, quit), check(1, Run{Part: 5, Also: []int{0}, Damaged: true, Outcome: OutcomeFailed})}, -1, false},
		"a check that isn't read in pieces":       {[]Run{check(1, Run{Part: 3, Interrupted: true})}, -1, false},
		"while the clock was a year ahead":        {[]Run{check(1, quit), check(-365, Run{Part: 3, Outcome: OutcomeSuccess})}, 2, true},
	} {
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		for _, r := range c.runs {
			if err := l.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		last, ok, err := l.CutOffCheck("nas", 3)
		if err != nil {
			t.Fatal(err)
		}
		if ok != (c.read >= 0) || ok && (last.Read != c.read || last.Pieces != 8) {
			t.Errorf("%s: it goes on from %+v (%v), want %d", name, last, ok, c.read)
		}
		half, err := l.HalfChecked()
		if err != nil {
			t.Fatal(err)
		}
		if _, is := half["nas"]; is != c.half {
			t.Errorf("%s: due by itself: %v", name, is)
		}
	}
}

// The last check that ended on its own says how the storage is. One that somebody stopped, or
// that came upon it locked, says nothing, and what was known before still holds.
func TestTheLastCheckThatSaysSomething(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for day, c := range []struct {
		run  Run
		want int // the day of the check that counts then, or -1
	}{
		{Run{Outcome: OutcomeCancelled}, -1},
		{Run{Outcome: OutcomeSuccess, Action: ActionPrune}, -1},
		{Run{Outcome: OutcomeSuccess}, 2},
		{Run{Outcome: OutcomeCancelled}, 2},
		{Run{Outcome: OutcomeSkipped}, 2},
		{Run{Outcome: OutcomeFailed, Interrupted: true}, 2},
		{Run{Outcome: OutcomeFailed}, 6},
		{Run{Outcome: OutcomeSuccess, Repo: "another"}, 6},
	} {
		c.run.Started, c.run.Action, c.run.Repo = t0.AddDate(0, 0, day), cmp.Or(c.run.Action, ActionCheck), cmp.Or(c.run.Repo, "nas")
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		last, err := l.LastCheck()
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := last["nas"]; ok != (c.want >= 0) || ok && !got.Started.Equal(t0.AddDate(0, 0, c.want)) {
			t.Errorf("after day %d, %+v: %+v (%v)", day, c.run, got, ok)
		}
	}
}

// How long it has been tried for counts from the last check that got to its end, whatever that
// found. Nothing is said of storage whose last one did.
func TestChecksInVain(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for day, c := range []struct {
		run               Run
		since, last, says string // the days
	}{
		{Run{Outcome: OutcomeSuccess, Action: ActionBackup}, "", "", ""},
		{Run{Outcome: OutcomeFailed, ErrorMessage: "no answer"}, "1", "none", "no answer"},
		{Run{Outcome: OutcomeCancelled, Interrupted: true, ErrorMessage: "off"}, "1", "none", "off"},
		{Run{Outcome: OutcomeSuccess, Repo: "another"}, "1", "none", "off"},
		{Run{Outcome: OutcomeSuccess}, "", "", ""},
		{Run{Outcome: OutcomeSkipped, ErrorMessage: "locked"}, "5", "4", "locked"},
		{Run{Outcome: OutcomeSuccess, Action: ActionPrune}, "5", "4", "locked"},
		{Run{Outcome: OutcomeCancelled, ErrorMessage: "cancelled"}, "5", "4", "cancelled"},
		{Run{Outcome: OutcomeFailed, Damaged: true}, "", "", ""},
		{Run{Outcome: OutcomeFailed}, "9", "8", ""},
	} {
		c.run.Started, c.run.Action, c.run.Repo = t0.AddDate(0, 0, day), cmp.Or(c.run.Action, ActionCheck), cmp.Or(c.run.Repo, "nas")
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		vain, err := l.CheckedInVain()
		if err != nil {
			t.Fatal(err)
		}
		on := func(at time.Time) string {
			if at.IsZero() {
				return "none"
			}
			return fmt.Sprint(at.Sub(t0).Hours() / 24)
		}
		var since, last, says string
		if v, ok := vain["nas"]; ok {
			since, last, says = on(v.Since), on(v.Last), v.Why
		}
		if since != c.since || last != c.last || says != c.says {
			t.Errorf("after day %d, %+v: since %q, after %q, %q, want %q, %q, %q", day, c.run, since, last, says, c.since, c.last, c.says)
		}
	}
}

// Most runs of most folders find nothing changed, and none of those has a size of its own.
// Whoever wants to know how large a folder is asks the newest.
func TestAnUnchangedRunIsAsLargeAsItsBackup(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	at := func(h int) time.Time { return time.Date(2026, 10, 17, h, 0, 0, 0, time.UTC) }
	for _, r := range []Run{
		{Started: at(1), Action: ActionBackup, Repo: "nas", SnapshotID: "n1", Files: 3, BytesTotal: 900, BytesStored: 700},
		{Started: at(1), Action: ActionBackup, Repo: "usb", SnapshotID: "u1", Files: 2, BytesTotal: 800},
		{Started: at(2), Action: ActionBackup, Repo: "nas", SnapshotID: "n1", Unchanged: true},
		{Started: at(3), Action: ActionBackup, Repo: "usb", SnapshotID: "u1", Unchanged: true},
		// How much came back of one says nothing about how much there is of it.
		{Started: at(4), Action: ActionRestore, Repo: "nas", SnapshotID: "n1", Files: 1, BytesTotal: 5},
		{Started: at(5), Action: ActionBackup, Repo: "nas", SnapshotID: "n1", Unchanged: true},
		{Started: at(5), Action: ActionBackup, Repo: "box", SnapshotID: "not on record", Unchanged: true},
	} {
		r.SourceID, r.Outcome = "a", OutcomeSuccess
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	stand, err := l.Standings()
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{"nas": "3 files, 900", "usb": "2 files, 800", "box": "0 files, 0"} {
		r := stand.In("a", repo).Good
		if got := fmt.Sprintf("%d files, %d", r.Files, r.BytesTotal); !r.Unchanged || got != want {
			t.Errorf("in %s it has %s, want %s: %+v", repo, got, want, r)
		}
		if r.BytesStored != 0 {
			t.Errorf("in %s it stored %d again", repo, r.BytesStored)
		}
	}
}

// A backup that the PC before this one made is this folder's all the same. But how it went is
// not on record, and this PC has not been there for as long as that.
func TestABackupThatWasFound(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	at := func(day int) time.Time { return time.Date(2026, 10, day, 4, 0, 0, 0, time.UTC) }
	for _, r := range []Run{
		{Started: at(3), Action: ActionBackup, SourceID: "a", Repo: "nas", SnapshotID: "old", BytesTotal: 900, Outcome: OutcomeSuccess, Found: at(20)},
		{Started: at(21), Action: ActionBackup, SourceID: "b", Repo: "nas", SnapshotID: "new", Outcome: OutcomeSuccess},
	} {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if stand, err := l.Standings(); err != nil || !stand.In("a", "nas").Good.Started.Equal(at(3)) || stand.In("a", "nas").Good.BytesTotal != 900 {
		t.Errorf("a stands at %+v, %v", stand.In("a", "nas"), err)
	}
	if made, err := l.Made(); err != nil || len(made) != 1 || made["new"] != OutcomeSuccess {
		t.Errorf("this PC is said to have made %v, %v", made, err)
	}
	if first, err := l.FirstByRepo(); err != nil || !first["nas"].Equal(at(20)) {
		t.Errorf("it has been using it since %v, %v", first, err)
	}
}

// A crash part-way through a write leaves half a line at the end of the file.
// The next record must still be read back, rather than being joined onto the
// fragment and lost with it — and a file already damaged that way, before
// Append started a fresh line, still gives up its whole record.
func TestATornLastLineCostsOnlyItself(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 10, 17, 4, 0, 0, 0, time.UTC)
	if err := l.Append(Run{Started: t0, SourceID: "a", Outcome: OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"started":"2026-10-17T05:00:00Z","dura`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if err := l.Append(Run{Started: t0.Add(2 * time.Hour), SourceID: "b", Outcome: OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	runs, err := l.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].SourceID != "b" || runs[1].SourceID != "a" {
		t.Errorf("after a torn line: %+v", runs)
	}
	raw, _ := os.ReadFile(l.Path)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if !strings.HasPrefix(lines[len(lines)-1], `{"started":"2026-10-17T06:00:00Z"`) {
		t.Errorf("the record after a torn line did not start a line of its own:\n%s", raw)
	}

	// The old behaviour's damage: a fragment with a whole record behind it.
	old := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	joined := `{"started":"2026-10-17T05:00:00Z","dura` +
		`{"started":"2026-10-17T06:00:00Z","duration":0,"action":"backup","sourceId":"c","outcome":"success","error":"{\"started\":1}"}` + "\n"
	if err := os.WriteFile(old.Path, []byte(joined), 0o600); err != nil {
		t.Fatal(err)
	}
	runs, err = old.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].SourceID != "c" {
		t.Errorf("a joined line: %+v", runs)
	}
}

// A monthly prune followed by more than a month of hourly backups is still
// the repository's last prune: upkeep decides from it, and losing sight of it
// had the prune run again early.
func TestLastByRepoSeesPastABusyMonth(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)
	runs := []Run{
		{Started: t0, Action: ActionPrune, Repo: "personal", Outcome: OutcomeSuccess},
		{Started: t0.Add(time.Minute), Action: ActionPrune, Repo: "work", Outcome: OutcomeFailed},
	}
	for h := 1; h <= 40*24; h++ {
		runs = append(runs, Run{Started: t0.Add(time.Duration(h) * time.Hour), Action: ActionBackup,
			SourceID: "s", Repo: "personal", Outcome: OutcomeSuccess})
	}
	var b strings.Builder
	for _, r := range runs {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(l.Path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := l.LastByRepo(ActionPrune)
	if err != nil {
		t.Fatal(err)
	}
	if !got["personal"].Started.Equal(t0) || got["work"].Outcome != OutcomeFailed || len(got) != 2 {
		t.Errorf("last prunes: %+v", got)
	}
}

// Damage stays known until a check finds the storage sound. One that could not look,
// or was stopped, does not make it so.
func TestDamageIsKnownUntilACheckFindsNone(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for day, c := range []struct {
		run  Run
		want int // the day of the damage that is known then, or -1
	}{
		{Run{Outcome: OutcomeSuccess}, -1},
		{Run{Outcome: OutcomeFailed, ErrorMessage: "nobody there"}, -1},
		{Run{Outcome: OutcomeFailed, Damaged: true}, 2},
		{Run{Outcome: OutcomeFailed, ErrorMessage: "nobody there"}, 2},
		{Run{Outcome: OutcomeCancelled}, 2},
		{Run{Outcome: OutcomeFailed, Damaged: true}, 5},
		{Run{Outcome: OutcomeSuccess, Action: ActionPrune}, 5},
		{Run{Outcome: OutcomeSuccess, Repo: "another"}, 5},
		{Run{Outcome: OutcomeSuccess}, -1},
	} {
		r := c.run
		r.Started = t0.AddDate(0, 0, day)
		r.Action, r.Repo = cmp.Or(r.Action, ActionCheck), cmp.Or(r.Repo, "drive")
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
		got, err := l.LastDamaged()
		if err != nil {
			t.Fatal(err)
		}
		d, known := got["drive"]
		if known != (c.want >= 0) || known && !d.Found.Equal(t0.AddDate(0, 0, c.want)) || len(got) > 1 {
			t.Errorf("after day %d, %+v: %v", day, c.run, got)
		}
	}
}

// A repair goes by the files that were found broken. In a part of which nobody noted any, it has
// to read everything back first.
func TestWhichFilesWereFoundBroken(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	// restic reads those with it that begin with 02, 0a, 12 and so on.
	const third, thirdToo, fifth = "02f8270d85", "0a11111111", "0422222222"
	for day, c := range []struct {
		run    Run
		broken []string
		unread []int
	}{
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 3}, nil, []int{3}}, // from before they were noted
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 3, Broken: []string{third}}, []string{third}, nil},
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 3, Broken: []string{thirdToo, third}}, []string{third, thirdToo}, nil},
		// A restore came upon these, and nobody can say of it that there are no more in that part.
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 5, Also: []int{6}, Broken: []string{fifth}},
			[]string{third, fifth, thirdToo}, []int{6}},
		{Run{Outcome: OutcomeFailed, Damaged: true}, []string{third, fifth, thirdToo}, []int{6}}, // the index is in no part
		{Run{Outcome: OutcomeSuccess, Part: 3}, []string{fifth}, []int{6}},
		// What was broken before it was sound counts for nothing when it is damaged again.
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 3}, []string{fifth}, []int{3, 6}},
	} {
		c.run.Started, c.run.Action, c.run.Repo = t0.AddDate(0, 0, day), ActionCheck, "drive"
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		all, err := l.LastDamaged()
		if err != nil {
			t.Fatal(err)
		}
		d := all["drive"]
		slices.Sort(d.Unread)
		if !slices.Equal(d.Broken, c.broken) || !slices.Equal(d.Unread, c.unread) {
			t.Errorf("after day %d: broken are %q and unread %v, want %q and %v", day, d.Broken, d.Unread, c.broken, c.unread)
		}
	}
}

func TestTheLastRepairThatGotToItsEnd(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	some := &Missing{Files: 2, Names: []string{"film.bin"}}
	for day, c := range []struct {
		run  Run
		want int // the day it was on, or -1
	}{
		{Run{Action: ActionRepair, Outcome: OutcomePartial, Lost: some}, 0},
		{Run{Action: ActionCheck, Outcome: OutcomeFailed, Damaged: true}, 0},
		// It may have taken more out, and nobody was told what was in that.
		{Run{Action: ActionRepair, Outcome: OutcomeFailed}, -1},
		{Run{Action: ActionRepair, Outcome: OutcomePartial, Lost: some}, 3},
		{Run{Action: ActionRepair, Outcome: OutcomeCancelled}, -1},
		{Run{Action: ActionCheck, Outcome: OutcomeSuccess}, -1},
	} {
		c.run.Started, c.run.Repo = t0.AddDate(0, 0, day), "drive"
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		last, err := l.LastRepair()
		got, any := last["drive"]
		if err != nil || any != (c.want >= 0) || any && (!got.Started.Equal(t0.AddDate(0, 0, c.want)) || got.Lost == nil || got.Lost.Files != 2) {
			t.Errorf("after day %d: %+v, %v", day, last, err)
		}
	}
}

// When the damage began tells whether a repair was about it.
func TestSinceWhenThereIsDamage(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for day, c := range []struct {
		run          Run
		since, named int // the days, or -1
	}{
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 3, Broken: []string{"02aa"}}, 0, 0},
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 5}, 0, 0},
		{Run{Outcome: OutcomeSuccess, Part: 3}, 0, 0},
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 6, Broken: []string{"05aa"}}, 0, 3},
		{Run{Outcome: OutcomeSuccess, Part: 5}, 0, 3},
		{Run{Outcome: OutcomeSuccess, Part: 6}, -1, -1},
		{Run{Outcome: OutcomeFailed, Damaged: true, Part: 1}, 6, 3},
	} {
		c.run.Started, c.run.Action, c.run.Repo = t0.AddDate(0, 0, day), ActionCheck, "drive"
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		all, err := l.LastDamaged()
		d, any := all["drive"]
		if err != nil || any != (c.since >= 0) || any && (!d.Since.Equal(t0.AddDate(0, 0, c.since)) || !d.Named.Equal(t0.AddDate(0, 0, c.named))) {
			t.Errorf("after day %d: %+v, %v", day, d, err)
		}
	}
}

// A check reads one part of the data. That there is no damage in it says nothing about the
// others, where a restore may have come upon some.
func TestDamageElsewhereIsNotForgotten(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	t0 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	ok := func(part int) Run { return Run{Outcome: OutcomeSuccess, Part: part} }
	bad := func(parts ...int) Run {
		return Run{Outcome: OutcomeFailed, Damaged: true, Part: parts[0], Also: parts[1:]}
	}
	for day, c := range []struct {
		run  Run
		want string // the parts with damage, the one to look at next first
	}{
		{bad(3, 5), "[3 5]"},
		{ok(1), "[3 5]"},
		{ok(3), "[5]"},
		{bad(5), "[5]"},
		{bad(2), "[5 2]"},
		{bad(5), "[2 5]"},
		{bad(0), "[2 5 0]"}, // something that is in none of them, such as the index
		{ok(7), "[2 5]"},
		{ok(0), "[2 5]"}, // the command line's, which looks at what holds it together and at no data
		{Run{Outcome: OutcomeSuccess, Whole: true}, ""},
		{bad(8), "[8]"},
		{Run{Outcome: OutcomeFailed, Part: 8}, "[8]"},
		{ok(8), ""},
	} {
		c.run.Started, c.run.Action, c.run.Repo = t0.AddDate(0, 0, day), ActionCheck, "drive"
		if err := l.Append(c.run); err != nil {
			t.Fatal(err)
		}
		all, err := l.LastDamaged()
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if d, known := all["drive"]; known {
			got = fmt.Sprint(d.Parts)
		}
		if got != c.want {
			t.Errorf("after day %d, %+v: damage in %s, want %s", day, c.run, got, c.want)
		}
	}

	sound, err := l.LastSound()
	if err != nil {
		t.Fatal(err)
	}
	// All of them were on day 9, and part 8 once more on day 12.
	if in := sound["drive"]; len(in) != Parts || !in[3].Equal(t0.AddDate(0, 0, 9)) || !in[8].Equal(t0.AddDate(0, 0, 12)) {
		t.Errorf("found sound: %v", sound)
	}
}

// What was found while the clock was ahead does not come after all that is found since. Where
// nothing else is known, it does count.
func TestDamageFoundWhileTheClockWasAhead(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	defer func() { clock = time.Now }()
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	for _, r := range []Run{
		{Started: now.AddDate(1, 0, 0), Repo: "mended", Outcome: OutcomeFailed, Damaged: true, Part: 2},
		{Started: now.Add(-time.Hour), Repo: "mended", Outcome: OutcomeSuccess, Part: 2},
		{Started: now.AddDate(1, 0, 0), Repo: "spoilt", Outcome: OutcomeSuccess, Part: 4},
		{Started: now.Add(-time.Hour), Repo: "spoilt", Outcome: OutcomeFailed, Damaged: true, Part: 4},
		{Started: now.AddDate(1, 0, 0), Repo: "new", Outcome: OutcomeFailed, Damaged: true, Part: 6},
	} {
		r.Action = ActionCheck
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.LastDamaged()
	if err != nil {
		t.Fatal(err)
	}
	if _, bad := got["mended"]; bad || len(got) != 2 || len(got["spoilt"].Parts) != 1 || len(got["new"].Parts) != 1 {
		t.Errorf("known to be damaged: %v", got)
	}
	if sound, err := l.LastSound(); err != nil || len(sound) != 1 || sound["mended"][2].IsZero() {
		t.Errorf("found sound: %v (%v)", sound, err)
	}
}

// A run recorded while the clock was a year ahead stays first in the history
// whatever runs after it. The last run is the newest one not in the future;
// the future one counts only where there is nothing else.
func TestARunDatedInTheFutureIsNotTheLastRun(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	defer func() { clock = time.Now }()

	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	for _, r := range []Run{
		{Started: now.Add(-48 * time.Hour), Action: ActionBackup, SourceID: "a", Repo: "r", Outcome: OutcomeSuccess},
		{Started: now.AddDate(1, 0, 0), Action: ActionBackup, SourceID: "a", Repo: "r", Outcome: OutcomeSuccess},
		{Started: now.Add(-time.Hour), Action: ActionBackup, SourceID: "a", Repo: "r", Outcome: OutcomeSuccess, Unchanged: true},
		{Started: now.AddDate(1, 0, 0), Action: ActionBackup, SourceID: "only", Outcome: OutcomeSuccess},
		{Started: now.AddDate(1, 0, 0), Action: ActionCheck, Repo: "r", Outcome: OutcomeSuccess},
		{Started: now.Add(-24 * time.Hour), Action: ActionCheck, Repo: "r", Outcome: OutcomeFailed},
		{Started: now.Add(5 * time.Minute), Action: ActionBackup, SourceID: "drift", Outcome: OutcomeSuccess},
	} {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	last, _ := l.LastBySource(ActionBackup)
	if !last["a"].Started.Equal(now.Add(-time.Hour)) {
		t.Errorf("a: last run %v, want an hour ago", last["a"].Started)
	}
	if last["only"].Started.IsZero() {
		t.Error("a source whose only run is in the future looks never run")
	}
	if !last["drift"].Started.Equal(now.Add(5 * time.Minute)) {
		t.Error("a run a few minutes ahead is drift and still counts")
	}
	checks, _ := l.LastByRepo(ActionCheck)
	if checks["r"].Outcome != OutcomeFailed {
		t.Errorf("last check %+v, want yesterday's failure", checks["r"])
	}
	stored, _ := l.LastStored()
	if at := stored.In("a", "r").Started; !at.Equal(now.Add(-48 * time.Hour)) {
		t.Errorf("a: last stored %v, want two days ago", at)
	}

	// Nor where the runs are of two places: one in the future is not the later of them.
	was, wrong := Run{Started: now.Add(-time.Hour)}, Run{Started: now.AddDate(1, 0, 0)}
	places := ByPlace{{"a", "r"}: was, {"a", ""}: wrong, {"b", "r"}: wrong, {"b", ""}: was, {"only", "r"}: wrong}
	for source, want := range map[string]Run{"a": was, "b": was, "only": wrong, "none": {}} {
		if got := places.In(source, "r"); !got.Started.Equal(want.Started) {
			t.Errorf("%s: the later of two is %v, want %v", source, got.Started, want.Started)
		}
	}
}

// The last good backup in the history may be one that someone deleted. Then the one
// before it counts, if that is still stored, and else none does.
func TestADeletedBackupDoesNotCount(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	defer func() { clock = time.Now }()
	at := func(ago time.Duration, r Run) Run { r.Started = now.Add(-ago); return r }
	backup := func(ago time.Duration, repo string) Run {
		return at(ago, Run{Action: ActionBackup, Repo: repo, Outcome: OutcomeSuccess})
	}
	failed := func(ago time.Duration, repo string) Run {
		return at(ago, Run{Action: ActionBackup, Repo: repo, Outcome: OutcomeFailed})
	}
	emptied := func(ago time.Duration, repo string) Run {
		return at(ago, Run{Action: ActionDelete, Repo: repo, Outcome: OutcomeSuccess, Emptied: true})
	}
	cutOff := func(ago time.Duration, repo string) Run {
		return at(ago, Run{Action: ActionDelete, Repo: repo, Outcome: OutcomeFailed})
	}
	takenBack := func(ago time.Duration, repo string) Run {
		return at(ago, Run{Action: ActionDelete, SourceID: RepoID(repo), Repo: repo, Outcome: OutcomeSuccess, Emptied: true})
	}
	const h = time.Hour
	type stands struct {
		last, good time.Duration // how long ago; 0 for none
		deleted    bool
	}
	never := stands{}
	for name, c := range map[string]struct {
		runs     []Run
		usb, nas stands
		good     time.Duration // the last one that is still there, wherever
		since    bool          // whether something may have been deleted since the newest run
	}{
		"nothing was deleted":                {[]Run{backup(3*h, "usb"), backup(h, "usb")}, stands{h, h, false}, never, h, false},
		"all of it was":                      {[]Run{backup(3*h, "usb"), backup(2*h, "usb"), emptied(h, "usb")}, stands{0, 0, true}, never, 0, true},
		"and it was backed up again":         {[]Run{backup(3*h, "usb"), emptied(2*h, "usb"), backup(h, "usb")}, stands{h, h, false}, never, h, false},
		"and the next backup failed":         {[]Run{backup(3*h, "usb"), emptied(2*h, "usb"), failed(h, "usb")}, stands{h, 0, true}, never, 0, false},
		"after a backup that failed":         {[]Run{backup(3*h, "usb"), failed(2*h, "usb"), emptied(h, "usb")}, stands{2 * h, 0, true}, never, 0, true},
		"other storage still has it":         {[]Run{backup(3*h, "usb"), backup(2*h, "nas"), emptied(h, "nas")}, stands{3 * h, 3 * h, false}, stands{0, 0, true}, 3 * h, true},
		"what other storage had":             {[]Run{backup(3*h, "usb"), backup(2*h, "nas"), emptied(h, "usb")}, stands{0, 0, true}, stands{2 * h, 2 * h, false}, 2 * h, false},
		"what each had":                      {[]Run{backup(4*h, "usb"), backup(3*h, "nas"), emptied(2*h, "usb"), emptied(h, "nas")}, stands{0, 0, true}, stands{0, 0, true}, 0, true},
		"one of the two fails":               {[]Run{backup(3*h, "usb"), backup(2*h, "nas"), failed(h, "usb")}, stands{h, 3 * h, false}, stands{2 * h, 2 * h, false}, 2 * h, false},
		"cut off, and something is left":     {[]Run{backup(3*h, "usb"), cutOff(h, "usb")}, stands{3 * h, 3 * h, false}, never, 3 * h, true},
		"never backed up":                    {[]Run{failed(h, "usb")}, stands{h, 0, false}, never, 0, false},
		"on a day that is still to come":     {[]Run{emptied(-48*h, "usb"), backup(h, "usb")}, stands{h, h, false}, never, h, false},
		"the storage was taken back":         {[]Run{backup(3*h, "usb"), backup(2*h, "usb"), takenBack(h, "usb")}, stands{0, 0, true}, never, 0, true},
		"and there is a new one":             {[]Run{backup(3*h, "usb"), takenBack(2*h, "usb"), backup(h, "usb")}, stands{h, h, false}, never, h, false},
		"another one was taken back":         {[]Run{backup(3*h, "usb"), backup(2*h, "nas"), takenBack(h, "nas")}, stands{3 * h, 3 * h, false}, stands{0, 0, true}, 3 * h, true},
		"before Spareshelf recorded as much": {[]Run{backup(3*h, "usb"), at(h, Run{Action: ActionDelete, Repo: "usb", Outcome: OutcomeSuccess})}, stands{3 * h, 3 * h, false}, never, 3 * h, true},
		// What ran before Spareshelf wrote down where may have been in either.
		"nobody knows where that was":   {[]Run{backup(3*h, ""), backup(2*h, "usb"), failed(h, "")}, stands{h, 2 * h, false}, stands{h, 3 * h, false}, 2 * h, false},
		"nor where it was deleted from": {[]Run{backup(4*h, ""), emptied(3*h, ""), backup(2*h, "usb")}, stands{2 * h, 2 * h, false}, stands{0, 0, true}, 2 * h, false},
	} {
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		other := backup(h/2, "usb")
		other.SourceID = "another folder"
		for _, r := range append(c.runs, other) {
			r.SourceID = cmp.Or(r.SourceID, "docs")
			if err := l.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		all, err := l.Standings()
		if err != nil {
			t.Fatal(err)
		}
		ago := func(r Run) time.Duration {
			if r.Started.IsZero() {
				return 0
			}
			return now.Sub(r.Started)
		}
		for repo, want := range map[string]stands{"usb": c.usb, "nas": c.nas} {
			st := all.In("docs", repo)
			if got := (stands{ago(st.Last), ago(st.Good), st.Deleted}); got != want {
				t.Errorf("%s: in %s it stands at %v, want %v", name, repo, got, want)
			}
		}
		left, deleted := all.Anywhere("docs")
		if got, gone := ago(left), c.good == 0 && (c.usb.deleted || c.nas.deleted); got != c.good || deleted != gone {
			t.Errorf("%s: the last one still there is from %v ago, all deleted: %v; want %v, %v", name, got, deleted, c.good, gone)
		}
		if st := all.In("another folder", "usb"); ago(st.Good) != h/2 || st.Deleted {
			t.Errorf("%s: another folder has %+v", name, st)
		}
		backups, err := l.LastBySource(ActionBackup)
		if err != nil {
			t.Fatal(err)
		}
		if since, err := l.DeletedSince(backups["docs"]); err != nil || since != c.since {
			t.Errorf("%s: deleted since its last backup: %v, %v; want %v", name, since, err, c.since)
		}
	}
}

// A deletion can leave older backups, and what is gone can be the doing of somebody else, which
// this PC only finds out. Then the last one that is still there counts, and the folder is not
// up to date just because its last backup went well.
func TestABackupThatTurnedOutToBeGone(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clock = func() time.Time { return now }
	defer func() { clock = time.Now }()
	const h = time.Hour
	backup := func(ago time.Duration, id string) Run {
		return Run{Started: now.Add(-ago), Action: ActionBackup, Outcome: OutcomeSuccess, SnapshotID: id}
	}
	failed := func(ago time.Duration) Run {
		return Run{Started: now.Add(-ago), Action: ActionBackup, Outcome: OutcomeFailed}
	}
	// Those from after left are gone, or all of them where that is 0.
	here := func(ago, left time.Duration) Run {
		d := Run{Started: now.Add(-ago), Action: ActionDelete, Outcome: OutcomeSuccess, Emptied: left == 0}
		if left != 0 {
			d.Left = now.Add(-left)
		}
		return d
	}
	elsewhere := func(ago, left time.Duration) Run {
		d := here(ago, left)
		d.Found = d.Started
		return d
	}
	found := func(ago, since time.Duration, id string) Run {
		r := backup(ago, id)
		r.Found = now.Add(-since)
		return r
	}
	// The storage is somewhere else now, and these did not come along.
	behind := func(ago, left time.Duration) Run {
		d := here(ago, left)
		d.LeftBehind = true
		return d
	}
	type stands struct {
		good, went        time.Duration // how long ago; 0 for none
		vanished, deleted bool
		last              time.Duration // the last run, as the scheduler hears of it
		gone              bool
	}
	for name, c := range map[string]struct {
		runs []Run
		want stands
	}{
		"nothing is gone": {[]Run{backup(3*h, "a"), backup(2*h, "b")}, stands{2 * h, 0, false, false, 2 * h, false}},

		"the last was deleted here":                {[]Run{backup(3*h, "a"), backup(2*h, "b"), here(h, 3*h)}, stands{3 * h, h, false, false, 2 * h, false}},
		"an older one was":                         {[]Run{backup(3*h, "a"), backup(2*h, "b"), here(h, 2*h)}, stands{2 * h, 0, false, false, 2 * h, false}},
		"all were, here":                           {[]Run{backup(3*h, "a"), backup(2*h, "b"), here(h, 0)}, stands{0, h, false, true, 2 * h, false}},
		"the last was deleted elsewhere":           {[]Run{backup(3*h, "a"), backup(2*h, "b"), elsewhere(h, 3*h)}, stands{3 * h, h, true, false, 2 * h, true}},
		"the last three were":                      {[]Run{backup(5*h, "a"), backup(4*h, "b"), backup(3*h, "c"), backup(2*h, "d"), elsewhere(h, 5*h)}, stands{5 * h, h, true, false, 2 * h, true}},
		"all were":                                 {[]Run{backup(3*h, "a"), backup(2*h, "b"), elsewhere(h, 0)}, stands{0, h, true, true, 2 * h, true}},
		"one after the other":                      {[]Run{backup(5*h, "a"), backup(4*h, "b"), elsewhere(3*h, 5*h), elsewhere(2*h, 0)}, stands{0, 2 * h, true, true, 4 * h, true}},
		"and it was backed up again":               {[]Run{backup(3*h, "a"), elsewhere(2*h, 0), backup(h, "b")}, stands{h, 0, false, false, h, false}},
		"and the next backup failed":               {[]Run{backup(4*h, "a"), backup(3*h, "b"), elsewhere(2*h, 4*h), failed(h)}, stands{4 * h, 2 * h, true, false, h, false}},
		"and then what is left was, here":          {[]Run{backup(5*h, "a"), backup(4*h, "b"), elsewhere(3*h, 5*h), here(2*h, 0)}, stands{0, 2 * h, false, true, 4 * h, true}},
		"and then an older one was, here":          {[]Run{backup(5*h, "a"), backup(4*h, "b"), elsewhere(3*h, 5*h), here(2*h, 5*h)}, stands{5 * h, 3 * h, true, false, 4 * h, true}},
		"and is there again":                       {[]Run{backup(4*h, "a"), elsewhere(3*h, 0), found(4*h-1, 2*h, "a")}, stands{4*h - 1, 0, false, false, 4*h - 1, false}},
		"which nothing had changed since":          {[]Run{backup(5*h, "a"), backup(4*h, "a"), elsewhere(3*h, 0), found(5*h-1, 2*h, "a")}, stands{4 * h, 0, false, false, 4 * h, false}},
		"and gone once more":                       {[]Run{backup(4*h, "a"), elsewhere(3*h, 0), found(4*h-1, 2*h, "a"), elsewhere(h, 0)}, stands{0, h, true, true, 4*h - 1, true}},
		"but an older one is there again":          {[]Run{backup(5*h, "a"), backup(4*h, "b"), elsewhere(3*h, 0), found(5*h-1, 2*h, "a")}, stands{5*h - 1, 3 * h, true, false, 4 * h, true}},
		"but there is one that nobody knew of":     {[]Run{backup(3*h, "a"), elsewhere(2*h, 4*h), found(4*h, 2*h, "x")}, stands{4 * h, 2 * h, true, false, 3 * h, true}},
		"and that one went as well":                {[]Run{backup(3*h, "a"), elsewhere(2*h, 4*h), found(4*h, 2*h, "x"), elsewhere(h, 0)}, stands{0, h, true, true, 3 * h, true}},
		"on a day that the clock was not right on": {[]Run{backup(2*h, "a"), elsewhere(-48*h, 0)}, stands{2 * h, 0, false, false, 2 * h, false}},

		"the last was left behind":              {[]Run{backup(3*h, "a"), backup(2*h, "b"), behind(h, 3*h)}, stands{3 * h, h, false, false, 2 * h, true}},
		"all were left behind":                  {[]Run{backup(3*h, "a"), backup(2*h, "b"), behind(h, 0)}, stands{0, h, false, true, 2 * h, true}},
		"left behind, and backed up again":      {[]Run{backup(3*h, "a"), behind(2*h, 0), backup(h, "b")}, stands{h, 0, false, false, h, false}},
		"left behind, and copied after it":      {[]Run{backup(4*h, "a"), behind(3*h, 0), found(4*h-1, 2*h, "a")}, stands{4*h - 1, 0, false, false, 4*h - 1, false}},
		"left behind, and then gone from there": {[]Run{backup(5*h, "a"), backup(4*h, "b"), behind(3*h, 5*h), elsewhere(2*h, 0)}, stands{0, 2 * h, true, true, 4 * h, true}},
	} {
		l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
		other := backup(6*h, "z")
		other.SourceID = "another folder"
		for _, r := range append(c.runs, other) {
			r.SourceID, r.Repo = cmp.Or(r.SourceID, "docs"), "nas"
			if err := l.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		all, err := l.Standings()
		if err != nil {
			t.Fatal(err)
		}
		last, err := l.LastByPlace(ActionBackup)
		if err != nil {
			t.Fatal(err)
		}
		ago := func(r Run) time.Duration {
			if r.Started.IsZero() {
				return 0
			}
			return now.Sub(r.Started)
		}
		st, run := all.In("docs", "nas"), last.In("docs", "nas")
		if got := (stands{ago(st.Good), ago(st.Went), st.Vanished(), st.Deleted, ago(run), run.Gone}); got != c.want {
			t.Errorf("%s: it stands at %+v, want %+v", name, got, c.want)
		}
		if st := all.In("another folder", "nas"); ago(st.Good) != 6*h || !st.Went.Started.IsZero() || last.In("another folder", "nas").Gone {
			t.Errorf("%s: another folder has %+v", name, st)
		}
	}
}

// A folder that goes to two storages has a last run in each. The one in the drive was
// taken for the one on the server, which then never got what had changed.
func TestEachPlaceHasALastRunOfItsOwn(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	base := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return base.Add(time.Duration(h) * time.Hour) }
	for _, r := range []Run{
		{Started: at(1), Repo: "server", Outcome: OutcomeSuccess},
		{Started: at(2), Repo: "drive", Outcome: OutcomeSuccess},
		{Started: at(3), Repo: "server", Outcome: OutcomeSuccess, Unchanged: true},
		{Started: at(4), Repo: "drive", Outcome: OutcomeFailed},
		{Started: at(5), Repo: "drive", Outcome: OutcomeCancelled},
		{Started: at(6), Repo: "server", Outcome: OutcomeCancelled, Interrupted: true},
		{Started: at(7), Repo: "server", Outcome: OutcomeSuccess, Action: ActionOffload},
	} {
		r.SourceID, r.Action = "docs", cmp.Or(r.Action, ActionBackup)
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		ask           func() (ByPlace, error)
		server, drive int
	}{
		"any":     {func() (ByPlace, error) { return l.LastByPlace(ActionBackup) }, 3, 5},
		"settled": {func() (ByPlace, error) { return l.LastSettledByPlace(ActionBackup) }, 3, 4},
		"stored":  {l.LastStored, 1, 2},
	} {
		got, err := c.ask()
		if err != nil {
			t.Fatal(err)
		}
		if s, d := got.In("docs", "server"), got.In("docs", "drive"); !s.Started.Equal(at(c.server)) || !d.Started.Equal(at(c.drive)) {
			t.Errorf("%s: the last are %v and %v", name, s.Started, d.Started)
		}
		if other := got.In("docs", "nas"); !other.Started.IsZero() || !got.Anywhere("docs") || got.Anywhere("nothing") {
			t.Errorf("%s: %+v in storage it never went to", name, other)
		}
	}
	if last, err := l.LastBySource(ActionBackup); err != nil || !last["docs"].Started.Equal(at(5)) {
		t.Errorf("the last one anywhere is %v, %v", last["docs"].Started, err)
	}
}

// A cleanup asks which of the stored backups this PC made, and how each went.
// Only a run that made one says so: a restore names the backup it read, and a
// check that found nothing new the one from before.
func TestTheLogSaysWhichBackupsThisPCMade(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	if made, err := l.Made(); err != nil || made == nil || len(made) != 0 {
		t.Errorf("with no log yet: %v, %v", made, err)
	}
	if first, err := l.FirstByRepo(); err != nil || len(first) != 0 {
		t.Errorf("with no log yet, storage was first used at %v, %v", first, err)
	}
	base := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for i, r := range []Run{
		{Action: ActionBackup, Outcome: OutcomeFailed}, // before there was any storage
		{Action: ActionBackup, SnapshotID: "whole", Outcome: OutcomeSuccess, Repo: "nas"},
		{Action: ActionBackup, SnapshotID: "partial", Outcome: OutcomePartial, Repo: "usb"},
		{Action: ActionBackup, SnapshotID: "whole", Outcome: OutcomeSuccess, Unchanged: true, Repo: "nas"},
		{Action: ActionBackup, SnapshotID: "another PC's", Outcome: OutcomeSuccess, Unchanged: true},
		{Action: ActionOffload, SnapshotID: "archive", Outcome: OutcomeSuccess},
		{Action: ActionBackup, SnapshotID: "nothing in it", Outcome: OutcomeFailed},
		{Action: ActionBackup, Outcome: OutcomeFailed},
		{Action: ActionRestore, SnapshotID: "from the old PC", Outcome: OutcomeSuccess},
	} {
		r.Started = base.Add(time.Duration(i) * time.Hour)
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	made, err := l.Made()
	want := map[string]Outcome{"whole": OutcomeSuccess, "partial": OutcomePartial, "archive": OutcomeSuccess, "nothing in it": OutcomeFailed}
	if err != nil || !maps.Equal(made, want) {
		t.Errorf("made %v, %v; want %v", made, err, want)
	}
	first, err := l.FirstByRepo()
	if err != nil || len(first) != 2 || !first["nas"].Equal(base.Add(time.Hour)) || !first["usb"].Equal(base.Add(2*time.Hour)) {
		t.Errorf("storage was first used at %v, %v; want an hour after %v for nas and two for usb", first, err, base)
	}

	// One that cannot be read is not one that says nothing was made here.
	bad := &Log{Path: t.TempDir()}
	if made, err := bad.Made(); err == nil {
		t.Errorf("a log that cannot be read says %v", made)
	}
	if first, err := bad.FirstByRepo(); err == nil {
		t.Errorf("a log that cannot be read says storage was first used at %v", first)
	}
}

// A run cut off by quitting or sleep is neither done nor failed: whichever
// way it is asked, the run before it is the one that counts.
func TestInterruptedRunsAreSkipped(t *testing.T) {
	l := &Log{Path: filepath.Join(t.TempDir(), "history.jsonl")}
	base := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for _, r := range []Run{
		{Started: base, Action: ActionBackup, SourceID: "s", Outcome: OutcomeSuccess},
		{Started: base.Add(time.Hour), Action: ActionBackup, SourceID: "s", Outcome: OutcomeCancelled, Interrupted: true},
		{Started: base, Action: ActionCheck, Repo: "r", Outcome: OutcomeSuccess},
		{Started: base.Add(time.Hour), Action: ActionCheck, Repo: "r", Outcome: OutcomeFailed, Interrupted: true},
	} {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	last, err := l.LastBySource(ActionBackup)
	if err != nil {
		t.Fatal(err)
	}
	if got := last["s"]; !got.Started.Equal(base) || got.Interrupted {
		t.Errorf("LastBySource = %+v, want the run before the interrupted one", got)
	}
	checks, err := l.LastByRepo(ActionCheck)
	if err != nil {
		t.Fatal(err)
	}
	if got := checks["r"]; got.Outcome != OutcomeSuccess {
		t.Errorf("LastByRepo = %+v, want the check before the interrupted one", got)
	}
}
