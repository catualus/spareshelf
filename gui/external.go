package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/schedule"
)

// External repositories are written by another machine and only maintained
// here — see config.Repo.External. Everything in this file is the difference
// between maintaining one of those and maintaining Spareshelf's own.

// externalPruneJob reads what applying an external repository's own
// retention needs.
//
// No maintenance window: an external repository is opened with a login that may
// delete, so there is no forced command to rewrite. What the other writer signs
// in with is not touched.
func externalPruneJob(cfg *config.Config, r config.Repo) repoJob {
	if err := r.ExternalPolicy(); err != nil {
		return repoJob{why: err.Error()}
	}
	if missingSecret(r) != "" {
		return repoJob{why: passwordMissing(r), skip: passwordMissing(r)}
	}
	repo, err := openRepo(cfg, r.Name)
	if err != nil {
		return repoJob{why: err.Error()}
	}
	return repoJob{cfg: cfg, r: r, repo: repo}
}

// runExternalPrune is the prune itself.
func (a *App) runExternalPrune(ctx context.Context, job repoJob) {
	r, repo := job.r, job.repo
	start := time.Now()
	err := a.lookFirst(ctx, job)
	if err == nil {
		err = maintenance.PruneExternal(ctx, repo, r, func(p maintenance.Phase) {
			runner.progress(ctx, func(s *JobState) { s.Phase = string(p) })
		})
	}
	run := history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionPrune,
		SourceID: "repo:" + r.Name, SourceName: r.Name, Repo: r.Name,
		Outcome: classify(err, 0), ErrorMessage: text(err),
	}
	if deferExternal(&run, r, err) {
		recordRun(run)
		runner.finish(ctx, false, run.ErrorMessage)
		return
	}
	if err != nil {
		recordRun(run)
		runner.finish(ctx, true, run.ErrorMessage)
		return
	}
	externalFigures(ctx, repo, r, &run)
	recordRun(run)
	runner.finish(ctx, false, fmt.Sprintf("%s cleaned up — what is older than %s is deleted, and %s of %s left",
		r.Name, spelled(r.KeepWithin), count(run.Snapshots, "backup", "backups"), r.SnapshotHost))
}

// spelled is one of restic's durations in words: "1y6m14d" is "1 year, 6 months and 14 days".
func spelled(within string) string {
	units := map[byte][2]string{'y': {"year", "years"}, 'm': {"month", "months"}, 'd': {"day", "days"}, 'h': {"hour", "hours"}}
	var parts []string
	for rest := within; rest != ""; {
		i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if i < 0 {
			return within
		}
		n, err := strconv.Atoi(rest[:i])
		unit, ok := units[rest[i]]
		if err != nil || !ok {
			return within
		}
		parts, rest = append(parts, count(n, unit[0], unit[1])), rest[i+1:]
	}
	return someOf(parts)
}

// deferExternal turns a lock collision into a deferral, reporting whether it
// did.
//
// On a repository another machine writes to, finding it locked is the two
// schedules meeting, not a fault: nothing was changed, and the run is recorded
// as skipped so it is tried again after schedule.RetryAfter without showing as
// a failure. Anything else — a wrong password, an unreachable box — stays a
// failure.
func deferExternal(run *history.Run, r config.Repo, err error) bool {
	if !restic.IsLocked(err) {
		return false
	}
	run.Outcome = history.OutcomeSkipped
	run.ErrorMessage = fmt.Sprintf("%s was locked by the machine that writes to it for more than %d minutes, "+
		"so nothing was changed. It will be tried again in %d minutes.",
		r.Name, int(externalLockWait.Minutes()), int(schedule.RetryAfter.Minutes()))
	return true
}

// externalFigures records what an external repository holds, after a run that
// succeeded. Best effort: the run already did its job, and a figure that could
// not be read is simply left out.
func externalFigures(ctx context.Context, repo *restic.Repo, r config.Repo, run *history.Run) {
	runner.progress(ctx, func(s *JobState) { s.Phase = "counting what is stored" })
	if snaps, err := repo.Snapshots(ctx); err == nil {
		for _, s := range snaps {
			if r.SnapshotHost != "" && s.Hostname != r.SnapshotHost {
				continue
			}
			run.Snapshots++
			if run.Oldest.IsZero() || s.Time.Before(run.Oldest) {
				run.Oldest = s.Time
			}
			if s.Time.After(run.Newest) {
				run.Newest = s.Time
			}
		}
	}
	if st, err := repo.Stats(ctx, "raw-data"); err == nil {
		run.BytesTotal = st.TotalSize
	}
}

// upkeepAllowed reports whether the scheduler may start work on r now, and why
// not.
func upkeepAllowed(r config.Repo, now time.Time) (bool, string) {
	if r.TakenBack != nil {
		return false, takenBack(r)
	}
	// Not an error worth retrying every day: the Settings row asks for the
	// password, and nothing can happen until it is given.
	if missing := missingSecret(r); missing != "" {
		return false, "needs its " + missing
	}
	if !r.External {
		return true, "" // nobody else writes to it, so any time will do
	}
	return outsideQuietHours(r, now)
}

// outsideQuietHours is the clock half of upkeepAllowed. Unreadable quiet hours
// hold the repository rather than ignoring them, since they exist to keep this
// machine's exclusive lock out of the other writer's way.
func outsideQuietHours(r config.Repo, now time.Time) (bool, string) {
	q, err := schedule.ParseQuiet(r.QuietHours)
	if err != nil {
		return false, err.Error()
	}
	if q.Contains(now) {
		return false, "quiet hours " + r.QuietHours
	}
	return true, ""
}

// pruneEvery is a repository's prune interval in days. The global setting of 0
// still means never, for every repository: it is the one switch that stops
// this application destroying history, and a per-repository number must not
// quietly override it.
func pruneEvery(cfg *config.Config, r config.Repo) int {
	if cfg.Settings.PruneEveryDays < 1 {
		return 0
	}
	if r.PruneEveryDays > 0 {
		return r.PruneEveryDays
	}
	return cfg.Settings.PruneEveryDays
}
