package restic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// locksIn has this program stand in for restic, on a repository of which there is no more
// than the locks in that folder. That way they can be anybody's.
const locksIn = "SPARESHELF_TEST_LOCKS_IN"

// heldLock is a lock, and what else there is to it.
type heldLock struct {
	lock
	Held string `json:"held"` // what whoever has it does with it
	Says string `json:"says"` // what reading it fails with
}

const (
	nobodys  = ""
	atWork   = "at work"   // puts another in its place while it is being watched
	justNow  = "just now"  // has done so once it has been listed, the first time
	oneAhead = "one ahead" // and every time
	stuck    = "stuck"     // is long gone, and the storage does not let go of it
)

// lockAt is the one in that file, and whether it is whole.
func lockAt(at string) (l heldLock, whole bool) {
	data, _ := os.ReadFile(at)
	whole = json.Unmarshal(data, &l) == nil
	return l, whole
}

// onlyLocks is that. It goes by what restic 0.20.0 does.
func onlyLocks(dir string) {
	fail := func(status int, says string) {
		said, _ := json.Marshal(map[string]any{"message_type": "exit_error", "code": status, "message": says})
		fmt.Fprintln(os.Stderr, string(said))
		os.Exit(status)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	here, _ := os.Hostname()
	switch asked := os.Args; {
	case slices.Contains(asked, "list"):
		for _, at := range files {
			fmt.Println(filepath.Base(at))
			if l, _ := lockAt(at); l.Held == oneAhead || l.Held == justNow && len(filepath.Base(at)) == 64 {
				_ = os.Rename(at, at+"0")
			}
		}
	case slices.Contains(asked, "cat"):
		at := filepath.Join(dir, asked[slices.Index(asked, "cat")+2])
		next, _ := filepath.Glob(filepath.Join(dir+".next", "*"))
		for _, come := range next { // while this one is being read
			_ = os.Rename(come, filepath.Join(dir, filepath.Base(come)))
		}
		if _, err := os.Stat(at); err != nil {
			fail(1, "Load(<lock/ab>, 0, 0) failed: "+err.Error())
		}
		switch l, whole := lockAt(at); {
		case l.Says != "":
			fail(1, l.Says)
		case !whole:
			fail(1, "LoadRaw(<lock/ab>): invalid data returned")
		default:
			_ = json.NewEncoder(os.Stdout).Encode(l)
		}
	case slices.Contains(asked, "unlock"):
		for _, at := range files {
			l, whole := lockAt(at)
			p, err := os.FindProcess(l.PID)
			if err == nil {
				_ = p.Release()
			}
			if slices.Contains(asked, "--remove-all") ||
				whole && (time.Since(l.Time) > 30*time.Minute || l.Hostname == here && err != nil) {
				if l.Held == stuck {
					fail(1, "remove "+at+": Access is denied.")
				}
				_ = os.Remove(at)
			}
		}
	case slices.Contains(asked, "--no-lock"):
		fmt.Println("{}")
	default:
		for _, at := range files {
			l, whole := lockAt(at)
			if whole {
				fail(exitLocked, fmt.Sprintf("unable to create lock in backend: repository is already locked exclusively by "+
					"PID %d on %s by someone", l.PID, l.Hostname))
			}
			if is, err := os.Stat(at); err == nil && is.Size() > 0 { // an empty one it passes over
				fail(1, "Fatal: invalid lock file: LoadRaw(<lock/ab>): invalid data returned\n\nthe `unlock --remove-all` "+
					"command can be used to remove invalid locks.")
			}
		}
		fmt.Println("{}")
	}
	os.Exit(0)
}

// lockedBy is a repository with these locks in it.
func lockedBy(t *testing.T, locks ...heldLock) (*Repo, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "locks")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, l := range locks {
		putLock(t, dir, i+1, l)
	}
	t.Setenv(locksIn, dir)
	watchAtOnce(t, dir)
	return &Repo{Binary: self, URL: dir, Backend: "local", Password: StaticPassword("test")}, dir
}

// watchAtOnce has the time that a lock in that folder is watched for pass at once.
func watchAtOnce(t *testing.T, dir string) {
	really := pause
	t.Cleanup(func() { pause = really })
	pause = func(_ context.Context, d time.Duration) {
		for _, known := range seen.since {
			for name, since := range known {
				known[name] = since.Add(-d)
			}
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, at := range files {
			if data, _ := os.ReadFile(at); strings.Contains(string(data), atWork) { // also in a broken one
				_ = os.Rename(at, at+"0")
			}
		}
	}
}

// putLock puts one into a folder, under a name that begins with nameOf its number.
func putLock(t *testing.T, dir string, n int, l heldLock) {
	t.Helper()
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, nameOf(n)), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func nameOf(n int) string { return fmt.Sprintf("%064x", n) }

// What an interrupted run has left is in nobody's way, and what somebody has stays theirs,
// also where restic would take it from them: from others who use this PC, and from a PC
// whose clock is slow.
func TestWhoseLocksAreClearedAway(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	gone := exec.Command(os.Args[0], "-test.run=^$")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	ended, windows := gone.Process.Pid, 4 // which is there, and nobody may look at it

	for what, c := range map[string]struct {
		age     time.Duration
		on, by  string
		pid     int
		held    string
		watched bool // only that shows it
		cleared bool
	}{
		"a run here that was cut off":            {0, here, me.Username, ended, nobodys, false, true},
		"a run here that is at work":             {0, here, me.Username, os.Getpid(), atWork, false, false},
		"a run here, and it is just being asked": {0, here, me.Username, os.Getpid(), justNow, false, false},
		"a run here of yesterday":                {24 * time.Hour, here, me.Username, ended, nobodys, false, true},
		"a run here, its number somebody else's": {24 * time.Hour, here, me.Username, os.Getpid(), nobodys, true, true},
		"a run here, and then the clock was set": {24 * time.Hour, here, me.Username, os.Getpid(), atWork, true, false},
		"somebody else here, at work":            {0, here, `PC\ann`, windows, atWork, true, false},
		"somebody else here, long gone":          {0, here, `PC\ann`, windows, nobodys, true, true},
		"a Linux in this Windows, at work":       {0, here, "ann", ended, atWork, true, false},
		"another PC, at work":                    {time.Minute, "another", "ann", ended, atWork, false, false},
		"another PC, cut off a moment ago":       {time.Minute, "another", "ann", ended, nobodys, false, false},
		"another PC, cut off an hour ago":        {time.Hour, "another", "ann", ended, nobodys, true, true},
		"another PC, at work and its clock slow": {time.Hour, "another", "ann", ended, atWork, true, false},
		"another PC, always one ahead":           {time.Hour, "another", "ann", ended, oneAhead, false, false},
	} {
		t.Run(what, func(t *testing.T) {
			repo, dir := lockedBy(t, heldLock{lock: lock{time.Now().Add(-c.age), c.on, c.by, c.pid}, Held: c.held})
			watches := 0
			repo.Watching = func(context.Context) func() {
				watches++
				return func() { watches += 100 }
			}
			ctx := t.Context()
			err := repo.ForgetWithin(ctx, "PC", "30d", true)
			left, _ := os.ReadDir(dir)
			if cleared := len(left) == 0; cleared != c.cleared || cleared != (err == nil) || !cleared && !IsLocked(err) {
				t.Errorf("cleared away %v, and the run: %v", cleared, err)
			}
			if c.watched && watches != 101 || !c.watched && watches != 0 {
				t.Errorf("was told %d times of a watch, and %d times of its end", watches%100, watches/100)
			}
			// It is the same for the one that upkeep begins with.
			if err := repo.Unlock(ctx, false); err != nil && !IsLocked(err) {
				t.Errorf("clearing up: %v", err)
			}
			if now, _ := os.ReadDir(dir); len(now) != len(left) {
				t.Errorf("clearing up on its own left %d locks, and not %d", len(now), len(left))
			}
		})
	}

	cutOff := heldLock{lock: lock{time.Now(), here, me.Username, ended}}
	anHourAgo := heldLock{lock: lock{time.Now().Add(-time.Hour), "another", "ann", ended}}
	busyHere := heldLock{lock: lock{time.Now(), here, `PC\ann`, windows}, Held: atWork}
	busyThere := heldLock{lock: lock{time.Now(), "a third", "bob", ended}, Held: atWork}
	asleep := heldLock{lock: lock{time.Now(), "a third", "bob", ended}} // for less than half an hour
	const broken = 9                                                    // its number
	zeros := make([]byte, 180)                                          // which a power cut makes of one

	for what, c := range map[string]struct {
		there  []heldLock
		broken []byte
		next   []heldLock // that come while the first one is being read
		left   []int      // their numbers, and none is that the run got in
	}{
		// Somebody at work is no reason to keep what another has left.
		"one of an hour ago beside one at work": {there: []heldLock{anHourAgo, busyThere}, left: []int{2}},

		// One that is broken keeps everybody out for good, and restic leaves it where it is.
		"a broken one":                        {broken: zeros},
		"a broken one of somebody at work":    {broken: []byte(atWork), left: []int{broken}},
		"a broken one and one that was left":  {there: []heldLock{anHourAgo}, broken: zeros},
		"a broken one and one at work":        {there: []heldLock{busyThere}, broken: zeros, left: []int{1, broken}},
		"a broken one and somebody else's":    {there: []heldLock{busyHere}, broken: zeros, left: []int{1, broken}},
		"a broken one and one of a PC asleep": {there: []heldLock{asleep}, broken: zeros, left: []int{1, broken}},
		"an empty one and one that was left":  {there: []heldLock{cutOff}, broken: []byte{}},

		// The one that was left is clear at once. What has come since is not.
		"one that comes in between": {there: []heldLock{cutOff}, next: []heldLock{busyHere}, left: []int{1, 2}},

		// That one could not be read says nothing about whose it is.
		"one that nobody gets to read":              {there: []heldLock{outOfReach(busyHere, nobodys)}},
		"one that nobody gets to read, of somebody": {there: []heldLock{outOfReach(busyHere, atWork)}, left: []int{1}},
	} {
		t.Run(what, func(t *testing.T) {
			repo, dir := lockedBy(t, c.there...)
			if c.broken != nil {
				if err := os.WriteFile(filepath.Join(dir, nameOf(broken)), c.broken, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(dir+".next", 0o755); err != nil {
				t.Fatal(err)
			}
			for i, l := range c.next {
				putLock(t, dir+".next", len(c.there)+i+1, l)
			}
			if err := repo.ForgetWithin(t.Context(), "PC", "30d", true); (err == nil) != (c.left == nil) || err != nil && !IsLocked(err) {
				t.Errorf("the run: %v", err)
			}
			var left []int
			files, _ := os.ReadDir(dir)
			for _, f := range files {
				for n := range broken + 1 {
					if strings.HasPrefix(f.Name(), nameOf(n)) {
						left = append(left, n)
					}
				}
			}
			if !slices.Equal(left, c.left) {
				t.Errorf("there is now %v, and not %v", left, c.left)
			}
		})
	}

	// On a stick that is in this PC no other can be at work.
	t.Run("another PC, an hour ago, on a stick", func(t *testing.T) {
		repo, _ := lockedBy(t, anHourAgo)
		repo.Alone = true
		pause = func(_ context.Context, d time.Duration) { t.Errorf("it is watched for %v", d) }
		if err := repo.ForgetWithin(t.Context(), "PC", "30d", true); err != nil {
			t.Error(err)
		}
	})

	// A server that has had enough of connections is no reason to clear anything away.
	t.Run("a server that hangs up", func(t *testing.T) {
		l := cutOff
		l.Says = "subprocess ssh: kex_exchange_identification: read: Connection aborted"
		repo, dir := lockedBy(t, l)
		pause = func(_ context.Context, d time.Duration) { t.Errorf("it is watched for %v", d) }
		if err := repo.ForgetWithin(t.Context(), "PC", "30d", true); err == nil || IsLocked(err) || !Unanswered(err.Error()) {
			t.Errorf("the run: %v", err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 1 {
			t.Errorf("there is now %v", left)
		}
	})
}

// outOfReach is a lock that reading fails on, though it is whole.
func outOfReach(l heldLock, held string) heldLock {
	l.Held, l.Says = held, "Load(<lock/ab>, 0, 0) failed: Access is denied."
	return l
}

// That one is broken is known by restic's words for it, so here they are its own.
func TestABrokenLockInARealRepository(t *testing.T) {
	dir := t.TempDir()
	repo := &Repo{Binary: resticHere(t), URL: filepath.Join(dir, "repo"), Backend: "local",
		CacheDir: filepath.Join(dir, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	locks := filepath.Join(repo.URL, "locks")
	if err := os.WriteFile(filepath.Join(locks, strings.Repeat("ab", 32)), make([]byte, 180), 0o600); err != nil {
		t.Fatal(err)
	}
	watchAtOnce(t, locks)
	if err := repo.Unlock(t.Context(), false); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(locks); len(left) != 0 {
		t.Errorf("there is still %v", left)
	}
}

// Whoever has too little time to watch a lock hears so at once, and gets past it on a later
// try. The page with the keys never has more, and nothing else would clear it there.
func TestALockIsKnownTheNextTime(t *testing.T) {
	repo, dir := lockedBy(t, heldLock{lock: lock{time.Now().Add(-time.Hour), "another", "ann", 1}})
	repo.Options = []string{"rclone.program=ssh one"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for range 2 {
		if err := repo.ForgetWithin(ctx, "PC", "30d", true); !IsLocked(err) {
			t.Fatalf("got %v", err)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Fatalf("there is now %v", left)
	}
	pause(ctx, renewed)
	other := *repo // on another server, where the address is the same
	other.Options = []string{"rclone.program=ssh another"}
	other.known(nil)
	if err := repo.ForgetWithin(ctx, "PC", "30d", true); err != nil {
		t.Error(err)
	}
}

// One that has ended is still there for restic while anything has it open, and what it was cut
// off from counts as locked. That is over in a moment, and nobody has to be told of it.
func TestALockOfOneThatIsStillLookedAt(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		until    int // it has been waited for so often
		hurry    time.Duration
		atWork   bool
		locks    int // that it had, or one
		waits    int
		getsPast bool
	}{
		"for a moment":                     {until: 3, waits: 3, getsPast: true},
		"for a moment, with two locks":     {until: 3, locks: 2, waits: 3, getsPast: true},
		"for good":                         {until: -1, waits: 90},
		"for good, with two locks":         {until: -1, locks: 2, waits: 90},
		"and whoever asks has little time": {until: 3, hurry: 40 * time.Second},
		"but this one is still at work":    {until: 3, atWork: true},
	} {
		t.Run(what, func(t *testing.T) {
			cutOff := exec.Command(os.Args[0], "-test.run=^$")
			if err := cutOff.Start(); err != nil {
				t.Fatal(err)
			}
			looksAtIt, err := os.FindProcess(cutOff.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			defer looksAtIt.Release()
			lock := lock{time.Now().Add(time.Second), here, me.Username, cutOff.Process.Pid}
			if err := cutOff.Wait(); err != nil {
				t.Fatal(err)
			}
			if c.atWork {
				lock.PID = os.Getpid()
			}
			repo, dir := lockedBy(t, slices.Repeat([]heldLock{{lock: lock}}, max(c.locks, 1))...)
			repo.Watching = func(context.Context) func() { t.Error("it is watched"); return func() {} }
			waits := 0
			pause = func(context.Context, time.Duration) {
				if waits++; waits == c.until {
					_ = looksAtIt.Release()
				}
			}
			ctx := t.Context()
			if c.hurry > 0 {
				within, cancel := context.WithTimeout(ctx, c.hurry)
				defer cancel()
				ctx = within
			}
			err = repo.ForgetWithin(ctx, "PC", "30d", true)
			left, _ := os.ReadDir(dir)
			if (err == nil) != c.getsPast || err != nil && !IsLocked(err) || (len(left) == 0) != c.getsPast || waits != c.waits {
				t.Errorf("after waiting %d times, with %d locks there, the run: %v", waits, len(left), err)
			}
		})
	}
}

// Whoever cancels while a lock is being watched has cancelled, and did not fail on the lock.
func TestCancellingInFrontOfALock(t *testing.T) {
	really := pause
	repo, _ := lockedBy(t, heldLock{lock: lock{time.Now().Add(-time.Hour), "another", "ann", 1}})
	cancelled := errors.New("cancelled")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	pause = func(ctx context.Context, d time.Duration) {
		cancel(cancelled)
		really(ctx, d)
	}
	if err := repo.ForgetWithin(ctx, "PC", "30d", true); !errors.Is(err, cancelled) {
		t.Errorf("got %v", err)
	}
}
