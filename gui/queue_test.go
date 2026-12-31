package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Each test gets its own runner, because the real one is a package global and
// tests that shared it would queue behind each other.
func newRunner(t *testing.T) *jobs {
	t.Helper()
	old := runner
	runner = &jobs{}
	t.Cleanup(func() { runner = old })
	return runner
}

// waitUntil is patient, because what it waits for may take restic several starts, and a PC
// that runs eight tests at once is slow to start anything.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The bug this exists for: adding a source while another is backing up said it
// had been added, then silently never ran it. The second must wait, not vanish.
func TestSecondJobWaitsInsteadOfBeingDropped(t *testing.T) {
	j := newRunner(t)
	j.maxBackups = 1 // the queue, not the lanes, is under test

	release := make(chan struct{})
	var order []string
	var mu sync.Mutex
	work := func(name string) func(ctx context.Context) {
		return func(ctx context.Context) {
			<-release
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			j.finish(ctx, false, name+" done")
		}
	}

	if msg := j.enqueue("backup", "first", "a", work("first")); msg != "" {
		t.Fatalf("first: %s", msg)
	}
	waitUntil(t, "the first job to start", func() bool { return j.snapshot().Running })

	if msg := j.enqueue("backup", "second", "b", work("second")); msg != "" {
		t.Fatalf("second was refused: %s", msg)
	}

	st := j.snapshot()
	if len(st.Waiting) != 1 || st.Waiting[0].TargetID != "b" {
		t.Fatalf("the second job is not shown as waiting: %+v", st.Waiting)
	}

	close(release)
	waitUntil(t, "both jobs to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 2
	})

	mu.Lock()
	defer mu.Unlock()
	if order[0] != "first" || order[1] != "second" {
		t.Errorf("ran in the wrong order: %v", order)
	}
}

// Queueing the same thing twice is a double click, not a request to do it
// twice — and the second run would be against a repository the first has just
// finished writing.
func TestTheSameJobIsNotQueuedTwice(t *testing.T) {
	j := newRunner(t)
	release := make(chan struct{})
	var runs int
	var mu sync.Mutex

	work := func(ctx context.Context) {
		<-release
		mu.Lock()
		runs++
		mu.Unlock()
		j.finish(ctx, false, "done")
	}

	if msg := j.enqueue("backup", "src", "a", work); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "it to start", func() bool { return j.snapshot().Running })

	if msg := j.enqueue("backup", "src", "a", work); msg == "" {
		t.Error("the running job was queued again")
	}
	if msg := j.enqueue("backup", "other", "b", work); msg != "" {
		t.Fatal(msg)
	}
	if msg := j.enqueue("backup", "other", "b", work); msg == "" {
		t.Error("a waiting job was queued again")
	}

	// A different kind against the same target is a different operation.
	if msg := j.enqueue("archive", "src", "a", work); msg != "" {
		t.Errorf("archive of a backing-up source was refused: %s", msg)
	}

	close(release)
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })
	mu.Lock()
	defer mu.Unlock()
	if runs != 3 {
		t.Errorf("ran %d jobs, want 3", runs)
	}
}

// Queueing makes a wrong click cost ten minutes instead of nothing, so it has
// to be possible to take one back.
func TestQueuedJobCanBeCancelledBeforeItRuns(t *testing.T) {
	j := newRunner(t)
	j.maxBackups = 1 // the queue, not the lanes, is under test
	release := make(chan struct{})
	var ran []string
	var mu sync.Mutex
	work := func(name string) func(ctx context.Context) {
		return func(ctx context.Context) {
			<-release
			mu.Lock()
			ran = append(ran, name)
			mu.Unlock()
			j.finish(ctx, false, "done")
		}
	}

	_ = j.enqueue("backup", "first", "a", work("first"))
	waitUntil(t, "the first to start", func() bool { return j.snapshot().Running })
	_ = j.enqueue("backup", "second", "b", work("second"))
	_ = j.enqueue("backup", "third", "c", work("third"))

	a := &App{}
	if msg := a.CancelQueued("backup", "b"); msg != "" {
		t.Fatalf("CancelQueued: %s", msg)
	}
	if msg := a.CancelQueued("backup", "b"); msg == "" {
		t.Error("cancelling the same queued job twice reported success")
	}

	st := j.snapshot()
	if len(st.Waiting) != 1 || st.Waiting[0].TargetID != "c" {
		t.Fatalf("queue after cancel: %+v", st.Waiting)
	}

	close(release)
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 2 || ran[0] != "first" || ran[1] != "third" {
		t.Errorf("ran %v, want [first third]", ran)
	}
}

// Cancelling the running job must not throw away what is queued behind it.
func TestCancellingTheRunningJobKeepsTheQueue(t *testing.T) {
	j := newRunner(t)
	j.maxBackups = 1
	started := make(chan struct{})
	var ran []string
	var mu sync.Mutex

	_ = j.enqueue("backup", "first", "a", func(ctx context.Context) {
		close(started)
		<-ctx.Done() // cancelled
		mu.Lock()
		ran = append(ran, "first")
		mu.Unlock()
		j.finish(ctx, true, "cancelled")
	})
	<-started
	_ = j.enqueue("backup", "second", "b", func(ctx context.Context) {
		mu.Lock()
		ran = append(ran, "second")
		mu.Unlock()
		j.finish(ctx, false, "done")
	})

	a := &App{}
	if msg := a.CancelJob(""); msg != "" {
		t.Fatalf("CancelJob: %s", msg)
	}
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })

	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 2 || ran[1] != "second" {
		t.Errorf("ran %v — cancelling one job should not drop the rest", ran)
	}
}

// A job that returns without reporting would leave the state Running forever
// and strand everything behind it.
func TestAJobThatNeverFinishesDoesNotStrandTheQueue(t *testing.T) {
	j := newRunner(t)
	done := make(chan struct{})

	_ = j.enqueue("backup", "bad", "a", func(ctx context.Context) {}) // never calls finish
	_ = j.enqueue("backup", "good", "b", func(ctx context.Context) {
		j.finish(ctx, false, "done")
		close(done)
	})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the second job never ran — the queue stalled behind the first")
	}
	waitUntil(t, "the queue to empty", func() bool { return !j.busy() })
}

// A panicking job must not take the queue down with it.
func TestAPanickingJobDoesNotKillTheQueue(t *testing.T) {
	j := newRunner(t)
	done := make(chan struct{})

	_ = j.enqueue("backup", "boom", "a", func(ctx context.Context) { panic("boom") })
	_ = j.enqueue("backup", "good", "b", func(ctx context.Context) {
		j.finish(ctx, false, "done")
		close(done)
	})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a panic in one job stopped the queue")
	}
}

// End to end against the storage in your own settings: add one source,
// it starts backing up, add a second while it runs. The second must be queued
// and must actually run, not be reported as added and then ignored.
func TestAddingTwoSourcesInARowBacksUpBoth(t *testing.T) {
	if os.Getenv("SPARESHELF_LIVE_QUEUE") == "" {
		t.Skip("set SPARESHELF_LIVE_QUEUE=1 to run against your own storage")
	}
	a := &App{}
	stamp := time.Now().Format("150405")

	var ids []string
	for _, suffix := range []string{"one", "two"} {
		dir := t.TempDir()
		for i := 0; i < 3; i++ {
			p := filepath.Join(dir, suffix+string(rune('a'+i))+".txt")
			if err := os.WriteFile(p, []byte("queue drill "+time.Now().Format(time.RFC3339Nano)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		name := "queue-drill-" + stamp + "-" + suffix
		if msg := a.AddFolder(dir, FolderChoices{Name: name, Category: "projects", Schedule: "manual", Priority: "normal"}); msg != "" {
			t.Fatalf("adding %s: %s", name, msg)
		}
		id := configIDFor(t, a, name)
		ids = append(ids, id)
		t.Cleanup(func() { _ = a.RemoveSource(id) })

		// No wait between the two — that is the whole point.
		if suffix == "one" {
			st := a.Job()
			t.Logf("after the first add: running=%v target=%q", st.Running, st.Target)
		}
	}

	st := a.Job()
	t.Logf("after the second add: running=%q, waiting=%d", st.Target, len(st.Waiting))
	if !st.Running && len(st.Waiting) == 0 {
		t.Fatal("neither source is running or queued")
	}

	// Drain.
	deadline := time.Now().Add(15 * time.Minute)
	for runner.busy() {
		if time.Now().After(deadline) {
			t.Fatal("the queue did not drain in 15 minutes")
		}
		time.Sleep(2 * time.Second)
	}

	// Both must have snapshots, which is the claim the interface made.
	for _, id := range ids {
		repoName := firstStorage(t, a, id)
		p := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
		if p.Error != "" {
			t.Fatalf("checking %s: %s", id, p.Error)
		}
		if p.Count == 0 {
			t.Errorf("%s was added but never backed up", id)
			continue
		}
		t.Logf("%s: %d snapshot(s)", p.Name, p.Count)

		// Clean up after ourselves rather than leaving drill data on the box.
		if msg := a.StartDeleteRemote("source", id, repoName, p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
			t.Logf("could not clean up %s: %s", id, msg)
			continue
		}
		awaitJob(t, a, 15*time.Minute)
	}
}

// End to end against the storage in your own settings: a folder that is mostly
// build output, archived with "free the space". Only the stored part used to be
// deleted, so the folder stayed nearly as large as before.
func TestArchiveFreesExcludedFilesToo(t *testing.T) {
	if os.Getenv("SPARESHELF_LIVE_ARCHIVE") == "" {
		t.Skip("set SPARESHELF_LIVE_ARCHIVE=1 to run against your own storage")
	}
	a := &App{}

	// t.TempDir cleans up, but the point of the test is that the tree is gone;
	// a fixed directory makes the leftovers inspectable if it fails.
	dir := t.TempDir()
	mk := func(rel string, size int) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Real work: 3 files.
	mk("src/main.ts", 1000)
	mk("src/util.ts", 1000)
	mk("README.md", 500)
	// Build output and dependencies, skipped: 5 files, much larger.
	mk("node_modules/react/index.js", 200_000)
	mk("node_modules/react/pkg.json", 200_000)
	mk("node_modules/lodash/a.js", 200_000)
	mk("dist/bundle.js", 200_000)
	mk("build/out.map", 200_000)

	name := "archive-drill-" + time.Now().Format("150405")
	// dist and build are ordinary words, so they are skipped only when ticked.
	ticked := []string{config.FolderPattern("dist"), config.FolderPattern("build")}
	as := FolderChoices{Name: name, Category: "projects", Schedule: "manual", Priority: "normal", Skip: ticked}
	if msg := a.AddFolder(dir, as); msg != "" {
		t.Fatalf("AddFolder: %s", msg)
	}
	id := configIDFor(t, a, name)
	t.Cleanup(func() { _ = a.RemoveSource(id) })
	awaitJob(t, a, 10*time.Minute) // the add starts the first backup

	p := a.PreviewArchive(id)
	if p.Error != "" {
		t.Fatalf("preview: %s", p.Error)
	}
	t.Logf("preview: %d stored (%d B), %d excluded (%d B)",
		p.StoredFiles, p.StoredBytes, p.ExcludedFiles, p.ExcludedBytes)
	if p.StoredFiles != 3 {
		t.Errorf("expected 3 real files, preview says %d", p.StoredFiles)
	}
	if p.ExcludedFiles != 5 {
		t.Errorf("expected 5 excluded files, preview says %d", p.ExcludedFiles)
	}

	if msg := a.StartArchiveSource(id, skippedIn(p)); msg != "" {
		t.Fatalf("StartArchiveSource: %s", msg)
	}
	awaitJob(t, a, 15*time.Minute)

	// The whole point: nothing should be left.
	var left []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			left = append(left, p)
		}
		return nil
	})
	if len(left) != 0 {
		t.Errorf("%d file(s) left on disk after freeing the space: %v", len(left), left)
	}

	// And it must be restorable — the stored half, at least.
	if msg := a.StartRestoreSource(id, "", "newer", 0); msg != "" {
		t.Fatalf("StartRestoreSource: %s", msg)
	}
	awaitJob(t, a, 15*time.Minute)

	for _, want := range []string{"src/main.ts", "src/util.ts", "README.md"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(want))); err != nil {
			t.Errorf("%s was not restored: %v", want, err)
		}
	}
	// The excluded files are in no backup, so they must NOT come back — if they
	// did, they were stored after all and the exclude did nothing.
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err == nil {
		t.Error("node_modules came back from the snapshot, so it was being stored")
	}

	// Clean the drill data off the box.
	repoName := firstStorage(t, a, id)
	d := a.PreviewRemoteDelete(context.Background(), "source", id, repoName)
	if d.Error == "" && d.Count > 0 {
		if msg := a.StartDeleteRemote("source", id, repoName, d.SnapshotIDs, d.ArchivedAs, d.LastCopy); msg == "" {
			awaitJob(t, a, 15*time.Minute)
		}
	}
}

// Two backups run side by side; a third waits for a lane. Anything else waits
// for every lane to empty, and nothing starts beside it — not even a backup
// queued after it while a lane is free.
func TestBackupsShareLanesAndEverythingElseRunsAlone(t *testing.T) {
	j := newRunner(t)
	var mu sync.Mutex
	running := map[string]bool{}
	var log []string
	release := map[string]chan struct{}{}
	work := func(name string) func(context.Context) {
		release[name] = make(chan struct{})
		return func(ctx context.Context) {
			mu.Lock()
			running[name] = true
			var others []string
			for n := range running {
				if n != name {
					others = append(others, n)
				}
			}
			log = append(log, fmt.Sprintf("%s beside %d", name, len(others)))
			mu.Unlock()
			j.progress(ctx, func(s *JobState) { s.Phase = name + " working" })
			<-release[name]
			mu.Lock()
			delete(running, name)
			mu.Unlock()
			j.finish(ctx, false, name+" done")
		}
	}
	isRunning := func(name string) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return running[name] }
	}

	_ = j.enqueue("backup", "a", "a", work("a"))
	_ = j.enqueue("backup", "b", "b", work("b"))
	_ = j.enqueue("backup", "c", "c", work("c"))
	_ = j.enqueue("check", "repo", "repo", work("check"))
	_ = j.enqueue("backup", "d", "d", work("d"))
	waitUntil(t, "a and b to run together and report", func() bool {
		n := 0
		for _, l := range j.snapshot().Lanes {
			if strings.HasSuffix(l.Phase, " working") {
				n++
			}
		}
		return n == 2
	})

	st := j.snapshot()
	if len(st.Lanes) != 2 || len(st.Waiting) != 3 {
		t.Fatalf("lanes %d waiting %d", len(st.Lanes), len(st.Waiting))
	}
	phases := map[string]bool{}
	for _, l := range st.Lanes {
		phases[l.Phase] = true
	}
	if !phases["a working"] || !phases["b working"] {
		t.Errorf("each lane should report its own progress: %v", phases)
	}
	if msg := (&App{}).CancelJob("nope"); msg == "" {
		t.Error("cancelling something not running reported success")
	}

	close(release["a"])
	waitUntil(t, "c to take a's lane", isRunning("c"))
	close(release["b"])
	close(release["c"])
	waitUntil(t, "the check to start", isRunning("check"))
	time.Sleep(20 * time.Millisecond)
	if isRunning("d")() {
		t.Fatal("a backup started beside the check")
	}
	close(release["check"])
	waitUntil(t, "d to run", isRunning("d"))
	close(release["d"])
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })

	mu.Lock()
	defer mu.Unlock()
	for _, l := range log {
		if strings.HasPrefix(l, "check ") && l != "check beside 0" {
			t.Errorf("the check ran beside something: %s", l)
		}
		if strings.HasPrefix(l, "d ") && l != "d beside 0" {
			t.Errorf("d ran beside something: %s", l)
		}
	}
	if s := j.snapshot(); s.Running || s.Message != "d done" {
		t.Errorf("final state %+v", s)
	}
}

// copyJob is the backup of a source into one storage, on a device.
func copyJob(source, repo, device string, run func(context.Context)) queued {
	return queued{QueuedJob: QueuedJob{Kind: "backup", Target: source, TargetID: source, Repo: repo}, device: device, run: run}
}

// A folder's backups to two storages are two jobs, that can run side by side. To the
// queue they were one and the same: the second was turned away as already running.
func TestAFolderInTwoStoragesIsTwoJobs(t *testing.T) {
	j := newRunner(t)
	release := make(chan struct{})
	work := func(ctx context.Context) { <-release; j.finish(ctx, false, "done") }
	for _, repo := range []string{"Box", "USB"} {
		if msg := j.add(copyJob("docs", repo, repo, work)); msg != "" {
			t.Fatalf("to %s: %s", repo, msg)
		}
	}
	waitUntil(t, "both to run", func() bool { return len(j.snapshot().Lanes) == 2 })
	if msg := j.add(copyJob("docs", "USB", "USB", work)); msg != "docs is already running" {
		t.Errorf("a second backup to the same storage: %q", msg)
	}
	if !j.holds("backup", "docs") || !j.holdsIn("backup", "docs", "USB") || j.holdsIn("backup", "docs", "Attic") || j.holds("archive", "docs") {
		t.Error("the runner does not know what it runs")
	}
	repos := map[string]bool{}
	for _, l := range j.snapshot().Lanes {
		repos[l.Repo] = true
	}
	if !repos["Box"] || !repos["USB"] {
		t.Errorf("the page is told of backups to %v", repos)
	}
	close(release)
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })
	if j.holds("backup", "docs") {
		t.Error("it is still held")
	}
}

// handWork is a runner whose jobs each run until the test says that they are done.
type handWork struct {
	t *testing.T
	*jobs
	mu      sync.Mutex
	at      map[string]bool // which of them run, and whether as one more than there are places for
	release map[string]chan struct{}
}

func byHand(t *testing.T) *handWork {
	return &handWork{t: t, jobs: newRunner(t), at: map[string]bool{}, release: map[string]chan struct{}{}}
}

func (w *handWork) begin(kind, name, device string, short bool) {
	w.t.Helper()
	done := make(chan struct{})
	w.mu.Lock()
	w.release[name] = done
	w.mu.Unlock()
	q := copyJob(name, "to "+device, device, func(ctx context.Context) {
		extra, repo := w.extra(ctx), &restic.Repo{Streams: backupSessions}
		if w.share(ctx, repo); (repo.Streams == 1) != extra {
			w.t.Errorf("%s has %d sessions", name, repo.Streams)
		}
		w.mu.Lock()
		w.at[name] = extra
		w.mu.Unlock()
		<-done
		w.mu.Lock()
		delete(w.at, name)
		w.mu.Unlock()
		w.finish(ctx, false, name+" done")
	})
	q.Kind, q.short = kind, short
	if msg := w.jobs.add(q); msg != "" {
		w.t.Fatalf("%s: %s", name, msg)
	}
}

func (w *handWork) done(names ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, name := range names {
		close(w.release[name])
	}
}

// now is that these run and no others. One with a "+" runs beside as many as there are places for.
func (w *handWork) now(want ...string) {
	w.t.Helper()
	slices.Sort(want)
	see := func() []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		var got []string
		for name, extra := range w.at {
			if extra {
				name += "+"
			}
			got = append(got, name)
		}
		slices.Sort(got)
		return got
	}
	waitUntil(w.t, fmt.Sprintf("%q to run", want), func() bool { return slices.Equal(see(), want) })
	time.Sleep(10 * time.Millisecond) // for one that should not have started
	if got := see(); !slices.Equal(got, want) {
		w.t.Fatalf("%q run, want %q", got, want)
	}
}

// A copy for the USB drive takes minutes, and stood behind two uploads that took all
// night. It starts beside those, for nothing else goes to its drive. More than two at
// once to one server would be more than it allows, so those still wait.
func TestABackupToAnotherDeviceDoesNotWaitForTheUploads(t *testing.T) {
	w := byHand(t)
	add := func(kind, name, device string) { t.Helper(); w.begin(kind, name, device, false) }
	free := func(device string, want bool) {
		t.Helper()
		if got := w.backupLaneFree(device, false); got != want {
			t.Errorf("room for a backup to %s: %v, want %v", device, got, want)
		}
		if why := w.inTheWay(device); (why == "") != want {
			t.Errorf("a backup to %s waits for %q", device, why)
		}
	}

	free("box", true)
	add("backup", "a", "box")
	add("backup", "b", "box")
	w.now("a", "b")
	free("box", false)
	free("usb", true)
	add("backup", "c", "box")
	w.now("a", "b")
	add("backup", "photos", "usb") // passes c, which has to wait in any case
	w.now("a", "b", "photos")
	free("usb", false)
	free("nas", true)
	add("backup", "films", "usb")
	w.now("a", "b", "photos")

	// A check needs all of it to itself, and is not to be passed for ever.
	add("check", "check", "")
	free("nas", false)
	add("backup", "late", "nas")
	w.now("a", "b", "photos")

	w.done("photos")
	w.now("a", "b", "films")
	w.done("a") // two are left, and only the first to a device may be a third
	w.now("b", "films")
	w.done("films")
	w.now("b", "c")
	w.done("b", "c")
	w.now("check")
	w.done("check")
	w.now("late")
	w.done("late")
	waitUntil(t, "the queue to drain", func() bool { return !w.busy() })
}

// Two folders with some hundred gigabytes each took both places for days, and whatever
// changed in the others by then was in no backup, for want of a few minutes.
func TestAShortBackupDoesNotWaitForTheUploads(t *testing.T) {
	w := byHand(t)
	w.begin("backup", "Videos", "box", false)
	if why := w.inTheWay("box"); why != "" {
		t.Errorf("with one place left a backup waits for %q", why)
	}
	w.begin("backup", "Pictures", "box", false)
	w.now("Pictures", "Videos")
	if why := w.inTheWay("box"); why != "the backups of Videos and Pictures" {
		t.Errorf("a backup waits for %q", why)
	}
	if w.backupLaneFree("box", false) || !w.backupLaneFree("box", true) {
		t.Error("there is no place left, except for one that is soon done")
	}
	w.begin("backup", "Music", "box", false)
	w.begin("backup", "Letters", "box", true)
	w.now("Pictures", "Videos", "Letters+")

	// Only one of them: the server would refuse more.
	w.begin("backup", "Diary", "box", true)
	w.now("Pictures", "Videos", "Letters+")
	if w.backupLaneFree("box", true) {
		t.Error("there is a place more though it is taken")
	}
	w.done("Letters")
	w.now("Pictures", "Videos", "Diary+")

	// Music was there first, and has the next place that is one. The one beside does not
	// hold it back, or one short one after another would do that for good.
	w.done("Videos")
	w.now("Pictures", "Music", "Diary+")
	w.done("Diary")
	w.now("Pictures", "Music")

	// Of one that waits it can turn out later, and nothing comes of it for one that does not.
	notes := QueuedJob{Kind: "backup", TargetID: "Notes", Repo: "to box"}
	w.begin("backup", "Notes", "box", false)
	w.now("Pictures", "Music")
	if !w.waits(notes) {
		t.Error("it is said not to wait")
	}
	w.letPast(notes)
	w.now("Pictures", "Music", "Notes+")
	if w.waits(notes) {
		t.Error("it is said to wait still")
	}
	w.letPast(notes)
	w.done("Notes")

	// One that goes to a drive takes no place of theirs either.
	w.begin("backup", "Films", "usb", false)
	w.begin("backup", "Mail", "box", true)
	w.now("Pictures", "Music", "Films", "Mail+")
	w.done("Pictures", "Music", "Films", "Mail")
	waitUntil(t, "the queue to drain", func() bool { return !w.busy() })

	// What else is at work has all of it to itself, and it is said in words that fit: the name
	// can be that of a file, and the monitor is told of this.
	for kind, says := range map[string]string{
		"restore": "a restore", "archive": "the archiving of a folder", "delete": "a deletion", "check": "a check", "prune": "a cleanup",
	} {
		w.begin(kind, "letter to Ann.txt", "", false)
		w.now("letter to Ann.txt")
		if why := w.inTheWay("box"); why != says || w.backupLaneFree("box", true) {
			t.Errorf("during a %s a backup waits for %q", kind, why)
		}
		w.done("letter to Ann.txt")
		waitUntil(t, "it to end", func() bool { return !w.busy() })
	}
}

// A Cancel meant for a job that has since finished must not stop the next job
// on the same target: the click names a job, not a target.
func TestCancelByIDLeavesALaterJobOnTheSameTarget(t *testing.T) {
	j := newRunner(t)
	j.maxBackups = 1

	_ = j.enqueue("backup", "docs", "a", func(ctx context.Context) { j.finish(ctx, false, "done") })
	waitUntil(t, "the first to finish", func() bool { return !j.busy() })
	first := j.snapshot().JobID
	if first == 0 {
		t.Fatal("a finished job carries no ID")
	}

	stop := make(chan struct{})
	_ = j.enqueue("backup", "docs", "a", func(ctx context.Context) {
		select {
		case <-ctx.Done():
			j.finish(ctx, true, text(context.Cause(ctx)))
		case <-stop:
			j.finish(ctx, false, "done")
		}
	})
	waitUntil(t, "the second to start", func() bool { return j.snapshot().Running })
	second := j.snapshot().JobID
	if second == first {
		t.Fatalf("both jobs have ID %d", first)
	}

	a := &App{}
	if msg := a.CancelJobID(first); msg == "" {
		t.Error("cancelling a finished job's ID reported success")
	}
	if !j.snapshot().Running {
		t.Fatal("cancelling the old ID stopped the new job")
	}
	if msg := a.CancelJobID(second); msg != "" {
		t.Fatalf("CancelJobID(second): %s", msg)
	}
	waitUntil(t, "the second to stop", func() bool { return !j.busy() })
	if st := j.snapshot(); !st.Cancelled {
		t.Errorf("second job ended %+v, want cancelled", st)
	}
	close(stop)
}

// The queue's own × names the job by ID.
func TestCancelQueuedJobByID(t *testing.T) {
	j := newRunner(t)
	j.maxBackups = 1
	release := make(chan struct{})
	hold := func(ctx context.Context) { <-release; j.finish(ctx, false, "done") }

	_ = j.enqueue("backup", "first", "a", hold)
	waitUntil(t, "the first to start", func() bool { return j.snapshot().Running })
	_ = j.enqueue("backup", "second", "b", hold)
	w := j.snapshot().Waiting
	if len(w) != 1 || w[0].ID == 0 {
		t.Fatalf("waiting: %+v", w)
	}
	if msg := (&App{}).CancelQueuedJob(w[0].ID); msg != "" {
		t.Fatalf("CancelQueuedJob: %s", msg)
	}
	if n := len(j.snapshot().Waiting); n != 0 {
		t.Errorf("%d still waiting", n)
	}
	close(release)
	waitUntil(t, "the queue to drain", func() bool { return !j.busy() })
}
