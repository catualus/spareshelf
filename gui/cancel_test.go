package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/schedule"
)

// runUntilDone enqueues a job that waits to be stopped and then fails the way
// every restic-backed job does — with the reason restic.stopped hands back —
// and returns the state it finished in.
func runUntilDone(t *testing.T, j *jobs, kind string, stop func()) JobState {
	t.Helper()
	started := make(chan struct{})
	if msg := j.enqueue(kind, "Website", "src-website", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		err := context.Cause(ctx)
		j.finish(ctx, true, text(err))
	}); msg != "" {
		t.Fatal(msg)
	}
	<-started
	stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s := j.snapshot(); s.Done && !s.Running {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the job never finished")
	return JobState{}
}

func TestACancelledBackupIsNotAFailure(t *testing.T) {
	j := &jobs{}
	s := runUntilDone(t, j, "backup", func() {
		j.mu.Lock()
		cancel := j.lanes[0].cancel
		j.mu.Unlock()
		cancel(errCancelled)
	})
	if s.Failed || !s.Cancelled {
		t.Errorf("failed %v cancelled %v, want a cancel", s.Failed, s.Cancelled)
	}
	if !strings.Contains(s.Message, "Backup of Website cancelled") || strings.Contains(s.Message, "rclone") {
		t.Errorf("message %q", s.Message)
	}
	if classify(errCancelled, 0) != history.OutcomeCancelled {
		t.Error("a cancel is recorded as something other than cancelled")
	}
}

// A job the watchdog gave up on did fail, and says so in words.
func TestAStalledJobIsAFailureInWords(t *testing.T) {
	j := &jobs{}
	s := runUntilDone(t, j, "backup", func() {
		j.mu.Lock()
		cancel := j.lanes[0].cancel
		j.mu.Unlock()
		cancel(stallError{after: 15 * time.Minute})
	})
	if !s.Failed || s.Cancelled {
		t.Errorf("failed %v cancelled %v, want a failure", s.Failed, s.Cancelled)
	}
	if !strings.Contains(s.Message, "without progress") {
		t.Errorf("message %q", s.Message)
	}
}

// A job in front of a lock that may be somebody's stands still for minutes. It says why,
// and goes on with what it was at.
func TestAJobSaysThatItWatchesALock(t *testing.T) {
	j := newRunner(t)
	repo, err := openRepo(withStorage("restic"), "personal")
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	done := make(chan struct{})
	if msg := j.enqueue("archive", "Website", "src-website", func(ctx context.Context) {
		defer close(done)
		at := func(phase string) { j.progress(ctx, func(s *JobState) { s.Phase = phase }) }
		say := func() { said = append(said, j.snapshot().Phase) }

		at(confirming)
		over := repo.Watching(ctx)
		say()
		over()
		say()
		over = repo.Watching(ctx)
		at("cancelling")
		over()
		say()
		// A page that is being filled is no part of the job beside it.
		over = repo.Watching(t.Context())
		say()
		over()
		j.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	<-done
	if want := []string{watching, confirming, "cancelling", "cancelling"}; !slices.Equal(said, want) {
		t.Errorf("it said %q, want %q", said, want)
	}
}

// Cancelling must not bring the backup back half an hour later "to retry" —
// it waits for its next scheduled time. A failure is still retried.
func TestACancelledBackupIsNotRetried(t *testing.T) {
	day := time.Date(2026, 9, 24, 0, 0, 0, 0, time.Local)
	at := day.Add(15*time.Hour + 53*time.Minute)
	later := at.Add(45 * time.Minute)

	cancelled := history.Run{Started: at, Outcome: history.OutcomeCancelled}
	if d := schedule.Due("04:00", stateOf(cancelled), later); d.Due {
		t.Errorf("a cancelled daily backup was due again: %s", d.Reason)
	}
	failed := history.Run{Started: at, Outcome: history.OutcomeFailed}
	if d := schedule.Due("04:00", stateOf(failed), later); !d.Due {
		t.Error("a failed backup was not retried")
	}
	if d := schedule.Due("04:00", stateOf(cancelled), day.Add(28*time.Hour)); !d.Due {
		t.Error("a cancelled backup did not run at its next scheduled time")
	}
}

// A source whose folder is gone is skipped rather than retried every half
// hour; anything short of "not there" is left to the backup to report.
func TestOnlyAFolderThatIsGoneCountsAsMissing(t *testing.T) {
	here := t.TempDir()
	if foldersMissing([]string{here}) {
		t.Error("an existing folder counted as missing")
	}
	if !foldersMissing([]string{here + `\gone`}) {
		t.Error("a folder that does not exist was not missing")
	}
	if foldersMissing([]string{here + `\gone`, here}) {
		t.Error("a source with one folder still present counted as missing")
	}
	if foldersMissing(nil) {
		t.Error("a source with no folders counted as missing")
	}
}
