package maintenance

import (
	"context"
	"fmt"
	"log"
	"slices"

	"github.com/catualus/spareshelf/internal/restic"
)

// Phase reports where a prune has got to, for a progress display.
type Phase string

const (
	PhaseUnlocking Phase = "clearing locks left by interrupted runs"
	PhaseOpening   Phase = "unlocking the storage, since nothing can be deleted there otherwise"
	PhasePruning   Phase = "deleting older backups and freeing their space"
	PhaseClosing   Phase = "locking the storage again"
)

// Result is what a prune did, and — the part that matters — whether the
// repository was left protected.
type Result struct {
	// Closed reports that --append-only is back on, or never was. It is checked
	// against the far end rather than assumed, and it is false whenever that
	// check did not succeed, including when it could not be performed.
	Closed bool
	// Began reports that restic was told to remove them, so some may be gone
	// however it ended.
	Began    bool
	PruneErr error
	CloseErr error
}

// Err folds the outcome into one error, ordered by what the user most needs to
// act on. A repository left writable outranks a failed prune: the prune can be
// retried next month, whereas an open window is a standing invitation.
func (r Result) Err() error {
	switch {
	case r.CloseErr != nil && r.PruneErr != nil:
		return &restic.SaidError{
			Says: "the cleanup failed, and the storage could not be locked again, so its backups can still be deleted from this PC",
			Err:  fmt.Errorf("%w; the cleanup: %v", r.CloseErr, r.PruneErr),
		}
	case r.CloseErr != nil:
		return &restic.SaidError{
			Says: "cleaned up, but the storage could not be locked again, so its backups can still be deleted from this PC",
			Err:  r.CloseErr,
		}
	case r.PruneErr != nil:
		return r.PruneErr
	default:
		return nil
	}
}

// Prune removes what a plan says to and reclaims the space, inside a
// maintenance window. With nothing to remove, the repository stays append-only
// throughout. One without a window is still rid of what backups that were cut
// off left in it: that is in no snapshot, takes up room like the rest, and
// nothing else ever clears it away.
//
// It is given the plan rather than the policy, so that what was shown to
// someone, or written to a log, is what goes. maxRepack bounds the work, so a
// prune with more to do than fits in one window does part of it now and the
// rest next time rather than holding the repository lock for days.
func Prune(
	ctx context.Context, repo *restic.Repo, w Window, plan Plan, maxRepack string, onPhase func(Phase),
) Result {
	if len(plan.Remove) == 0 && !w.Direct {
		return Result{Closed: true}
	}
	return remove(ctx, repo, w, IDs(plan.Remove), maxRepack, PhasePruning, onPhase)
}

// IDs names snapshots the way restic is told which to remove.
func IDs(snaps []restic.Snapshot) []string {
	ids := make([]string, 0, len(snaps))
	for _, s := range snaps {
		ids = append(ids, s.ID)
	}
	return ids
}

// remove destroys the named snapshots inside a maintenance window, for a
// repository that has one.
//
// The sequence is open, forget, close, verify — and the close happens on every
// path out, including a cancelled context, because the failure this exists to
// avoid is a repository left writable.
func remove(
	ctx context.Context, repo *restic.Repo, w Window, ids []string, maxRepack string,
	removing Phase, onPhase func(Phase),
) Result {
	phase := func(p Phase) {
		if onPhase != nil {
			onPhase(p)
		}
	}

	if err := w.Validate(); err != nil {
		// Nothing was touched, so the repository is as protected as it was.
		return Result{Closed: true, PruneErr: err}
	}

	// Clear orphaned locks first. Removing anything needs an exclusive lock, so
	// a single backup that was killed mid-run blocks it indefinitely — and
	// because later backups only need a shared lock, they keep succeeding and
	// nothing reports a problem. Doing this before opening the window also
	// means a failure here leaves the repository append-only.
	phase(PhaseUnlocking)
	if err := repo.Unlock(ctx, false); err != nil {
		return Result{Closed: true, PruneErr: fmt.Errorf("clear stale locks: %w", err)}
	}

	if w.Direct {
		phase(removing)
		if repo.Sweep != nil {
			// First, for it makes room, and the rest may need some. Without it the
			// rest is as good as ever.
			if err := repo.Sweep(ctx); err != nil {
				log.Printf("maintenance: what was left half sent stays where it is: %v", err)
			}
		}
		err := reclaim(ctx, repo, ids, maxRepack)
		if err != nil && ctx.Err() == nil && !restic.Unanswered(err.Error()) && !restic.Dropped(err.Error()) && !restic.TakesNoLock(err) {
			err = squeeze(ctx, repo, ids, err)
		}
		return Result{Closed: true, Began: len(ids) > 0, PruneErr: err}
	}

	phase(PhaseOpening)
	if err := w.Open(ctx); err != nil {
		return openFailed(w, err)
	}

	phase(removing)
	err := repo.ForgetIDs(ctx, ids, true, maxRepack)

	// Close uses its own context deliberately: the usual reason this ends early
	// is that ctx was cancelled, and inheriting that would leave the window
	// open exactly when something has already gone wrong.
	phase(PhaseClosing)
	closeErr := w.Close()

	return Result{Closed: closeErr == nil, Began: true, PruneErr: err, CloseErr: closeErr}
}

// reclaim removes the named snapshots, if any, and what no snapshot refers to.
func reclaim(ctx context.Context, repo *restic.Repo, ids []string, maxRepack string) error {
	if len(ids) == 0 {
		return repo.Prune(ctx, maxRepack)
	}
	return repo.ForgetIDs(ctx, ids, true, maxRepack)
}

// squeeze is another go at a reclaim that failed with why, which writes nothing
// anew but the index. Before restic takes away a file that is only partly needed it
// stores the rest of it again, and storage that is full to the last byte has no room
// for that. It would then stay full for good, whatever was deleted. Storage says
// that it is full in too many ways to go by.
func squeeze(ctx context.Context, repo *restic.Repo, ids []string, why error) error {
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return why
	}
	var left []string // of those that were to go
	for _, s := range snaps {
		if slices.Contains(ids, s.ID) {
			left = append(left, s.ID)
		}
	}
	if err := reclaim(ctx, repo, left, "0"); err != nil {
		return why
	}
	return nil
}

// openFailed is the result of an Open that failed. The failure may have come
// after the upload — the read-back cancelled or cut off — so the window may be
// open all the same. Close is a no-op on a closed window, so it always runs.
func openFailed(w Window, err error) Result {
	closeErr := w.Close()
	return Result{Closed: closeErr == nil, PruneErr: fmt.Errorf("unlock the storage: %w", err), CloseErr: closeErr}
}
