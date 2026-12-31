package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/catualus/spareshelf/internal/config"
)

// cmdSnapshotSize reports the restore size of individual snapshots, so a
// deletion can be justified by measurement rather than by reading path lists.
func cmdSnapshotSize(ctx context.Context, repoName string, ids []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, cfg.Settings.Connections)
	if err != nil {
		return err
	}
	var failed []error
	for _, id := range ids {
		st, err := repo.StatsFor(ctx, "restore-size", id)
		if ctx.Err() != nil {
			return errors.Join(append(failed, ctx.Err())...)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", id, err))
			continue
		}
		fmt.Printf("  %-10s %10s across %d files\n", id, humanBytes(st.TotalSize), st.TotalFileCount)
	}
	return errors.Join(failed...)
}
