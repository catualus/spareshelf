package restic

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Word is what whoever lent this PC the storage says of it now.
type Word struct {
	// Closed is why nothing more may be stored there, or nil. Over is that they have
	// deleted what was in it as well.
	Closed error
	Over   bool
	// Limit is how much may lie there, in bytes.
	Limit int64
}

// LentFunc asks them. It fails where there is no finding out.
type LentFunc func(ctx context.Context) (Word, error)

// LentAgain is how often that is asked while something is being stored. Whoever takes
// storage back waits for it that long, so that nothing comes in once they have emptied it.
const LentAgain = 2 * time.Minute

// lentAgain is replaceable, so that a test needs no minutes.
var lentAgain = LentAgain

// whileLent is do, which stores something, for as long as the storage is lent to this PC.
//
// restic does not notice that a repository is emptied under it. It makes the folders again
// that are missing, sends the rest, and says that all went well, with a snapshot that
// nobody can open. Every folder would be called backed up that has no backup left.
func (r *Repo) whileLent(ctx context.Context, do func(context.Context) error) error {
	if r.Lent == nil {
		return do(ctx)
	}
	within, stop := context.WithCancelCause(ctx)
	var asking sync.WaitGroup
	asking.Go(func() {
		for {
			select {
			case <-within.Done():
				return
			case <-time.After(lentAgain):
			}
			// Without an answer it goes on. That is for the backup to find out about.
			if said, _ := r.Lent(within); said.Over {
				stop(said.Closed)
			}
		}
	})
	err := do(within)
	why := context.Cause(within)
	stop(nil)
	asking.Wait()
	switch {
	case ctx.Err() != nil: // somebody here stopped it
		return err
	case why != nil:
		return why // and not an UnfinishedError: there is nothing left to go on from
	case err != nil:
		return err
	}
	// It can all have been over before that was asked again.
	if said, _ := r.Lent(ctx); said.Over {
		return said.Closed
	}
	// And whoever deletes the lot by hand leaves nothing there that says so.
	if found, err := r.Look(ctx); err == nil && found == FoundNothing {
		return errEmptied
	}
	return nil
}

var errEmptied = errors.New("Everything that was kept there was deleted while this backup ran, and this backup with it. " +
	"Ask whoever the storage belongs to, or back up to other storage.")
