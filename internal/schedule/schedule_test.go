package schedule

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		kind Kind
	}{
		{"", Manual},
		{"manual", Manual},
		{"1h", Every},
		{"30m", Every},
		{"04:00", Daily},
		{"4:5", Daily},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", c.in, err)
			continue
		}
		if got.Kind != c.kind {
			t.Errorf("Parse(%q) kind = %v, want %v", c.in, got.Kind, c.kind)
		}
	}

	for _, s := range []string{"24:00", "04:60", "-1:00", "aa:bb", "banana", "1x"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) accepted an invalid schedule", s)
		}
	}
}

// Below the floor the machine spends its time walking trees for no benefit.
func TestParseRejectsIntervalsBelowTheFloor(t *testing.T) {
	if _, err := Parse("1m"); err == nil {
		t.Error("want 1m rejected")
	}
	if _, err := Parse("5m"); err != nil {
		t.Errorf("want 5m accepted, got %v", err)
	}
}

// "90m" and "01:30" are the same length of time and must not be confused.
func TestColonDistinguishesTimeOfDayFromInterval(t *testing.T) {
	iv, err := Parse("90m")
	if err != nil || iv.Kind != Every || iv.Interval != 90*time.Minute {
		t.Fatalf("Parse(90m) = %+v, %v", iv, err)
	}
	d, err := Parse("01:30")
	if err != nil || d.Kind != Daily || d.Hour != 1 || d.Minute != 30 {
		t.Fatalf("Parse(01:30) = %+v, %v", d, err)
	}
}

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"":      "manual",
		"1h":    "hourly",
		"6h":    "every 6 hours",
		"30m":   "every 30 min",
		"04:00": "daily at 04:00",
	}
	for in, want := range cases {
		if got := Describe(in); got != want {
			t.Errorf("Describe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIntervalDueOnceElapsed(t *testing.T) {
	st := State{LastRun: at("2026-09-17 09:00"), LastOK: true}
	if d := Due("1h", st, at("2026-09-17 09:30")); d.Due {
		t.Errorf("not due after 30 min of an hourly schedule: %q", d.Reason)
	}
	if d := Due("1h", st, at("2026-09-17 10:00")); !d.Due {
		t.Errorf("want due after an hour, got %q", d.Reason)
	}
}

// The case the whole design exists for: the machine was asleep and wakes long
// after the schedule came round. A timer-based scheduler misses this entirely.
func TestDueAfterMissedRunWhileAsleep(t *testing.T) {
	daily := State{LastRun: at("2026-09-16 04:00"), LastOK: true}
	if d := Due("04:00", daily, at("2026-09-17 09:00")); !d.Due {
		t.Fatalf("daily: a run missed overnight should be due, got %q", d.Reason)
	}
	hourly := State{LastRun: at("2026-09-16 22:00"), LastOK: true}
	if d := Due("1h", hourly, at("2026-09-17 09:00")); !d.Due {
		t.Fatalf("hourly: should be due after a night asleep, got %q", d.Reason)
	}
}

// And it must fire once, not on every poll.
func TestNotDueAgainAfterRunning(t *testing.T) {
	st := State{LastRun: at("2026-09-17 09:00"), LastOK: true}
	for _, sched := range []string{"1h", "04:00"} {
		if d := Due(sched, st, at("2026-09-17 09:01")); d.Due {
			t.Errorf("%s: should not be due one minute after running: %q", sched, d.Reason)
		}
	}
	if d := Due("04:00", st, at("2026-09-17 23:59")); d.Due {
		t.Errorf("daily should not fire twice in one day: %q", d.Reason)
	}
}

// A week powered off is still one run, not a hundred and sixty-eight.
func TestLongOutageFiresOnce(t *testing.T) {
	st := State{LastRun: at("2026-09-10 04:00"), LastOK: true}
	if d := Due("1h", st, at("2026-09-17 09:00")); !d.Due {
		t.Fatalf("want due after a week off, got %q", d.Reason)
	}
	after := State{LastRun: at("2026-09-17 09:00"), LastOK: true}
	if d := Due("1h", after, at("2026-09-17 09:05")); d.Due {
		t.Errorf("want a single catch-up run, got another: %q", d.Reason)
	}
}

func TestNeverRunIsDueImmediately(t *testing.T) {
	for _, sched := range []string{"1h", "04:00"} {
		d := Due(sched, State{}, at("2026-09-17 13:00"))
		if !d.Due || d.Reason != "never backed up" {
			t.Errorf("%s: got due=%v reason=%q", sched, d.Due, d.Reason)
		}
	}
}

func TestManualIsNeverDue(t *testing.T) {
	for _, sched := range []string{"", "manual"} {
		if d := Due(sched, State{}, at("2026-09-17 13:00")); d.Due {
			t.Errorf("%q must never fire on its own: %q", sched, d.Reason)
		}
	}
}

func TestFailedRunRetriesAfterBackoffNotImmediately(t *testing.T) {
	failed := State{LastRun: at("2026-09-17 04:00"), LastOK: false}
	if d := Due("04:00", failed, at("2026-09-17 04:10")); d.Due {
		t.Errorf("a failure should back off, not retry straight away: %q", d.Reason)
	}
	if d := Due("04:00", failed, at("2026-09-17 04:31")); !d.Due {
		t.Errorf("want a retry after the backoff, got %q", d.Reason)
	}
}

// The backoff must not make an hourly source wait longer than its own interval
// would have.
func TestFailedHourlyRetriesAtTheBackoffNotTheHour(t *testing.T) {
	failed := State{LastRun: at("2026-09-17 09:00"), LastOK: false}
	if d := Due("1h", failed, at("2026-09-17 09:31")); !d.Due {
		t.Errorf("want a retry 31 minutes after a failure, got %q", d.Reason)
	}
}

func TestNextIsAlwaysInTheFutureForDaily(t *testing.T) {
	st := State{LastRun: at("2026-09-17 04:00"), LastOK: true}
	for _, now := range []string{"2026-09-17 01:30", "2026-09-17 04:00", "2026-09-17 23:59"} {
		got, err := Next("04:00", st, at(now))
		if err != nil {
			t.Fatal(err)
		}
		if !got.After(at(now)) {
			t.Errorf("Next at %s returned %v, which is not in the future", now, got)
		}
	}
}

// A row that says "tomorrow 04:00" while the scheduler intends to retry in nine
// minutes is telling the user something untrue.
func TestNextAttemptReportsTheRetryNotTomorrow(t *testing.T) {
	failed := State{LastRun: at("2026-09-17 22:02"), LastOK: false}

	got, err := NextAttempt("04:00", failed, at("2026-09-17 22:23"))
	if err != nil {
		t.Fatal(err)
	}
	if want := at("2026-09-17 22:32"); !got.Equal(want) {
		t.Errorf("got %v, want the retry at %v", got, want)
	}

	// Once the backoff has elapsed, the schedule is the honest answer again.
	got, _ = NextAttempt("04:00", failed, at("2026-09-17 23:00"))
	if want := at("2026-09-18 04:00"); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNextForIntervalIsLastRunPlusInterval(t *testing.T) {
	st := State{LastRun: at("2026-09-17 09:00"), LastOK: true}
	got, err := Next("1h", st, at("2026-09-17 09:20"))
	if err != nil {
		t.Fatal(err)
	}
	if want := at("2026-09-17 10:00"); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A schedule the user hand-edited into nonsense must not make the source run
// constantly, nor panic the scheduler loop.
func TestInvalidScheduleIsNotDue(t *testing.T) {
	d := Due("25:00", State{}, at("2026-09-17 13:00"))
	if d.Due {
		t.Errorf("an unparseable schedule must not fire: %q", d.Reason)
	}
	if d.Reason == "" {
		t.Error("want a reason explaining why it will never run")
	}
}

// A server backs up to its storage at half past one, say. Maintenance holds an
// exclusive lock, so it must not start around then, nor in the half-hour before,
// when a prune could still be running.
func TestQuietHoursAroundAServersBackup(t *testing.T) {
	q, err := ParseQuiet("01:00-02:00")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"2026-10-10 01:00", "2026-10-10 01:30", "2026-10-10 01:59"} {
		if !q.Contains(at(s)) {
			t.Errorf("%s should be quiet", s)
		}
	}
	for _, s := range []string{"2026-10-10 00:59", "2026-10-10 02:00", "2026-10-10 13:00", "2026-10-10 00:00"} {
		if q.Contains(at(s)) {
			t.Errorf("%s should not be quiet", s)
		}
	}

	// Past midnight.
	night, err := ParseQuiet("23:00-01:00")
	if err != nil {
		t.Fatal(err)
	}
	if !night.Contains(at("2026-10-10 23:30")) || !night.Contains(at("2026-10-10 00:30")) {
		t.Error("a span across midnight lost one side")
	}
	if night.Contains(at("2026-10-10 12:00")) {
		t.Error("a span across midnight swallowed midday")
	}

	if none, err := ParseQuiet(""); err != nil || none.Contains(at("2026-10-10 01:30")) {
		t.Error("no quiet hours should mean never quiet")
	}
	for _, bad := range []string{"04:00", "04:00-", "4-5", "05:00-05:00", "25:00-26:00"} {
		if _, err := ParseQuiet(bad); err == nil {
			t.Errorf("ParseQuiet(%q) accepted", bad)
		}
	}
}

// A run recorded while the clock was a year ahead, after the clock has been put
// right. Measured from a time still to come, nothing was ever due again until
// the clock caught up; it must be due now, and say so. A few minutes ahead is
// drift, not a moved clock.
func TestAFutureLastRunIsDueNotUpToDate(t *testing.T) {
	now := at("2026-09-17 09:00")
	future := State{LastRun: at("2027-09-17 09:00"), LastOK: true}
	for _, sched := range []string{"1h", "04:00"} {
		if d := Due(sched, future, now); !d.Due {
			t.Errorf("%s: a run dated a year ahead left the source %q", sched, d.Reason)
		}
		if n, _ := NextAttempt(sched, future, now); !n.Equal(now) {
			t.Errorf("%s: next attempt %v, want now", sched, n)
		}
	}
	if n, _ := Next("1h", future, now); !n.Equal(now) {
		t.Errorf("hourly next %v, want now", n)
	}
	failed := State{LastRun: at("2027-09-17 09:00")}
	if d := Due("1h", failed, now); !d.Due {
		t.Errorf("a failure dated a year ahead is never retried: %q", d.Reason)
	}

	drift := State{LastRun: now.Add(2 * time.Minute), LastOK: true}
	if d := Due("1h", drift, now); d.Due {
		t.Errorf("a run two minutes ahead is drift, not a moved clock: %q", d.Reason)
	}
}

func TestOverdueFollowsTheSchedule(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	cases := []struct {
		sched string
		ago   time.Duration
		want  bool
	}{
		{"15m", 2 * time.Hour, false},
		{"15m", 3 * time.Hour, true}, // 40 hours used to pass as green
		{"1h", 3 * time.Hour, false},
		{"1h", 5 * time.Hour, true},
		{"6h", 13 * time.Hour, false},
		{"6h", 15 * time.Hour, true},
		{"04:00", 49 * time.Hour, false},
		{"04:00", 51 * time.Hour, true},
		{"", 1000 * time.Hour, false},
		{"manual", 1000 * time.Hour, false},
		{"nonsense", 1000 * time.Hour, false},
	}
	for _, c := range cases {
		if got := Overdue(c.sched, now.Add(-c.ago), now); got != c.want {
			t.Errorf("Overdue(%q, %s ago) = %v, want %v", c.sched, c.ago, got, c.want)
		}
	}
	if !Overdue("1h", time.Time{}, now) {
		t.Error("a scheduled source that never ran successfully is not overdue")
	}
	if Overdue("manual", time.Time{}, now) {
		t.Error("a manual source is overdue")
	}
}
