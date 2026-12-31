package restic

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/user"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/procgroup"
)

// lock is what restic writes into one about whoever holds it.
type lock struct {
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Username string    `json:"username"`
	PID      int       `json:"pid"`
}

// Whoever holds a lock puts another in its place every five minutes, and gives up when that
// has failed for 23 of them. So an old one is nobody's. restic clears one away after expired,
// and here it counts as old a little earlier, because no two clocks are quite the same.
const (
	expired = 30 * time.Minute
	aged    = 25 * time.Minute
)

// renewed is how long it takes until whoever holds a lock has another. Only one whose
// connection fails just then takes longer.
const renewed = 7 * time.Minute

// pause waits for that, or until ctx is over. A variable for the tests.
var pause = func(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// errAtWork is a lock that has to stay where it is. It begins as restic's own words for
// one do, which IsLocked and Explain go by.
var errAtWork = errors.New("repository is already locked by a run that may still be at work")

// here reports whether it was made on this PC.
func (l lock) here() bool {
	name, err := os.Hostname()
	return err == nil && name == l.Hostname
}

// stale is what restic goes by when it clears locks away: one is nobody's when it is old, or
// when it was made on this PC by a process that it cannot get at.
func (l lock) stale(old time.Duration) bool {
	return time.Since(l.Time) > old || l.here() && procgroup.StateOf(l.PID) != procgroup.There
}

// doubtful reports whether restic might clear a lock away that somebody has.
//
// A clock that is half an hour slow, or that has just been put right, makes an old one out
// of a new one. That is for nothing with those of another PC where no other can be at work:
// alone, see Repo. And a process that restic cannot get at has not always ended. Those of
// everybody else who uses this PC are like that.
func (l lock) doubtful(alone bool) bool {
	switch {
	case !l.stale(aged):
		return false
	case !l.here():
		return !alone
	case procgroup.StateOf(l.PID) != procgroup.Gone:
		return true
	}
	// A Linux inside this Windows goes by the same name, and its processes are not among
	// those here.
	me, err := user.Current()
	return err != nil || !strings.EqualFold(me.Username, l.Username)
}

// ending reports whether whoever made it on this PC has ended, and there is a process with
// that number all the same. restic goes by the number.
func (l lock) ending() bool {
	return l.here() && !l.stale(expired) && !procgroup.Running(l.PID, l.Time)
}

// letGo waits a moment for restic to see that whoever made one of these has ended, if they
// have. There is a process with the number for as long as any program has it open. A virus
// scanner may, or whatever else looks at what is running, and that was seen to take 25
// seconds: a check had been cut off, and the backup after it was told that the storage is
// locked.
//
// If Windows has given the number to somebody else, that is for nothing. The lock is in the
// way until it is old then, but no other goes with it, as they would if all were taken away.
func letGo(ctx context.Context, locks []lock) {
	const long, step = 45 * time.Second, time.Second / 2
	if until, ok := ctx.Deadline(); ok && time.Until(until) < long {
		return
	}
	for range long / step {
		if !slices.ContainsFunc(locks, lock.ending) {
			return
		}
		pause(ctx, step)
	}
}

// Nothing can be written any more to a stick at the end of its life, a card with its switch
// on, a disk that is full, or with a login that may only look. All that is there can still be
// read. But restic leaves a lock in storage before it brings anything back from it, and so a
// restore ended there: the backups were on a drive that was about to die, and nobody got them.

// noLock begins what restic says when it could not leave a lock in storage, and noOther what it
// says when it could not put another in its place later on.
const (
	noLock  = "unable to create lock in backend"
	noOther = "failed to refresh lock in time"
)

// errStuck is a lock that nobody holds any longer and that cannot be taken away.
var errStuck = errors.New("a lock that was left behind could not be taken away")

// takesNoLock reports whether a failure is storage that was asked for a lock and has not taken
// it, or does not let go of an old one. What it has can be read all the same, unless it does
// not answer at all.
func takesNoLock(err error) bool {
	if err == nil || IsLocked(err) {
		return false
	}
	low := lasting(err.Error())
	return saysAny(low, noLock, noOther, errStuck.Error()) && !away(low)
}

// TakesNoLock is that for whoever would try again what needs one.
func TakesNoLock(err error) bool { return takesNoLock(err) }

// refusals goes through what restic says about storage that does not do something, and gives up
// on it where restic would go on asking for a quarter of an hour. That a card is
// write-protected is as true the next time. For storage that does not answer, or has too much
// to do, it is right to wait.
type refusals struct {
	of     string // what restic asks for, as it says it: "Save(<lock/"
	most   int    // how often it may be refused for any other reason, or 0 for as long as restic likes
	giveUp func(why string)

	line  []byte
	times int
}

// Write takes what restic says as it comes, which need not be whole lines.
func (f *refusals) Write(p []byte) (int, error) {
	f.line = append(f.line, p...)
	for {
		line, rest, whole := bytes.Cut(f.line, []byte("\n"))
		if !whole {
			return len(p), nil
		}
		f.line = rest
		m := retryNotice.FindSubmatch(line)
		if m == nil || !bytes.HasPrefix(line, []byte(f.of)) {
			continue
		}
		why := strings.TrimSpace(string(m[1]))
		if away(why) || busy(why) {
			continue
		}
		if f.times++; f.times == f.most || f.times >= 2 && stays(why) {
			f.giveUp(why)
		}
	}
}

// withoutLock is how often a restore asks for a lock before it does without, and how often
// one that was left behind is told to go. A virus scanner has a new file to itself for less
// long than that takes.
const withoutLock = 4

// looks is how often the locks are listed until nothing new is among them. Where there
// always is, somebody is at work.
const looks = 6

// leftBehind is what restic has to be told to clear away the locks that nobody has any
// more, or nil where there are none at all. It fails where that would take one that
// somebody has.
//
// A backup that gets in beside a cleanup relies on what is just being deleted, and a
// cleanup that gets in beside a backup deletes what has only just arrived. So a lock that
// is in doubt is watched for as long as it takes whoever holds it to replace it: one that
// is there under the same name after that is nobody's. One that cannot be read is in doubt
// as well.
func (r *Repo) leftBehind(ctx context.Context) ([]string, error) {
	locks := map[string]*lock{} // those that were listed before, and nil for what could not be read
	watched := false
	for range looks {
		out, err := r.output(ctx, "list", "locks", "--no-lock")
		if err != nil {
			return nil, err
		}
		names := strings.Fields(string(out))
		if len(names) == 0 {
			return nil, nil
		}
		known := r.known(names)

		more, broken := false, false
		for _, name := range names {
			l, before := locks[name]
			if l != nil {
				continue
			}
			more = more || !before
			l = new(lock)
			if err := r.document(ctx, l, "cat", "lock", name, "--no-lock"); err != nil {
				if ctx.Err() != nil || away(err.Error()) {
					return nil, err
				}
				broken = broken || strings.Contains(err.Error(), "invalid data returned")
				l = nil
			}
			locks[name] = l
		}
		if more {
			// Somebody may have come while they were being read, and one that could not be
			// read may only have been replaced.
			continue
		}
		var all []lock
		for name := range known {
			if l := locks[name]; l != nil {
				all = append(all, *l)
			}
		}
		letGo(ctx, all)

		// restic leaves a broken one where it is, and nobody gets in while it is there. Only
		// taking them all helps, so beside it there must be none that restic would leave.
		how, wait := []string{"unlock"}, time.Duration(0)
		if broken {
			how = append(how, "--remove-all")
		}
		for name, since := range known {
			l := locks[name]
			if broken && l != nil && !l.stale(expired) {
				return nil, errAtWork
			}
			if broken || l == nil || l.doubtful(r.Alone) {
				wait = max(wait, renewed-time.Since(since))
			}
		}
		if wait <= 0 {
			return how, nil
		}
		if until, ok := ctx.Deadline(); watched || ok && time.Until(until) < wait {
			return nil, errAtWork
		}
		over := func() {}
		if r.Watching != nil {
			over = r.Watching(ctx)
		}
		pause(ctx, wait)
		over()
		if why := stopped(ctx); why != nil {
			return nil, why
		}
		watched = true
	}
	return nil, errAtWork
}

// seen is since when each lock has been known here, by its repository and its name.
// Whoever has too little time to watch one that is in doubt, as the page with the keys
// has, gets past it on the next try.
var seen = struct {
	sync.Mutex
	since map[string]map[string]time.Time
}{since: map[string]map[string]time.Time{}}

// known is since when that is for the locks that are there now.
func (r *Repo) known(names []string) map[string]time.Time {
	// Behind an ssh the address is the same for every server.
	repo := strings.Join(append([]string{r.URL}, r.Options...), "\n")
	seen.Lock()
	defer seen.Unlock()
	now := map[string]time.Time{}
	for _, name := range names {
		since, ok := seen.since[repo][name]
		if !ok {
			since = time.Now()
		}
		now[name] = since
	}
	seen.since[repo] = now
	return now
}
