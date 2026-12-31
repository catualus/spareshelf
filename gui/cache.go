package main

import (
	"slices"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/catualus/spareshelf/internal/report"
)

// The expensive screens are served from a cache and refreshed in the
// background.
//
// Dashboard and Snapshots both wait on something slow: they spawn restic,
// which opens an SSH connection to the storage box and waits for a round trip
// per repository. Doing
// that synchronously inside the call the frontend awaits means every visit to
// those screens costs seconds, and switching between them feels broken even
// though nothing is wrong.
//
// So a visit returns whatever is known now — instantly — and says whether it is
// still loading. A refresh runs behind it and emits an event when it lands, at
// which point the view redraws with real numbers. The screen is useful
// immediately and correct a moment later, instead of blank and then correct.
type cache[T any] struct {
	mu      sync.Mutex
	val     T
	fresh   time.Time
	loading bool
	// everLoaded survives invalidate, so a finished backup refreshes the numbers
	// in place instead of throwing the screen back to placeholders.
	everLoaded bool
	// gen counts invalidations, so a refresh can tell whether one arrived
	// while it was loading. See refresh.
	gen uint64
	// loads counts the values that were loaded, and turn has one renew after another.
	loads int
	turn  sync.Mutex

	// event is emitted when a refresh produces a new value.
	event string
	// ttl is how long a value is served before a visit triggers a refresh.
	ttl time.Duration
	// load produces a new value. It runs off the UI call, so it may block.
	load func() T
	// failed, where there is one, says that a value is that something gave no answer. That
	// one is served for only as long as again: it is what "Try again" and F5 are for, which
	// otherwise did nothing for the rest of the ttl.
	failed func(T) bool
	again  time.Duration
	// quick, where there is one, does the part of it again that no storage is asked for,
	// on the value there is.
	quick func(T) T
}

// get returns the current value, whether a refresh is in flight, and whether a
// load has ever completed. It kicks off a refresh if the value is missing or
// stale.
//
// loaded is the important one, and its absence was a real bug: on a cold start
// the zero value was served as though it were an answer, so the dashboard
// announced "0 B — host unreachable", "0 sources · all current" and "Nothing
// has run yet" a moment before showing the real size, sources and runs.
// Every one of those statements was false, and the alarming ones were false in
// the direction that makes someone think their backups are gone. A screen must
// be able to say "I do not know yet", which means distinguishing an empty value
// from an unfetched one.
func (c *cache[T]) get() (T, bool, bool) {
	c.mu.Lock()
	val := c.val
	loaded := c.everLoaded
	ttl := c.ttl
	if c.failed != nil && c.failed(val) {
		ttl = min(ttl, c.again)
	}
	stale := time.Since(c.fresh) > ttl
	loading := c.loading
	start := stale && !loading
	if start {
		c.loading, loading = true, true
	}
	c.mu.Unlock()

	if start {
		go c.refresh()
	}
	return val, loading, loaded
}

// peek is the value last loaded, without starting a reload: for a lookup on
// the side, such as a name for a job label, that should not cost a refresh.
func (c *cache[T]) peek() T {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.val
}

// invalidate forces the next visit to reload. Called after anything that
// changes what these screens report, so a finished backup does not leave the
// dashboard showing figures from before it.
func (c *cache[T]) invalidate() {
	c.mu.Lock()
	c.fresh = time.Time{}
	c.gen++
	c.mu.Unlock()
}

// refresh loads a new value, and loads again if the value was invalidated
// while the first load was running.
//
// Without the second load an invalidation could be lost outright. A backup
// that finished while the dashboard was mid-load invalidated the cache, the
// screen asked again and was told a load was already running, and that load —
// which had read the history and the repository before the backup ended —
// then stamped its figures fresh. The run that had just finished was missing
// from the dashboard for the next ninety seconds.
func (c *cache[T]) refresh() {
	for {
		c.mu.Lock()
		gen := c.gen
		c.mu.Unlock()

		v := c.load()

		c.mu.Lock()
		again := c.gen != gen
		c.val, c.loading, c.everLoaded = v, again, true
		c.loads++
		c.fresh = time.Now()
		if again {
			c.fresh = time.Time{}
		}
		c.mu.Unlock()

		// Emitted either way: what was just loaded is still newer than what
		// the screen is showing, and it is marked as still loading.
		c.tell()
		if !again {
			return
		}
		c.renew() // that load may have put back what was so before the change
	}
}

// renew does the quick part again. Loading can take a minute, and the screen need not be a
// minute behind in what this PC knows by itself: Home went on saying what was so before a
// backup for as long as reading the size of the storage took.
func (c *cache[T]) renew() {
	c.turn.Lock()
	defer c.turn.Unlock()
	c.mu.Lock()
	v, loads, ready := c.val, c.loads, c.quick != nil && c.everLoaded
	c.mu.Unlock()
	if !ready {
		return
	}
	v = c.quick(v)

	c.mu.Lock()
	if c.loads == loads { // otherwise all of it is newer
		c.val = v
	}
	c.mu.Unlock()
	c.tell()
}

// tell has the screen read the value again.
func (c *cache[T]) tell() {
	if app := application.Get(); app != nil {
		app.Event.Emit(c.event, nil)
	}
}

// Short enough that the numbers are never misleading, long enough that moving
// between screens does not re-fetch everything each time.
const cacheTTL = 90 * time.Second

// failedTTL is that for a value without an answer. Not zero: the page reads the value again
// as soon as it is there, which would have it loaded over and over.
const failedTTL = 5 * time.Second

// The two expensive screens. Each is declared here rather than beside its
// loader so the refresh policy is in one place.
var (
	dashboardCache = &cache[DashboardView]{event: "dashboard-updated", ttl: cacheTTL, failed: noFigures, again: failedTTL}
	snapshotsCache = &cache[snapshotList]{event: "snapshots-updated", ttl: cacheTTL, failed: notListed, again: failedTTL}
)

// noFigures is that some storage gave no answer, or nothing could be read at all. A drive
// that isn't plugged in is no failure, nor is storage whose password this PC doesn't have.
func noFigures(v DashboardView) bool {
	return v.Error != "" || slices.ContainsFunc(v.Repos, func(r report.RepoUsage) bool {
		return !r.Reachable && r.Absent == "" && r.Needs == ""
	})
}

func notListed(l snapshotList) bool {
	return slices.ContainsFunc(l.errors, func(e RepoError) bool { return !e.Unplugged })
}

// bindCaches wires the loaders in. Done once at startup rather than in the
// variable declarations, because the loaders are methods on App.
func bindCaches(a *App) {
	dashboardCache.load, dashboardCache.quick = a.loadDashboard, a.standing
	snapshotsCache.load = a.loadSnapshots
}

// seed serves v until the first load lands, unless one already has. It
// counts as loaded but not fresh, so the next visit still starts a load.
func (c *cache[T]) seed(v T) {
	c.mu.Lock()
	apply := !c.everLoaded
	if apply {
		c.val, c.everLoaded = v, true
	}
	c.mu.Unlock()
	if apply {
		c.tell() // the screen may already be up on placeholders
	}
}

// warm fills a cache once, unless a load has already filled it or is
// filling it. A seeded value does not count: it is there to be replaced.
func (c *cache[T]) warm() {
	c.mu.Lock()
	skip := c.loading || !c.fresh.IsZero()
	if !skip {
		c.loading = true
	}
	c.mu.Unlock()
	if !skip {
		c.refresh()
	}
}

// warmCaches fetches the expensive screens at startup instead of on first
// visit.
//
// Without it the whole cost — several SSH round trips per repository — is paid
// at the moment someone opens the screen and is watching it. The work has to
// happen either way, so it should happen while the window is still appearing.
func warmCaches(a *App) {
	go func() {
		// The dashboard opens on the figures last read from the box while
		// the read that replaces them takes its minute.
		dashboardCache.seed(a.buildDashboard(true))
		// Sequential: both spawn restic against the same storage box over the
		// same link, so racing them buys nothing and only adds contention.
		dashboardCache.warm()
		snapshotsCache.warm()
	}()
}

// invalidateViews is called after anything that changes what these screens
// report, so a finished backup does not leave the dashboard showing figures
// from before it ran.
func invalidateViews() {
	dashboardCache.invalidate()
	go dashboardCache.renew()
	snapshotsCache.invalidate()
	// Snapshot listings cannot go stale on their own — a snapshot is immutable
	// — but a delete or a prune makes one stop existing.
	invalidateBrowse()
	// A backup adds a snapshot and a delete removes some, so the Files screen
	// asks the storage box again shortly — and indexes the new backup while
	// nothing else is running.
	files.soon()
}

// learned has the pages read again what they show, after something turned out to be otherwise
// than they say: a folder is here after all, or storage has backups of it that this PC did
// not know of. Nothing in storage has changed, so that is not read again.
func learned() {
	dashboardCache.invalidate()
	go func() {
		dashboardCache.renew()
		if app := application.Get(); app != nil {
			app.Event.Emit("drives", nil) // what every page with folders on it listens to
		}
	}()
}

// Dashboard returns what is known now and refreshes behind the call.
func (a *App) Dashboard() DashboardView {
	v, loading, loaded := dashboardCache.get()
	v.Loading, v.Loaded = loading, loaded
	// Reading the figures of storage that was added just now can take a minute,
	// and until then Home would go on saying that there is none.
	if cfg, err := a.cfg(); err == nil {
		v.fromHere(cfg)
		v.NewVersion, v.Version = versions.notice(cfg), buildVersion
	}
	return v
}

// SnapshotsView wraps the list so the screen can tell "none yet" apart from
// "not fetched yet". Returning a bare slice made those the same value, and the
// screen said "No snapshots yet" — a claim about the repository — while still
// waiting on the first answer from it.
type SnapshotsView struct {
	Snapshots []SnapshotView `json:"snapshots"`
	Loading   bool           `json:"loading"`
	Loaded    bool           `json:"loaded"`
	// Errors are repositories that could not be read. Without them a box
	// that was offline read as a box with nothing on it.
	Errors []RepoError `json:"errors,omitempty"`
}

// Snapshots returns the cached list, refreshing behind the call.
func (a *App) Snapshots() SnapshotsView {
	v, loading, loaded := snapshotsCache.get()
	return SnapshotsView{Snapshots: v.snaps, Errors: v.errors, Loading: loading, Loaded: loaded}
}
