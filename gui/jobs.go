package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/storage"
)

// etaText is time left in words a person reads at a glance. Duration's own
// String gave "76h12m7s" for three days, and seconds that tick every update
// on a run that will take hours.
func etaText(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Minute:
		return "under a minute"
	case d.Round(time.Minute) < time.Hour:
		return fmt.Sprintf("%d min", int(d.Round(time.Minute).Minutes()))
	case d < 24*time.Hour:
		h := int(d / time.Hour)
		m := int((d % time.Hour).Round(time.Minute) / time.Minute)
		if m == 60 {
			h, m = h+1, 0
		}
		if m == 0 {
			return fmt.Sprintf("%d h", h)
		}
		return fmt.Sprintf("%d h %d min", h, m)
	default:
		days := int(d / (24 * time.Hour))
		h := int((d % (24 * time.Hour)).Round(time.Hour) / time.Hour)
		if h == 24 {
			days, h = days+1, 0
		}
		if h == 0 {
			return fmt.Sprintf("%d d", days)
		}
		return fmt.Sprintf("%d d %d h", days, h)
	}
}

// JobState is what the UI renders while something is running.
type JobState struct {
	Running   bool    `json:"running"`
	Kind      string  `json:"kind"`   // backup | archive | restore | check | prune | delete
	Target    string  `json:"target"` // human label
	TargetID  string  `json:"targetId"`
	Repo      string  `json:"repo"`    // the storage that a backup goes to
	Percent   float64 `json:"percent"` // 0..1
	BytesDone int64   `json:"bytesDone"`
	Bytes     int64   `json:"bytes"`
	FilesDone int64   `json:"filesDone"`
	Files     int64   `json:"files"`
	// Counting is while Bytes and Files are only what it has come across so far. Percent
	// goes by the last backup then, or is 0 where there is nothing to go by.
	Counting bool   `json:"counting,omitempty"`
	Elapsed  string `json:"elapsed"`
	ETA      string `json:"eta"`
	Phase    string `json:"phase"`
	Errors   int    `json:"errors"`
	// Seq orders job events: the page ignores one older than the last it
	// drew.
	Seq uint64 `json:"seq"`
	// JobID is the ID the job had in the queue.
	JobID uint64 `json:"jobId"`

	Done   bool `json:"done"`
	Failed bool `json:"failed"`
	// Cancelled is a job someone stopped: not a failure, and not shown as one.
	Cancelled bool   `json:"cancelled"`
	Message   string `json:"message"`

	// Waiting is what is queued behind the running job, in the order it will
	// run. Shown so that "it didn't back up" is never the conclusion.
	Waiting []QueuedJob `json:"waiting,omitempty"`
	// Lanes is every job running side by side, and the last to finish in each
	// lane; the fields above are the one in front.
	Lanes []JobState `json:"lanes,omitempty"`
}

// QueuedJob is one item waiting its turn.
type QueuedJob struct {
	// ID is this job's own, from queueing to finish. Kind and target are not
	// enough to name one: by the time a click arrives, the job it was meant
	// for may have ended and another for the same target begun.
	ID       uint64 `json:"id"`
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	TargetID string `json:"targetId"`
	Repo     string `json:"repo"` // as on JobState
}

// queued is a job that has not started yet. The work is held as a closure so
// the queue does not have to know what any particular operation involves.
type queued struct {
	QueuedJob
	device string // what a backup goes to; see wayTo
	short  bool   // it is soon done, and may start beside as many as there are places for
	run    func(context.Context)
	// dropped is called when somebody takes it out of the queue, and may be nil: for
	// a job that has announced something already, which has to be taken back then.
	// Quitting drops the queue without it, since there may be no time left for it.
	dropped func()
}

// errCancelled is why a job stopped when someone pressed Cancel. It travels
// back up through restic (see restic.stopped) so every job can tell a cancel
// from a failure without having to be taught to.
var errCancelled = errors.New("cancelled")

// stallError is why a job stopped when the watchdog gave up on it.
type stallError struct {
	after time.Duration
	here  bool // what it was at then had nothing to do with the storage
	once  bool // it is not begun again unless somebody asks for it
}

func (e stallError) Error() string { return "no progress for " + e.lasted() }

func (e stallError) lasted() string {
	if e.after >= 2*time.Hour {
		return fmt.Sprintf("%.0f hours", e.after.Hours())
	}
	return count(int(e.after.Minutes()), "minute", "minutes")
}

// cancelledMessage says what a cancel meant for the kind of job it stopped.
func cancelledMessage(kind, target string) string {
	switch kind {
	case "backup":
		// See restic.UnfinishedError. A small one that was cancelled is sent again
		// in full, and was promised that it would not be.
		return fmt.Sprintf("Backup of %s cancelled. Nothing was lost. The next one goes on from here, "+
			"except that it sends the last ten minutes of this one again.", target)
	case "restore":
		return fmt.Sprintf("Restore of %s cancelled.", target)
	case "check":
		return fmt.Sprintf("Check of %s cancelled.", target)
	case "prune":
		return fmt.Sprintf("Cleanup of %s cancelled.", target)
	case "repair":
		return fmt.Sprintf("Repair of %s cancelled.", target)
	default:
		return target + " cancelled."
	}
}

// ---------------------------------------------------------------- backup

// StartBackup backs one configured source up in the background, to every
// storage that it goes to. It is refused only when none of them can take it:
// what is wrong with one of several is said about that one, on Home.
func (a *App) StartBackup(sourceID string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		return config.ErrNoFolder.Error()
	}
	started, why := false, ""
	for _, in := range storage.AtHand(cfg, storage.Absent(cfg), src) {
		msg := a.startCopy(in.ID, in.Repo)
		started, why = started || msg == "", cmp.Or(why, msg)
	}
	if started {
		return ""
	}
	return why
}

// startCopy backs a source up to one of the storages that it goes to. Should that have to
// wait for others, it is found out whether it is soon done, and is let past them then.
func (a *App) startCopy(sourceID, repoName string) string {
	msg := a.queueCopy(sourceID, repoName, false)
	q := QueuedJob{Kind: "backup", TargetID: sourceID, Repo: repoName}
	if msg != "" || !runner.waits(q) {
		return msg
	}
	go func() {
		if cfg, err := a.cfg(); err == nil {
			if src, ok := cfg.Source(sourceID); ok && a.short(src.In(repoName)) {
				runner.letPast(q)
			}
		}
	}()
	return ""
}

// queueCopy is startCopy for a backup of which it is known whether it is soon done.
//
// What it checks here it checks again when the job starts, and the job runs
// on the configuration as it is then. A backup can wait hours behind a check
// or an archive, and one that ran on what was read when it was queued backed
// up folders since removed, with excludes since changed, into a repository
// since repointed — all under the source's ID.
func (a *App) queueCopy(sourceID, repoName string, short bool) (msg string) {
	defer func() {
		if msg == "" {
			beat.accepted(history.Place{Source: sourceID, Repo: repoName})
		}
	}()
	job := a.backupJob(sourceID, repoName)
	if job.why != "" {
		return job.why
	}
	queuedAs, wentTo := job.src, job.storages
	r, _ := job.cfg.Repo(repoName)
	return runner.add(queued{QueuedJob: QueuedJob{Kind: "backup", Target: job.label(), TargetID: sourceID, Repo: repoName},
		device: wayTo(job.cfg, r), short: short, run: func(ctx context.Context) {
			job := a.backupJob(sourceID, repoName)
			switch {
			case job.moved:
				// What it goes to instead has not been asked for a backup.
				runner.finish(ctx, false, job.why)
				for _, name := range job.storages {
					if !slices.Contains(wentTo, name) {
						a.startCopy(sourceID, name)
					}
				}
				return
			case job.skip != "":
				// Removed, paused or archived while it waited: someone changed
				// their mind, which is not a failure, and nothing ran to record.
				runner.finish(ctx, false, job.skip)
				return
			case job.why != "":
				recordRun(history.Run{
					Started: time.Now(), Action: history.ActionBackup,
					SourceID: queuedAs.ID, SourceName: queuedAs.Name, Category: queuedAs.Category, Repo: queuedAs.Repo,
					Outcome: history.OutcomeFailed, ErrorMessage: job.why,
				})
				runner.finish(ctx, true, job.why)
				return
			}
			runner.share(ctx, job.repo)
			a.runBackup(ctx, job)
		}})
}

// shareOf is how much of the limit for uploads a backup gets, extra being that it is a short one
// beside a large one: a fifth, and the large one has the rest. It has no more while it is alone
// either. What restic is started with it keeps to until it is done, and so the large one could
// not make room once there is another.
func shareOf(limit int64, extra bool) int64 {
	fifth := limit / 5
	if extra {
		return fifth
	}
	return limit - fifth
}

// sourceJob is what a job on one source needs from the configuration. why
// says why there is none. skip is set as well when that is the source itself
// being gone, paused or archived — a decision rather than a fault — and is
// what a job that waited says on finding it so. moved is a backup that waited
// for storage which the source does not go to any more.
type sourceJob struct {
	cfg      *config.Config
	src      config.Source // as it is for the one storage, for a backup
	storages []string      // every one that it goes to
	repo     *restic.Repo
	to       []archive.Storage // the same for an archive, which goes to all of them
	why      string
	skip     string
	moved    bool
}

// label is what a backup is called while it waits and runs: which of several it
// is, where the source has more than one.
func (j sourceJob) label() string {
	if len(j.storages) > 1 {
		return j.src.Name + " (" + j.src.Repo + ")"
	}
	return j.src.Name
}

// backupJob reads what a backup of sourceID into repoName needs, from the
// configuration as it is now.
func (a *App) backupJob(sourceID, repoName string) sourceJob {
	cfg, err := a.cfg()
	if err != nil {
		return sourceJob{why: err.Error()}
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		return sourceJob{why: config.ErrNoFolder.Error(),
			skip: "Not backed up: the folder was taken off the list while its backup waited."}
	}
	storages := src.Storages()
	if repoName != src.Repo && !src.GoesTo(repoName) {
		return sourceJob{src: src, storages: storages, moved: true,
			why: fmt.Sprintf("%s is not backed up to “%s” any more.", src.Name, repoName)}
	}
	src = src.In(repoName)
	// Refused here as well as filtered from the schedule, because this is also
	// reachable from the row's own Back up button — and an archived source
	// backing up is not a slow failure, it is an immediate one that reads as a
	// broken tool.
	if why := cfg.BackupBlocker(src); why != "" {
		return sourceJob{src: src, why: src.Name + ": " + why,
			skip: fmt.Sprintf("%s was not backed up: %s.", src.Name, why)}
	}
	// Refused rather than tried: it would fail every half hour, with the same
	// line in Activity each time, until someone gives the password.
	if r, ok := cfg.Repo(repoName); ok && missingSecret(r) != "" {
		return sourceJob{src: src, why: passwordMissing(r)}
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return sourceJob{src: src, why: err.Error()}
	}
	forBackup(repo)
	return sourceJob{cfg: cfg, src: src, storages: storages, repo: repo}
}

// runBackup is the backup itself, on what backupJob read as it started.
func (a *App) runBackup(ctx context.Context, job sourceJob) {
	cfg, src, repo := job.cfg, job.src, job.repo
	start := time.Now()
	var missed coverage.Missed

	// restic will not follow a symlink or junction, so their targets are
	// handed to it as paths in their own right. Without this, a junction
	// inside the source is stored as a link and its contents are in no
	// snapshot. Found here, in the job, because it walks the whole source:
	// done before queueing, it held the Back up button (and the
	// scheduler) for as long as the walk took.
	runner.progress(ctx, func(s *JobState) { s.Phase = lookingForLinks })
	paths, followed, err := handed(ctx, cfg, src)
	// Cancelled while looking: stop here, before restic, rather than
	// let the walk run to the end first. Recorded like any other cancel:
	// the source stayed due without, and began again by itself.
	if err != nil {
		recordRun(history.Run{
			Started: start, Duration: time.Since(start), Action: history.ActionBackup,
			SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: src.Repo,
			Outcome: classify(err, 0), ErrorMessage: text(err),
		})
		runner.finish(ctx, true, text(err))
		return
	}
	for i, l := range followed {
		if i == mostNamed {
			log.Printf("backup: following %d more links in %s", len(followed)-i, src.Name)
			break
		}
		log.Printf("backup: following %s -> %s", l.Path, l.Target)
	}

	end := begin(history.Run{
		Started: start, Action: history.ActionBackup,
		SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: src.Repo,
	})
	far := expecting(lastSize(src.ID))
	how := restic.BackupOptions{
		Tags:            append([]string{"source=" + src.ID}, src.Tags...),
		Excludes:        src.Excludes,
		ReadConcurrency: cfg.Settings.ReadConcurrency,
	}
	var sum *restic.BackupSummary
	notHere, err := coverage.OnlyOnline(ctx, src, paths, func() ([]restic.Snapshot, error) {
		return ownSnapshots(ctx, cfg, repo, src.Repo, src.ID)
	}, filesIn(repo))
	notHere.Apply(&how)
	heard := func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			runner.progress(ctx, func(s *JobState) {
				far.storing.show(s, e)
				s.Phase = "uploading"
			})
		case restic.Sizing:
			runner.progress(ctx, func(s *JobState) { far.sizing(s, e) })
		case restic.ErrorEvent:
			missed.Add(e)
			if n := missed.Count(); n <= maxLoggedDamage {
				log.Printf("backup: %s: %s: %s", src.Name, e.Item, e.Message)
			}
			runner.progress(ctx, func(s *JobState) { s.Errors = missed.Count() })
		}
	}
	if err == nil {
		sum, err = repo.Backup(ctx, paths, how, heard)
	}
	err = a.whyGone(cfg, src.Repo, repo, err)

	errMsg, without := text(err), ""
	if err == nil {
		without = missed.Say(followed)
		errMsg = without
	}
	// A backup that failed after the PC slept under it was cut off —
	// its connection to the box rarely survives a sleep — rather than
	// broken. It is due again once the network is back, and raises no
	// alert: two lid-closes during long uploads sent "down". Unless its owner
	// has closed the storage, which running it again does not change.
	outcome := classify(err, missed.Count())
	_, closed := errors.AsType[*storage.ClosedError](err)
	interrupted := outcome == history.OutcomeFailed && !closed && wake.resumedAt().After(start)
	if interrupted {
		errMsg += " The PC slept while it ran, so it will run again."
	}
	// Nothing stored is a failure although it made its snapshot: the home
	// screen would call the folder protected.
	nothing := ""
	if err == nil && summaryFiles(sum) == 0 {
		if nothing = coverage.NothingStored(src, paths, repo.Never, missed); nothing != "" {
			outcome, errMsg = history.OutcomeFailed, nothing
		}
	}
	var dropped []string
	if err == nil {
		dropped = notHere.Warnings()
	}
	recordRun(history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionBackup,
		SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: src.Repo,
		Warnings:        dropped,
		Interrupted:     interrupted,
		Outcome:         outcome,
		ErrorCount:      missed.Count(),
		SnapshotID:      summaryID(sum),
		Files:           summaryFiles(sum),
		FilesNew:        summaryNew(sum),
		FilesChanged:    summaryChanged(sum),
		FilesUnmodified: summaryUnmodified(sum),
		BytesTotal:      summaryBytes(sum),
		BytesStored:     summaryStored(sum),
		ErrorMessage:    errMsg,
		Missing:         missed.Gone,
		NoRoom:          noRoom(err),
		Stopped:         stopped(err),
		Unfinished:      unfinished(err),
	})
	end()

	if err != nil {
		runner.finish(ctx, true, textOf(src.Name, err))
		return
	}
	if nothing != "" {
		runner.finish(ctx, true, nothing)
		return
	}
	done := src.Name + " backed up"
	if len(job.storages) > 1 {
		done += " to “" + src.Repo + "”"
	}
	msg := fmt.Sprintf("%s — %s stored", done, humanBytes(summaryStored(sum)))
	if notHere.Files > 0 {
		left := fmt.Sprintf("%s only online (%s) left out", count(notHere.Files, "file that is", "files that are"), humanBytes(notHere.Bytes))
		if notHere.Files == 1 && notHere.Dropped == 1 {
			left += ", which earlier backups have"
		} else if notHere.Dropped > 0 {
			left += fmt.Sprintf(", %d of which earlier backups have", notHere.Dropped)
		}
		log.Printf("backup: %s: %s", src.Name, left)
		msg += "; " + left
	}
	if without != "" {
		msg += "; " + without
	}
	runner.finish(ctx, false, msg)
	// After the backup rather than instead of it: the files that age out
	// are in this snapshot too, so they are stored twice over before any
	// is removed.
	a.queueAgeOut(src.ID)
}

// ---------------------------------------------------------------- helpers

// begin notes that a run is under way which would leave nothing behind if the PC were
// turned off in the middle of it: not what a backup had sent, nor what a check had
// read. What it returns is for after recordRun.
func begin(r history.Run) (end func()) {
	runs, err := history.Default()
	if err != nil {
		return func() {}
	}
	end, err = runs.Begin(r)
	if err != nil {
		log.Printf("%s of %s: %v", r.Action, r.SourceName, err)
	}
	return end
}

func recordRun(r history.Run) {
	// Once quitting has begun, every cancel is the quit's. The work was not
	// done, and is due again when Spareshelf next starts; recorded as an
	// ordinary cancel it counted as settled, and waited a full cycle.
	if r.Outcome == history.OutcomeCancelled && runner.isClosing() {
		r.Interrupted = true
		r.ErrorMessage = "stopped because Spareshelf was quitting"
	}
	if log, err := history.Default(); err == nil {
		_ = log.Append(r) // history must never fail the work it describes
	}
	// Scheduled or clicked, a backup changes what the monitor should be told, and
	// so does a check, or that backups are gone which nobody deleted here.
	switch {
	case r.Action == history.ActionBackup && r.SourceID != "":
		beat.ran(history.Place{Source: r.SourceID, Repo: r.Repo})
	case r.Action == history.ActionCheck, r.Action == history.ActionDelete && !r.Found.IsZero():
		beat.poke()
	}
}

func classify(err error, errCount int) history.Outcome {
	switch {
	case errors.Is(err, errCancelled):
		return history.OutcomeCancelled
	case err != nil:
		return history.OutcomeFailed
	case errCount > 0:
		return history.OutcomePartial
	default:
		return history.OutcomeSuccess
	}
}

// text is the error as the user should read it.
//
// Every job routes its failure through here, so the translation happens in one
// place rather than in each of the eleven that can fail. What reaches the
// interface is a sentence about what happened and what to do; what reaches the
// log is the same, which matters because the run log is where someone looks
// when they are trying to work out what went wrong last night.
func text(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errCancelled) {
		return "cancelled"
	}
	var said *restic.SaidError
	if errors.As(err, &said) {
		return strings.ToUpper(said.Says[:1]) + said.Says[1:] + ": " + text(said.Err)
	}
	if stall, ok := errors.AsType[stallError](err); ok {
		say := "Stopped after " + stall.lasted() + " without progress."
		switch {
		case stall.here:
			return say
		case stall.once:
			return say + " The connection to the storage has probably dropped."
		}
		return say + " The connection to the storage has probably dropped; it will be tried again."
	}
	// Not restic's words, which are what Explain looks for. It would find them
	// in the name of a folder, or of a drive: "quota" there meant that the storage
	// was full.
	var absent *storage.AbsentError
	if errors.As(err, &absent) {
		return absent.Error()
	}
	var secret *storage.NoSecretError
	if errors.As(err, &secret) {
		return secret.Error()
	}
	if refused, ok := errors.AsType[restore.Refused](err); ok {
		return refused.Error()
	}
	if gaveUp, ok := errors.AsType[restore.GaveUp](err); ok {
		return gaveUp.Error()
	}
	if none, ok := errors.AsType[*restore.LostError](err); ok {
		if none.Lost[0].Unsound {
			return "What is stored of it is damaged, so none of it came back."
		}
		return lossOf(none.Lost) + "."
	}
	var full *restic.NoRoomError
	if errors.As(err, &full) {
		return full.Error()
	}
	var lost *archive.LostError
	if errors.As(err, &lost) {
		return lost.Error()
	}
	var gone *archive.GoneError
	if errors.As(err, &gone) {
		return gone.Error()
	}
	if none, ok := errors.AsType[*archive.NoneError](err); ok {
		return none.Error()
	}
	var closed *storage.ClosedError
	if errors.As(err, &closed) {
		return closed.Error()
	}
	return restic.Explain(err.Error())
}

// textOf is text for the end of a job, which is told in a corner of the window.
// That may be hours after anybody asked for it, and "This does not fit" has no
// folder beside it there.
func textOf(name string, err error) string {
	var full *restic.NoRoomError
	if errors.As(err, &full) {
		return full.Of(name)
	}
	return text(err)
}

// noRoom reports whether something was turned away because it did not fit into
// the part of somebody's storage that this PC was given. That another backup is
// just being stored there says nothing about how full it is.
func noRoom(err error) bool {
	var full *restic.NoRoomError
	return errors.As(err, &full) && !full.Others
}

// stopped reports whether nothing was taken because whoever the storage belongs to has
// stopped it. One that they took back is another matter: everything here is told of that.
func stopped(err error) bool {
	closed, ok := errors.AsType[*storage.ClosedError](err)
	return ok && !closed.TakenBack
}

// unfinished reports whether something was cut off that had begun to send.
func unfinished(err error) bool {
	var cut *restic.UnfinishedError
	return errors.As(err, &cut)
}

func summaryID(s *restic.BackupSummary) string {
	if s == nil {
		return ""
	}
	return s.SnapshotID
}
func summaryFiles(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.FilesProcessed
}
func summaryNew(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.FilesNew
}
func summaryChanged(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.FilesChanged
}
func summaryUnmodified(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.FilesUnmodified
}
func summaryBytes(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.BytesProcessed
}
func summaryStored(s *restic.BackupSummary) int64 {
	if s == nil {
		return 0
	}
	return s.DataAddedPack
}

// StartRestore brings a snapshot back into a folder the user picks.
//
// This is the counterpart to every backup in the application, and for a long
// time folder sources could be backed up and then only restored from the
// command line, which is not a backup tool.
//
// Putting a snapshot back where it came from is not done here. It goes through
// FilesRestoreCheck and FilesPutBack, as restoring from the Files screen does,
// so the Snapshots screen says what is on disk now and asks about files that
// differ, rather than replacing them on the strength of a warning. One engine
// for putting things back, not two with different safety.
func (a *App) StartRestore(repoName, snapshotID string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return err.Error()
	}

	// Resolve the snapshot before queueing, so a typo or an unreachable
	// repository reports as a refusal rather than as a job that fails later.
	lookup, cancelLookup := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelLookup()

	snaps, err := repo.Snapshots(lookup)
	if err != nil {
		return err.Error()
	}
	var target *restic.Snapshot
	for i := range snaps {
		if snaps[i].ShortID == snapshotID || snaps[i].ID == snapshotID {
			target = &snaps[i]
			break
		}
	}
	if target == nil {
		return fmt.Sprintf("Backup %s is no longer in “%s”.", short(snapshotID), repoName)
	}

	// Ask where to put it before anything starts. A native folder chooser is
	// the only way this is not a "type the path correctly" exercise.
	dest, err := choose(openDialog().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true).
		SetTitle("Restore into which folder?"))
	if err != nil {
		return err.Error()
	}
	if dest == "" {
		return "" // cancelled
	}
	return a.restoreInto(cfg, repo, repoName, target, dest, "")
}

// restoreInto queues the restore of a whole backup into a folder. after is as in halfRestore,
// or "".
func (a *App) restoreInto(cfg *config.Config, repo *restic.Repo, repoName string, target *restic.Snapshot, dest, after string) string {
	label := cmp.Or(strings.Join(target.Paths, ", "), target.ShortID)
	opt := restore.Options{Verify: cfg.Settings.VerifyRestores, Paths: target.Paths,
		Name: "from backup " + target.Time.Local().Format("2006-01-02 15.04")}
	return runner.enqueue("restore", label, target.ShortID, func(ctx context.Context) {
		run := history.Run{Started: time.Now(), Action: history.ActionRestore, SourceID: "snapshot:" + target.ShortID,
			SourceName: label, Repo: repoName, SnapshotID: target.ShortID}
		defer begin(run)()
		half := beginRestore(halfRestore{Name: label, Repo: repoName, After: after, JobID: target.ShortID, Backup: &askedBackup{Of: *target, Dest: dest}})
		opt.Fetching = half.fetching
		phase, emit := follow(ctx)
		phase("from the backup of " + humanTime(target.Time))
		res, rerr := restore.ToFolder(ctx, repo, target.ID, dest, opt, half.heard(emit))
		if res == nil {
			res = &restore.Result{}
		}
		rerr = a.whyGone(cfg, repoName, repo, rerr)
		noteRestore(run, res, rerr)

		other := elsewhere(cfg, groupSnapshots(cfg, repoName, []restic.Snapshot{*target})[0].Key, res.Lost)
		left := half.over(res, rerr)
		switch {
		case errors.Is(rerr, errCancelled):
			runner.cancelled(ctx, left)
			return
		case rerr != nil:
			runner.finish(ctx, true, sentences(nothingFrom(label, repoName, rerr), left, other))
			return
		}
		said := ""
		if len(res.Warnings) > 0 {
			said = capital(res.Warnings[0])
		}
		msg := fmt.Sprintf("restored %s across %s to %s", humanBytes(res.Bytes), count(int(res.Files), "file", "files"), res.Target)
		if res.Target != dest {
			msg += ", since " + dest + " has some of the same already"
		}
		runner.finish(ctx, len(res.Lost) > 0, sentences(msg+without(res.Lost, repoName), capital(res.Doubt), said, other))
	})
}
