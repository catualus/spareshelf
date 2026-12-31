package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/power"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// jobs runs queued operations, one at a time — except backups, which may run
// side by side.
//
// Serialising is correctness, not simplicity: check, prune and delete take an
// exclusive restic lock, and an archive racing a backup could delete local
// files while they were still being read. Refusing a second request because
// of that was the wrong conclusion, though: adding two sources in a row is
// ordinary, and the second being told "something is already running" reads as
// it having been added and then ignored. So the second waits.
//
// Backups are the exception. restic's backup lock is shared, so two backups —
// of one repository or two — do not get in each other's way; and a single SSH
// stream to the storage box carries a fraction of what the link can, so a
// second backup is close to free throughput. One more may run beside those if
// nothing is being backed up to where it goes: a copy for the USB drive is done
// in minutes, and is not to wait for an upload that takes all night. And so may one
// that is soon done, whatever is going there: two folders with some hundred gigabytes
// each took both places for days, and what changed in the others by then was in no
// backup. Everything else still runs alone: it waits for every lane to empty, and
// nothing starts beside it.
//
// While there is a limit for uploads there is one place for all that goes over the
// internet, and the one more for what is soon done: see wayTo and shareOf. It is the
// limit that holds a backup back then, and two of them at once would be done no sooner.
//
// The queue is first come, first served, except that a backup which waits for a
// lane lets those past it that need not. A check holds back the backups behind
// it even while a lane is free; letting them past would starve exactly the jobs
// that need the repository to themselves.
type jobs struct {
	mu    sync.Mutex
	queue []queued
	lanes []*lane

	// maxBackups is how many backups may run at once, but for the first to each
	// device and one that is soon done. Zero means the default.
	maxBackups int
	// last is the lane that most recently started or finished, which is the
	// one the job bar shows when nothing is running.
	last *lane
	// closing is set once Spareshelf has begun to quit, so the scheduler cannot
	// start something new while the running jobs are being stopped.
	closing bool
	// seq numbers every view in the order it was taken. Views are emitted
	// after the lock is released, so two can reach the page in the wrong
	// order; the page keeps the higher number.
	seq uint64
	// lastID is the last job ID handed out.
	lastID uint64
}

// lane is one job running, or the last one that ran in it.
type lane struct {
	busy    bool // occupied until its job's function returns
	state   JobState
	device  string // what its backup goes to; see wayTo
	extra   bool   // its backup is one more than there are places for; see queued.short
	cancel  context.CancelCauseFunc
	ctx     context.Context // the running job's, for why it stopped
	lastPub time.Time

	// moved is when the job last made measurable progress, and mark is what it
	// had done then. The watchdog compares against these.
	moved time.Time
	mark  int64
	// through is how many bytes restic has read and written for the job. See moving.
	through int64
	// instead, if set, is told once that the job stands still, and the job goes on.
	// See ifStalled.
	instead func(error)
}

const defaultParallelBackups = 2

var runner = &jobs{}

type laneKey struct{}

// laneOf is the lane a job's context belongs to.
func (j *jobs) laneOf(ctx context.Context) *lane {
	if ctx != nil {
		if l, ok := ctx.Value(laneKey{}).(*lane); ok {
			return l
		}
	}
	// Outside any job: whatever is running, for the callers that only ever
	// had one lane to think about.
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, l := range j.lanes {
		if l.busy {
			return l
		}
	}
	if len(j.lanes) > 0 {
		return j.lanes[0]
	}
	return &lane{}
}

// stallAfter is how long a running job may make no progress before it is
// cancelled.
//
// Failure injection showed why this is needed: pulling the connection out from
// under a backup does not fail it. restic keeps retrying with backoff, the
// progress display keeps showing a confident percentage and a rising estimate,
// and the job sits there — holding its lane, so everything behind it waits on
// a backup that is going nowhere.
//
// Fifteen minutes is chosen against the legitimate worst case rather than the
// typical one. What restic reads and writes counts as well, a megabyte at a time: see
// moving. Its own count only goes on when a pack has arrived, and with several on their
// way at once over a slow line that can take longer than this; a first backup was
// cancelled there every time. A quarter of an hour without even that is not a slow
// backup, it is a stopped one. One that only tries again and again is not told apart by
// it, but restic gives that up by itself, after a quarter of an hour as well.
const stallAfter = 15 * time.Minute

// quietStallAfter is the limit for jobs that report no progress at all while
// they work: prune, check and delete, an archive while the storage is asked
// whether it has everything, or while the files are deleted here, and whatever
// first goes through the files here, or a restore after it has written them. Their
// counters never move, so the fifteen-minute rule cancelled every prune that had
// more than a quarter of an hour of repacking to do, every time it ran. This is
// only a backstop against a run that has hung outright.
//
// What restic reads and writes counts for them, too. Without that the check of a large
// storage over a slow line was cancelled after four hours, on every day anew, and no
// check of it ever passed. The limit is not the shorter one for all that: restic can
// be busy with a large index for a long time, and read nothing meanwhile.
const quietStallAfter = 4 * time.Hour

func stallLimit(s JobState) time.Duration {
	switch {
	case s.Kind == "prune", s.Kind == "check", s.Kind == "delete", s.Kind == "repair",
		strings.HasPrefix(s.Phase, makingSure), atFilesHere(s.Phase):
		return quietStallAfter
	}
	return stallAfter
}

// atFilesHere reports whether a job in this phase has nothing to do with the storage.
func atFilesHere(phase string) bool {
	switch phase {
	case lookingForLinks, lookingThrough, deletingHere, lookingHere, comparing:
		return true
	}
	return false
}

// watchdog cancels a lane's job, the one with this ID, once it stops making
// progress.
func (j *jobs) watchdog(l *lane, id uint64) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	prev := time.Now()
	for range t.C {
		now := time.Now()
		// Time asleep is not time without progress: the job was frozen along
		// with everything else. Without this, every job running at suspend was
		// cancelled on wake and recorded as a failure.
		resumed := slept(prev, now)
		prev = now

		j.mu.Lock()
		running, same, what := l.state.Running, l.state.JobID == id, l.state.Target
		limit := stallLimit(l.state)
		if resumed || l.state.Phase == watching {
			l.moved = now // nor is time spent in front of a lock
		}
		stalled := l.still(now)
		cancel := l.cancel
		j.mu.Unlock()

		// The job finished, or a different one took its place.
		if !running || !same {
			return
		}
		if stalled >= limit && cancel != nil {
			log.Printf("jobs: %s has made no progress for %s — cancelling", what, stalled.Round(time.Second))
			if !j.giveUp(l, stalled) {
				return
			}
		}
	}
}

// still is for how long the lane's job has made no progress, as of now. The caller holds the
// lock.
func (l *lane) still(now time.Time) time.Duration {
	// One that hangs still sees to its lock, a few hundred bytes at a time.
	done := l.state.BytesDone + l.state.FilesDone + l.through>>20
	if done != l.mark {
		l.mark, l.moved = done, now
	}
	return now.Sub(l.moved)
}

// moving is told how much restic has read and written for the job that ctx belongs to.
func (j *jobs) moving(ctx context.Context, bytes int64) {
	l, ok := ctx.Value(laneKey{}).(*lane)
	if !ok {
		return // a page that is being filled
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	l.through += bytes
}

// giveUp ends a lane's job, which has made no progress for that long, or only what it is at if
// it has another way to go on. It reports whether the job goes on.
func (j *jobs) giveUp(l *lane, stalled time.Duration) bool {
	j.mu.Lock()
	why := stallError{
		after: stalled.Round(time.Minute),
		here:  atFilesHere(l.state.Phase),
		once:  slices.Contains([]string{"restore", "delete", "archive", "repair"}, l.state.Kind),
	}
	ctx, cancel, instead := l.ctx, l.cancel, l.instead
	l.instead, l.moved = nil, time.Now()
	j.mu.Unlock()
	if instead != nil {
		instead(why)
		return true
	}
	j.progress(ctx, func(s *JobState) { s.Phase = "no progress for " + why.lasted() + " — giving up" })
	cancel(why)
	return false
}

// ifStalled has the watchdog call do, once, should the job of ctx make no progress, and not
// cancel all of it. nil is that it may do that again.
func (j *jobs) ifStalled(ctx context.Context, do func(error)) {
	l := j.laneOf(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	l.instead = do
}

// snapshot is everything the job bar shows: the lane in front, every lane, and
// what is waiting.
func (j *jobs) snapshot() JobState {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.viewLocked()
}

func (j *jobs) viewLocked() JobState {
	var front *lane
	for _, l := range j.lanes {
		if l.state.Running {
			front = l
			break
		}
	}
	if front == nil {
		front = j.last
	}
	var s JobState
	if front != nil {
		s = front.state
	}
	j.seq++
	s.Seq = j.seq
	s.Waiting = j.waitingLocked()
	s.Lanes = nil
	for _, l := range j.lanes {
		if l.state.Running || l.state.Done {
			ls := l.state
			ls.Waiting, ls.Lanes = nil, nil
			s.Lanes = append(s.Lanes, ls)
		}
	}
	return s
}

// busy is "there is work in hand", covering every running job and anything
// queued.
//
// The scheduler needs this rather than Running alone: between two queued items
// nothing is briefly running, and a scheduler that jumped into that gap would
// put its own work ahead of what the user asked for.
func (j *jobs) busy() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.queue) > 0 {
		return true
	}
	for _, l := range j.lanes {
		if l.busy {
			return true
		}
	}
	return false
}

// running reports whether any job is running now.
func (j *jobs) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, l := range j.lanes {
		if l.state.Running {
			return true
		}
	}
	return false
}

// alone is the kind of the job that is running now, if that is one that runs alone, which is
// anything but a backup, and "" otherwise.
func (j *jobs) alone() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, l := range j.lanes {
		if l.busy && l.state.Kind != "backup" {
			return l.state.Kind
		}
	}
	return ""
}

// anyWaiting reports whether a job is queued behind those that run.
func (j *jobs) anyWaiting() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.queue) > 0
}

// isClosing reports whether Spareshelf has begun to quit.
func (j *jobs) isClosing() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closing
}

// holds reports whether a job of this kind for this target is running or
// waiting, whatever storage it is about. Callers ask this rather than reading
// enqueue's message for the word "already".
func (j *jobs) holds(kind, targetID string) bool {
	return j.has(func(q QueuedJob) bool { return q.Kind == kind && q.TargetID == targetID })
}

// holdsIn is holds for the one backup of a source that goes to repo.
func (j *jobs) holdsIn(kind, targetID, repo string) bool {
	return j.has(QueuedJob{Kind: kind, TargetID: targetID, Repo: repo}.same)
}

func (j *jobs) has(match func(QueuedJob) bool) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	running, waiting := j.hasLocked(match)
	return running || waiting
}

func (j *jobs) hasLocked(match func(QueuedJob) bool) (running, waiting bool) {
	running = slices.ContainsFunc(j.lanes, func(l *lane) bool {
		return l.busy && match(QueuedJob{ID: l.state.JobID, Kind: l.state.Kind, Target: l.state.Target,
			TargetID: l.state.TargetID, Repo: l.state.Repo})
	})
	return running, slices.ContainsFunc(j.queue, func(q queued) bool { return match(q.QueuedJob) })
}

// same reports whether two jobs do the same thing.
func (q QueuedJob) same(o QueuedJob) bool {
	return q.Kind == o.Kind && q.TargetID == o.TargetID && q.Repo == o.Repo
}

// backupLaneFree reports whether a backup to device would start at once if it
// were queued now, short being that it is soon done. A job that waits for every
// lane to empty must not be overtaken. The backups that wait can be: had there
// been a lane for one to this device, one of them would be in it.
func (j *jobs) backupLaneFree(device string, short bool) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.freeLocked(device, short)
}

func (j *jobs) freeLocked(device string, short bool) bool {
	if slices.ContainsFunc(j.queue, func(q queued) bool { return q.Kind != "backup" }) {
		return false
	}
	l, _ := j.laneForLocked("backup", device, short)
	return l != nil
}

// inTheWay is what a backup to device that isn't soon done waits for, as it is put into a
// sentence, or "" if it could start now. It names the folders that are being backed up. What
// else is at work it doesn't name, since that can be a file, and the monitor is told of this.
func (j *jobs) inTheWay(device string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.freeLocked(device, false) {
		return ""
	}
	var kinds, backups []string
	for _, l := range j.lanes {
		if l.busy {
			kinds = append(kinds, l.state.Kind)
			if device != theInternet || l.device == device { // one to a drive takes no place there
				backups = append(backups, l.state.Target)
			}
		}
	}
	for _, q := range j.queue {
		kinds = append(kinds, q.Kind)
	}
	for _, kind := range kinds {
		switch kind {
		case "backup":
		case "restore", "check", "repair":
			return "a " + kind
		case "prune":
			return "a cleanup"
		case "archive":
			return "the archiving of a folder"
		case "delete":
			return "a deletion"
		default:
			return "something else"
		}
	}
	return plural(len(backups), "the backup of ", "the backups of ") + someOf(backups)
}

// letPast has a backup that waits start beside as many as there are places for, as it is soon
// done.
func (j *jobs) letPast(q QueuedJob) {
	j.mu.Lock()
	i := slices.IndexFunc(j.queue, func(o queued) bool { return o.same(q) })
	if i < 0 {
		j.mu.Unlock()
		return // started or dropped meanwhile
	}
	j.queue = slices.Clone(j.queue)
	j.queue[i].short = true
	j.dispatchLocked()
	s := j.viewLocked()
	j.mu.Unlock()
	emit(s)
}

// reroute gives the backups that run and those that wait another device each, by the storage
// that they go to. One that runs was no company to those that came once there was a limit for
// uploads, and there were more of them at a time than before.
func (j *jobs) reroute(device map[string]string) {
	j.mu.Lock()
	for _, l := range j.lanes {
		if to := device[l.state.Repo]; to != "" && l.busy && l.state.Kind == "backup" {
			l.device = to
		}
	}
	j.queue = slices.Clone(j.queue)
	for i, q := range j.queue {
		if to := device[q.Repo]; to != "" && q.Kind == "backup" {
			j.queue[i].device = to
		}
	}
	j.dispatchLocked()
	s := j.viewLocked()
	j.mu.Unlock()
	emit(s)
}

// waits reports whether this job is queued behind others.
func (j *jobs) waits(q QueuedJob) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	_, waiting := j.hasLocked(q.same)
	return waiting
}

// extra reports whether the job of ctx is a backup beside as many as there are places for.
func (j *jobs) extra(ctx context.Context) bool {
	l, ok := ctx.Value(laneKey{}).(*lane)
	if !ok {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return l.extra
}

// share gives the backup of ctx its part of what there is for all of them.
func (j *jobs) share(ctx context.Context, repo *restic.Repo) {
	extra := j.extra(ctx)
	if extra {
		repo.Streams = 1 // the other two have most of what a server allows
	}
	repo.Upload = shareOf(repo.Upload, extra)
}

// enqueue adds work to the queue, starting it at once if it can. It returns ""
// when the work was accepted.
//
// run is handed a context that is cancelled when the job is cancelled or the
// work returns; it must call finish with that context exactly once.
func (j *jobs) enqueue(kind, target, targetID string, run func(context.Context)) string {
	return j.add(queued{QueuedJob: QueuedJob{Kind: kind, Target: target, TargetID: targetID}, run: run})
}

// add is enqueue for a job that has more to it.
func (j *jobs) add(q queued) string {
	j.mu.Lock()

	if j.closing {
		j.mu.Unlock()
		return "Spareshelf is quitting"
	}

	// The same thing twice is a double click or an over-eager scheduler, not a
	// request to do it twice. Queueing both would mean the second runs against
	// a repository the first has just finished writing, for no benefit.
	if running, waiting := j.hasLocked(q.same); running || waiting {
		j.mu.Unlock()
		if running {
			return q.Target + " is already running"
		}
		return q.Target + " is already waiting to run"
	}

	j.lastID++
	q.ID = j.lastID
	j.queue = append(j.queue, q)
	j.dispatchLocked()
	s := j.viewLocked()
	j.mu.Unlock()

	emit(s)
	return ""
}

// waitingLocked lists the queue without the closures. Caller holds the lock.
func (j *jobs) waitingLocked() []QueuedJob {
	if len(j.queue) == 0 {
		return nil
	}
	out := make([]QueuedJob, len(j.queue))
	for i, q := range j.queue {
		out[i] = q.QueuedJob
	}
	return out
}

// laneForLocked is the lane a job of this kind may start in now, or nil if it
// has to wait. extra is that every place is taken and this is the one more that
// there is for a backup that is soon done. Caller holds the lock.
func (j *jobs) laneForLocked(kind, device string, short bool) (free *lane, extra bool) {
	max := j.maxBackups
	if max <= 0 {
		max = defaultParallelBackups
	}
	if device == theInternet {
		max = 1
	}
	places := 0      // that are taken
	beside := false  // one of those goes to the same device
	another := false // and there is one more that is soon done
	for _, l := range j.lanes {
		switch {
		case !l.busy:
			if free == nil {
				free = l
			}
		case kind != "backup" || l.state.Kind != "backup":
			return nil, false
		case l.extra:
			another = true
		default:
			places++
			beside = beside || l.device == device
		}
	}
	extra = beside && places >= max
	if extra && (!short || another) {
		return nil, false
	}
	if free == nil {
		free = &lane{}
		j.lanes = append(j.lanes, free)
	}
	return free, extra
}

// dispatchLocked starts what can start, in the order of the queue. Caller holds
// the lock.
func (j *jobs) dispatchLocked() {
	for i := 0; i < len(j.queue); {
		next := j.queue[i]
		l, extra := j.laneForLocked(next.Kind, next.device, next.short)
		if l == nil {
			if next.Kind != "backup" {
				return
			}
			i++ // one that goes somewhere else may not have to wait
			continue
		}
		j.queue = slices.Delete(slices.Clone(j.queue), i, i+1)

		ctx, cancel := context.WithCancelCause(context.Background())
		ctx = context.WithValue(ctx, laneKey{}, l)
		l.busy, l.device, l.extra = true, next.device, extra
		l.state = JobState{
			Running: true, Kind: next.Kind, Target: next.Target, TargetID: next.TargetID, Repo: next.Repo,
			JobID: next.ID, Phase: "starting",
		}
		l.cancel, l.ctx = cancel, ctx
		l.moved, l.mark, l.through, l.instead = time.Now(), 0, 0, nil
		j.last = l
		go j.runLane(l, next, ctx, cancel)
	}
}

// runLane runs one job in its lane, then hands the lane to whatever can use
// it next.
func (j *jobs) runLane(l *lane, next queued, ctx context.Context, cancel context.CancelCauseFunc) {
	go j.watchdog(l, next.ID)

	// Idle sleep must not cut a job off: an upload interrupted every time the
	// machine dozes never finishes. Released once this lane is free again.
	awake := power.Hold(next.Kind + " " + next.Target)
	defer awake()

	// Anything that panics must not take the queue down with it, or one bad
	// job would strand everything behind it.
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("jobs: %s panicked: %v", next.TargetID, r)
				j.finish(ctx, true, fmt.Sprintf("%s failed unexpectedly", next.Target))
			}
		}()
		next.run(ctx)
	}()
	cancel(nil)

	// A body that returned without calling finish would leave the state
	// saying Running forever. Every path through every job does call it, which
	// is exactly why a mistake here would be invisible until the queue stopped
	// moving.
	j.mu.Lock()
	stuck := l.state.Running
	j.mu.Unlock()
	if stuck {
		log.Printf("jobs: %s returned without finishing", next.TargetID)
		j.finish(ctx, true, next.Target+" ended without reporting a result")
	}

	j.mu.Lock()
	l.busy = false
	j.dispatchLocked()
	s := j.viewLocked()
	j.mu.Unlock()
	emit(s)
	// What is due and found no lane free goes now rather than at the next tick.
	// On a new PC the third folder stood there as never backed up until then.
	sched.kick()
}

// CancelQueued drops a job that has not started yet.
func (a *App) CancelQueued(kind, targetID string) string {
	return runner.dropQueued(func(q QueuedJob) bool { return q.Kind == kind && q.TargetID == targetID })
}

// CancelQueuedJob drops the queued job with this ID, and nothing else.
func (a *App) CancelQueuedJob(id uint64) string {
	return runner.dropQueued(func(q QueuedJob) bool { return q.ID == id })
}

func (j *jobs) dropQueued(match func(QueuedJob) bool) string {
	j.mu.Lock()
	i := slices.IndexFunc(j.queue, func(q queued) bool { return match(q.QueuedJob) })
	if i < 0 {
		j.mu.Unlock()
		return "that is not in the queue"
	}
	removed := j.queue[i]
	j.queue = slices.Delete(slices.Clone(j.queue), i, i+1)
	s := j.viewLocked()
	j.mu.Unlock()

	if removed.dropped != nil {
		removed.dropped()
	}
	emit(s)
	return ""
}

// finish records how the job running in ctx's lane ended.
func (j *jobs) finish(ctx context.Context, failed bool, msg string) { j.end(ctx, failed, msg, "") }

// cancelled is finish for a job that somebody stopped, and which has more to say than that it
// was stopped: how far it got.
func (j *jobs) cancelled(ctx context.Context, more string) { j.end(ctx, true, "", more) }

func (j *jobs) end(ctx context.Context, failed bool, msg, more string) {
	// Whatever just ran, it changed what the expensive screens report. Drop the
	// cached figures so the next visit reloads rather than showing the state
	// from before the job.
	invalidateViews()

	l := j.laneOf(ctx)
	j.mu.Lock()
	// A job stopped by Cancel reports itself as cancelled rather than failed —
	// unless it had something else to say, such as a repository it could not
	// lock again, which must stay loud.
	cancelled := failed && l.ctx != nil && errors.Is(context.Cause(l.ctx), errCancelled) &&
		(msg == "" || msg == text(errCancelled))
	if cancelled {
		failed, msg = false, sentences(cancelledMessage(l.state.Kind, l.state.Target), more)
	}
	// The run log is where someone looks to find out what went wrong last
	// night, and without this a failure reached only the screen.
	if failed {
		log.Printf("jobs: %s %s failed: %s", l.state.Kind, l.state.Target, msg)
	}
	l.state.Running = false
	l.state.Done = true
	l.state.Failed = failed
	l.state.Cancelled = cancelled
	l.state.Message = msg
	l.state.Phase = ""
	l.cancel = nil
	j.last = l
	s := j.viewLocked()
	j.mu.Unlock()
	emit(s)
}

// progress updates the state of the job running in ctx's lane, and publishes
// it, throttled.
//
// restic emits status roughly ten times a second. Forwarding every one of those
// across the IPC boundary makes the webview do more work repainting than the
// backup does transferring, so publication is capped while the state itself
// stays current for anything that polls.
func (j *jobs) progress(ctx context.Context, fn func(*JobState)) {
	l := j.laneOf(ctx)
	j.mu.Lock()
	phase, errs := l.state.Phase, l.state.Errors
	fn(&l.state)
	now := time.Now()
	// Only the counters are throttled. A change of phase or a new error is
	// published at once: under the throttle "cancelling" was usually
	// swallowed, and Cancel looked as though it had done nothing.
	publish := now.Sub(l.lastPub) > 250*time.Millisecond ||
		l.state.Phase != phase || l.state.Errors != errs
	if publish {
		l.lastPub = now
	}
	if l.state.Phase != phase {
		l.moved = now // the time the last one took is not to be held against it
	}
	s := j.viewLocked()
	j.mu.Unlock()

	if publish {
		emit(s)
	}
}

func emit(s JobState) {
	if app := application.Get(); app != nil {
		app.Event.Emit("job", s)
	}
}

// Job returns the current state, for the initial render and as a fallback if an
// event is missed.
func (a *App) Job() JobState { return runner.snapshot() }

// CancelJob stops a running operation: the one for targetID, or, given "",
// the first one running.
//
// Cancelling a backup is safe: restic leaves the repository consistent and the
// next run resumes from what was already uploaded. Cancelling an archive is
// safe for a different reason — the local files are deleted only after the
// archive has been verified, so a cancel before that point simply leaves them
// in place.
func (a *App) CancelJob(targetID string) string {
	return runner.cancelRunning(func(s JobState) bool { return targetID == "" || s.TargetID == targetID })
}

// CancelJobID stops the running job with this ID. A job that has already
// finished is not mistaken for a later one on the same target.
func (a *App) CancelJobID(id uint64) string {
	if msg := runner.cancelRunning(func(s JobState) bool { return s.JobID == id }); msg != "" {
		return "that job is no longer running"
	}
	return ""
}

func (j *jobs) cancelRunning(match func(JobState) bool) string {
	j.mu.Lock()
	var cancel context.CancelCauseFunc
	var ctx context.Context
	for _, c := range j.lanes {
		if c.state.Running && c.cancel != nil && match(c.state) {
			cancel, ctx = c.cancel, c.ctx
			break
		}
	}
	j.mu.Unlock()
	if cancel == nil {
		return "nothing is running"
	}
	cancel(errCancelled)
	j.progress(ctx, func(s *JobState) { s.Phase = "cancelling" })
	return ""
}
