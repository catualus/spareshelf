package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/gaming"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// checkParts is how many parts a repository's actual data is read in, one with
// each check.
const checkParts = history.Parts

// partToCheck is the part whose turn it is. One with damage in it comes first, so that it
// turns out when that has been mended. Otherwise it is the one that was read back and found
// sound the longest time ago, so one that a check did not get through comes again.
//
// To restic "1/8" means the first eighth and not any of them. Every check used to
// ask for that one, so all of them read the same data, and the rest was never looked
// at. Storage with no part written down begins with the second for that reason.
func partToCheck(repoName string) (int, error) {
	runs, err := history.Default()
	if err != nil {
		return 0, err
	}
	bad, err := runs.LastDamaged()
	if err != nil {
		return 0, err
	}
	sound, err := runs.LastSound()
	if err != nil {
		return 0, err
	}
	for _, part := range bad[repoName].Parts {
		if part > 0 {
			return part, nil
		}
	}
	read, last := sound[repoName], 1
	for part, at := range read {
		if at.After(read[last]) {
			last = part
		}
	}
	next := last%checkParts + 1
	for i := range checkParts {
		if part := (last+i)%checkParts + 1; read[part].Before(read[next]) {
			next = part
		}
	}
	return next, nil
}

// A part of large storage is read in pieces of about checkPiece. Whatever waits gets its turn
// between two of them, and a check that is cut off goes on with the next one another time. An
// eighth of a terabyte takes ten hours and more, with every backup behind it, and where the PC
// is only on in the evening it began again from nothing each time.
//
// They are half as large from then on if one is cut off after longPiece, or a slow line would
// never see the end of any.
var checkPiece int64 = 4 << 30

var longPiece = 20 * time.Minute

const mostPieces = restic.MostPieces / checkParts

// piecesOf is how many pieces a part is read in, and how many of them the last check of it had
// done when it was cut off, given how much is stored all together.
func piecesOf(stored int64, last history.Run) (read, pieces int) {
	read, pieces = last.Read, max(1, last.Pieces)
	for pieces < mostPieces && stored/int64(checkParts*pieces) > checkPiece {
		read, pieces = 2*read, 2*pieces // see restic.Piece
	}
	return read, pieces
}

// halve has the check that goes on from run read half as much in each piece.
func halve(run *history.Run) {
	if run.Pieces < mostPieces {
		run.Read, run.Pieces = 2*run.Read, 2*run.Pieces
	}
}

// amountIn is about how much is in a repository, or 0 where that is not known: as the dashboard
// last read it, and only if it has not, as restic says now, which goes through every backup for
// that.
func amountIn(ctx context.Context, repo *restic.Repo, repoName string) int64 {
	for _, u := range lastStorage().Repos {
		if u.Name == repoName && u.Bytes > 0 {
			return u.Bytes
		}
	}
	st, err := repo.Stats(ctx, "raw-data")
	if err != nil {
		log.Printf("check: how much is in %s: %v", repoName, err)
		return 0
	}
	return st.TotalSize
}

// stillDamaged is what to say of a check that found nothing wrong with storage in which
// something is known to be, or "" where nothing is.
func stillDamaged(d history.Damage) string {
	if len(d.Parts) == 0 {
		return ""
	}
	return "Nothing is wrong with the part of the data that it read, but the damage found on " + humanTime(d.Found) +
		" is in another one. The next check reads that"
}

// StartCheck verifies a repository's integrity.
func (a *App) StartCheck(repoName string) string {
	return startRepoJob("check", repoName, history.ActionCheck, func() repoJob { return a.checkJob(repoName) },
		a.runCheck)
}

// checkJob reads what a check of repoName needs.
func (a *App) checkJob(repoName string) repoJob {
	cfg, err := a.cfg()
	if err != nil {
		return repoJob{why: err.Error()}
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		return repoGone(repoName)
	}
	if missingSecret(r) != "" {
		// Shown on the repository's row, and the scheduler waits for it.
		return repoJob{why: passwordMissing(r), skip: passwordMissing(r)}
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return repoJob{why: err.Error()}
	}
	return repoJob{cfg: cfg, r: r, repo: repo}
}

// runCheck is the check itself.
func (a *App) runCheck(ctx context.Context, job repoJob) {
	r, repo, repoName := job.r, job.repo, job.r.Name
	run := history.Run{
		Started: time.Now(), Action: history.ActionCheck,
		SourceID: "repo:" + repoName, SourceName: repoName, Repo: repoName,
	}
	var errCount int
	var broken []string

	var err error
	if run.Part, err = partToCheck(repoName); err != nil {
		log.Printf("check: which part of %s was read last: %v", repoName, err)
		run.Part = 1 + int(run.Started.Unix()/(24*60*60))%checkParts // any, so long as it is not one and the same
	}

	// Taken away once the run is on record.
	noted := func() {}
	defer func() { noted() }()

	var madeWay string
	if err = clearLocks(ctx, repo, repoName); err == nil {
		// Once it finds no more damage, there is no repair to mark them.
		if can := a.repairJob(repoName); can.why == "" {
			if err := markCut(ctx, can); err != nil {
				log.Printf("check: the backups that were cut in %s are not marked yet: %v", repoName, err)
			}
		}
		madeWay, err = a.readBack(ctx, job, &run, finds(ctx, repoName, &errCount, &broken), func() {
			before := noted
			noted = begin(run)
			before()
		})
	}
	err = a.whyGone(job.cfg, repoName, repo, err)

	run.Duration = time.Since(run.Started)
	if madeWay != "" {
		run.Outcome, run.Interrupted = history.OutcomeCancelled, true
		run.ErrorMessage = "it made way for " + madeWay + ", and goes on by itself afterwards"
		recordRun(run)
		runner.finish(ctx, false, fmt.Sprintf("The check of “%s” made way for %s. It goes on by itself afterwards.", repoName, madeWay))
		return
	}
	if run.Damaged = err != nil && restic.Damaged(err.Error()); run.Damaged {
		run.Broken = toNote(broken)
	}
	switch {
	case run.Damaged && errCount == 0:
		// Where restic does not get as far as looking, this is all that it says of it.
		log.Printf("check: %s: %v", repoName, err)
	case err != nil && !run.Damaged:
		errCount = 0 // what it missed once the storage was gone is not something it found
	}
	run.Outcome, run.ErrorCount, run.ErrorMessage = classify(err, errCount), errCount, text(err)
	if r.External {
		if deferExternal(&run, r, err) {
			recordRun(run)
			runner.finish(ctx, false, run.ErrorMessage)
			return
		}
		if err == nil {
			externalFigures(ctx, repo, r, &run)
		}
	}
	if err == nil && !r.External {
		run.Warnings = append(run.Warnings, a.lookForArchives(ctx, repo, repoName)...)
	}
	recordRun(run)

	if err != nil {
		if errors.Is(err, errCancelled) && run.Read > 0 {
			runner.cancelled(ctx, "What it has read back is not read again: the next one goes on from there")
			return
		}
		runner.finish(ctx, true, checkFailure(repoName, err))
		return
	}
	known, derr := lastDamaged()
	if derr != nil {
		log.Printf("check: whether anything else is damaged in %s: %v", repoName, derr)
	}
	if left := stillDamaged(known[repoName]); left != "" {
		runner.finish(ctx, true, sentences(repoName+" was checked", left, capital(strings.Join(run.Warnings, "; "))))
		return
	}
	if len(run.Warnings) > 0 {
		runner.finish(ctx, true, fmt.Sprintf("%s has no damage, but %s", repoName, strings.Join(run.Warnings, "; ")))
		return
	}
	runner.finish(ctx, false, fmt.Sprintf("%s checked — no damage found", repoName))
}

// lookForArchives says which archives are not in a repository any more, and puts what it has of
// them on the list. A check proves the data is sound, not that what Spareshelf relies on is still
// there: to restic, an archive that somebody deleted is no damage.
func (a *App) lookForArchives(ctx context.Context, repo *restic.Repo, repoName string) []string {
	cfg, err := a.cfg()
	if err != nil {
		log.Printf("check: which archives are in %s: %v", repoName, err)
		return nil
	}
	has, err := listing(cfg, repoName, cfg.Sources, func() ([]restic.Snapshot, error) { return repo.Snapshots(ctx) })
	if err != nil {
		log.Printf("check: listing %s to find its archives: %v", repoName, err)
		return nil
	}
	for _, s := range cfg.Sources {
		if src := cfg.Resolve(s); src.Archived && src.ArchiveIn(repoName) != "" {
			files.learn(has.folder(repoName, src.ID))
		}
	}
	files.tellArchives()
	return missingArchives(cfg, repoName, has)
}

// clearLocks takes away the locks that killed runs have left in a repository, and fails if there
// is no use in a check now.
//
// A check needs the repository to itself, and restic counts a lock left by a killed run — a
// cancel, a restart, a shutdown — as someone still using it. Ten of them had piled up in one, and
// every check of it failed with "already locked", every half hour. Only stale locks are removed,
// so a run that really is in progress is left alone and still reported.
func clearLocks(ctx context.Context, repo *restic.Repo, repoName string) error {
	runner.progress(ctx, func(s *JobState) { s.Phase = "clearing locks left by interrupted runs" })
	err := repo.Unlock(ctx, false)
	if err == nil {
		return nil
	}
	log.Printf("check: clearing stale locks on %s: %v", repoName, err)
	// With nobody there, or with somebody at work, the check would only find that out
	// once more. Over S3 it would take a quarter of an hour.
	if ctx.Err() != nil || restic.IsLocked(err) || restic.Unanswered(err.Error()) || restic.HungUp(err.Error()) {
		return err
	}
	return nil
}

// readBack reads back the part of the data that run is for, piece by piece, going on from where
// the last check of it was cut off. It calls note before each, and says what it made way for if
// that was before the end.
func (a *App) readBack(ctx context.Context, job repoJob, run *history.Run, emit func(restic.Event), note func()) (madeWay string, err error) {
	name := job.r.Name
	last := cutOffCheck(name, run.Part)
	if job.r.MovedAt.After(last.Started) { // that was of what is where the storage was
		last = history.Run{}
	}
	runner.progress(ctx, func(s *JobState) { s.Phase = "looking at how much there is to read" })
	part := amountIn(ctx, job.repo, name) / checkParts
	run.Read, run.Pieces = piecesOf(part*checkParts, last)
	piece := part / int64(run.Pieces)

	var moved int64 // in this piece
	show := func(s *JobState) {
		s.Phase = fmt.Sprintf("reading back part %d of %d of the data", run.Part, checkParts)
		// In whole megabytes, for the watchdog takes any more to be progress, and one that
		// hangs has a few kilobytes to say for itself.
		s.BytesDone, s.Counting = (int64(run.Read)*piece+min(moved, piece))>>20<<20, true
		if part > 0 {
			s.Percent = float64(s.BytesDone) / float64(part)
		}
	}
	repo := *job.repo
	repo.Moving = func(ctx context.Context, bytes int64) {
		runner.moving(ctx, bytes)
		if !exact(job.r) {
			return
		}
		moved += bytes
		runner.progress(ctx, show)
	}
	playing := gaming.GameRunning()
	for first := run.Read; run.Read < run.Pieces; run.Read++ {
		if run.Read == first {
			// Turned off in the middle of it, the PC left no trace of a check, and the next one began
			// with the same piece in the same size, evening after evening. So what is left is as if
			// there were less in each.
			is := *run
			halve(run)
			note()
			*run = is
		} else {
			note()
			if madeWay = a.wayFor(job.r, playing); madeWay != "" {
				return madeWay, nil
			}
		}
		moved = 0
		runner.progress(ctx, show)
		read := repo.CheckMore
		if run.Read == first {
			// The index and all that leads to the files, from the storage and not from this PC. It
			// is evenings since a check that goes on now has seen them.
			read = repo.Check
		}
		began := time.Now()
		if err := read(ctx, restic.Piece(run.Part, checkParts, run.Read, run.Pieces), emit); err != nil {
			if time.Since(began) >= longPiece {
				halve(run)
			}
			return "", err
		}
	}
	run.Read, run.Pieces = 0, 0 // there is nothing to go on from
	return "", nil
}

// exact reports whether restic gets what is in r from files or through a pipe, of which Windows
// says how much it was. See restic.Repo.Moving.
func exact(r config.Repo) bool {
	switch config.BackendOf(r.URL) {
	case "local", "sftp", "rclone":
		return true
	}
	return false
}

// wayFor is what a check of r makes way for between two pieces, or "". One that was asked for in
// the middle of a game goes on with it, and one while the schedule is paused has nobody who
// would go on with it afterwards.
func (a *App) wayFor(r config.Repo, playing bool) string {
	cfg, err := a.cfg()
	switch {
	case err != nil || cfg.Settings.SchedulePaused:
	case runner.anyWaiting():
		return "what was waiting"
	case sched.heldBack(cfg):
		return "a backup that was due"
	case cfg.Settings.ThrottleWhileGaming && !playing && gaming.GameRunning():
		return "a game"
	case r.External:
		if ok, _ := outsideQuietHours(r, time.Now()); !ok {
			return "the PC that backs up there"
		}
	}
	return ""
}

// cutOffCheck is the last check of a part of a repository where it was cut off, and an empty one
// where it was not, or nobody can say.
func cutOffCheck(repoName string, part int) history.Run {
	runs, err := history.Default()
	if err != nil {
		return history.Run{}
	}
	last, _, err := runs.CutOffCheck(repoName, part)
	if err != nil {
		log.Printf("check: how far the last one of %s got: %v", repoName, err)
	}
	return last
}

// UncheckedStorage is storage that was checked again and again for weeks, and no check of it got
// to its end.
type UncheckedStorage struct {
	Name string `json:"name"`
	// Last is when one last did, and nothing if none ever has.
	Last *time.Time `json:"last,omitempty"`
	// Why is what is said of the newest of them.
	Why string `json:"why,omitempty"`
}

// What a check is for is to find damage before somebody wants something back. That none comes
// about is no fault of the backups, and was to be seen in Settings and in Activity only. A few
// weeks without one can be a holiday, though, so it takes a week of trying as well.
const (
	uncheckedFor = 21 * 24 * time.Hour // and three times the days between two of them at least
	triedFor     = 7 * 24 * time.Hour
)

// unchecked is the storage in cfg that is, except where that is said by other words already:
// it is damaged, it is not there, or it cannot be opened.
func unchecked(cfg *config.Config, now time.Time) ([]UncheckedStorage, error) {
	out := []UncheckedStorage{}
	if cfg.Settings.CheckEveryDays < 1 || cfg.Settings.SchedulePaused {
		return out, nil // nobody wants any
	}
	runs, err := history.Default()
	if err != nil {
		return nil, err
	}
	vain, err := runs.CheckedInVain()
	if err != nil {
		return nil, err
	}
	first, err := runs.FirstByRepo()
	if err != nil {
		return nil, err
	}
	known, err := runs.LastDamaged()
	if err != nil {
		return nil, err
	}
	long := max(uncheckedFor, 3*time.Duration(cfg.Settings.CheckEveryDays)*24*time.Hour)
	absent, quiet := storage.Absent(cfg), silent(cfg)
	for _, r := range cfg.Repos {
		v, tried := vain[r.Name]
		since := v.Last
		if since.IsZero() {
			since = first[r.Name]
		}
		if !tried || now.Sub(v.Since) < triedFor || now.Sub(since) < long || len(known[r.Name].Parts) > 0 ||
			absent[r.Name] != "" || quiet[r.Name] || r.TakenBack != nil || missingSecret(r) != "" {
			continue
		}
		u := UncheckedStorage{Name: r.Name, Why: v.Why}
		if !v.Last.IsZero() {
			u.Last = &v.Last
		}
		out = append(out, u)
	}
	return out, nil
}

// lookFirst makes sure before a cleanup that nothing of a repository is missing, where no check
// has found that lately: they are switched off, say, or the last one lost its connection. There
// was no cleanup at all then, and the storage filled up without a word. In storage that has lost
// something, what a cleanup deletes may be the last that is whole; see maintenance.Looked.
func (a *App) lookFirst(ctx context.Context, job repoJob) error {
	name := job.r.Name
	runs, err := history.Default()
	if err != nil {
		return err
	}
	sound, hurt, err := maintenance.Looked(runs, job.r)
	switch {
	case err != nil:
		return err
	case len(hurt.Parts) > 0: // found since this was asked for
		return errors.New(notCleaned(name, damageStands(hurt)))
	case sound:
		return nil
	}
	if err := clearLocks(ctx, job.repo, name); err != nil {
		return err
	}
	runner.progress(ctx, func(s *JobState) { s.Phase = makingSure + "nothing is missing there" })
	var n int
	var broken []string
	err = a.whyGone(job.cfg, name, job.repo, job.repo.Check(ctx, "", finds(ctx, name, &n, &broken)))
	if err != nil && restic.Damaged(err.Error()) {
		if n == 0 {
			log.Printf("check: %s: %v", name, err)
		}
		noteDamage(name, "Found before a cleanup. "+text(err), []int{0}, broken)
		return &restic.SaidError{Says: "nothing was deleted, as that could do more harm", Err: err}
	}
	return err
}

// finds is what a check does with what it comes upon: it counts it, and has it in the log. What
// is said of damage in the end sends whoever reads it there. broken is the files of the storage
// that it is about, which a repair begins with.
func finds(ctx context.Context, repoName string, n *int, broken *[]string) func(restic.Event) {
	return func(ev restic.Event) {
		e, ok := ev.(restic.ErrorEvent)
		if !ok {
			return
		}
		*broken = append(*broken, restic.BrokenIn(e.Message)...)
		if *n++; *n <= maxLoggedDamage {
			log.Printf("check: %s: %s", repoName, e.Message)
		}
		runner.progress(ctx, func(s *JobState) { s.Errors = *n })
	}
}

// maxLoggedDamage is how much of what a check finds goes in the log. With a whole
// drive going bad it would be every file on it.
const maxLoggedDamage = 100

// checkFailure is what is said of a check that came to nothing. Only one that
// found damage is a check the storage failed: a server that was off for the
// night "failed its integrity check", as if the backups on it were lost.
func checkFailure(repoName string, err error) string {
	switch {
	case errors.Is(err, errCancelled):
		return text(err) // finish has words for that
	case restic.Damaged(err.Error()):
		return fmt.Sprintf("%s failed its integrity check. %s", repoName, text(err))
	}
	return fmt.Sprintf("%s could not be checked. %s", repoName, text(err))
}
