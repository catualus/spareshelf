package storage

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"regexp"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
)

// halfSent is a file that was still on its way when a backup was cut off, by the
// name restic gives it until all of it is there: first the one on a server, then the
// one on a drive or a NAS. S3 has none, for there a file is there as a whole or not
// at all.
//
// restic never looks at one again, and its prune leaves it where it is. Every time a
// connection is lost or a PC is turned off, as many stay behind as are sent at once,
// and each takes up its room for good.
var halfSent = regexp.MustCompile(`^(data/[0-9a-f]{2}|index|snapshots)/[0-9a-f]{64}-(restic-temp-[0-9a-f]{32}|tmp-[0-9]+)$`)

const (
	// leftFor is how long one has not been written to when it is taken for left
	// behind. Another PC may be sending one right now, and the clock of a server can
	// be hours out.
	leftFor = 24 * time.Hour
	// mostSwept is how many go at a time. It is far more than there ever are, unless
	// somebody has the storage make them up.
	mostSwept = 1000
	// sweepFor is how long a prune waits for it. A server that never answers would
	// otherwise keep it from the rest of its work.
	sweepFor = 10 * time.Minute
)

// sweep clears away what has been lying half sent in the folder of a repository, and
// says how much the rest comes to.
func sweep(ctx context.Context, f remote.Folder) (held int64, err error) {
	before := time.Now().Add(-leftFor)
	left := map[string]int64{}
	err = f.Each(ctx, func(name string, e remote.Entry) {
		if len(left) < mostSwept && !e.Changed.IsZero() && e.Changed.Before(before) && halfSent.MatchString(name) {
			left[name] = e.Size
			return
		}
		held = remote.Plus(held, e.Size)
	})
	if err != nil {
		return 0, err
	}
	var stays error
	for name, size := range left {
		if err := f.Remove(ctx, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			stays = err
			held = remote.Plus(held, size) // for as long as it is there
		}
	}
	if stays != nil {
		log.Printf("storage: what was left half sent could not be cleared away: %v", stays)
	}
	return held, context.Cause(ctx)
}

// sweeper is what a prune has done besides, for storage where files stay behind half
// sent, and nil for the rest.
func sweeper(repo *restic.Repo) func(context.Context) error {
	if kind := config.BackendOf(repo.URL); kind != "sftp" && kind != "local" {
		return nil
	}
	return func(ctx context.Context) error {
		ctx, done := context.WithTimeoutCause(ctx, sweepFor, errors.New("the storage took too long to answer"))
		defer done()
		f, err := filesOf(ctx, repo)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = sweep(ctx, f)
		return err
	}
}
