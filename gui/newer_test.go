package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
)

// inPublic is a Spareshelf 0.6.0 whose releases are asked for on this PC, as answer has it.
func inPublic(t *testing.T, answer http.HandlerFunc) (asked *atomic.Int32) {
	t.Helper()
	asked = &atomic.Int32{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		answer(w, r)
	}))
	version, at, asks, watch := buildVersion, releasedAt, asksAt, versions
	buildVersion, releasedAt, asksAt = "0.6.0", "ann/shelf", s.URL
	versions = &versionWatch{poke: make(chan struct{}, 1), file: filepath.Join(t.TempDir(), "newest-version.json")}
	figures := dashboardCache // which take long to read, and have nothing to do with it
	dashboardCache = &cache[DashboardView]{load: func() DashboardView { return DashboardView{} }}
	t.Cleanup(func() {
		s.Close()
		buildVersion, releasedAt, asksAt, versions, dashboardCache = version, at, asks, watch, figures
	})
	return asked
}

// ignoring switches the looking off or on, as the switch in Settings does.
func ignoring(t *testing.T, a *App, off bool) {
	t.Helper()
	s := a.Settings().Settings
	s.IgnoreNewVersions = off
	if msg := a.SaveSettings(s); msg != "" {
		t.Fatal(msg)
	}
}

func TestANewVersion(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	is := "v0.7.0"
	asked := inPublic(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"` + is + `"}`)) })
	now := time.Now()
	look := func(at time.Time, want int32, says string) {
		t.Helper()
		versions.look(a, at)
		if n := asked.Load(); n != want {
			t.Errorf("GitHub was asked %d times, want %d", n, want)
		}
		if got := a.Dashboard().NewVersion; got != says {
			t.Errorf("Home says %q, want %q", got, says)
		}
	}
	look(now, 1, "0.7.0")
	if v := a.Dashboard(); v.Version != "0.6.0" {
		t.Errorf("Home says that this is %q", v.Version)
	}
	look(now.Add(23*time.Hour), 1, "0.7.0") // once a day
	is = "v0.8.0"
	look(now.Add(25*time.Hour), 2, "0.8.0")

	// Switched off, it asks nobody and says nothing. On again, it is still known.
	ignoring(t, a, true)
	look(now.Add(100*time.Hour), 2, "")
	ignoring(t, a, false)
	look(now.Add(26*time.Hour), 2, "0.8.0")

	// After a restart as well, until it is this one that runs.
	again := &versionWatch{poke: make(chan struct{}, 1), file: versions.file}
	again.remember()
	versions = again
	look(now.Add(27*time.Hour), 2, "0.8.0")
	buildVersion = "0.8.0"
	look(now.Add(28*time.Hour), 2, "")
	if v := a.Settings().NewVersions; !v.Newest {
		t.Error("Settings doesn't say that this was the newest")
	}
	buildVersion = "0.9.0" // put there by hand, before GitHub was asked again
	if v := a.Settings().NewVersions; v.Newest || v.Version != "" {
		t.Errorf("Settings says of a version that GitHub never spoke of: %+v", v)
	}

	// The clock was a year ahead when it asked last.
	look(now.Add(-365*24*time.Hour), 3, "")
}

// Before the first backup the page of first steps stands in for Home. The new version may be
// what gets that backup done.
func TestANewVersionBeforeTheFirstBackup(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	inPublic(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"v0.7.0"}`)) })
	versions.look(a, time.Now())
	if s := a.Setup(); s == nil || s.NewVersion != "0.7.0" || s.Version != "0.6.0" {
		t.Errorf("the first steps say %+v", s)
	}
	ignoring(t, a, true)
	if s := a.Setup(); s.NewVersion != "" {
		t.Errorf("switched off, they say %q", s.NewVersion)
	}
}

// Whatever GitHub answers is enough for a day. Without a network it is tried again soon.
func TestGitHubHasNothingToSay(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	answer := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"v0.7.0"}`)) }
	asked := inPublic(t, func(w http.ResponseWriter, r *http.Request) { answer(w, r) })
	now, hangsUp := time.Now(), func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	for _, c := range []struct {
		after  time.Duration
		answer http.HandlerFunc
		want   int32
		says   string
	}{
		{0, answer, 1, "0.7.0"},
		{25 * time.Hour, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, 2, "0.7.0"},
		{27 * time.Hour, nil, 2, "0.7.0"},
		{50 * time.Hour, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"nightly"}`)) }, 3, "0.7.0"},
		{52 * time.Hour, nil, 3, "0.7.0"},
		{75 * time.Hour, hangsUp, 4, "0.7.0"},
		{75*time.Hour + 5*time.Minute, nil, 4, "0.7.0"},
		{75*time.Hour + 11*time.Minute, http.NotFound, 5, ""}, // the release was taken back
		{77 * time.Hour, nil, 5, ""},
	} {
		if c.answer != nil {
			answer = c.answer
		}
		versions.look(a, now.Add(c.after))
		if n, v := asked.Load(), a.Settings().NewVersions; n != c.want || v.Version != c.says || v.Newest || v.At == nil {
			t.Errorf("after %v GitHub was asked %d times, want %d, and Settings says %+v", c.after, n, c.want, v)
		}
	}
}

// Somebody who built Spareshelf for themselves has no version to compare, and before there is a
// public repository there is nowhere to look.
func TestWhereThereIsNothingToLookFor(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	asked := inPublic(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"tag_name":"v9.0.0"}`)) })
	for _, c := range []struct{ version, at string }{{"dev", "ann/shelf"}, {"0.6.0", ""}} {
		buildVersion, releasedAt = c.version, c.at
		versions.look(a, time.Now())
		if v := a.Settings().NewVersions; v != nil || a.Dashboard().NewVersion != "" || asked.Load() != 0 {
			t.Errorf("%+v: Settings says %+v, GitHub was asked %d times", c, v, asked.Load())
		}
	}
	if msg := a.OpenNewVersion(); msg == "" { // releasedAt is empty here, so nothing opens
		t.Error("a page was opened that there is not")
	}
}

// Settings that can't be read may say that it is off.
func TestNothingIsAskedWithoutSettings(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	asked := inPublic(t, http.NotFound)
	p, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"version": 99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.cfg(); err == nil {
		t.Fatal("the settings can be read after all")
	}
	versions.look(a, time.Now())
	if n := asked.Load(); n != 0 {
		t.Errorf("GitHub was asked %d times", n)
	}
}

// The copy that stands in for damaged settings is from before the last change to them, which
// can have been switching it off.
func TestNothingIsAskedByOlderSettings(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	asked := inPublic(t, http.NotFound)
	ignoring(t, a, true)
	p, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"version`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := a.cfg()
	if err != nil || cfg.Settings.IgnoreNewVersions || config.Recovered() == "" {
		t.Fatalf("no older copy that says something else is in use: %v, %q", err, config.Recovered())
	}
	versions.look(a, time.Now())
	if n := asked.Load(); n != 0 {
		t.Errorf("GitHub was asked %d times", n)
	}
}
