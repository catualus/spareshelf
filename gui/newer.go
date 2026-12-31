package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/newer"
)

// Once a day Spareshelf asks GitHub whether there is a newer version, and says so on Home.
// That is all: it downloads nothing and installs nothing, and Settings can switch it off.

// releasedAt is the repository on GitHub where Spareshelf's releases are, "owner/name".
//
// Were it empty, there would be nowhere to look, so nothing would be asked and Settings would
// have no switch for it. A repository that is not public answers as if it were not there.
var releasedAt = "catualus/spareshelf"

// asksAt is GitHub, or what stands in for it in a test.
var asksAt = newer.GitHub

const (
	looksEvery = 24 * time.Hour
	// triesAgain is how long it waits where it did not get as far as GitHub. Not long: a PC
	// that is on for an hour a day has often only just woken up, and has no network yet.
	triesAgain = 10 * time.Minute
	// asksItself is how often it looks whether it is time. A PC that was asleep has no other
	// way to know.
	asksItself = 5 * time.Minute
)

// versionWatch is what is known of newer versions.
type versionWatch struct {
	poke chan struct{}
	// file is where it is kept, so that a restart neither asks again nor forgets it.
	file string

	mu    sync.Mutex
	known newest
	tried time.Time // and got no answer
}

// newest is the newest version that GitHub knew of, and when that was.
type newest struct {
	Version string    `json:"version"`
	At      time.Time `json:"at"`
}

var versions = &versionWatch{poke: make(chan struct{}, 1)}

// looksForNew is whether this Spareshelf can be told apart from a newer one, and there is
// somewhere to look.
func looksForNew() bool { return releasedAt != "" && newer.IsVersion(buildVersion) }

func (w *versionWatch) start(a *App) {
	if !looksForNew() {
		return
	}
	if at, err := home.Local("newest-version.json"); err == nil {
		w.file = at
		w.remember()
	}
	go func() {
		time.Sleep(time.Minute) // signing in to Windows is work enough
		t := time.NewTicker(asksItself)
		defer t.Stop()
		for {
			w.look(a, time.Now().Round(0)) // by the clock on the wall, which goes on while the PC sleeps
			select {
			case <-w.poke:
			case <-t.C:
			}
		}
	}()
}

// remember reads what was found before the restart.
func (w *versionWatch) remember() {
	b, err := os.ReadFile(w.file)
	if err != nil {
		return
	}
	var was newest
	if json.Unmarshal(b, &was) != nil || was.Version != "" && !newer.IsVersion(was.Version) {
		return
	}
	w.mu.Lock()
	w.known = was
	w.mu.Unlock()
}

// again has it look whether it is time, as when it was switched on just now.
func (w *versionWatch) again() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// due is whether it is time to ask. A clock that was ahead must not put it off for years.
func (w *versionWatch) due(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	since := func(t time.Time, long time.Duration) bool { return now.Before(t) || now.Sub(t) >= long }
	return since(w.known.At, looksEvery) && since(w.tried, triesAgain)
}

func (w *versionWatch) look(a *App, now time.Time) {
	// Settings that can't be read may well say that it is off, and so may those that an older
	// copy of them stands in for.
	cfg, err := a.cfg()
	if err != nil || config.Recovered() != "" || cfg.Settings.IgnoreNewVersions || !looksForNew() || !w.due(now) {
		return
	}
	is, err := newer.Release(context.Background(), asksAt, releasedAt)

	w.mu.Lock()
	defer w.mu.Unlock()
	was := w.known.Version
	_, useless := errors.AsType[*newer.UselessError](err)
	switch {
	case useless:
		// It was asked, and will say the same in an hour. What was new before still is.
		log.Printf("new versions: %v", err)
		if is = was; !newer.Than(was, buildVersion) {
			is = ""
		}
	case err != nil:
		if w.tried.IsZero() { // once, and not all day long without a network
			log.Printf("new versions: %v", err)
		}
		w.tried = now
		return
	}
	w.known, w.tried = newest{Version: is, At: now}, time.Time{}
	w.keep()
	if is == was {
		return
	}
	log.Printf("new versions: the newest is %q, this is %s", is, buildVersion)
	if app := application.Get(); app != nil {
		app.Event.Emit("dashboard-updated")
	}
}

// keep writes it down. Without the file it only asks once more after a restart.
func (w *versionWatch) keep() {
	if w.file == "" {
		return
	}
	b, _ := json.Marshal(w.known)
	tmp := w.file + ".tmp"
	err := os.WriteFile(tmp, b, 0o600)
	if err == nil {
		err = os.Rename(tmp, w.file)
	}
	if err != nil {
		log.Printf("new versions: could not write down what was found: %v", err)
	}
}

// NewVersions is what Settings says about it.
type NewVersions struct {
	// Version is one newer than this, or "".
	Version string `json:"version,omitempty"`
	// Newest is that this was the newest one when it asked last. Neither is so where there is
	// no release, or this one was installed since.
	Newest bool `json:"newest"`
	// At is when GitHub last answered, or nil.
	At *time.Time `json:"at,omitempty"`
}

// view is nil where it does not look for new versions at all.
func (w *versionWatch) view() *NewVersions {
	if !looksForNew() {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	v := &NewVersions{}
	if newer.Than(w.known.Version, buildVersion) {
		v.Version = w.known.Version
	}
	v.Newest = w.known.Version == buildVersion
	if at := w.known.At; !at.IsZero() {
		v.At = &at
	}
	return v
}

// notice is the newer version that Home speaks of, or "".
func (w *versionWatch) notice(cfg *config.Config) string {
	if v := w.view(); v != nil && !cfg.Settings.IgnoreNewVersions {
		return v.Version
	}
	return ""
}

// OpenNewVersion shows the page of the newest version in the browser. The address is put
// together here and never taken from what GitHub answered.
func (a *App) OpenNewVersion() string {
	if releasedAt == "" {
		return "There is no page for new versions yet"
	}
	return openWithWindows("https://github.com/" + releasedAt + "/releases/latest")
}
