package main

import (
	"log"
	"sync"
	"time"
)

// Sleep has to be noticed by hand. A ticker does not fire while the machine is
// suspended, and when it resumes, every "how long since…" spans the whole
// sleep: the stall watchdog took a backup that was frozen with the machine for
// one that had hung and cancelled it as a failure, and the scheduler started
// overdue runs into a network that was not up yet. Both produced alerts about
// a machine that was fine.
//
// A loop that ticks every minute and finds several minutes passed since its
// last tick was asleep in between. Wall-clock readings are compared, with the
// monotonic reading stripped, because the wall clock is guaranteed to include
// the sleep on every platform.

// sleptAfter is the gap between ticks that counts as having slept.
const sleptAfter = 3 * time.Minute

// settleAfterResume is the quiet period after a resume, for Wi-Fi and DNS to
// come back before anything tries to reach the storage box.
const settleAfterResume = 2 * time.Minute

type wakeTracker struct {
	mu      sync.Mutex
	seen    time.Time // wall clock at the last observation
	resumed time.Time // wall clock when a resume was last noticed
}

var wake = &wakeTracker{}

// observe is called from every periodic loop. It reports whether this
// observation is the first after a sleep.
func (w *wakeTracker) observe(now time.Time) bool {
	now = now.Round(0)
	w.mu.Lock()
	defer w.mu.Unlock()
	slept := !w.seen.IsZero() && now.Sub(w.seen) > sleptAfter
	if slept {
		w.resumed = now
	}
	w.seen = now
	return slept
}

// watchEvery is how often watch looks at the clock: well under sleptAfter.
const watchEvery = 30 * time.Second

// watch observes the clock on a goroutine of its own, forever. It used to be
// observed from the scheduler's loop, where a slow step — the unchanged walk
// of a large game folder on a spinning disk can take minutes — looked exactly
// like a sleep, and held the scheduler and restarted the heartbeat's warm-up
// for nothing.
func (w *wakeTracker) watch() {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	w.observe(time.Now())
	for range t.C {
		if w.observe(time.Now()) {
			log.Printf("wake: the machine was asleep; waiting %s for the network", settleAfterResume)
		}
	}
}

// resumedAt is when the machine last woke, or zero.
//
// It looks at the clock itself first. After a sleep the scheduler's, the
// heartbeat's and watch's tickers all fire at once, in no set order; read
// before watch had noticed, the resume was missed, and the heartbeat raised
// every source the sleep had made late, warm-up or not.
func (w *wakeTracker) resumedAt() time.Time {
	if w.observe(time.Now()) {
		log.Printf("wake: the machine was asleep; waiting %s for the network", settleAfterResume)
	}
	return w.lastResume()
}

// lastResume is when a resume was last noticed, without looking again.
func (w *wakeTracker) lastResume() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.resumed
}

// slept reports whether more than sleptAfter of wall-clock time passed
// between two readings — a loop's previous tick and this one.
func slept(prev, now time.Time) bool {
	return !prev.IsZero() && now.Round(0).Sub(prev.Round(0)) > sleptAfter
}
