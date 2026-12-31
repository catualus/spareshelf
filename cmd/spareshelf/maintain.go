package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// cmdWindow reports or changes a repository's append-only state without doing
// anything else.
//
// It exists so the mechanism can be exercised on its own. Verifying that the
// window opens and shuts is a different question from whether a prune works,
// and finding out about both at once, against a live repository, is the wrong
// way round.
func cmdWindow(ctx context.Context, repoName, action string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		return fmt.Errorf("no repo %q", repoName)
	}
	w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err != nil {
		return err
	}
	if err := w.Validate(); err != nil {
		return err
	}
	if w.Direct {
		return fmt.Errorf("%s is not append-only: this PC can delete from it at any time, so there is no window to open", repoName)
	}

	switch action {
	case "", "status":
		open, err := w.IsOpen(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%s: %s\n", repoName, map[bool]string{
			true:  "WRITABLE — the maintenance window is open",
			false: "append-only",
		}[open])
		if l, ok := w.Holder(); ok {
			fmt.Printf("  held: %v\n", maintenance.HeldError{Lease: l})
		} else if open {
			fmt.Println("  held by nobody — Spareshelf closes it the next time it looks")
		}
		return nil

	case "open":
		fmt.Printf("opening the maintenance window for %s\n", repoName)
		// By hand, so the window stays open once this command exits rather
		// than being taken for abandoned and closed by Spareshelf.
		if err := w.OpenByHand(ctx); err != nil {
			return err
		}
		fmt.Println("open — this repository can now be deleted from. Close it when you are done.")
		return nil

	case "close":
		fmt.Printf("closing the maintenance window for %s\n", repoName)
		if err := w.Close(); err != nil {
			return err
		}
		fmt.Println("closed — append-only is back on")
		return nil

	default:
		return fmt.Errorf("unknown action %q; use status, open or close", action)
	}
}

// planPrune works out which backups each folder no longer keeps, and prints it.
// Removing them has no undo, so this is the last point at which a wrong number
// is still cheap to notice.
func planPrune(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName string) (maintenance.Plan, error) {
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return maintenance.Plan{}, fmt.Errorf("work out what would be removed: %w", err)
	}
	if names := vanished(cfg, repoName, snaps); len(names) > 0 {
		return maintenance.Plan{}, fmt.Errorf("nothing was deleted: the only archive of %s is gone from %s, and what is left there "+
			"of its files would go for good. Put it back, or take the folder off the list in Spareshelf's window", strings.Join(names, ", "), repoName)
	}
	log, err := history.Default()
	if err != nil {
		return maintenance.Plan{}, err
	}
	made, err := log.Made()
	if err != nil {
		return maintenance.Plan{}, fmt.Errorf("tell which backups this PC made: %w", err)
	}
	policy, err := maintenance.PolicyFor(cfg, repoName, made)
	if err != nil {
		return maintenance.Plan{}, err
	}
	plan := policy.Plan(snaps)
	for _, s := range cfg.Sources {
		if t, ok := plan.Folders[s.ID]; ok {
			fmt.Printf("  %s keeps %s: %d stay, %d go\n", s.Name, policy.Folders[s.ID].Keep, t.Keep, t.Remove)
		}
	}
	if plan.Apart > 0 {
		fmt.Printf("  %d left alone: of a folder that is archived, has moved or is no longer in Spareshelf, or made by hand\n", plan.Apart)
	}
	if plan.Others > 0 {
		fmt.Printf("  %d left alone: made by another PC\n", plan.Others)
	}
	for _, s := range plan.Remove {
		fmt.Printf("    remove %s  %s  %v\n",
			s.ShortID, s.Time.Local().Format("2006-01-02 15:04"), s.Paths)
	}
	return plan, nil
}

// vanished is the archived folders whose only archive should be among snaps and is not, unless
// that was left behind when the storage moved. The app has the same rule, in gui/archive.go.
func vanished(cfg *config.Config, repoName string, snaps []restic.Snapshot) (names []string) {
	r, _ := cfg.Repo(repoName)
	for _, s := range cfg.Sources {
		src := cfg.Resolve(s)
		id := src.ArchiveIn(repoName)
		if !src.Archived || id == "" || src.ArchiveDropped(repoName) || src.ArchiveLeaves(repoName) || len(src.ArchiveKept()) > 1 ||
			r.MovedAt.After(src.ArchivedAt) {
			continue
		}
		is := func(of string) bool { return strings.HasPrefix(of, id[:min(8, len(id))]) }
		if !slices.ContainsFunc(snaps, func(s restic.Snapshot) bool { return is(s.ID) || is(s.Original) }) {
			names = append(names, src.Name)
		}
	}
	return names
}

// lookFirst makes sure that nothing is missing or damaged in a storage before old backups are
// deleted from it, as the app does. The older one that would go may be the last that has a file
// whole.
func lookFirst(ctx context.Context, repo *restic.Repo, r config.Repo) error {
	runs, err := history.Default()
	if err != nil {
		return err
	}
	sound, hurt, err := maintenance.Looked(runs, r)
	switch {
	case err != nil:
		return fmt.Errorf("find out whether anything is damaged in %s: %w", r.Name, err)
	case len(hurt.Parts) > 0:
		said := "nothing was deleted: damage was found in " + r.Name + " on " + hurt.Found.Local().Format("2006-01-02 15:04") +
			", and deleting anything could make that worse. Once it is mended, these find out:"
		for _, part := range hurt.Parts {
			if part == 0 {
				said += "\n  spareshelf check " + r.Name
			} else {
				said += fmt.Sprintf("\n  spareshelf check %s %d/%d", r.Name, part, history.Parts)
			}
		}
		return errors.New(said)
	case sound:
		return nil
	}
	fmt.Println("  making sure that nothing is missing there")
	// A lock that an interrupted run left there would be in the way of it, as the app has it.
	if err := repo.Unlock(ctx, false); err != nil &&
		(ctx.Err() != nil || restic.IsLocked(err) || restic.Unanswered(err.Error()) || restic.HungUp(err.Error())) {
		return err
	}
	start := time.Now()
	err = repo.Check(ctx, "", func(ev restic.Event) {
		if e, ok := ev.(restic.ErrorEvent); ok {
			fmt.Printf("  ! %s\n", e.Message)
		}
	})
	if err != nil && restic.Damaged(err.Error()) {
		record(history.Run{
			Started: start, Duration: time.Since(start), Action: history.ActionCheck,
			SourceID: history.RepoID(r.Name), SourceName: r.Name, Repo: r.Name,
			Outcome: history.OutcomeFailed, ErrorMessage: "Found before a cleanup. " + err.Error(), Damaged: true,
		})
		return fmt.Errorf("nothing was deleted, as that could do more harm: %w", err)
	}
	return err
}

// cmdMaintain thins each folder's backups down to the history it keeps and
// reclaims their space, inside a maintenance window where there is one.
func cmdMaintain(ctx context.Context, repoName string, dryRun bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		return fmt.Errorf("no repo %q", repoName)
	}
	if r.External {
		return maintainExternal(ctx, cfg, r, dryRun)
	}
	w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, cfg.Settings.Connections)
	if err != nil {
		return err
	}

	fmt.Printf("what each folder keeps in %s:\n", repoName)
	plan, err := planPrune(ctx, cfg, repo, repoName)
	if err != nil {
		return err
	}
	if dryRun {
		fmt.Println("dry run — nothing was changed")
		return nil
	}
	if err := lookFirst(ctx, repo, r); err != nil {
		return err
	}

	run := history.Run{
		Started: time.Now(), Action: history.ActionPrune,
		SourceID: history.RepoID(repoName), SourceName: repoName, Repo: repoName,
	}
	err = maintenance.Prune(ctx, repo, w, plan, "5G", func(p maintenance.Phase) {
		fmt.Printf("  %s\n", p)
	}).Err()
	if err == nil {
		run.Removed = len(plan.Remove)
	}
	run.Duration, run.Outcome, run.ErrorMessage = time.Since(run.Started), outcome(ctx, err, 0), errText(ctx, err)
	record(run)

	switch {
	case err != nil:
		return err
	case run.Removed == 0:
		fmt.Println("nothing to remove")
	case w.Direct:
		fmt.Printf("done — %d removed\n", run.Removed)
	default:
		fmt.Printf("done — %d removed, and append-only is back on\n", run.Removed)
	}
	return nil
}

// maintainExternal prunes a repository another machine writes to, by its own
// policy and with no maintenance window — see maintenance.PruneExternal.
func maintainExternal(ctx context.Context, cfg *config.Config, r config.Repo, dryRun bool) error {
	if err := r.ExternalPolicy(); err != nil {
		return err
	}
	repo, err := openRepo(cfg, r.Name, 0)
	if err != nil {
		return err
	}
	fmt.Printf("keeping %s of %s's snapshots in %s (external: no append-only window)\n",
		r.KeepWithin, r.SnapshotHost, r.Name)
	if dryRun {
		snaps, err := repo.Snapshots(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("  %d snapshot(s) stored; dry run — nothing was changed\n", len(snaps))
		return nil
	}

	start := time.Now()
	err = lookFirst(ctx, repo, r)
	if err != nil && !restic.IsLocked(err) {
		return err
	}
	if err == nil {
		err = maintenance.PruneExternal(ctx, repo, r, func(p maintenance.Phase) {
			fmt.Printf("  %s\n", p)
		})
	}
	went, msg := outcome(ctx, err, 0), errText(ctx, err)
	if restic.IsLocked(err) {
		// The other writer's run, not a fault: recorded as skipped, so the
		// scheduler tries again rather than reporting a failure.
		went = history.OutcomeSkipped
		msg = r.Name + " was locked by the machine that writes to it; nothing was changed"
	}
	record(history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionPrune,
		SourceID: history.RepoID(r.Name), SourceName: r.Name, Repo: r.Name,
		Outcome: went, ErrorMessage: msg,
	})
	if err != nil {
		if went == history.OutcomeSkipped {
			return fmt.Errorf("%s — try again later", msg)
		}
		return err
	}
	fmt.Println("done")
	return nil
}

// cmdUnlock clears locks left behind by interrupted runs.
func cmdUnlock(ctx context.Context, repoName string, removeAll bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, cfg.Settings.Connections)
	if err != nil {
		return err
	}
	if removeAll {
		fmt.Println("removing ALL locks, including any held by a run happening right now")
	} else {
		fmt.Println("removing the locks nobody holds any longer; where that is in doubt, it takes seven minutes to find out")
	}
	if err := repo.Unlock(ctx, removeAll); err != nil {
		return err
	}
	fmt.Println("locks cleared")
	return nil
}
