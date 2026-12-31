package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// Damage was found, named on Home, and that was that. The other storage that a folder goes to had
// all of it, and so had this PC more often than not, but nothing brought the two together.
//
// A repair takes what is broken out of the storage and stores what was in it once more, from the
// folder here or from other storage: see restic.TakeOut. It never says by itself that the storage
// is sound. The check that comes after it does.

// RepairPlan is what somebody is told before they have storage repaired.
type RepairPlan struct {
	Error string `json:"error,omitempty"`
	// From is the other storage that copies can come from, and Away what of it is not at hand.
	From []string `json:"from"`
	Away []string `json:"away"`
	// Reads is how many parts of the data have to be read back first, of Parts all together,
	// because nobody noted what is broken in them.
	Reads int `json:"reads"`
	Parts int `json:"parts"`
	// Lost is what the last repair found no copy of, and only that much can be given up.
	Lost *history.Missing `json:"lost,omitempty"`
}

// PreviewRepair says what a repair of a storage would go by.
func (a *App) PreviewRepair(repoName string) RepairPlan {
	job := a.repairJob(repoName)
	if job.why != "" {
		return RepairPlan{Error: job.why}
	}
	known, err := lastDamaged()
	if err != nil {
		return RepairPlan{Error: historyUnread(err)}
	}
	plan := RepairPlan{From: []string{}, Away: []string{}, Reads: len(known[repoName].Unread), Parts: checkParts}
	for _, name := range othersThan(job.cfg, repoName) {
		if notAtHand(job.cfg, name) != "" {
			plan.Away = append(plan.Away, name)
		} else {
			plan.From = append(plan.From, name)
		}
	}
	plan.Lost, _ = lostFor(repoName)
	return plan
}

func historyUnread(err error) string {
	return "the run history could not be read, and only it says what is damaged: " + err.Error()
}

// lostFor is what the last repair of a storage found no copy of, or nil.
func lostFor(repoName string) (*history.Missing, error) {
	known, err := lastDamaged()
	if err != nil {
		return nil, err
	}
	last, err := lastRepairs()
	return lostOfRepair(known[repoName], last[repoName]), err
}

// lostOfRepair is what the last repair of a storage found no copy of, as long as that is what is
// wrong with it: the repair was about this damage and not about that of last year, and no more
// has turned out to be broken since.
func lostOfRepair(d history.Damage, repair history.Run) *history.Missing {
	if len(d.Parts) == 0 || !repair.Started.After(d.Since) || d.Named.After(repair.Started) {
		return nil
	}
	return repair.Lost
}

// awaitsCheck reports whether damage that was found in a storage has been seen to since, as far
// as a repair can tell, and is only to be checked. A check reads one part, and there may be
// damage on record in several.
func awaitsCheck(d history.Damage, repair history.Run) bool {
	return len(d.Parts) > 0 && repair.Lost == nil && repair.Started.After(d.Found)
}

// checkedAfter reports whether a check of repaired storage comes by itself, whatever the
// settings say. last is the last check of it. One that somebody cancelled is not begun again,
// and one that could not look is tried a day later.
func checkedAfter(d history.Damage, repair, last history.Run) bool {
	return awaitsCheck(d, repair) && (last.Outcome != history.OutcomeCancelled || last.Started.Before(repair.Started))
}

// afterRepair is whether repaired storage is being checked part by part now, or was repaired and
// is only checked if somebody has that done.
func afterRepair(cfg *config.Config, d history.Damage, repair, last history.Run) (checking, mended bool) {
	if !awaitsCheck(d, repair) {
		return false, false
	}
	checking = cfg.Settings.CheckEveryDays > 0 || checkedAfter(d, repair, last)
	return checking, !checking
}

// othersThan is the storage besides repoName that can have copies of what is in it, the sound
// first and of that the nearest.
func othersThan(cfg *config.Config, repoName string) []string {
	var out []string
	for _, r := range cfg.Repos {
		if r.Name != repoName && !r.External && r.TakenBack == nil {
			out = append(out, r.Name)
		}
	}
	hurt, far := unsound(cfg), farAway(cfg)
	rank := func(name string) int {
		if hurt[name] {
			return 10 + far(name)
		}
		return far(name)
	}
	slices.SortStableFunc(out, func(x, y string) int { return cmp.Compare(rank(x), rank(y)) })
	return out
}

// StartRepair has a damaged storage put right from the copies that there are.
func (a *App) StartRepair(repoName string) string {
	return startRepoJob("repair", repoName, history.ActionRepair, func() repoJob { return a.repairJob(repoName) },
		a.runRepair)
}

// repairJob reads what a repair of repoName needs.
func (a *App) repairJob(repoName string) repoJob {
	job := a.checkJob(repoName)
	if job.why != "" {
		return job
	}
	if why := noRepair(job.cfg, job.r); why != "" {
		return repoJob{why: why}
	}
	job.window, _ = maintenance.ForRepo(job.r, job.cfg.Settings.MaintenanceKey)
	return job
}

// noRepair is why Spareshelf here can't repair a storage, or "".
func noRepair(cfg *config.Config, r config.Repo) string {
	if r.External {
		return fmt.Sprintf("Another machine writes its backups to “%s”, so it is repaired there.", r.Name)
	}
	w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err == nil {
		err = w.Validate()
	}
	switch {
	case err == nil:
		return ""
	case r.LentBy != "":
		return fmt.Sprintf("“%s” belongs to %s, and nothing can be taken out of it from here. Tell them that it is damaged.", r.Name, r.LentBy)
	}
	return fmt.Sprintf("Repairing takes what is broken out of “%s”, and nothing can be deleted there: %s", r.Name, text(err))
}

// repairsAt is the folder for what a repair needs on this PC for a while. It has copies of
// somebody's files in it, so nothing of it is to be left lying around.
func repairsAt() (string, error) { return home.Local("repair") }

// sweepRepairs deletes what a repair has left here that was cut off with the PC.
func sweepRepairs() {
	if dir, err := repairsAt(); err == nil {
		// Some of it can have the permissions of C:\Users, as it does after any restore.
		if err := restore.RemoveStaging(dir); err != nil {
			log.Printf("repair: what the last one left in %s: %v", dir, err)
		}
	}
}

// mending is what a repair has stored in a storage for as long as it takes.
func mending(cfg *config.Config, repoName string, snaps []restic.Snapshot) []restic.Snapshot {
	var out []restic.Snapshot
	for _, s := range snaps {
		if s.Mending() && cfg.Mine(repoName, s.Hostname) {
			out = append(out, s)
		}
	}
	return out
}

// during is maintenance.During for a job.
func (job repoJob) during(ctx context.Context, doing maintenance.Phase, do func(context.Context) error) error {
	err := maintenance.During(ctx, job.repo, job.window, doing, func(p maintenance.Phase) {
		runner.progress(ctx, func(s *JobState) { s.Phase = string(p) })
	}, do)
	if err != nil && !job.window.Direct {
		log.Printf("repair: %s: %v", job.r.Name, err)
	}
	return err
}

// logs is for what restic says went wrong while it repairs.
func (job repoJob) logs(ev restic.Event) {
	if e, ok := ev.(restic.ErrorEvent); ok {
		log.Printf("repair: %s: %s", job.r.Name, e.Message)
	}
}

// broken is the files of a storage that are to be taken out, as it names them: those that were
// noted when the damage was found, and what is found now where nobody did.
func (a *App) broken(ctx context.Context, job repoJob, known history.Damage) (out []string, any bool, err error) {
	names := slices.Clone(known.Broken)
	look := func(what, subset string) error {
		runner.progress(ctx, func(s *JobState) { s.Phase = what })
		var n int
		err := job.repo.Check(ctx, subset, finds(ctx, job.r.Name, &n, &names))
		if err != nil && restic.Damaged(err.Error()) {
			any = true
			return nil
		}
		return err
	}
	if err := look("looking for what is missing", ""); err != nil {
		return nil, false, err
	}
	for i, part := range known.Unread {
		if err := look(fmt.Sprintf("reading back part %d of the data, %d of %d, to see what is broken in it", part, i+1, len(known.Unread)),
			fmt.Sprintf("%d/%d", part, checkParts)); err != nil {
			return nil, false, err
		}
	}
	stored, err := job.repo.Stored(ctx)
	if err != nil {
		return nil, false, err
	}
	if len(stored) == 0 {
		return nil, false, errors.New("the storage has no data in it any more, so there is nothing to repair. " +
			"If it is only not connected as it should be, see to that, and try again")
	}
	for _, id := range stored {
		if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(id, name) }) {
			out = append(out, id)
		}
	}
	return out, any, nil
}

// repairRun begins the record of a repair.
func repairRun(name string) history.Run {
	return history.Run{
		Started: time.Now(), Action: history.ActionRepair,
		SourceID: history.RepoID(name), SourceName: name, Repo: name,
	}
}

// runRepair is the repair itself.
func (a *App) runRepair(ctx context.Context, job repoJob) {
	name := job.r.Name
	run := repairRun(name)
	defer begin(run)()
	runner.progress(ctx, func(s *JobState) { s.Errors = 0 })
	before, left, err := a.repair(ctx, job)
	if err = a.whyGone(job.cfg, name, job.repo, err); err != nil {
		run.Duration, run.Outcome, run.ErrorMessage = time.Since(run.Started), classify(err, 0), text(err)
		recordRun(run)
		invalidateViews()
		if errors.Is(err, errCancelled) {
			runner.cancelled(ctx, "What was put back by then is there, and another repair goes on from there")
			return
		}
		runner.finish(ctx, true, fmt.Sprintf("“%s” could not be repaired. %s", name, capital(text(err))))
		return
	}

	files, folders := 0, 0
	for f := range before.files {
		if _, still := left.left.files[f]; !still {
			files++
		}
	}
	for p := range before.folders {
		if left.left.folders[p] == nil {
			folders++
		}
	}
	run.Files, run.Lost = int64(files), left.missing()
	if run.Lost != nil {
		if len(left.tooLarge) > 0 {
			var names []string
			for l := range left.tooLarge {
				names = append(names, l.path)
			}
			log.Printf("repair: there is no room on this PC to bring over %s", someOf(names))
		}
		run.ErrorMessage = sentences(notBack(run.Lost), "")
		if err := agreeable.keep(name, run.Started, left.left.names()); err != nil {
			log.Printf("repair: could not keep what is missing from %s: %v", name, err)
		}
	}
	// It is done, whatever became of the tidying up after it.
	tidy := a.forgetMending(ctx, job)
	if tidy != nil {
		run.Warnings = append(run.Warnings, "What the repair had stored for itself could not be tidied up: "+text(tidy))
	}
	run.Duration, run.Outcome = time.Since(run.Started), classify(nil, btoi(run.Lost != nil))
	recordRun(run)
	invalidateViews()

	back, whole := "Nothing is missing from the backups in “"+name+"”", ""
	if files > 0 {
		whole = count(files, "damaged file", "damaged files")
	}
	if folders > 0 {
		whole = strings.Join(slices.DeleteFunc([]string{whole, count(folders, "folder", "folders")}, func(s string) bool { return s == "" }), " and ")
	}
	if whole != "" {
		back = fmt.Sprintf("“%s” was repaired: %s in its backups %s whole again", name, whole, plural(files+folders, "is", "are"))
	}
	untidy := ""
	if _, open := errors.AsType[*maintenance.DoneError](tidy); open {
		untidy = text(tidy)
	}
	if run.Lost == nil {
		runner.finish(ctx, untidy != "", sentences(back, untidy, "It is checked now, to make sure"))
		a.queued(name, "check", a.StartCheck(name))
		return
	}
	if whole == "" {
		back = "“" + name + "” could not be repaired all the way"
	}
	// Whatever is on this PC now is to be in there whole all the same. restic reads a file anew
	// that has not changed where the storage has lost some of it. A folder that somebody only
	// backs up by hand is left to them, unless this is about its backups.
	hit := map[string]bool{}
	for _, s := range left.left.in {
		if left.mine(s) {
			_, id, _ := classifySnapshot(s.Tags)
			hit[id] = true
		}
	}
	cfg, err := a.cfg() // somebody can have paused one in the meantime
	if err != nil {
		cfg = job.cfg
	}
	var again []config.Source
	for _, s := range cfg.Sources {
		if src := cfg.Resolve(s); src.GoesTo(name) && cfg.Backupable(src.In(name)) && (hit[src.ID] || src.Schedule != "") {
			again = append(again, src)
		}
	}
	runner.finish(ctx, true, sentences(back, untidy, notBack(run.Lost), whatNext(name, run.Lost), storedAgain(again)))
	for _, src := range again {
		a.queued(name, "backup of "+src.Name, a.startCopy(src.ID, name))
	}
}

// storedAgain says which folders are backed up after a repair that did not get everything back.
func storedAgain(folders []config.Source) string {
	if len(folders) == 0 {
		return ""
	}
	var names []string
	for _, s := range folders {
		names = append(names, s.Name)
	}
	return fmt.Sprintf("%s %s backed up there now, so that what is on this PC is in there whole", someOf(names), plural(len(names), "is", "are"))
}

func (a *App) queued(repoName, what, msg string) {
	if msg != "" {
		log.Printf("repair: the %s after the one of %s: %s", what, repoName, msg)
	}
}

// repair puts back what it can, and says what was missing before that and what still is.
func (a *App) repair(ctx context.Context, job repoJob) (before *lacking, m *mender, err error) {
	known, err := lastDamaged()
	if err != nil {
		return nil, nil, errors.New(historyUnread(err))
	}
	if err := clearLocks(ctx, job.repo, job.r.Name); err != nil {
		return nil, nil, err
	}
	if err := markCut(ctx, job); err != nil {
		return nil, nil, err
	}
	broken, missing, err := a.broken(ctx, job, known[job.r.Name])
	if err != nil {
		return nil, nil, err
	}
	sweepRepairs()
	dir, err := repairsAt()
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	defer sweepRepairs()
	if len(broken) > 0 || missing {
		scratch, err := os.MkdirTemp(dir, "broken-")
		if err != nil {
			return nil, nil, err
		}
		if err := job.during(ctx, maintenance.PhaseTakingOut, func(ctx context.Context) error {
			return job.repo.TakeOut(ctx, broken, scratch, job.logs)
		}); err != nil {
			return nil, nil, err
		}
	}

	m = &mender{job: job, dir: dir, tooLarge: map[lack]bool{}, refused: map[lack]string{}}
	if err := m.again(ctx); err != nil {
		return nil, nil, err
	}
	before = m.left
	if !m.left.none() {
		err = m.fromHere(ctx)
	}
	for _, name := range othersThan(job.cfg, job.r.Name) {
		if err != nil || m.done() {
			break
		}
		if notAtHand(job.cfg, name) != "" {
			m.unasked = append(m.unasked, name)
			continue
		}
		if ferr := m.fromStorage(ctx, name); ferr != nil {
			if ctx.Err() != nil {
				m.failed = context.Cause(ctx)
			}
			if err = m.failed; err != nil {
				break
			}
			log.Printf("repair: what %s lacks was not to be had from %s: %v", job.r.Name, name, ferr)
			m.unasked = append(m.unasked, name)
			err = m.again(ctx)
		}
	}
	return before, m, err
}

// forgetMending forgets the backups that a repair made. What is in them stays, for the others.
// One that is cut off leaves them there, for the next repair or cleanup to forget.
func (a *App) forgetMending(ctx context.Context, job repoJob) error {
	snaps, err := job.repo.Snapshots(ctx, restic.MendingTag)
	if err != nil {
		return err
	}
	ids := maintenance.IDs(mending(job.cfg, job.r.Name, snaps))
	if len(ids) == 0 {
		return nil
	}
	return job.during(ctx, "tidying up", func(ctx context.Context) error { return job.repo.ForgetIDs(ctx, ids, false, "") })
}

// notBack says what a repair could not put back, and what is known of it.
func notBack(m *history.Missing) string {
	bases := func(paths []string) []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = filepath.Base(p)
		}
		return out
	}
	var parts []string
	if m.Files > 0 {
		what := firstOf(bases(m.Names), m.Files)
		if len(m.Unasked) > 0 {
			parts = append(parts, "No copy was found so far of "+what)
		} else {
			parts = append(parts, "No copy was found of "+what)
		}
	}
	if m.NoRoomHere > 0 {
		parts = append(parts, fmt.Sprintf("There is a copy of %s, but not enough room on this PC to bring %s over",
			firstOf(bases(m.NoRoomNames), m.NoRoomHere), plural(m.NoRoomHere, "it", "them")))
	}
	if m.Refused > 0 {
		parts = append(parts, fmt.Sprintf("There is a copy of %s, but this PC could not read or write %s: %s",
			firstOf(bases(m.RefusedNames), m.Refused), plural(m.Refused, "it", "them"), m.RefusedWhy))
	}
	if m.Folders > 0 {
		say := fmt.Sprintf("What was in the %s %s is not known there any more", plural(m.Folders, "folder", "folders"), firstOf(bases(m.FolderNames), m.Folders))
		if len(m.FolderIn) > 0 {
			say += fmt.Sprintf(", but %s has that in its own backups", named(m.FolderIn))
		}
		parts = append(parts, say)
	}
	if m.Backups > 0 {
		parts = append(parts, count(m.Backups, "backup", "backups")+" can't be read at all")
	}
	return strings.Join(parts, ". ")
}

// whatNext says what there is to do about that.
func whatNext(name string, m *history.Missing) string {
	var do []string
	if m.NoRoomHere > 0 {
		do = append(do, "Make some room here, and repair it again")
	}
	if m.Refused > 0 {
		do = append(do, "Close what has the "+plural(m.Refused, "file", "files")+" open, or have your virus scanner leave "+plural(m.Refused, "it", "them")+" alone, and repair it again")
	}
	if len(m.Unasked) > 0 {
		do = append(do, fmt.Sprintf("%s could not be asked. Once %s at hand, repair it again", named(m.Unasked), plural(len(m.Unasked), "it is", "they are")))
	}
	if len(m.Others) > 0 {
		do = append(do, fmt.Sprintf("Some of the backups are from %s, which may still have the files: check “%s” in Spareshelf there, and repair it from there as well",
			someOf(m.Others), name))
	}
	if len(do) == 0 {
		return "In Settings you can have the part kept that can still be read"
	}
	return strings.Join(do, ". ")
}

// ------------------------------------------------------- giving up the rest

// agreements is what was missing from each storage at the end of its last repair, by the names of
// everything. Somebody who gives it up was told of that, by the first few names and a count. The
// same count can be of something else by then.
type agreements string

// agreeable is the file for that. Without it a storage has to be repaired once more first.
const agreeable agreements = "given-up.json"

type agreement struct {
	Repaired time.Time `json:"repaired"`
	Names    []string  `json:"names"`
	// Cutting is the backups that something was about to be taken out of, for as long as it is not
	// sure that all of those are marked. Cut off in between, one without some of its files looked
	// like any other from then on.
	Cutting []string `json:"cutting,omitempty"`
}

func (a agreements) read() (at string, all map[string]agreement, err error) {
	dir, err := catalog.CacheDir()
	if err != nil {
		return "", nil, err
	}
	at, all = filepath.Join(dir, string(a)), map[string]agreement{}
	b, err := os.ReadFile(at)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return at, all, err
	}
	if json.Unmarshal(b, &all) != nil || all == nil {
		all = map[string]agreement{}
	}
	return at, all, nil
}

// keep writes down what was missing from a storage after the repair that began at that time.
func (a agreements) keep(repoName string, repaired time.Time, names []string) error {
	return a.change(repoName, func(is *agreement) { is.Repaired, is.Names = repaired, names })
}

// cutting writes down which backups are about to be cut, or with none that they are marked.
func (a agreements) cutting(repoName string, ids []string) error {
	return a.change(repoName, func(is *agreement) { is.Cutting = ids })
}

func (a agreements) change(repoName string, do func(*agreement)) error {
	at, all, err := a.read()
	if err != nil {
		return err
	}
	is := all[repoName]
	do(&is)
	all[repoName] = is
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(at+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(at+".tmp", at)
}

// covers reports whether nothing is missing now that was not at the end of that repair.
func (a agreements) covers(repoName string, repaired time.Time, now []string) bool {
	_, all, err := a.read()
	was := all[repoName]
	if err != nil || !was.Repaired.Equal(repaired) {
		return false
	}
	told := make(map[string]bool, len(was.Names))
	for _, n := range was.Names {
		told[n] = true
	}
	return !slices.ContainsFunc(now, func(n string) bool { return !told[n] })
}

// cut is the backups in a storage that something was taken out of, or was about to be, and that
// are not marked yet: by the ID that each had before.
func (a agreements) cut(repoName string) map[string]bool {
	_, all, err := a.read()
	if err != nil {
		log.Printf("repair: which backups in %s were cut is not known: %v", repoName, err)
	}
	of := map[string]bool{}
	for _, id := range all[repoName].Cutting {
		of[id] = true
	}
	return of
}

// markCut marks what was cut in a storage before something came in between.
func markCut(ctx context.Context, job repoJob) error {
	_, all, err := agreeable.read()
	if err != nil {
		log.Printf("repair: which backups in %s were cut is not known: %v", job.r.Name, err)
		return nil
	}
	of := all[job.r.Name].Cutting
	if len(of) == 0 {
		return nil
	}
	if err := job.during(ctx, "marking the backups that something was taken out of", func(ctx context.Context) error {
		return job.repo.MarkPartly(ctx, of)
	}); err != nil {
		return err
	}
	return agreeable.cutting(job.r.Name, nil)
}

// StartKeepReadable gives up what no copy was found of, so that the storage has nothing in it any
// more that can't be read. Files that are not whole are then as long as what there is of them.
func (a *App) StartKeepReadable(repoName string) string {
	return startRepoJob("repair", repoName, history.ActionRepair, func() repoJob {
		job := a.repairJob(repoName)
		if job.why != "" {
			return job
		}
		if lost, err := lostFor(repoName); err != nil {
			return repoJob{why: historyUnread(err)}
		} else if lost == nil {
			return repoJob{why: fmt.Sprintf("Have “%s” repaired first. Only that shows what there is no other copy of.", repoName)}
		}
		return job
	}, a.runKeepReadable)
}

func (a *App) runKeepReadable(ctx context.Context, job repoJob) {
	name := job.r.Name
	run := repairRun(name)
	told, err := lostFor(name)
	if err != nil {
		log.Printf("repair: what the last repair of %s said is missing: %v", name, err)
	}
	defer begin(run)()
	given, began, err := a.keepReadable(ctx, job)
	open := ""
	if done, ok := errors.AsType[*maintenance.DoneError](err); ok {
		open, err = text(done.Err), nil
	}
	err = a.whyGone(job.cfg, name, job.repo, err)
	run.Duration, run.Outcome, run.ErrorMessage = time.Since(run.Started), classify(err, 0), text(err)
	if began {
		if err == nil {
			run.Warnings = append(run.Warnings, sentences(givenUp(given, told), "What could be read was kept"))
		} else {
			run.Warnings = append(run.Warnings, sentences("Some of this may have been given up before it stopped", givenUp(given, told), ""))
		}
	}
	if open != "" {
		run.Warnings = append(run.Warnings, open)
	}
	recordRun(run)
	if began {
		a.noteTakenOut(job, given.nothing)
	}
	invalidateViews()
	switch {
	case err == nil:
		runner.finish(ctx, open != "", sentences(fmt.Sprintf("“%s” has only what can be read in it now", name), open, "It is checked now, to make sure"))
		a.queued(name, "check", a.StartCheck(name))
	case began:
		why := text(err)
		if errors.Is(err, errCancelled) {
			why = "It was cancelled"
		}
		runner.finish(ctx, true, sentences(why, fmt.Sprintf("Some of what can't be read in “%s” may have been given up already. Have it repaired again to see what is still missing", name)))
	case errors.Is(err, errCancelled):
		runner.finish(ctx, true, text(err))
	default:
		runner.finish(ctx, true, fmt.Sprintf("Nothing was given up in “%s”. %s", name, capital(text(err))))
	}
}

// givenUp says what was, by its names. told is what the repair before had said of it: of some
// files there is a copy that it could not use.
func givenUp(l *lacking, told *history.Missing) string {
	if l == nil || l.none() {
		return ""
	}
	m := l.missing(nil, nil)
	if told != nil && told.NoRoomHere+told.Refused > 0 {
		m.Files, m.Names = max(0, m.Files-told.NoRoomHere-told.Refused), told.Names
		m.NoRoomHere, m.NoRoomNames = told.NoRoomHere, told.NoRoomNames
		m.Refused, m.RefusedNames, m.RefusedWhy = told.Refused, told.RefusedNames, told.RefusedWhy
	}
	return notBack(m)
}

// keepReadable takes out of the backups what can't be read. began is that some of that may have
// been done, also with an error.
func (a *App) keepReadable(ctx context.Context, job repoJob) (given *lacking, began bool, err error) {
	name := job.r.Name
	last, err := lastRepairs()
	if err != nil {
		return nil, false, errors.New(historyUnread(err))
	}
	if err := markCut(ctx, job); err != nil {
		return nil, false, err
	}
	err = job.during(ctx, "taking out what can't be read", func(ctx context.Context) error {
		// A file of the storage that was away can be there again, and restic only goes by its lists.
		if err := job.repo.Relist(ctx, job.logs); err != nil {
			return err
		}
		left, err := whatLacks(ctx, job)
		if err != nil || left.none() {
			return err
		}
		// Somebody said yes to losing what they were told of, and it may be something else by now.
		if !agreeable.covers(name, last[name].Started, left.names()) {
			return errors.New("something else is missing there now than you were told. Have it repaired again first")
		}
		given = left
		ids := make([]string, len(left.in))
		for i, s := range left.in {
			ids[i] = s.ID
		}
		if err := agreeable.cutting(name, ids); err != nil {
			return err
		}
		began = true
		if err := job.repo.KeepReadable(ctx, ids); err != nil {
			return err
		}
		if err := agreeable.cutting(name, nil); err != nil {
			log.Printf("repair: that the backups in %s are marked could not be kept, so it is looked at again: %v", name, err)
		}
		return nil
	})
	return given, began, err
}

// noteTakenOut has the history say of the folders that these backups are of that they are gone,
// and that it was this PC that did it. Otherwise they are news once the storage is listed.
func (a *App) noteTakenOut(job repoJob, gone []restic.Snapshot) {
	of := map[string][]string{}
	for _, s := range gone {
		if kind, id, _ := classifySnapshot(s.Tags); kind == "source" && madeBy(job.cfg, job.r.Name, s) == "" {
			of[id] = append(of[id], s.ID)
		}
	}
	for _, src := range job.cfg.Sources {
		ids := of[src.ID]
		if len(ids) == 0 {
			continue
		}
		start := time.Now()
		left, err := a.afterDelete(job.cfg, job.repo, job.r.Name, src.ID, ids, false)
		if err != nil {
			log.Printf("repair: what is left of %s in %s: %v", src.Name, job.r.Name, err)
		}
		if left.asked == len(ids) {
			continue // they are still there
		}
		recordRun(history.Run{
			Started: start, Duration: time.Since(start), Action: history.ActionDelete,
			SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: job.r.Name, Outcome: history.OutcomeSuccess,
			Emptied: left.nothing, Left: left.last,
			Warnings: []string{count(len(ids), "backup that could not be read was", "backups that could not be read were") + " taken out in a repair"},
		})
	}
}
