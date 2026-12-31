package maintenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/procgroup"
)

// A lease is this machine's record of who has a repository's maintenance
// window in hand: a file naming the process, kept from just before the window
// opens until it is closed.
//
// Without one, an open window could only be told apart from a forgotten one
// by asking the storage server, and that cannot say who opened it. So the GUI
// looked only at launch — when nothing of its own could own one — and a
// window left open by a quit that timed out, or by a crashed CLI prune,
// stayed open until the next launch; while a CLI prune that was running when
// the GUI launched had its window closed under it. With a lease, a window
// that is open and held by nobody alive is known to be abandoned whenever it
// is looked at, and one that is held is left alone.
//
// The lease is also the lock between the two. Opening waits for a lease held
// by anyone else, and the GUI's check for abandoned windows takes it for as
// long as it looks.

// Lease names who holds a window.
type Lease struct {
	PID   int       `json:"pid"`
	Since time.Time `json:"since"`
	// ByHand is a window opened with `spareshelf window open`. Its process
	// exits at once, and the window is meant to stay open until someone runs
	// `spareshelf window close`, so it is not abandoned when its process is
	// gone. A prune or delete may still take it over; it closes the window
	// when it is done, as it would have anyway.
	ByHand bool   `json:"byHand,omitempty"`
	Host   string `json:"host"`
	Key    string `json:"key"`
}

// HeldError is a window someone else has in hand.
type HeldError struct{ Lease Lease }

func (e HeldError) Error() string {
	if e.Lease.ByHand {
		return fmt.Sprintf("the storage was unlocked by hand at %s, with `spareshelf window open`",
			e.Lease.Since.Local().Format("2006-01-02 15:04"))
	}
	return fmt.Sprintf("another Spareshelf on this PC (process %d) has had the storage unlocked since %s",
		e.Lease.PID, e.Lease.Since.Local().Format("15:04"))
}

// leaseWait is how long Open waits for someone else's lease. The longest a
// holder that is only looking keeps it is a read and, if the window was
// abandoned, a close, each bounded at about a minute or two.
const leaseWait = 3 * time.Minute

// DefaultLeaseDir is where leases are kept: beside the other records of this
// machine's own processes, not in the roaming profile, since a process ID
// means nothing anywhere else.
func DefaultLeaseDir() (string, error) { return home.Local("windows") }

// held is the leases this process holds. The file alone cannot tell two holders
// in one process apart — the GUI's check and its own prune — since both carry
// the same process ID.
var held = struct {
	sync.Mutex
	keys map[string]bool
}{keys: map[string]bool{}}

func (w Window) leasePath() string {
	if w.LeaseDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(w.Host + "\n" + w.Comment))
	return filepath.Join(w.LeaseDir, hex.EncodeToString(sum[:8])+".json")
}

// alive reports whether a lease's process is still running.
func alive(l Lease) bool { return procgroup.Running(l.PID, l.Since) }

// Holder reports who holds this window's lease, if anyone does who counts:
// a process still running, or someone working by hand.
func (w Window) Holder() (Lease, bool) {
	path := w.leasePath()
	if path == "" {
		return Lease{}, false
	}
	held.Lock()
	defer held.Unlock()
	if held.keys[path] {
		return Lease{PID: os.Getpid(), Host: w.Host, Key: w.Comment}, true
	}
	l, ok := readLease(path)
	if !ok || l.PID == os.Getpid() && !l.ByHand {
		return Lease{}, false
	}
	return l, l.ByHand || alive(l)
}

// acquire takes this window's lease, waiting up to wait for whoever has it.
// takeByHand lets it take over a window opened by hand.
func (w Window) acquire(ctx context.Context, wait time.Duration, takeByHand bool) error {
	path := w.leasePath()
	if path == "" {
		return nil // a window built by hand, as the tests do, keeps no lease
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("note who has the storage unlocked: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := w.tryAcquire(path, takeByHand)
		var busy HeldError
		if !errors.As(err, &busy) {
			return err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(min(left, 500*time.Millisecond)):
		}
	}
}

func (w Window) tryAcquire(path string, takeByHand bool) error {
	held.Lock()
	defer held.Unlock()
	self := os.Getpid()
	if held.keys[path] {
		return HeldError{Lease{PID: self, Since: time.Now(), Host: w.Host, Key: w.Comment}}
	}
	if cur, ok := readLease(path); ok {
		switch {
		case cur.ByHand && takeByHand:
		case cur.ByHand:
			return HeldError{cur}
		case cur.PID == self:
			// This process's, and not held by it: left by a holder that is
			// gone, which is what a lease is for noticing.
		case alive(cur):
			return HeldError{cur}
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("take over the note of who has the storage unlocked: %w", err)
		}
	}
	body, err := json.Marshal(Lease{PID: self, Since: time.Now(), Host: w.Host, Key: w.Comment})
	if err != nil {
		return err
	}
	// Created exclusively, so two processes that both found it free cannot
	// both believe they hold it; the loser sees the winner's on its next try.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		cur, _ := readLease(path)
		return HeldError{cur}
	}
	if err != nil {
		return fmt.Errorf("note who has the storage unlocked: %w", err)
	}
	_, werr := f.Write(body)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("note who has the storage unlocked: %w", werr)
	}
	held.keys[path] = true
	return nil
}

// markByHand turns this process's lease into one held by hand, which
// outlives the process.
func (w Window) markByHand() error {
	path := w.leasePath()
	if path == "" {
		return nil
	}
	held.Lock()
	defer held.Unlock()
	l, ok := readLease(path)
	if !ok || l.PID != os.Getpid() {
		return fmt.Errorf("another process has noted that it has the storage unlocked")
	}
	l.ByHand = true
	body, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return err
	}
	delete(held.keys, path)
	return nil
}

// release gives the lease up once the window is closed. The file goes if it
// is this process's, by hand, or its holder is gone; one another live process
// holds is its own to give up.
func (w Window) release() {
	path := w.leasePath()
	if path == "" {
		return
	}
	held.Lock()
	defer held.Unlock()
	delete(held.keys, path)
	l, ok := readLease(path)
	if !ok || l.PID == os.Getpid() || l.ByHand || !alive(l) {
		_ = os.Remove(path)
	}
}

// readLease reads a lease file. One that cannot be read or parsed counts as
// none: a torn write is a lease whose holder did not get as far as opening.
func readLease(path string) (Lease, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Lease{}, false
	}
	var l Lease
	if json.Unmarshal(data, &l) != nil || l.PID == 0 {
		return Lease{}, false
	}
	return l, true
}

// Abandoned is what CloseAbandoned found.
type Abandoned struct {
	// HeldBy is set when someone holds the window, which was then left alone.
	HeldBy *Lease
	// WasOpen is a window that was open with nobody holding it. Closed says
	// whether it is now shut.
	WasOpen bool
	Closed  bool
}

// CloseAbandoned closes this window if it is open and nobody holds it. A
// window someone holds — a prune running in this process or another, or one
// opened by hand — is left alone, and the storage box is not asked.
func (w Window) CloseAbandoned(ctx context.Context) (Abandoned, error) {
	if w.leasePath() == "" {
		return Abandoned{}, errors.New("this machine keeps no record of who holds the window, so whether it is abandoned cannot be told")
	}
	if err := w.acquire(ctx, 0, false); err != nil {
		var busy HeldError
		if errors.As(err, &busy) {
			return Abandoned{HeldBy: &busy.Lease}, nil
		}
		return Abandoned{}, err
	}
	defer w.release()
	open, err := w.IsOpen(ctx)
	if err != nil || !open {
		return Abandoned{}, err
	}
	if err := w.set(ctx, false); err != nil {
		return Abandoned{WasOpen: true}, err
	}
	return Abandoned{WasOpen: true, Closed: true}, nil
}
