package maintenance

import (
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
)

// checkedLately is for how long a check that found nothing wrong will do for a cleanup.
const checkedLately = 35 * 24 * time.Hour

// Looked is what the history knows of a repository before old backups in it are deleted: the
// damage that was found there and is not mended, and whether a check has found all of it there
// lately. In storage that has lost something, what a cleanup deletes may be the last that is
// whole, so nothing goes where there is damage, and without a check somebody has to look first.
//
// A check from before the storage was somewhere else says nothing of whether all of it arrived
// there.
func Looked(runs *history.Log, r config.Repo) (sound bool, hurt history.Damage, err error) {
	known, err := runs.LastDamaged()
	if err != nil {
		return false, hurt, err
	}
	last, err := runs.LastCheck()
	if err != nil {
		return false, hurt, err
	}
	hurt = known[r.Name]
	c := last[r.Name]
	return len(hurt.Parts) == 0 && c.Outcome == history.OutcomeSuccess && time.Since(c.Started) < checkedLately && c.Started.After(r.MovedAt), hurt, nil
}
