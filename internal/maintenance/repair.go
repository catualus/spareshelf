package maintenance

import (
	"context"
	"fmt"

	"github.com/catualus/spareshelf/internal/restic"
)

// PhaseTakingOut is the step of a repair that deletes something.
const PhaseTakingOut Phase = "taking out what is broken"

// DoneError is that what During was to do is done, and only the storage could not be locked again
// after it.
type DoneError struct{ Err error }

func (e *DoneError) Error() string { return e.Err.Error() }
func (e *DoneError) Unwrap() error { return e.Err }

// During does something that the storage takes only from whoever may delete there, and locks it
// again behind that on every way out, as remove does.
func During(ctx context.Context, repo *restic.Repo, w Window, doing Phase, onPhase func(Phase), do func(context.Context) error) error {
	if err := w.Validate(); err != nil {
		return err
	}
	onPhase(PhaseUnlocking)
	if err := repo.Unlock(ctx, false); err != nil {
		return fmt.Errorf("clear stale locks: %w", err)
	}
	if w.Direct {
		onPhase(doing)
		return do(ctx)
	}
	onPhase(PhaseOpening)
	if err := w.Open(ctx); err != nil {
		return stillOpen(openFailed(w, err))
	}
	onPhase(doing)
	err := do(ctx)
	onPhase(PhaseClosing)
	closeErr := w.Close()
	open := stillOpen(Result{Closed: closeErr == nil, PruneErr: err, CloseErr: closeErr})
	if err == nil && open != nil {
		return &DoneError{open}
	}
	return open
}

func stillOpen(r Result) error {
	if r.CloseErr == nil {
		return r.PruneErr
	}
	err := r.CloseErr
	if r.PruneErr != nil {
		err = fmt.Errorf("%w; the repair: %v", r.CloseErr, r.PruneErr)
	}
	return &restic.SaidError{Says: "the storage could not be locked again, so its backups can still be deleted from this PC", Err: err}
}
