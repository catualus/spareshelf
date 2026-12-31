package restic

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// onceTheCacheIsMade is do, a run of restic, and that again while another restic is only just
// making the cache for the same storage.
//
// That one makes the file that mendCaches is about, and then writes it. Whoever reads it in
// between finds it empty and gives up, though nothing is wrong: of a backup and a list of the
// backups that begin together on new storage, one failed. restic looks there before it does
// anything else, so there is nothing yet of a run that ends like this.
func onceTheCacheIsMade(ctx context.Context, do func() error) error {
	for wait := 50 * time.Millisecond; ; wait *= 2 {
		err := do()
		if err == nil || wait > time.Second || !strings.Contains(err.Error(), "unable to open cache: readVersion") {
			return err
		}
		select {
		case <-ctx.Done():
			return stopped(ctx)
		case <-time.After(wait):
		}
	}
}

// mendCaches has restic begin a cache again that it can't open. dir is where they are, or
// empty for where restic keeps them when it isn't told.
//
// There is one for each storage, with a file in it that says which kind of cache it is and is
// written only once, when the storage is first used on this PC. Left empty, by a PC that went
// off just then, it had every run of restic fail from there on: no backup and no restore, and
// all that there was to read was that "" is no number. Without the file restic writes it again,
// and goes on with whatever is in the cache.
func mendCaches(dir string) {
	if dir == "" {
		dir = os.Getenv("RESTIC_CACHE_DIR")
	}
	if dir == "" {
		local, err := os.UserCacheDir()
		if err != nil {
			return
		}
		dir = filepath.Join(local, "restic")
	}
	caches, _ := os.ReadDir(dir) // which it makes itself where there is none yet
	for _, c := range caches {
		f := filepath.Join(dir, c.Name(), "version")
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if _, err := strconv.ParseUint(string(b), 10, 32); err != nil {
			_ = os.Remove(f) // while another restic is writing it, Windows does not allow that
		}
	}
}
