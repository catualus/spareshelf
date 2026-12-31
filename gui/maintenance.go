package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// maxRepack bounds a prune's repacking work.
//
// Pruning rewrites packs to reclaim space inside them, and unbounded repacking
// of hundreds of gigabytes over a single stream is a multi-day operation that
// holds the repository lock throughout. Bounding it means a prune that has
// more to do simply does some of it now and the rest next month.
const maxRepack = "5G"

// repackAtMost is maxRepack, or no more than can be sent in an hour, where there is a limit for
// uploads: every backup waits for as long as this takes.
func repackAtMost(repo *restic.Repo) string {
	if hour := repo.Upload * 3600; hour > 0 && hour < 5<<30 {
		return strconv.FormatInt(hour>>20, 10) + "M"
	}
	return maxRepack
}

// repoJob is what upkeep of one repository needs from the configuration, as
// sourceJob is for a source: why says why there is none, and skip is set when
// that is a decision — the repository removed, say — rather than a fault.
type repoJob struct {
	cfg  *config.Config
	r    config.Repo
	repo *restic.Repo
	why  string
	skip string

	// For a prune of one of Spareshelf's own repositories.
	policy maintenance.Policy
	window maintenance.Window
}

// startRepoJob queues upkeep of a repository. read is asked twice: now, so
// that a refusal answers the click, and again when the job starts, which runs
// on the configuration as it is then rather than as it was when queued.
func startRepoJob(kind, repoName string, action history.Action, read func() repoJob,
	run func(context.Context, repoJob)) string {
	if job := read(); job.why != "" {
		return job.why
	}
	return runner.enqueue(kind, repoName, repoName, func(ctx context.Context) {
		job := read()
		switch {
		case job.skip != "":
			runner.finish(ctx, false, job.skip)
		case job.why != "":
			recordRun(history.Run{
				Started: time.Now(), Action: action,
				SourceID: "repo:" + repoName, SourceName: repoName, Repo: repoName,
				Outcome: history.OutcomeFailed, ErrorMessage: job.why,
			})
			runner.finish(ctx, true, job.why)
		default:
			run(ctx, job)
		}
	})
}

// repoGone is what a queued job says when its repository was removed while
// it waited.
func repoGone(repoName string) repoJob {
	return repoJob{why: noSuchStorage(repoName),
		skip: fmt.Sprintf("“%s” was removed while this waited, so nothing was done.", repoName)}
}

// StartPrune thins each folder's backups down to the history it keeps and
// reclaims their space, inside a maintenance window.
func (a *App) StartPrune(repoName string) string {
	return startRepoJob("prune", repoName, history.ActionPrune, func() repoJob { return a.pruneJob(repoName) },
		func(ctx context.Context, job repoJob) {
			if job.r.External {
				a.runExternalPrune(ctx, job)
				return
			}
			a.runPrune(ctx, job)
		})
}

// pruneJob reads what a prune of repoName needs.
func (a *App) pruneJob(repoName string) repoJob {
	cfg, err := a.cfg()
	if err != nil {
		return repoJob{why: err.Error()}
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		return repoGone(repoName)
	}
	// Whoever pressed the button deleted what the schedule left alone for that.
	known, err := lastDamaged()
	if err != nil {
		return repoJob{why: "the run history could not be read, and only it says whether anything is damaged there: " + err.Error()}
	}
	if d := known[repoName]; len(d.Parts) > 0 {
		why := notCleaned(repoName, damageStands(d))
		return repoJob{why: why, skip: why + "."}
	}
	if r.External {
		return externalPruneJob(cfg, r)
	}
	if missingSecret(r) != "" {
		return repoJob{why: passwordMissing(r), skip: passwordMissing(r)}
	}
	if names := vanishedFrom(cfg, repoName); len(names) > 0 {
		why := notCleaned(repoName, wouldFinish(names))
		return repoJob{why: why, skip: why + "."}
	}
	made, err := madeHere()
	if err != nil {
		return repoJob{why: "the run history could not be read, and only it says which backups are whole: " + err.Error()}
	}
	policy, err := maintenance.PolicyFor(cfg, repoName, made)
	if err != nil {
		return repoJob{why: err.Error(), skip: notCleaned(repoName, err.Error()) + "."}
	}
	window, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err != nil {
		return repoJob{why: err.Error()}
	}
	if err := window.Validate(); err != nil {
		return repoJob{why: err.Error()}
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return repoJob{why: err.Error()}
	}
	return repoJob{cfg: cfg, r: r, repo: repo, policy: policy, window: window}
}

// runPrune is a prune of one of Spareshelf's own repositories.
func (a *App) runPrune(ctx context.Context, job repoJob) {
	repoName := job.r.Name
	run := history.Run{
		Started: time.Now(), Action: history.ActionPrune,
		SourceID: "repo:" + repoName, SourceName: repoName, Repo: repoName,
	}

	runner.progress(ctx, func(s *JobState) { s.Phase = "working out which backups each folder no longer keeps" })
	var plan maintenance.Plan
	when := time.Now()
	snaps, err := job.repo.Snapshots(ctx)
	if err == nil {
		// The list that pruneJob went by can be a day old.
		now := newContents(when, groupSnapshots(job.cfg, repoName, snaps))
		if gone := vanished(job.cfg, repoName, func(src config.Source) bool { return now.has(src.ArchiveIn(repoName)) }); len(gone) > 0 {
			err = errors.New(wouldFinish(gone))
		}
	}
	if err == nil {
		plan = job.policy.Plan(snaps)
		plan.Remove = append(plan.Remove, mending(job.cfg, repoName, snaps)...) // of a repair that was cut off
		// What has to be unlocked first is left alone where there is nothing to delete.
		if len(plan.Remove) > 0 || job.window.Direct {
			err = a.lookFirst(ctx, job)
		}
	}
	if err == nil {
		res := maintenance.Prune(ctx, job.repo, job.window, plan, repackAtMost(job.repo), func(p maintenance.Phase) {
			runner.progress(ctx, func(s *JobState) { s.Phase = string(p) })
		})
		if err = res.Err(); err == nil {
			run.Removed = len(plan.Remove)
		}
		if !res.Closed {
			// Loud, and in the log as well as the UI: a window left open is
			// the one outcome nothing else in the application would notice.
			log.Printf("maintenance: FAILED TO CLOSE the window for %s: %v", repoName, res.CloseErr)
		}
	}

	run.Duration, run.Outcome, run.ErrorMessage = time.Since(run.Started), classify(err, 0), text(err)
	recordRun(run)
	switch {
	case err != nil:
		runner.finish(ctx, true, text(err))
	case run.Removed == 0:
		runner.finish(ctx, false, fmt.Sprintf("%s holds nothing past what its folders keep, so no backup was removed", repoName))
	default:
		runner.finish(ctx, false, fmt.Sprintf("%s cleaned up — %s deleted%s",
			repoName, count(run.Removed, "old backup", "old backups"), lockedAgain(job.window)))
	}
}

// lockedAgain is what a message about something removed says at its end about
// storage that only lets this PC add.
func lockedAgain(w maintenance.Window) string {
	if w.Direct {
		return ""
	}
	return ", and it is locked again"
}

// notCleaned says that a cleanup did not come about, and why.
func notCleaned(repoName, why string) string {
	return fmt.Sprintf("“%s” was not cleaned up: %s", repoName, why)
}

// damageStands is why storage in which d was found is not cleaned up. The older backup that
// would go may be the last one that has a file whole.
func damageStands(d history.Damage) string {
	return "damage was found in it on " + humanTime(d.Found) + ", and deleting anything could make that worse"
}

// RepoMaintenance is one repository's maintenance state, for the UI.
type RepoMaintenance struct {
	Repo string `json:"repo"`
	// HistoryError is set when the run log could not be read, so "never"
	// checked or pruned would be a guess.
	HistoryError string `json:"historyError,omitempty"`
	LastCheck    string `json:"lastCheck,omitempty"`
	CheckOK      bool   `json:"checkOk"`
	CheckError   string `json:"checkError,omitempty"`
	// HalfChecked is how far a check since then got that made way for something else, in
	// percent. It goes on by itself.
	HalfChecked int    `json:"halfChecked,omitempty"`
	LastPrune   string `json:"lastPrune,omitempty"`
	PruneOK     bool   `json:"pruneOk"`
	PruneError  string `json:"pruneError,omitempty"`
	// CanPrune is false when no maintenance key is configured, which is the
	// common reason pruning silently never happens.
	CanPrune bool   `json:"canPrune"`
	Blocker  string `json:"blocker,omitempty"`
	// Damaged is that something is known to be broken in it. NoRepair is why Spareshelf here
	// can't see to that, Lost what a repair found no copy of, and Checking that one put all of it
	// back, and the checks have not got through everything since. Mended is the same where no
	// check comes by itself.
	Damaged  bool             `json:"damaged,omitempty"`
	NoRepair string           `json:"noRepair,omitempty"`
	Lost     *history.Missing `json:"lost,omitempty"`
	Checking bool             `json:"checking,omitempty"`
	Mended   bool             `json:"mended,omitempty"`

	// Needs is what opens the repository and has never been given here:
	// "password", or what its storage calls the secret it wants first. The row
	// offers to set it, and the scheduler leaves the repository alone until it is.
	Needs string `json:"needs,omitempty"`
	// PruneDeferred is a last prune that found the repository locked by its
	// other writer and will be retried — not a failure.
	PruneDeferred bool `json:"pruneDeferred"`

	// External repositories are written by another machine. Policy describes
	// their retention in words, and the figures are what the last check or
	// prune found, with Measured saying when that was.
	External   bool   `json:"external"`
	Policy     string `json:"policy,omitempty"`
	QuietHours string `json:"quietHours,omitempty"`
	Snapshots  int    `json:"snapshots,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
	SpanDays   int    `json:"spanDays,omitempty"`
	Measured   string `json:"measured,omitempty"`
}

// Maintenance reports what has been verified and pruned, and what cannot be.
func (a *App) Maintenance() []RepoMaintenance {
	cfg, err := a.cfg()
	if err != nil {
		return nil
	}
	checks, herr := lastChecks(cfg)
	prunes, perr := lastByRepo(history.ActionPrune)
	known, derr := lastDamaged()
	halves, lerr := halfChecked()
	repairs, rerr := lastRepairs()
	herr = cmp.Or(herr, perr, derr, lerr, rerr)

	out := make([]RepoMaintenance, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		if r.TakenBack != nil {
			continue // there is nothing left in it to look after
		}
		m := RepoMaintenance{Repo: r.Name}
		if herr != nil {
			m.HistoryError = herr.Error()
		}
		if run, ok := checks[r.Name]; ok {
			m.LastCheck = humanSince(run.Started)
			m.CheckOK = run.Outcome == history.OutcomeSuccess
			m.CheckError = run.ErrorMessage
			if left := stillDamaged(known[r.Name]); left != "" && m.CheckOK {
				m.CheckOK, m.CheckError = false, sentences(left, "")
			}
		}
		if half, ok := halves[r.Name]; ok {
			m.HalfChecked = 100 * half.Read / half.Pieces
		}
		if run, ok := prunes[r.Name]; ok {
			m.LastPrune = humanSince(run.Started)
			m.PruneOK = run.Outcome == history.OutcomeSuccess
			m.PruneDeferred = run.Outcome == history.OutcomeSkipped
			m.PruneError = run.ErrorMessage
		}
		m.Needs = missingSecret(r)
		if m.Damaged = len(known[r.Name].Parts) > 0; m.Damaged {
			d, repair := known[r.Name], repairs[r.Name]
			m.NoRepair, m.Lost = noRepair(cfg, r), lostOfRepair(d, repair)
			m.Checking, m.Mended = afterRepair(cfg, d, repair, checks[r.Name])
		}
		if r.External {
			externalView(cfg, r, &m, checks[r.Name], prunes[r.Name])
			out = append(out, m)
			continue
		}
		if w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey); err != nil {
			m.Blocker = err.Error()
		} else if err := w.Validate(); err != nil {
			m.Blocker = err.Error()
		} else {
			m.CanPrune = true
		}
		out = append(out, m)
	}
	for i := range out {
		if d := known[out[i].Repo]; len(d.Parts) > 0 && out[i].CanPrune {
			out[i].CanPrune, out[i].Blocker = false, damageStands(d)
		} else if names := vanishedFrom(cfg, out[i].Repo); len(names) > 0 && out[i].CanPrune {
			out[i].CanPrune, out[i].Blocker = false, wouldFinish(names)
		}
	}
	return out
}

// externalView fills in what is particular to an external repository: its own
// policy in place of a maintenance window, and the figures its latest
// successful check or prune recorded.
func externalView(cfg *config.Config, r config.Repo, m *RepoMaintenance, check, prune history.Run) {
	m.External = true
	m.QuietHours = r.QuietHours
	if err := r.ExternalPolicy(); err != nil {
		m.Blocker = err.Error()
	} else {
		m.Policy = fmt.Sprintf("keeps %s of %s's backups", spelled(r.KeepWithin), r.SnapshotHost)
		if days := pruneEvery(cfg, r); days > 0 {
			m.Policy += ", and is cleaned up every " + count(days, "day", "days")
		} else {
			m.Policy += ", and is never cleaned up by itself, as that is switched off in Settings"
		}
		m.CanPrune = m.Needs == ""
	}
	if m.Needs != "" {
		m.Blocker = passwordMissing(r)
	}

	latest := check
	if prune.Snapshots > 0 && prune.Started.After(latest.Started) || latest.Snapshots == 0 {
		latest = prune
	}
	if latest.Snapshots > 0 {
		m.Snapshots = latest.Snapshots
		m.SizeBytes = latest.BytesTotal
		m.SpanDays = int(latest.Newest.Sub(latest.Oldest).Hours() / 24)
		m.Measured = humanSince(latest.Started)
	}
}

// madeHere is how each backup this PC has stored went, by ID; see
// history.Log.Made.
func madeHere() (map[string]history.Outcome, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	return log.Made()
}

// firstByRepo is when this PC first did anything with each repository.
func firstByRepo() (map[string]time.Time, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	return log.FirstByRepo()
}

// lastDamaged is what is known to be wrong with what is in each repository.
func lastDamaged() (map[string]history.Damage, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	return log.LastDamaged()
}

// lastRepairs is the last repair of each repository that got to its end.
func lastRepairs() (map[string]history.Run, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	return log.LastRepair()
}

// lastFull is when each repository last had no room for something.
func lastFull() (map[string]time.Time, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	return log.LastFull()
}

// lastUnfinished is when a backup to each repository was last cut off that has not
// been made since, one that ended with the PC being turned off too.
func lastUnfinished() (map[string]time.Time, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	if err := log.PickUp(); err != nil {
		return nil, err
	}
	return log.LastUnfinished()
}

// halfChecked is the check of each repository that is to go on where it stopped, one that
// ended with the PC being turned off too.
func halfChecked() (map[string]history.Run, error) {
	log, err := history.Default()
	if err != nil {
		return nil, err
	}
	if err := log.PickUp(); err != nil {
		return nil, err
	}
	return log.HalfChecked()
}

// lastChecks is the last check of each repository where it is now. After a move the one of the
// old place stood in Settings in green, and somebody was told to delete that place once the
// check of the new one had gone well.
func lastChecks(cfg *config.Config) (map[string]history.Run, error) {
	out, err := lastByRepo(history.ActionCheck)
	for _, r := range cfg.Repos {
		if out[r.Name].Started.Before(r.MovedAt) {
			delete(out, r.Name)
		}
	}
	return out, err
}

// lastByRepo is the most recent run of one action per repository, from the
// whole history — every upkeep decision is made on it.
func lastByRepo(action history.Action) (map[string]history.Run, error) {
	log, err := history.Default()
	if err != nil {
		return map[string]history.Run{}, err
	}
	out, err := log.LastByRepo(action)
	if err != nil {
		return map[string]history.Run{}, err
	}
	return out, nil
}
