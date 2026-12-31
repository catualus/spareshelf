package maintenance

import (
	"context"
	"fmt"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// PruneExternal applies an external repository's own retention and reclaims
// the space.
//
// There is no window here, deliberately. An external repository is reached
// over SFTP with the unrestricted key, so no forced command stands between this
// machine and the files and there is no --append-only to lift. The append-only
// key belongs to the other writer, and is left exactly as it is: it is what
// stops that machine deleting anything, and this function is the reason it
// never needs to.
//
// A lock the other writer holds comes back as an error restic.IsLocked
// recognises. The caller decides what that means; for a repository shared with
// a nightly job it means "try again later", not "something is broken".
func PruneExternal(ctx context.Context, repo *restic.Repo, r config.Repo, onPhase func(Phase)) error {
	phase := func(p Phase) {
		if onPhase != nil {
			onPhase(p)
		}
	}
	if err := r.ExternalPolicy(); err != nil {
		return err
	}

	// Only stale locks: a live one belongs to the other writer, and removing it
	// would let this prune delete packs its backup is still writing.
	phase(PhaseUnlocking)
	if err := repo.Unlock(ctx, false); err != nil {
		return fmt.Errorf("clear stale locks: %w", err)
	}

	phase(PhasePruning)
	return repo.ForgetWithin(ctx, r.SnapshotHost, r.KeepWithin, true)
}
