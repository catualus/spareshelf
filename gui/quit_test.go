package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Quitting during a prune must let the prune put the repository back to
// append-only before Spareshelf exits. The job here stands in for one: it waits
// to be cancelled, then takes a moment to close its window.
func TestShutdownWaitsForACancelledJobToCloseUp(t *testing.T) {
	j := &jobs{}
	var closed atomic.Bool
	started := make(chan struct{})
	if msg := j.enqueue("prune", "bulk-archive", "bulk-archive", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(300 * time.Millisecond) // the window closing
		closed.Store(true)
		j.finish(ctx, true, text(context.Cause(ctx)))
	}); msg != "" {
		t.Fatal(msg)
	}
	// Queued behind the prune, so it must be dropped, not started.
	ran := false
	if msg := j.enqueue("backup", "Website", "src-website", func(ctx context.Context) {
		ran = true
		j.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	<-started

	running, waiting := j.inHand()
	if len(running) != 1 || running[0] != "A cleanup of bulk-archive" || waiting != 1 {
		t.Fatalf("in hand: %q, %d waiting", running, waiting)
	}

	if !j.shutdown(5 * time.Second) {
		t.Fatal("shutdown gave up before the job stopped")
	}
	if !closed.Load() {
		t.Error("shutdown returned before the job had closed up")
	}
	if ran {
		t.Error("a queued job started while quitting")
	}
	if s := j.snapshot(); !s.Cancelled || s.Failed {
		t.Errorf("cancelled %v failed %v, want a cancel", s.Cancelled, s.Failed)
	}
	// The scheduler keeps ticking while the jobs stop; it must not start more.
	if msg := j.enqueue("backup", "Website", "src-website", func(ctx context.Context) {
		j.finish(ctx, false, "")
	}); msg == "" {
		t.Error("a job was accepted after quitting began")
	}
}

// What is asked names what would be stopped, and who wants to know. No is what Enter presses.
func TestWhatIsAskedBeforeQuitting(t *testing.T) {
	for _, c := range []struct {
		why     string
		running []string
		waiting int
		starts  string
		has     string
	}{
		{"", []string{"A backup of Photos"}, 0, "A backup of Photos is running.\n\nQuitting stops it.", "Stop it and quit?"},
		{"", []string{"A backup of Photos", "A cleanup of NAS"}, 0, "Running: A backup of Photos; A cleanup of NAS.\n\nQuitting stops them.", "Stop them and quit?"},
		{"", []string{"A check of NAS"}, 1, "A check of NAS is running. 1 more job is waiting to run.\n\n", "Stop them and quit?"},
		{"", nil, 2, "2 jobs are waiting to run.\n\nQuitting stops them.", "Stop them and quit?"},
		{"Setup can go on once Spareshelf has quit.", []string{"A backup of Photos"}, 0,
			"Setup can go on once Spareshelf has quit.\n\nA backup of Photos is running.\n\n", "Stop it and quit?"},
	} {
		if got := quitQuestion(c.why, c.running, c.waiting); !strings.HasPrefix(got, c.starts) || !strings.HasSuffix(got, c.has) {
			t.Errorf("%q, %d waiting: %q", c.running, c.waiting, got)
		}
	}

	before := messageBox
	t.Cleanup(func() { messageBox = before })
	for _, pressed := range []int32{idYes, 7, 0} {
		messageBox = func(_ string, kind uint32, _ string) int32 {
			if kind&windows.MB_DEFBUTTON2 == 0 {
				t.Error("Enter quits")
			}
			return pressed
		}
		if got := confirmQuit("Quit?"); got != (pressed == idYes) {
			t.Errorf("with button %d: %v", pressed, got)
		}
	}
}

// A job that will not stop does not keep Spareshelf from quitting.
func TestShutdownGivesUpAfterItsLimit(t *testing.T) {
	j := &jobs{}
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	if msg := j.enqueue("backup", "Website", "src-website", func(ctx context.Context) {
		close(started)
		<-release
		j.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	<-started
	if j.shutdown(300 * time.Millisecond) {
		t.Error("shutdown reported the lanes empty while a job was still running")
	}
}

// With nothing in hand, Quit closes the queue in the same step as finding it
// empty, so nothing can start between that and exiting.
func TestCloseIfIdle(t *testing.T) {
	j := &jobs{}
	release := make(chan struct{})
	started := make(chan struct{})
	if msg := j.enqueue("backup", "Website", "src-website", func(ctx context.Context) {
		close(started)
		<-release
		j.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	<-started
	if j.closeIfIdle() {
		t.Fatal("closed with a backup running")
	}
	close(release)
	waitFor(t, func() bool { return !j.busy() })
	if !j.closeIfIdle() {
		t.Fatal("did not close once idle")
	}
	if msg := j.enqueue("prune", "r", "r", func(ctx context.Context) { j.finish(ctx, false, "") }); msg == "" {
		t.Error("a job was accepted after closing")
	}
}
