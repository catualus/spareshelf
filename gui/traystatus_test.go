package main

import "testing"

// Setters never wait on the tray: with no writer running yet, any number of
// updates leave one wake-up pending, and the state is the newest.
func TestTrayUpdatesNeverBlock(t *testing.T) {
	ts := &trayState{wake: make(chan struct{}, 1)}
	for i := 0; i < 5; i++ {
		ts.setPaused(i%2 == 0)
		ts.setHealth(i%2 == 1, "1 source failing")
	}
	if n := len(ts.wake); n != 1 {
		t.Fatalf("%d wake-ups pending, want 1", n)
	}
	ts.mu.Lock()
	tip, alert := ts.wantedLocked()
	ts.mu.Unlock()
	if tip != "Spareshelf — 1 source failing (schedule paused)" || !alert {
		t.Errorf("wanted %q alert=%v", tip, alert)
	}
}

// While quitting, a health update cannot put the ordinary tooltip back.
func TestQuittingTooltipWins(t *testing.T) {
	ts := &trayState{wake: make(chan struct{}, 1)}
	ts.setQuitting()
	ts.setHealth(true, "")
	ts.mu.Lock()
	tip, _ := ts.wantedLocked()
	ts.mu.Unlock()
	if tip != "Spareshelf — stopping what is running before quitting" {
		t.Errorf("tooltip while quitting = %q", tip)
	}
}
