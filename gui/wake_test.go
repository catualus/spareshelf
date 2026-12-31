package main

import (
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/schedule"
)

func TestSlept(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 4, 15, 0, 0, time.Local)
	if slept(time.Time{}, t0) {
		t.Error("a first tick is not a resume")
	}
	if slept(t0, t0.Add(time.Minute)) {
		t.Error("an ordinary tick is not a resume")
	}
	if !slept(t0, t0.Add(55*time.Minute)) {
		t.Error("a 55-minute gap between one-minute ticks is a resume")
	}
}

func TestWakeObserve(t *testing.T) {
	w := &wakeTracker{}
	t0 := time.Date(2026, 12, 9, 4, 15, 0, 0, time.Local)
	if w.observe(t0) || w.observe(t0.Add(time.Minute)) {
		t.Fatal("ordinary ticks reported a resume")
	}
	if !w.observe(t0.Add(time.Hour)) || !w.lastResume().Equal(t0.Add(time.Hour)) {
		t.Fatal("an hour's gap was not reported as a resume")
	}
}

// A backup that was cut off after 55 minutes, as the PC went to sleep, was tried
// again seconds later into the same dead network. A failure's retry is timed from
// when it ended.
func TestRetryCountsFromTheEndOfAFailure(t *testing.T) {
	start := time.Date(2026, 12, 9, 4, 0, 10, 0, time.Local)
	run := history.Run{Started: start, Duration: 55 * time.Minute, Outcome: history.OutcomeFailed}
	now := start.Add(55*time.Minute + 16*time.Second)
	if d := schedule.Due("04:00", stateOf(run), now); d.Due {
		t.Fatalf("retried 16 s after a failure ended: %s", d.Reason)
	}
	if d := schedule.Due("04:00", stateOf(run), now.Add(schedule.RetryAfter)); !d.Due {
		t.Fatalf("not retried %s after the failure ended: %s", schedule.RetryAfter, d.Reason)
	}
	ok := history.Run{Started: start, Duration: 55 * time.Minute, Outcome: history.OutcomeSuccess}
	if !stateOf(ok).LastRun.Equal(start) {
		t.Fatal("a success's interval must still count from its start")
	}
}

// A reader that comes before watch has looked still sees the resume: after a
// sleep every ticker fires at once, in no set order.
func TestResumedAtNoticesASleepItself(t *testing.T) {
	w := &wakeTracker{}
	w.observe(time.Now().Add(-time.Hour)) // watch's last look, before the sleep
	if r := w.resumedAt(); r.IsZero() || time.Since(r) > time.Minute {
		t.Fatalf("resumedAt = %v, want the resume it just noticed", r)
	}
}
