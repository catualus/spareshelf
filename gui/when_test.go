package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
)

// The only folder with a schedule is on a drive that isn't plugged in. There is no next run
// then, and "Nothing is scheduled" was said of a folder that somebody had set a time for.
func TestAScheduledFolderThatIsNotHere(t *testing.T) {
	a, home := freshPC(t, "Letters", "Notes")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	step := func(letters, notes string) ScheduleStatus {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error {
			for i := range c.Sources {
				c.Sources[i].Schedule = map[string]string{"Letters": letters, "Notes": notes}[c.Sources[i].Name]
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		s := &scheduler{app: a, kicks: make(chan struct{}, 1), started: time.Now()} // which starts nothing yet
		s.step(time.Now())
		return s.status
	}
	if err := os.Rename(filepath.Join(home, "Letters"), filepath.Join(home, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if st := step("04:00", "manual"); st.Away != 1 || st.NextRun != "" {
		t.Errorf("with a schedule: %+v", st)
	}
	if st := step("manual", "manual"); st.Away != 0 || st.NextRun != "" {
		t.Errorf("without one: %+v", st)
	}
	if st := step("04:00", "04:00"); st.Away != 1 || st.NextName != "Notes" {
		t.Errorf("beside one that is here: %+v", st)
	}
}

// Home has been open since yesterday, and nothing at all has happened since, which is just
// what is wrong. It hears of that when the tray does.
func TestHomeHearsOfWhatTurnsBad(t *testing.T) {
	old, note, tray := dashboardCache, raise, trayStatus
	raise = func(_, _ string) {}
	trayStatus = &trayState{wake: make(chan struct{}, 1)}
	defer func() { dashboardCache, raise, trayStatus = old, note, tray }()
	a, _ := freshPC(t, "Letters")
	nobodyLooks()
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	recordRun(history.Run{Started: time.Now().Add(-60 * 24 * time.Hour), Action: history.ActionBackup,
		SourceID: configIDFor(t, a, "Letters"), Repo: "Here", Outcome: history.OutcomeSuccess})
	read := 0
	dashboardCache = &cache[DashboardView]{ttl: time.Hour, load: func() DashboardView { return DashboardView{} },
		quick: func(v DashboardView) DashboardView { read++; return v }}
	dashboardCache.warm()
	h := &heartbeat{app: a, started: time.Now().Add(-3 * time.Hour), pokeC: make(chan struct{}, 1), statePath: filepath.Join(t.TempDir(), "heartbeat.json")}
	h.once()
	h.once()
	if read != 0 {
		t.Errorf("while all is well Home was read again %d times", read)
	}
	// Asked for by hand it was not late, and with a time of day it is.
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "04:00"; return nil }); err != nil {
		t.Fatal(err)
	}
	h.once()
	h.once()
	if _, _, problems := h.assessNow(settings(t, a)); len(problems) == 0 {
		t.Fatal("nothing is wrong")
	}
	if read == 0 {
		t.Error("once something was wrong Home was not read again")
	}
}

func TestNextRunIsNamedByCalendarDay(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 28, 21, 0, 0, 0, loc) // a Monday
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, loc) }
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{at(2026, 12, 28, 23, 30), "today 23:30"},
		{at(2026, 12, 29, 4, 0), "tomorrow 04:00"},
		{at(2026, 12, 31, 4, 0), "Thu 04:00"},
		// Another year, five days on: not "tomorrow".
		{at(2027, 1, 2, 4, 0), "Sat 04:00"},
		{at(2027, 1, 3, 4, 0), "Sun 04:00"},
		{at(2027, 1, 4, 4, 0), "4 Jan 2027 04:00"},
		{at(2026, 12, 1, 4, 0), "today 04:00"}, // in the past: never a future day
	} {
		if got := humanWhen(c.t, now); got != c.want {
			t.Errorf("humanWhen(%s) = %q, want %q", c.t.Format("2006-01-02 15:04"), got, c.want)
		}
	}
	mid := time.Date(2026, 6, 10, 9, 0, 0, 0, loc)
	if got := humanWhen(time.Date(2026, 7, 2, 4, 0, 0, 0, loc), mid); got != "2 Jul 04:00" {
		t.Errorf("three weeks on = %q, want %q", got, "2 Jul 04:00")
	}
	// Just after midnight on New Year's Eve, the 1st is tomorrow.
	nye := time.Date(2026, 12, 31, 23, 50, 0, 0, loc)
	if got := humanWhen(time.Date(2027, 1, 1, 0, 30, 0, 0, loc), nye); got != "tomorrow 00:30" {
		t.Errorf("across the new year = %q, want %q", got, "tomorrow 00:30")
	}
}
