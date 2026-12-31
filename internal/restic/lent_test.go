package restic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Whoever lent this PC the storage takes it back while something is being stored there.
// restic goes on with it and says that all went well.
func TestStorageThatIsTakenBackMeanwhile(t *testing.T) {
	was := lentAgain
	t.Cleanup(func() { lentAgain = was })
	src, at := filepath.Join(t.TempDir(), "kept"), filepath.Join(t.TempDir(), "space")
	noise(t, src, 5*mib)
	r := localRepo(t, at, "x")
	if err := r.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	folder := func(ctx context.Context) (*BackupSummary, error) {
		return r.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {})
	}
	password := func(ctx context.Context) (*BackupSummary, error) {
		return r.BackupStdin(ctx, "passwords.json", []byte("secret"), nil)
	}
	stored := func() int {
		in, err := os.ReadDir(filepath.Join(at, "snapshots"))
		if err != nil {
			t.Fatal(err)
		}
		return len(in)
	}

	taken := errors.New("they have taken it back")
	over, stopped := Word{Closed: taken, Over: true}, Word{Closed: errors.New("they have stopped it")}
	for what, c := range map[string]struct {
		store  func(context.Context) (*BackupSummary, error)
		every  time.Duration
		says   Word
		silent error
		want   error
		more   int // backups that are there after it
	}{
		"at once":                {folder, time.Millisecond, over, nil, taken, 0},
		"at the end":             {folder, time.Hour, over, nil, taken, 1},
		"a password, at the end": {password, time.Hour, over, nil, taken, 1},
		"only stopped":           {folder, time.Millisecond, stopped, nil, nil, 1},
		"without an answer":      {folder, time.Millisecond, Word{}, errors.New("no answer"), nil, 1},
		"not at all":             {folder, time.Millisecond, Word{}, nil, nil, 1},
	} {
		before := stored()
		lentAgain = c.every
		r.Lent = func(context.Context) (Word, error) { return c.says, c.silent }
		if sum, err := c.store(t.Context()); err != c.want || (sum == nil) != (err != nil) {
			t.Errorf("%s: %v, %v, want %v", what, sum, err, c.want)
		}
		if n := stored() - before; n != c.more {
			t.Errorf("%s: %d more are stored, want %d", what, n, c.more)
		}
	}

	// Somebody here stops it, and that is why it ended, whatever the owner says.
	ctx, stop := context.WithCancelCause(t.Context())
	enough := errors.New("enough")
	lentAgain = time.Hour
	r.Lent = func(context.Context) (Word, error) { t.Error("asked about it"); return over, nil }
	stop(enough)
	if _, err := folder(ctx); !errors.Is(err, enough) {
		t.Errorf("stopped here: %v", err)
	}
}

// The one that is being asked when it ends is not left behind: what comes after it asks
// for itself, and the settings of the storage may be others by then.
func TestTheOwnerIsAskedOneQuestionAtATime(t *testing.T) {
	was := lentAgain
	t.Cleanup(func() { lentAgain = was })
	src := filepath.Join(t.TempDir(), "kept")
	noise(t, src, 5*mib)
	r := localRepo(t, filepath.Join(t.TempDir(), "space"), "x")
	if err := r.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	var asked, open atomic.Int32
	lentAgain = time.Millisecond
	r.Lent = func(ctx context.Context) (Word, error) {
		asked.Add(1)
		if open.Add(1) > 1 {
			t.Error("asked while the last question was still open")
		}
		defer open.Add(-1)
		time.Sleep(300 * time.Millisecond) // whatever ctx says
		return Word{}, nil
	}
	if _, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if asked.Load() < 2 || open.Load() != 0 {
		t.Errorf("asked %d times, and %d still open", asked.Load(), open.Load())
	}
}

// Whoever empties the place by hand leaves nothing there that says so. To restic that was a
// backup like any other, into a repository that nobody can open.
func TestStorageThatIsEmptiedMeanwhile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "kept")
	for n := range 4 {
		noise(t, filepath.Join(src, fmt.Sprintf("%d.raw", n)), 40*mib)
	}
	for what, says := range map[string]error{"no note any more": nil, "nor an answer": errors.New("permission denied")} {
		at := filepath.Join(t.TempDir(), "space")
		r := localRepo(t, at, "x")
		if err := r.Init(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.Lent = func(context.Context) (Word, error) { return Word{}, says }
		var once sync.Once
		sum, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(e Event) {
			if s, ok := e.(Status); !ok || s.BytesDone == 0 {
				return
			}
			once.Do(func() {
				// The rest of it is in use, and restic may stumble over that here.
				for _, name := range []string{"config", "keys", "snapshots", "index"} {
					if err := os.RemoveAll(filepath.Join(at, name)); err != nil {
						t.Error(err)
					}
				}
			})
		})
		if err != errEmptied || sum != nil {
			t.Errorf("%s: %v, %v", what, sum, err)
		}
	}
}
