package main

import (
	"context"
	"fmt"
	"os"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// record appends a run to the history log.
//
// A failure to write history must never fail the operation it describes — the
// backup already happened, and losing the note about it is a far smaller
// problem than reporting a successful backup as failed. So this warns and
// returns rather than propagating.
func record(r history.Run) {
	log, err := history.Default()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not locate history: %v\n", err)
		return
	}
	if err := log.Append(r); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not record run: %v\n", err)
	}
}

// begin notes that a run is under way, for when it is ended without a word, and for the app to
// know of it. What it returns is for after record.
func begin(r history.Run) (end func()) {
	log, err := history.Default()
	if err != nil {
		return func() {}
	}
	end, err = log.Begin(r)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	return end
}

// outcome classifies a run. Per-item errors mean partial rather than failed:
// restic skips what it cannot read and carries on, so the snapshot exists and
// is usable — it simply is not complete, and conflating that with a run that
// produced nothing would hide the difference that matters.
//
// One that somebody stopped with Ctrl-C is no failure either. The app tried it again half an
// hour later, and counted it among those that go wrong.
func outcome(ctx context.Context, err error, errCount int) history.Outcome {
	switch {
	case err != nil && ctx.Err() != nil:
		return history.OutcomeCancelled
	case err != nil:
		return history.OutcomeFailed
	case errCount > 0:
		return history.OutcomePartial
	default:
		return history.OutcomeSuccess
	}
}

// errText is what the history has of how a run went wrong. One that was stopped has there what
// the app says of its own.
func errText(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case ctx.Err() != nil:
		return "cancelled"
	default:
		return err.Error()
	}
}

func snapshotID(s *restic.BackupSummary) string {
	if s == nil {
		return ""
	}
	return s.SnapshotID
}

func filesProcessed(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.FilesProcessed
}

func bytesProcessed(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.BytesProcessed
}

// bytesStored is what actually crossed the wire, after deduplication and
// compression — the figure that makes a throughput number meaningful.
func bytesStored(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.DataAddedPack
}
