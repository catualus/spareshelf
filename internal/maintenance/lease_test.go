package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func leasedWindow(t *testing.T, box *fakeBox) Window {
	w := boxWindow(t, box)
	w.LeaseDir = t.TempDir()
	return w
}

func writeLease(t *testing.T, w Window, l Lease) {
	t.Helper()
	body, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.leasePath(), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A window a prune holds is left alone by the check for abandoned ones —
// without even asking the storage box — and its lease goes when it closes.
func TestAHeldWindowIsLeftAlone(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := leasedWindow(t, box)
	if err := w.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l, ok := w.Holder(); !ok || l.PID != os.Getpid() {
		t.Fatalf("holder after Open: %+v, %v", l, ok)
	}

	// The same window looked at while the prune has it: the box is not even
	// asked, which this one would fail.
	look := w
	look.remote = &fakeBox{files: map[string]string{}}
	got, err := look.CloseAbandoned(context.Background())
	if err != nil || got.HeldBy == nil || got.WasOpen {
		t.Fatalf("looked at while held: %+v, %v", got, err)
	}
	if open, _ := w.IsOpen(context.Background()); !open {
		t.Fatal("the held window was closed")
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.leasePath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lease outlived the close: %v", err)
	}
}

// A window open with its holder gone — a quit that gave up, a crashed CLI
// prune — is closed whenever it is looked at.
func TestAnAbandonedWindowIsClosed(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := leasedWindow(t, box)
	if err := w.set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// No process has an ID this high; Windows' are multiples of four.
	writeLease(t, w, Lease{PID: 0x7ffffff1, Since: time.Now().Add(-time.Hour), Host: w.Host, Key: w.Comment})
	if _, ok := w.Holder(); ok {
		t.Fatal("a dead process counted as holding the window")
	}

	got, err := w.CloseAbandoned(context.Background())
	if err != nil || !got.WasOpen || !got.Closed {
		t.Fatalf("CloseAbandoned: %+v, %v", got, err)
	}
	if box.files[authorizedKeys] != sample {
		t.Error("authorized_keys is not back to append-only")
	}
	if _, err := os.Stat(w.leasePath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the abandoned lease was left: %v", err)
	}

	// Closed and held by nobody: looking again changes nothing.
	if got, err := w.CloseAbandoned(context.Background()); err != nil || got.WasOpen {
		t.Errorf("looking at a closed window: %+v, %v", got, err)
	}
}

// `spareshelf window open` leaves the window open on purpose after it exits:
// that is not abandoned. A prune may still take it over, and closes it.
func TestAWindowOpenedByHandStaysOpen(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := leasedWindow(t, box)
	if err := w.OpenByHand(context.Background()); err != nil {
		t.Fatal(err)
	}
	// As the exited command leaves it: by hand, and a process long gone.
	writeLease(t, w, Lease{PID: 0x7ffffff1, Since: time.Now().Add(-time.Hour), ByHand: true, Host: w.Host, Key: w.Comment})

	got, err := w.CloseAbandoned(context.Background())
	if err != nil || got.HeldBy == nil || !got.HeldBy.ByHand || got.Closed {
		t.Fatalf("CloseAbandoned on a window opened by hand: %+v, %v", got, err)
	}
	if open, _ := w.IsOpen(context.Background()); !open {
		t.Fatal("a window opened by hand was closed")
	}

	if err := w.Open(context.Background()); err != nil {
		t.Fatalf("a prune could not take over a window opened by hand: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.Holder(); ok {
		t.Error("the window is still held after the prune closed it")
	}
}

// Opening waits for a live holder rather than opening under it.
func TestOpenWaitsForAnotherHolder(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := leasedWindow(t, box)
	// The test's parent is alive, and started before this lease was taken.
	writeLease(t, w, Lease{PID: os.Getppid(), Since: time.Now(), Host: w.Host, Key: w.Comment})
	if _, ok := w.Holder(); !ok {
		t.Skip("the parent process cannot be seen, so there is no live holder to test with")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	err := w.Open(ctx)
	var busy HeldError
	if !errors.As(err, &busy) || busy.Lease.PID != os.Getppid() {
		t.Fatalf("Open beside a live holder: %v", err)
	}
	if box.files[authorizedKeys] != sample {
		t.Error("the window was opened under another holder")
	}
	if got, err := w.CloseAbandoned(context.Background()); err != nil || got.HeldBy == nil {
		t.Errorf("CloseAbandoned beside a live holder: %+v, %v", got, err)
	}
}
