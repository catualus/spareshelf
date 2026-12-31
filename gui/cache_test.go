package main

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/report"
)

// The bug: a cold cache served its zero value as though it were an answer, so
// the dashboard announced "0 B — host unreachable" and "Nothing has run yet"
// before anything had been asked. loaded is what lets a screen tell "no data"
// apart from "no data yet", so it must be false until a load has finished.
func TestColdCacheReportsItHasNotLoaded(t *testing.T) {
	release := make(chan struct{})
	c := &cache[int]{ttl: time.Minute, load: func() int {
		<-release
		return 42
	}}

	v, loading, loaded := c.get()
	if loaded {
		t.Error("an unfetched cache claimed to be loaded")
	}
	if !loading {
		t.Error("the first get should start a load")
	}
	if v != 0 {
		t.Errorf("expected the zero value while loading, got %d", v)
	}

	close(release)
	waitFor(t, func() bool {
		_, _, l := c.get()
		return l
	})

	v, _, loaded = c.get()
	if !loaded || v != 42 {
		t.Errorf("after loading: value %d, loaded %v", v, loaded)
	}
}

// A real zero has to be distinguishable from an absent one, which is the whole
// point of tracking loaded separately from the value.
func TestALoadedZeroIsStillLoaded(t *testing.T) {
	c := &cache[int]{ttl: time.Minute, load: func() int { return 0 }}
	c.warm()

	v, _, loaded := c.get()
	if !loaded {
		t.Error("a completed load of zero was reported as not loaded")
	}
	if v != 0 {
		t.Errorf("expected 0, got %d", v)
	}
}

// invalidate must not throw a screen back to placeholders. A finished backup
// invalidates every view; if that cleared loaded, the dashboard would blank
// itself each time one ran, which is the opposite of what it is for.
func TestInvalidateKeepsTheScreenPopulated(t *testing.T) {
	c := &cache[int]{ttl: time.Minute, load: func() int { return 7 }}
	c.warm()

	c.invalidate()
	v, _, loaded := c.get()
	if !loaded {
		t.Error("invalidate cleared loaded, so the view would fall back to a skeleton")
	}
	if v != 7 {
		t.Errorf("stale value should still be served, got %d", v)
	}
}

// Storage that gives no answer is asked again as soon as somebody presses "Try again", and not
// a minute and a half later. The page reads the value again as soon as it is there, and that
// alone doesn't have it loaded once more.
func TestAValueWithoutAnAnswerIsLoadedAgainSoon(t *testing.T) {
	var loads atomic.Int32
	c := &cache[int]{ttl: time.Hour, again: 100 * time.Millisecond, failed: func(v int) bool { return v < 0 },
		load: func() int { return int(loads.Add(1)) - 2 }} // -1, 0, 1
	c.warm()
	if _, loading, _ := c.get(); loading || loads.Load() != 1 {
		t.Errorf("right after it there were %d loads, one going on: %v", loads.Load(), loading)
	}
	time.Sleep(150 * time.Millisecond)
	if _, loading, _ := c.get(); !loading {
		t.Error("a little later it was not loaded again")
	}
	waitFor(t, func() bool { v, loading, _ := c.get(); return v == 0 && !loading })
	time.Sleep(150 * time.Millisecond)
	if v, loading, _ := c.get(); v != 0 || loading {
		t.Errorf("with an answer it is loaded again: %d, %v", v, loading)
	}

	usage := func(u report.RepoUsage) DashboardView {
		var v DashboardView
		v.Repos = []report.RepoUsage{{Name: "Box", Reachable: true}, u}
		return v
	}
	for _, is := range []struct {
		what string
		v    DashboardView
		want bool
	}{
		{"all is read", usage(report.RepoUsage{Reachable: true}), false},
		{"no answer", usage(report.RepoUsage{Error: "timed out"}), true},
		{"in a drawer", usage(report.RepoUsage{Error: "not plugged in", Absent: "the drive BACKUP"}), false},
		{"no password", usage(report.RepoUsage{Error: "no password", Needs: "password"}), false},
	} {
		if got := noFigures(is.v); got != is.want {
			t.Errorf("%s: %v", is.what, got)
		}
	}
	if notListed(snapshotList{errors: []RepoError{{Error: "x", Unplugged: true}}}) || !notListed(snapshotList{errors: []RepoError{{Error: "x"}}}) {
		t.Error("a list without a drive that isn't there counts as failed, or one that couldn't be read doesn't")
	}
}

// An invalidation that lands while a load is running must not be lost. The
// load in flight read its figures before the change, so it cannot be the one
// stamped fresh: another load has to follow it.
func TestInvalidateDuringALoadLoadsAgain(t *testing.T) {
	var mu sync.Mutex
	value := 1
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	c := &cache[int]{ttl: time.Minute, load: func() int {
		mu.Lock()
		v := value
		mu.Unlock()
		entered <- struct{}{}
		<-release
		return v
	}}

	c.get()
	<-entered // the first load has read its figures
	// A backup finishes now, changing them, and invalidates.
	mu.Lock()
	value = 2
	mu.Unlock()
	c.invalidate()
	if _, loading, _ := c.get(); !loading {
		t.Fatal("a load was in flight, so get should report loading")
	}
	release <- struct{}{} // the first load returns its old figures
	select {
	case <-entered: // and a second one starts on its own
	case <-time.After(2 * time.Second):
		t.Fatal("the invalidation was lost: no second load started")
	}
	close(release)

	waitFor(t, func() bool {
		v, loading, _ := c.get()
		return v == 2 && !loading
	})
}

// Only one load may be in flight at a time, or opening a screen twice would
// spawn two restic processes against the same repository.
func TestConcurrentGetsStartOneLoad(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	c := &cache[int]{ttl: time.Minute, load: func() int {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return 1
	}}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.get() }()
	}
	wg.Wait()
	close(release)

	waitFor(t, func() bool {
		_, _, l := c.get()
		return l
	})
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("20 concurrent visits started %d loads, want 1", calls)
	}
}

// warm is a no-op once a value is there, so startup warming cannot duplicate
// work a visit has already started.
func TestWarmDoesNotReloadWhatIsAlreadyThere(t *testing.T) {
	calls := 0
	c := &cache[int]{ttl: time.Minute, load: func() int { calls++; return 1 }}
	c.warm()
	c.warm()
	c.warm()
	if calls != 1 {
		t.Errorf("warm ran the loader %d times, want 1", calls)
	}
}

// Home went on saying that a folder had no backup which had just got one, for as long as it
// took to read how much there is in the storage: up to a minute. What this PC knows by
// itself does not wait for that, and no load that began before puts back what was so then.
func TestWhatIsKnownHereDoesNotWaitForStorage(t *testing.T) {
	type view struct{ size, backups int }
	var mu sync.Mutex
	now := view{1, 1}
	read := func() view { mu.Lock(); defer mu.Unlock(); return now }
	started, finish := make(chan struct{}, 8), make(chan struct{})
	c := &cache[view]{ttl: time.Minute,
		load:  func() view { v := read(); started <- struct{}{}; <-finish; return v },
		quick: func(v view) view { v.backups = read().backups; return v },
	}
	shows := func(when string, want view) {
		t.Helper()
		if got, _, loaded := c.get(); got != want || !loaded {
			t.Errorf("%s it shows %+v, loaded %v; want %+v", when, got, loaded, want)
		}
	}
	change := func(v view) {
		mu.Lock()
		now = v
		mu.Unlock()
		c.invalidate()
		c.renew()
	}

	// Half of it is not made up into something to show before there is any.
	c.renew()
	if v, _, loaded := c.get(); loaded || v != (view{}) {
		t.Errorf("before anything was read it shows %+v, loaded %v", v, loaded)
	}
	<-started
	finish <- struct{}{}
	waitFor(t, func() bool { _, loading, _ := c.get(); return !loading })

	change(view{2, 2})
	shows("after a backup", view{1, 2})
	<-started // by being looked at
	change(view{3, 3})
	shows("after another, while the storage is read", view{1, 3})
	finish <- struct{}{}
	<-started // a second time: the first was from before that one
	shows("with what was read before it", view{2, 3})
	finish <- struct{}{}
	waitFor(t, func() bool { v, _, _ := c.get(); return v == view{3, 3} })
}

// Of two changes close to each other the second is the one that stays, and what was loaded
// meanwhile is newer than either.
func TestTheLastChangeIsTheOneShown(t *testing.T) {
	for _, loadedMeanwhile := range []bool{false, true} {
		var state, calls atomic.Int32
		entered, release := make(chan struct{}), make(chan struct{})
		c := &cache[int32]{ttl: time.Minute, load: func() int32 { return 10 * state.Load() }}
		c.warm()
		c.quick = func(int32) int32 {
			v := state.Load()
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return v
		}
		state.Store(1)
		var wg sync.WaitGroup
		wg.Go(c.renew)
		<-entered
		state.Store(2)
		want := int32(2)
		if loadedMeanwhile {
			c.refresh()
			want = 20
		} else {
			wg.Go(c.renew)
			time.Sleep(20 * time.Millisecond) // for it to get ahead of the first, if it could
		}
		close(release)
		wg.Wait()
		if v := c.peek(); v != want {
			t.Errorf("loaded meanwhile %v: it shows %d, want %d", loadedMeanwhile, v, want)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the load to finish")
}

// The Snapshots screen reads sv.snapshots, sv.loaded and sv.loading. Changing
// the method from a bare slice to a wrapper is exactly the kind of change that
// silently turns a full table into "No snapshots yet", so the field names the
// frontend depends on are pinned here.
func TestSnapshotsViewJSONShape(t *testing.T) {
	b, err := json.Marshal(SnapshotsView{
		Snapshots: []SnapshotView{{ID: "abc1234"}},
		Loading:   true,
		Loaded:    true,
		Errors:    []RepoError{{Repo: "bulk-archive", Error: "timeout", Kept: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"snapshots", "loading", "loaded", "errors"} {
		if _, ok := got[key]; !ok {
			t.Errorf("the frontend reads sv.%s, which is not in %s", key, b)
		}
	}
	list, ok := got["snapshots"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("snapshots did not marshal as a one-element list: %s", b)
	}
	// And each error's fields, which the banners are worded from.
	errs, _ := got["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("errors did not marshal as a one-element list: %s", b)
	}
	e, _ := errs[0].(map[string]any)
	if e["repo"] != "bulk-archive" || e["error"] != "timeout" || e["kept"] != true {
		t.Errorf("the frontend reads e.repo, e.error and e.kept: %s", b)
	}
}

// Same for the view that carries the flags inline.
func TestDashboardExposesLoaded(t *testing.T) {
	for _, v := range []any{DashboardView{Loaded: true}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got["loaded"] != true {
			t.Errorf("%T did not expose loaded:true — %s", v, b)
		}
	}
}
