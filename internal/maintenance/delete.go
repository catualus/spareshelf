package maintenance

import (
	"context"
	"fmt"

	"github.com/catualus/spareshelf/internal/restic"
)

// PhaseDeleting is the destructive step of Delete.
const PhaseDeleting Phase = "deleting the backups and freeing their space"

// Delete destroys the named snapshots and reclaims their space.
//
// This is the counterpart to Prune and deliberately a separate function.
// Prune ages history out according to a policy the user set once; Delete
// removes data the user has just pointed at and said should not exist. Sharing
// one entry point between "apply the retention policy" and "destroy this now"
// would make the difference a parameter, and it is not a detail — it is the
// whole distinction between routine upkeep and an irreversible act.
//
// The snapshots are named by ID rather than selected by tag here, so that what
// is destroyed is exactly what the caller already resolved, counted and showed.
// A tag filter evaluated a second time inside the window could match a snapshot
// created in between, which is precisely the snapshot nobody agreed to lose.
func Delete(
	ctx context.Context, repo *restic.Repo, w Window, ids []string, maxRepack string,
	onPhase func(Phase),
) Result {
	if len(ids) == 0 {
		return Result{Closed: true, PruneErr: fmt.Errorf("nothing to delete")}
	}
	return remove(ctx, repo, w, ids, maxRepack, PhaseDeleting, onPhase)
}
