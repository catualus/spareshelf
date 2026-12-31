package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/autostart"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/gaming"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// The scheduler polls rather than arming timers.
//
// A timer set for 04:00 does not survive the machine sleeping through it, and
// building the compensating logic — catch-up on wake, clock changes, the
// application being closed for a week — is where schedulers grow their bugs.
// Asking "is anything due?" from the wall clock once a minute costs nothing,
// needs no state of its own, and is correct across every one of those cases.
// See internal/schedule.
const tick = time.Minute

// Nothing fires for this long after launch. Opening the application should not
// immediately seize the uplink, and on a sign-in launch the machine is still
// busy starting everything else.
const settleAfterLaunch = 90 * time.Second

// scheduler owns the polling loop. It never runs a job itself — it decides what
// is due and hands it to the same job runner the buttons use, so a scheduled
// backup and a clicked one are the same code path and cannot diverge.
type scheduler struct {
	app *App

	mu      sync.Mutex
	status  ScheduleStatus
	started time.Time

	// refused is when upkeep of a repository was last refused before it
	// started. A refusal records no run, so without this the same refusal was
	// asked for and logged every minute for as long as its cause lasted.
	refused map[string]refusal
	// forgive has the next step drop all of those. Guarded by mu. See retry.
	forgive bool

	// stepping keeps two steps from running at once, which could both find
	// one source due and start it twice. Only the loop steps now, so this
	// guards the startup step against the first tick.
	stepping sync.Mutex

	// kicks asks the loop to step now rather than at the next tick. It holds
	// one request: any number of kicks while a step runs become one more
	// step after it, which sees all of their changes.
	kicks chan struct{}

	// walks is each source's comparison with its last backup in each storage:
	// running now, or what the last one found. Guarded by mu. See ready.
	walks map[history.Place]walk

	// waiting is the backups that need restic and found no lane free in the last
	// step. Guarded by mu. See heldBack.
	waiting []candidate
}

// walk is one source's comparison with the index of its last backup.
type walk struct {
	running bool
	// changed is a comparison that found something restic has to store, or
	// could not tell; the source goes to restic without being walked again.
	// Otherwise it was unchanged and has been recorded as such.
	changed bool
	at      time.Time
	// size is whether what changed is soon stored, once that was asked. See soonDone.
	size sizing
}

// sizing is how far it is known whether a backup is soon done.
type sizing int

const (
	sizeUnasked sizing = iota
	sizeAsked          // it is being found out
	sizeShort
	sizeLong
)

// maxWalks is how many sources are compared with their last backup at once.
// Each is a walk of a folder tree, so more than a few only queue up on the
// disk.
const maxWalks = 4

// walkState is where a source stands with its comparison.
type walkState int

const (
	walkPending walkState = iota // being compared, or waiting for a turn to be
	walkSettled                  // unchanged and recorded: nothing to start
	walkReady                    // needs restic
)

// changedFor is how long a comparison that found changes stands. Within it a
// source waiting for a lane starts restic as soon as one frees, rather than
// being walked again; after it, the folder may have changed back.
const changedFor = time.Hour

// kick asks for a step without waiting for it. A settings save, a pause or a
// new password used to run a whole step inside the call — autostart lookup,
// history read, the unchanged-source walk — and if one was already running,
// TryLock dropped the request, so the screen showed the old state until the
// next tick a minute later.
func (s *scheduler) kick() {
	select {
	case s.kicks <- struct{}{}:
	default: // one is already waiting, and it will see this change too
	}
}

// retry is kick for a change that may have put right what something was refused
// for. That is asked for again now rather than after its backoff: until then the
// screen would go on asking for a password that had just been given.
func (s *scheduler) retry() {
	s.mu.Lock()
	s.forgive = true
	s.mu.Unlock()
	s.kick()
}

// setPaused publishes a pause or resume at once, ahead of the step that
// follows it, so the switch the user just flipped never shows the old state.
func (s *scheduler) setPaused(paused bool) {
	s.mu.Lock()
	st := s.status
	st.Paused = paused
	if paused {
		st.Holding, st.Reason = false, ""
	}
	changed := s.status != st
	s.status = st
	s.mu.Unlock()
	if changed {
		emitSchedule(st)
		beat.poke() // a paused schedule is part of the tray's verdict
	}
}

type refusal struct {
	at  time.Time
	why string
}

// refusalBackoff is how long a refused check or prune waits before it is
// asked for again. A refused backup waits schedule.RetryAfter, as a failed one
// does: it is the backup that matters, and the refusal may well have passed.
const refusalBackoff = time.Hour

// backingOff reports why a backup (see candidate.key) or upkeep of a
// repository was refused, if that was within its backoff. Only step touches
// the map, under stepping.
func (s *scheduler) backingOff(key string, now time.Time) (string, bool) {
	r, ok := s.refused[key]
	wait := refusalBackoff
	if strings.HasPrefix(key, backupKey) {
		wait = schedule.RetryAfter
	}
	return r.why, ok && now.Sub(r.at) < wait
}

func (s *scheduler) refuse(key, why string, now time.Time) {
	if s.refused == nil {
		s.refused = map[string]refusal{}
	}
	s.refused[key] = refusal{now, why}
}

// ScheduleStatus is what the UI shows about the scheduler itself.
type ScheduleStatus struct {
	Paused bool `json:"paused"`
	// Holding is set when something due is being deliberately deferred, with
	// Reason saying why. Silence about a deferred backup is indistinguishable
	// from a broken one.
	Holding bool   `json:"holding"`
	Reason  string `json:"reason,omitempty"`
	// NextRun is the earliest upcoming scheduled time across all sources.
	NextRun  string `json:"nextRun,omitempty"`
	NextName string `json:"nextName,omitempty"`
	// Away is how many folders have a schedule and are not on this PC now. While no other
	// has one, there is no NextRun, and yet something is scheduled.
	Away      int  `json:"away,omitempty"`
	DueCount  int  `json:"dueCount"`
	AutoStart bool `json:"autoStart"`
	// AutoStartStale is an entry that exists and will not start the program,
	// with AutoStartProblem saying why. Distinct from off, because "off"
	// invites switching on something that is already on and broken.
	AutoStartStale   bool   `json:"autoStartStale"`
	AutoStartTarget  string `json:"autoStartTarget,omitempty"`
	AutoStartProblem string `json:"autoStartProblem,omitempty"`
	// SignInFailedAt is set when Windows' own log shows it tried to start
	// Spareshelf at the most recent sign-in and no process resulted.
	SignInFailedAt string `json:"signInFailedAt,omitempty"`
	Version        string `json:"version,omitempty"`
}

var sched = &scheduler{kicks: make(chan struct{}, 1)}

func (s *scheduler) start(a *App) {
	s.app = a
	s.started = time.Now()
	// Evaluate once before the first tick, in the background. Otherwise the
	// status stays at its zero value for a minute after launch, and the window
	// opens claiming "no schedules" at a user who has several.
	//
	// Autostart is checked, and repaired if it is set up but broken, first.
	// Reading the sign-in task goes through Task Scheduler, which is not
	// something the window should wait for.
	go func() {
		sweepRepairs() // before anything can be repaired, which nothing is by itself
		// What was running when the PC went off is in no record yet.
		if runs, err := history.Default(); err == nil {
			if err := runs.PickUp(); err != nil {
				log.Printf("scheduler: what was cut off last time: %v", err)
			}
		}
		if cfg, err := a.cfg(); err == nil {
			storageDrives.changed(cfg) // whatever is in a drawer now is no news later
		}
		repairAutostart()
		s.kick()
	}()
	go watchWindows(a)
	go watchSpaces(a)
	go watchHalves(context.Background())
	go wake.watch()
	go s.loop()
	beat.start(a)
	versions.start(a)

	// Fetch what the slow screens need now, so the first visit to one shows
	// figures rather than placeholders.
	bindCaches(a)
	warmCaches(a)

	// Everything stored, listed and indexed in the background so the Files
	// screen opens on it rather than on a progress bar.
	files.start(a)

	// A junction added since the last run hides data in plain sight, so look
	// once at startup rather than waiting for someone to go asking.
	go refreshCoverage(a, true)
}

func (s *scheduler) loop() {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-s.kicks:
		}
		func() {
			// One bad config or an unreachable repository must not take the
			// loop down; the next tick should try again.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("scheduler: recovered from %v", r)
				}
			}()
			s.step(time.Now())
		}()
	}
}

// candidate is a source the scheduler has decided about, as it is for one of the
// storages that it goes to.
type candidate struct {
	src    config.Source
	reason string
	short  bool // it is soon done, and starts beside as many as there are places for
}

// place tells it from the same source's backup in other storage.
func (c candidate) place() history.Place { return history.Place{Source: c.src.ID, Repo: c.src.Repo} }

const backupKey = "backup:"

// key is what a refusal of it goes by. Neither part has a line break in it.
func (c candidate) key() string { return backupKey + c.src.ID + "\n" + c.src.Repo }

// step is one poll. It is pure enough to reason about: gather state, decide,
// start what can start — passing over any that refuse to.
func (s *scheduler) step(now time.Time) {
	// Quitting stops every job, and each asks for a step as it ends. Nothing
	// starts any more by then, and each try would be logged as a refusal.
	if runner.isClosing() {
		return
	}
	// One already running covers this one; the next tick is a minute away.
	if !s.stepping.TryLock() {
		return
	}
	defer s.stepping.Unlock()
	s.mu.Lock()
	if s.forgive {
		s.refused, s.forgive = nil, false
	}
	s.mu.Unlock()
	st := ScheduleStatus{}
	var d dispatched
	defer func() {
		s.mu.Lock()
		changed := s.status != st
		s.status, s.waiting = st, d.waiting
		s.mu.Unlock()
		if changed {
			emitSchedule(st)
		}
	}()

	as := autostart.Inspect()
	st.AutoStart = as.State == autostart.On
	st.AutoStartStale = as.State == autostart.Broken
	st.AutoStartTarget, st.AutoStartProblem = as.Target, as.Reason
	st.SignInFailedAt = signInFailure()
	st.Version = buildVersion

	cfg, err := s.app.cfg()
	if err != nil {
		st.Holding, st.Reason = true, noSettings(err)
		return
	}
	st.Paused = cfg.Settings.SchedulePaused

	var last history.ByPlace
	if logf, err := history.Default(); err == nil {
		if m, err := logf.LastByPlace(history.ActionBackup); err == nil {
			last = m
		}
	}

	// Run order is critical first, so a long bulk upload can never delay
	// something irreplaceable — the same ordering the CLI uses.
	var due []candidate
	var nextAt time.Time
	var nextName string
	absent := storage.Absent(cfg)
	// SourcesInRunOrder already leaves out anything that cannot run — paused,
	// archived, or without paths.
	for _, src := range cfg.SourcesInRunOrder() {
		// A folder that is not on this disk is not coming back by retrying it
		// every half hour, and each retry added another identical failure to
		// Activity. It is shown as missing on its row instead, and picked up
		// again as soon as the folder exists.
		if foldersMissing(src.Paths) {
			if spec, err := schedule.Parse(src.Schedule); err == nil && spec.Kind != schedule.Manual {
				st.Away++
			}
			continue
		}
		before := len(due)
		for _, in := range storage.AtHand(cfg, absent, src) {
			d, state := whenDue(cfg, in, last, now)
			if d.Due {
				due = append(due, candidate{src: in, reason: d.Reason})
			}
			if n, err := schedule.NextAttempt(in.Schedule, state, now); err == nil {
				if nextAt.IsZero() || n.Before(nextAt) {
					nextAt, nextName = n, in.Name
				}
			}
		}
		if len(due) > before {
			st.DueCount++ // one folder, however many of its backups are
		}
	}
	if !nextAt.IsZero() {
		st.NextRun = humanWhen(nextAt, now)
		st.NextName = nextName
	}

	if st.Paused {
		return
	}
	// With nowhere to put a backup, no folder is in that list, and an empty one
	// reads as nothing left to do. Said over whatever upkeep has to say below:
	// this is what the person can do something about.
	st.DueCount += unplaced(cfg)
	if why := nowhere(cfg); why != "" {
		defer func() { st.Holding, st.Reason = true, why }()
	}
	if d := time.Since(s.started); d < settleAfterLaunch {
		if len(due) > 0 {
			st.Holding = true
			st.Reason = fmt.Sprintf("starting in %s", (settleAfterLaunch - d).Round(time.Second))
		}
		return
	}
	// Likewise after a resume, so a run that was due all night does not fail
	// against a network still coming back.
	if r := wake.resumedAt(); !r.IsZero() {
		if d := now.Round(0).Sub(r); d >= 0 && d < settleAfterResume {
			if len(due) > 0 {
				st.Holding = true
				st.Reason = fmt.Sprintf("just woke up — starting in %s", (settleAfterResume - d).Round(time.Second))
			}
			return
		}
	}
	if len(due) == 0 {
		// Nothing to back up, so this is the moment for upkeep.
		files.daily()
		s.maintenanceStep(cfg, now, &st)
		return
	}
	ways := map[string]string{} // to each storage, as it can take a run of ssh to find out
	way := func(c candidate) string {
		if ways[c.src.Repo] == "" {
			r, _ := cfg.Repo(c.src.Repo)
			ways[c.src.Repo] = wayTo(cfg, r)
		}
		return ways[c.src.Repo]
	}
	// A check, prune, archive or restore has the repository or the folders
	// to itself, and even the comparison below waits for it: an archive or a
	// restore part way through is no state to compare with anything. Only a
	// check changes neither, and makes way for what needs restic: see heldBack.
	if kind := runner.alone(); kind != "" && kind != "check" {
		d.waiting = due
		st.Holding, st.Reason = true, waitingFor(way(due[0]))
		return
	}
	// A source stays due until its run is recorded, so the one running now is
	// still in the list.
	var waiting []candidate
	for _, c := range due {
		if !runner.holdsIn("backup", c.src.ID, c.src.Repo) {
			waiting = append(waiting, c)
		}
	}
	if len(waiting) == 0 {
		return
	}

	// Gaming throttle. Only bulk work waits: an irreplaceable folder is small,
	// finishes in seconds and is not worth leaving unprotected all evening,
	// whereas a game install is large, replaceable and exactly the thing that
	// would cost ping.
	bulkPaused := cfg.Settings.ThrottleWhileGaming && gaming.GameRunning()
	away := map[string]string{} // storage that is not there now, asked for once
	d = s.dispatch(waiting, bulkPaused, now, dispatchHooks{
		ready:    func(c candidate) walkState { return s.ready(c, now) },
		laneFree: func(c candidate) bool { return runner.backupLaneFree(way(c), false) },
		short: func(c candidate) sizing {
			if !runner.backupLaneFree(way(c), true) {
				return sizeUnasked // it would have to wait all the same
			}
			return s.soonDone(c)
		},
		start: func(c candidate) string {
			why := away[c.src.Repo]
			if why == "" {
				why = s.startBackup(cfg, c)
			}
			if held(why) {
				// What the comparison found still stands. A drive can be in a
				// drawer for weeks, and forgetting it had the folder walked
				// again every minute until then.
				away[c.src.Repo] = why
				return why
			}
			s.handedOver(c, why == "")
			return why
		},
	})
	switch {
	case len(d.waiting) > 0:
		// A second backup may start beside the first, and a short one beside
		// both; anything else waits.
		st.Holding, st.Reason = true, waitingFor(way(d.waiting[0]))
	case d.started > 0 || d.walking > 0:
	case d.gameHeld:
		st.Holding, st.Reason = true, "a game is running — bulk folders wait until it ends"
	case d.refused != "":
		// Everything due was refused, now or within its backoff, or waits for
		// its storage. None of it starts in this step, so upkeep is not standing
		// in its way, and what lasts — a repository that cannot be opened, a
		// drive that is not plugged in — must not stop every check and prune of
		// the others with it. Each of those asks for its own storage.
		st.Holding, st.Reason = true, d.refused
		files.daily()
		s.maintenanceStep(cfg, now, &st)
	}
}

// unplaced is how many scheduled sources only the want of storage keeps from
// running.
func unplaced(cfg *config.Config) int {
	n := 0
	for _, s := range cfg.AwaitingStorage() {
		if s.Schedule != "" {
			n++
		}
	}
	return n
}

// waitingFor says what keeps a backup to this device from starting.
func waitingFor(device string) string {
	return "waiting for " + cmp.Or(runner.inTheWay(device), "the current job") + " to finish"
}

// waits is the backups that found no lane free in the last step.
func (s *scheduler) waits() map[history.Place]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := map[history.Place]bool{}
	for _, c := range s.waiting {
		all[c.place()] = true
	}
	return all
}

// heldBack reports whether a backup is waiting that would start if nothing else were
// running. The storage of one can be away, and that is known only once it is asked for.
func (s *scheduler) heldBack(cfg *config.Config) bool {
	s.mu.Lock()
	waiting := s.waiting
	s.mu.Unlock()
	return slices.ContainsFunc(waiting, func(c candidate) bool {
		ok, _ := reachable(cfg, c.src.Repo)
		return ok
	})
}

// dispatched is what dispatch did.
type dispatched struct {
	started  int         // backups queued
	walking  int         // sources still being compared with their last backup
	waiting  []candidate // sources that need restic and found no lane free
	gameHeld bool        // a bulk source waited for a game to end
	refused  string      // why the first source passed over could not start
}

// dispatchHooks is what dispatch asks of the world, so that the order it
// decides in can be tested without restic, folders or a queue.
type dispatchHooks struct {
	ready    func(candidate) walkState
	laneFree func(candidate) bool
	short    func(candidate) sizing // whether it may start all the same, being soon done
	start    func(candidate) string
}

// dispatch starts every waiting source, in run order, that can start now.
//
// It used to start one source a minute, and compare that one with its last
// backup inside the step, holding up every other decision while it walked.
// Ten daily sources took thirteen minutes to get through, nearly all of them
// unchanged in under half a second; a wake of a few minutes handled one; and
// one slow walk held the loop for two minutes. Now each due source is compared
// in the background, those found unchanged are recorded as they finish, and
// those that need restic go into every free lane in the same step.
//
// Run order still decides who gets a lane: a source needing restic does not
// start while one before it is still being compared, since that one may need
// the lane more. The comparison kicks another step when it finishes. With no lane
// to one storage there may still be one to another, or a place for one that is soon
// done. Whether it is, is found out for one after another, in this order.
//
// A refusal records no run, so a refused source would stay at the head of the
// due list, asked again every minute while every source after it, and all
// repository upkeep, waited behind one that was not going to start. A refused
// source waits out a backoff, and the next one is tried at once.
func (s *scheduler) dispatch(waiting []candidate, bulkPaused bool, now time.Time, h dispatchHooks) dispatched {
	var d dispatched
	full := map[string]bool{}   // storage that there is no lane to
	asking := map[string]bool{} // and the one place more there may soon be taken
	for _, c := range waiting {
		if bulkPaused && c.src.Priority == config.PriorityBulk {
			d.gameHeld = true
			continue
		}
		if why, wait := s.backingOff(c.key(), now); wait {
			if d.refused == "" {
				d.refused = c.src.Name + " could not start: " + why
			}
			continue
		}
		switch h.ready(c) {
		case walkPending:
			d.walking++
			continue
		case walkSettled:
			continue
		}
		// One earlier in the order may yet need a lane, and goes first. Later
		// ones are still compared, which needs no lane.
		if d.walking > 0 {
			continue
		}
		if full[c.src.Repo] || !h.laneFree(c) {
			full[c.src.Repo] = true
			size := sizeUnasked
			if !asking[c.src.Repo] {
				size = h.short(c)
			}
			if size != sizeShort {
				asking[c.src.Repo] = asking[c.src.Repo] || size == sizeAsked
				d.waiting = append(d.waiting, c)
				continue
			}
			c.short = true
		}
		msg := h.start(c)
		if msg == "" {
			d.started++
			continue
		}
		// Waiting for the network or for a drive is not a refusal to back off
		// from: the source goes the minute it is back.
		if held(msg) {
			if d.refused == "" {
				d.refused = msg
			}
			continue
		}
		s.refuse(c.key(), msg, now)
		if d.refused == "" {
			d.refused = c.src.Name + " could not start: " + msg
		}
	}
	return d
}

// upkeep is what the history has of each repository that a cleanup goes by: when it was last
// cleaned up, first used, last full and last sent something that is not all there yet, and
// what is damaged in it.
type upkeep struct {
	pruned                  map[string]history.Run
	first, full, unfinished map[string]time.Time
	damaged                 map[string]history.Damage
}

// maintenanceStep considers repository upkeep once no backup is due.
//
// Backups come first without exception. Verifying or pruning a repository is
// work about data that is already safe, and it must never be the reason
// something unprotected stayed that way — a check reads real data back down the
// same link a backup needs.
func (s *scheduler) maintenanceStep(cfg *config.Config, now time.Time, st *ScheduleStatus) {
	if runner.busy() {
		return
	}
	// Maintenance is bulk work by nature: a check downloads a slice of the
	// repository and a prune repacks it.
	if cfg.Settings.ThrottleWhileGaming && gaming.GameRunning() {
		st.Holding, st.Reason = true, "a game is running — checks and cleanups wait until it ends"
		return
	}

	checks, cerr := lastChecks(cfg)
	halves, herr := halfChecked()
	var was upkeep
	var perr, ferr, uerr, nerr, derr error
	was.pruned, perr = lastByRepo(history.ActionPrune)
	was.first, ferr = firstByRepo()
	was.full, uerr = lastFull()
	was.unfinished, nerr = lastUnfinished()
	was.damaged, derr = lastDamaged()
	repairs, rerr := lastRepairs()
	// An unreadable log reads as "never checked, never pruned", which would
	// start a check of every repository, and do it again each step.
	if err := errors.Join(cerr, perr, ferr, uerr, nerr, derr, herr, rerr); err != nil {
		st.Holding, st.Reason = true, "the run history could not be read, so maintenance is waiting: "+err.Error()
		return
	}

	// Full storage takes no backups, and a check of a large one can go on for several evenings.
	// The cleanup looks for itself whether anything is missing there.
	clean := func(r config.Repo, onlyFull bool) bool { return s.startPrune(cfg, r, now, was, onlyFull, st) }
	for _, r := range cfg.Repos {
		if clean(r, true) {
			return
		}
	}

	// Integrity first. Pruning rewrites packs, and doing that to a repository
	// whose damage has not been looked for is how corruption gets compacted
	// into the only copy that remains.
	for _, r := range cfg.Repos {
		// One that made way for something else, or was cut off, goes on as soon as it
		// can, also where it was only asked for by hand.
		_, half := halves[r.Name]
		run := checks[r.Name]
		// Whether everything has arrived where it is now is asked once, whatever the settings say:
		// somebody waits for that with the old copy in their hand.
		moved := !r.MovedAt.IsZero() && run.Started.IsZero()
		// So is whether it is sound once it was repaired, part by part.
		repaired := checkedAfter(was.damaged[r.Name], repairs[r.Name], run)
		if !half && !moved && !repaired && every(cfg.Settings.CheckEveryDays) == "" {
			continue
		}
		// Quiet hours and a missing password are waited out silently: a check
		// holds the exclusive lock an external repository's other writer
		// needs, and an absent password is shown on its Settings row.
		if ok, _ := upkeepAllowed(r, now); !ok {
			continue
		}
		if _, wait := s.backingOff("check:"+r.Name, now); wait {
			continue
		}
		if !half && checkFailedRecently(run, now) && !(repaired && run.Started.Before(repairs[r.Name].Started)) {
			continue
		}
		if half || moved || repaired || schedule.Due(every(cfg.Settings.CheckEveryDays), stateOf(run), now).Due {
			// Offline, a check fails at once and then waits a day.
			if ok, why := reachable(cfg, r.Name); !ok {
				st.Holding, st.Reason = true, why
				continue
			}
			log.Printf("scheduler: checking %s", r.Name)
			if msg := s.app.StartCheck(r.Name); msg != "" {
				log.Printf("scheduler: check of %s refused: %s", r.Name, msg)
				s.refuse("check:"+r.Name, msg, now)
				continue
			}
			return
		}
	}

	for _, r := range cfg.Repos {
		if clean(r, false) {
			return
		}
	}
}

// startPrune cleans r up if that is due now, or only if it is full as well, and reports
// whether it has begun.
func (s *scheduler) startPrune(cfg *config.Config, r config.Repo, now time.Time, was upkeep, onlyFull bool, st *ScheduleStatus) bool {
	days := pruneEvery(cfg, r)
	if days < 1 {
		return false
	}
	if ok, _ := upkeepAllowed(r, now); !ok {
		return false
	}
	// A repository no source backs up to has no retention policy, and so
	// nothing to prune. That is its normal state, not a problem: asking
	// anyway put "prune of <repository> blocked" in the navigation for
	// good, refreshed every minute.
	if !r.External {
		if _, err := maintenance.PolicyFor(cfg, r.Name, nil); err != nil {
			return false
		}
	}
	run := was.pruned[r.Name]
	// The first one comes a whole interval after this PC began to use the
	// repository. It was due at once, so a PC just set up from a key stick
	// went through years of backups minutes after its own first, by
	// settings nobody had looked at yet.
	sooner := fullPruneDays
	if run.Started.IsZero() && !r.External {
		run.Started, run.Outcome = was.first[r.Name], history.OutcomeSuccess
		sooner = fullFirstPruneDays
	}
	switch isFull, isSent := was.full[r.Name].After(run.Started), was.unfinished[r.Name].After(run.Started); {
	case onlyFull && !isFull:
		return false
	case isFull && !isSent:
		days = min(sooner, days)
	case isSent && !isFull:
		days *= unfinishedPrunePeriods
	}
	// A failed prune waits a day too, for the same reasons as a check: it
	// holds the exclusive lock and opens the maintenance window each try.
	if checkFailedRecently(run, now) {
		return false
	}
	if !schedule.Due(every(days), stateOf(run), now).Due {
		return false
	}
	// Reclaiming space is worth nothing next to not destroying history in a
	// repository that is damaged. One that no check has passed lately is looked
	// through before anything is deleted there: see lookFirst.
	if d := was.damaged[r.Name]; len(d.Parts) > 0 {
		st.Holding, st.Reason = true, notCleaned(r.Name, damageStands(d))
		return false
	}
	if names := vanishedFrom(cfg, r.Name); len(names) > 0 {
		st.Holding, st.Reason = true, notCleaned(r.Name, wouldFinish(names))
		return false
	}
	if why, wait := s.backingOff("prune:"+r.Name, now); wait {
		st.Holding, st.Reason = true, notCleaned(r.Name, why)
		return false
	}
	if ok, why := reachable(cfg, r.Name); !ok {
		st.Holding, st.Reason = true, why
		return false
	}
	log.Printf("scheduler: pruning %s", r.Name)
	if msg := s.app.StartPrune(r.Name); msg != "" {
		// The usual reason is no maintenance key, which is a configuration
		// problem the user has to see rather than a transient failure.
		log.Printf("scheduler: prune of %s refused: %s", r.Name, msg)
		st.Holding, st.Reason = true, notCleaned(r.Name, msg)
		s.refuse("prune:"+r.Name, msg, now)
		return false
	}
	return true
}

// Storage that had no room for a backup is cleaned up without waiting for the
// month to be over: what its folders no longer keep, and what a backup that was
// cut off left behind, may be all that is in the way. Once a day is enough, and
// the first time still leaves a week to look at the settings it goes by.
//
// With a backup that is still on its way there it is the other way round. A large
// one takes many goes where the PC is off at night, and until the last of them what
// has arrived is in no snapshot: a cleanup in between throws all of it away. So one
// that is due waits for it, though not for good, for some never get there. And full
// storage that is also being sent something is cleaned up as if it were neither.
const (
	fullPruneDays          = 1
	fullFirstPruneDays     = 7
	unfinishedPrunePeriods = 3
)

// failedCheckRetry is how long a failed integrity check waits before it is
// run again.
//
// A check followed the backup rule and was retried half an hour after failing,
// for as long as it kept failing. Each attempt reads an eighth of the data back
// down the link and holds the exclusive lock while it does, with every queued
// backup behind it; a check that keeps failing — it found damage, or the
// repository stays locked — did that every half hour, for weeks on end.
// Nothing about the repository is lost by
// leaving it a day: the failure is shown on the Maintenance screen, and nothing is
// deleted there while it is known to be damaged.
const failedCheckRetry = 24 * time.Hour

// checkFailedRecently reports whether a check's last run failed less than
// failedCheckRetry ago. A failure dated in the future is left to schedule.Due,
// which takes it as a moved clock.
func checkFailedRecently(run history.Run, now time.Time) bool {
	if run.Outcome != history.OutcomeFailed {
		return false
	}
	since := now.Sub(stateOf(run).LastRun)
	return since >= 0 && since < failedCheckRetry
}

// every renders a day count as an interval schedule, so repository upkeep goes
// through exactly the same due/catch-up/retry logic as a backup.
func every(days int) string {
	if days < 1 {
		return ""
	}
	return fmt.Sprintf("%dh", days*24)
}

// stateOf is what the scheduler needs from a source's last run. A cancelled
// run counts as settled: someone stopped it on purpose, and starting it again
// half an hour later "to retry" would overrule them. It waits for its next
// scheduled time instead. So does a partial run: its snapshot was made, and
// the files it could not read are usually held open, so retrying every half
// hour only repeats the same complaint. And so does a backup that failed
// because the folder skips everything in it, which is the one failure that
// made its snapshot: each retry would only store another empty one. And one
// into storage that its owner has stopped, which is for them to change.
//
// One whose backup is gone, and not by a deletion of this PC, did not settle
// anything, however well it went.
//
// A failure counts from when it ended, not when it began. The retry waits
// RetryAfter from LastRun, so measured from the start a run that took half an
// hour to fail was retried on the very next tick — into whatever had just made
// it fail.
func stateOf(run history.Run) schedule.State {
	st := schedule.State{
		LastRun: run.Started,
		LastOK: !run.Gone && (run.Outcome == history.OutcomeSuccess || run.Outcome == history.OutcomeCancelled ||
			run.Outcome == history.OutcomePartial || run.SnapshotID != "" || run.Stopped),
	}
	if !st.LastOK && !run.Started.IsZero() && run.Duration > 0 {
		st.LastRun = run.Started.Add(run.Duration)
	}
	return st
}

// whenDue is whether a source should be backed up now to the one storage that src
// is for, and the state of its last backup there that this was decided from. One in
// other storage says nothing about that: the source, or its category, was given this
// storage since, and until the next backup nothing of the source is in it. With a
// daily schedule that was a day away. So was one into storage that its owner had stopped,
// and has opened again since.
func whenDue(cfg *config.Config, src config.Source, last history.ByPlace, now time.Time) (schedule.Decision, schedule.State) {
	run := last.In(src.ID, src.Repo)
	st := stateOf(run)
	if r, _ := cfg.Repo(src.Repo); run.Stopped && !r.Stopped {
		st.LastOK = false
	}
	d := schedule.Due(src.Schedule, st, now)
	switch {
	case !d.Due:
	case run.Started.IsZero() && last.Anywhere(src.ID):
		d.Reason = "not in “" + src.Repo + "” yet"
	case run.Gone:
		d.Reason = "its last backup is gone from “" + src.Repo + "”"
	}
	return d, st
}

// ready reports where a source stands with its comparison against its last
// backup, starting one if it has none.
func (s *scheduler) ready(c candidate, now time.Time) walkState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.walks[c.place()]; ok {
		switch {
		case w.running:
			return walkPending
		case w.changed && now.Sub(w.at) < changedFor:
			return walkReady
		case !w.changed && now.Sub(w.at) < 2*tick:
			// Recorded as unchanged a moment ago, or handed to restic. Should
			// the record not have been written, this keeps the source from
			// being walked and started again on every kick, one of which comes
			// at the end of its own job; the tick after next tries again.
			return walkSettled
		}
	}
	running := 0
	for _, w := range s.walks {
		if w.running {
			running++
		}
	}
	if running >= maxWalks {
		return walkPending
	}
	if s.walks == nil {
		s.walks = map[history.Place]walk{}
	}
	s.walks[c.place()] = walk{running: true, at: now}
	go s.compare(c)
	return walkPending
}

// handedOver drops what a source's comparison found, once restic has been asked
// to run it. One that was started has nothing more to start for the moment; one
// that was refused is compared again before the next try.
func (s *scheduler) handedOver(c candidate, started bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.walks, c.place())
	if started {
		s.walks[c.place()] = walk{at: time.Now()}
	}
}

// compare walks one source against the index of its last backup, off the
// loop. Unchanged, the run is recorded here and now; otherwise the source is
// marked as needing restic. Either way the loop is kicked to act on it.
func (s *scheduler) compare(c candidate) {
	changed := true
	defer func() {
		if r := recover(); r != nil {
			log.Printf("scheduler: comparing %s: recovered from %v", c.src.Name, r)
		}
		s.mu.Lock()
		s.walks[c.place()] = walk{changed: changed, at: time.Now()}
		s.mu.Unlock()
		s.kick()
	}()

	start := time.Now()
	id, why := s.app.unchanged(c.src, start)
	if id == "" {
		if why != "" {
			log.Printf("scheduler: %s: running restic for %s — %s", c.src.Name, c.src.Repo, why)
		}
		return
	}
	changed = false
	// A click on Back up while this walked got there first, and restic is
	// storing the source anyway.
	if runner.holdsIn("backup", c.src.ID, c.src.Repo) {
		return
	}
	log.Printf("scheduler: %s is unchanged since %s in %s; restic not run (%s)", c.src.Name, short(id), c.src.Repo,
		time.Since(start).Round(time.Millisecond))
	recordRun(history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionBackup,
		SourceID: c.src.ID, SourceName: c.src.Name, Category: c.src.Category, Repo: c.src.Repo,
		Outcome: history.OutcomeSuccess, SnapshotID: id, Unchanged: true,
	})
	invalidateViews()
	// Recordings still age while nothing else changes.
	s.app.queueAgeOut(c.src.ID)
}

// soonDone is what is known of whether the backup of a source that has changed is soon
// done, which it has found out if nobody did yet. That stands for as long as the comparison.
func (s *scheduler) soonDone(c candidate) sizing {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.walks[c.place()]
	if w.size == sizeUnasked {
		w.size = sizeAsked
		s.walks[c.place()] = w
		go s.sizeUp(c)
	}
	return w.size
}

// sizeUp finds it out, off the loop, and has the loop act on it.
func (s *scheduler) sizeUp(c candidate) {
	size := sizeLong
	if s.app.short(c.src) {
		size = sizeShort
	}
	s.mu.Lock()
	if w, ok := s.walks[c.place()]; ok && w.size == sizeAsked { // and not compared again meanwhile
		w.size = size
		s.walks[c.place()] = w
	}
	s.mu.Unlock()
	s.kick()
}

// startBackup queues one backup that its comparison found needs restic,
// returning why it could not. The monitor hears about it through the
// heartbeat, which reports on every source together once the run is
// recorded.
func (s *scheduler) startBackup(cfg *config.Config, c candidate) string {
	// After the comparison, which needs no storage: a backup that has to reach
	// it waits for the network or the drive rather than failing for want of
	// one. Not a refusal either — an outage is not the source's trouble.
	if ok, why := reachable(cfg, c.src.Repo); !ok {
		return why
	}

	var msg string
	if c.short {
		log.Printf("scheduler: backing up %s to %s beside the others, as it is soon done (%s)", c.src.Name, c.src.Repo, c.reason)
		msg = s.app.queueCopy(c.src.ID, c.src.Repo, true)
	} else {
		log.Printf("scheduler: backing up %s to %s (%s)", c.src.Name, c.src.Repo, c.reason)
		msg = s.app.startCopy(c.src.ID, c.src.Repo)
	}
	if refusedBackup(c.src, msg) {
		// A refusal records no run, so the dashboard would stay green while
		// nothing was being backed up. The heartbeat reports it once it has
		// lasted, rather than on the first refusal of a passing condition.
		log.Printf("scheduler: %s refused: %s", c.src.Name, msg)
		beat.noteRefusal(c.place(), msg)
		return msg
	}
	beat.accepted(c.place())
	// The source was just walked, so anything new behind a link is worth
	// noticing now rather than in half an hour.
	go refreshCoverage(s.app, false)
	return ""
}

// refusedBackup reports whether startCopy's answer means that the source is not
// going to be backed up to the storage src is for. "Already running" or "already
// waiting" is not that: a click on Back up during the unchanged walk above got
// there first, and the source is being backed up either way — so it is neither
// reported nor backed off, which would hold the source for half an hour once that
// run ended. Asked of the runner rather than read from the message's wording.
func refusedBackup(src config.Source, msg string) bool {
	return msg != "" && !runner.holdsIn("backup", src.ID, src.Repo)
}

func emitSchedule(st ScheduleStatus) {
	if app := application.Get(); app != nil {
		app.Event.Emit("schedule", st)
	}
}

// ScheduleStatus is bound into the frontend.
func (a *App) ScheduleStatus() ScheduleStatus {
	sched.mu.Lock()
	defer sched.mu.Unlock()
	return sched.status
}

// SetSchedulePaused stops or resumes scheduled runs.
func (a *App) SetSchedulePaused(paused bool) string {
	if err := a.updateCfg(func(cfg *config.Config) error {
		cfg.Settings.SchedulePaused = paused
		return nil
	}); err != nil {
		return err.Error()
	}
	sched.setPaused(paused)
	sched.kick()
	return ""
}

// SetSourceSchedule sets one source's schedule: an interval ("15m", "2h"), a
// time of day ("04:00"), "manual", or "" to go back to whatever its category
// says.
//
// "" used to mean manual, stored as "manual", so once a row had been changed
// there was no way back to inheriting the category's schedule short of
// editing config.json. Manual is asked for by name now, and "" means what it
// means everywhere else in the config.
func (a *App) SetSourceSchedule(sourceID, at string) string {
	at = strings.TrimSpace(strings.ToLower(at))
	if at != "" {
		if _, err := schedule.Parse(at); err != nil {
			return err.Error()
		}
	}
	err := a.updateCfg(func(cfg *config.Config) error {
		for i := range cfg.Sources {
			if cfg.Sources[i].ID != sourceID {
				continue
			}
			cfg.Sources[i].Schedule = at
			return nil
		}
		return config.ErrNoFolder
	})
	if err != nil {
		return err.Error()
	}
	sched.kick()
	return ""
}

// SetCategory changes a category's defaults: the schedule, priority and
// retention of every source in it that does not set its own.
//
// There was no way to do this but editing config.json, so the defaults every
// source starts from could not be seen or changed. when is as for
// SetSourceSchedule's, except that "" and "manual" both mean manual: a
// category has nothing to inherit from.
func (a *App) SetCategory(id, when, priority string, keep config.Retention) string {
	when = strings.TrimSpace(strings.ToLower(when))
	if when == config.ScheduleManual {
		when = ""
	}
	if _, err := schedule.Parse(when); err != nil {
		return err.Error()
	}
	p := config.Priority(priority)
	if !p.Valid() {
		return fmt.Sprintf("%q is not a priority; use critical, normal or bulk", priority)
	}
	// All zero would mean "keep everything" to restic but "use the
	// priority's default" to Resolve, which is what a source with no policy
	// gets. Saying which it will be is better than storing a value that
	// reads as one thing and does another.
	if keep.Daily < 0 || keep.Weekly < 0 || keep.Monthly < 0 {
		return "a number of backups to keep cannot be below 0"
	}
	if keep.IsZero() {
		return "keep at least one backup: set a daily, weekly or monthly count above 0"
	}
	err := a.updateCfg(func(cfg *config.Config) error {
		for i := range cfg.Categories {
			if cfg.Categories[i].ID == id {
				cfg.Categories[i].Schedule = when
			}
		}
		return ofCategory(id, p, keep)(cfg)
	})
	if err != nil {
		return err.Error()
	}
	sched.kick()
	return ""
}

// autoStartEnabled reads the registry rather than a config field.
//
// The registry is the truth: the user can remove the entry from Task Manager's
// Startup tab at any time, and a config flag claiming otherwise would be a
// setting that lies about the state of the machine.
func autoStartEnabled() bool {
	on, err := autostart.Enabled()
	return err == nil && on
}

// SetAutoStart registers or removes the sign-in entry.
func (a *App) SetAutoStart(on bool) string {
	if err := autostart.Set(on); err != nil {
		return err.Error()
	}
	sched.kick()
	return ""
}

// RunDueNow starts every due source immediately, ignoring the settle delay
// and the gaming throttle. It is the manual override for "I know it is due,
// just do it".
//
// Home offers it for every folder that isn't protected, which is more than the
// scheduler calls due: one that failed waits for its retry, one whose backups
// were deleted for its usual time, and one backed up only when asked for ever.
// The button said "nothing is due" about all three.
func (a *App) RunDueNow() string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	var last history.ByPlace
	var standings history.Standings
	if logf, err := history.Default(); err == nil {
		if m, err := logf.LastByPlace(history.ActionBackup); err == nil {
			last = m
		}
		if m, err := logf.Standings(); err == nil {
			standings = m
		}
	}

	// Every due source is queued, in run order. The button says "Back up 3 due"
	// and used to back up exactly one of them, because there was nowhere to put
	// the other two; with a queue there is, and the button can now mean what it
	// says.
	now, absent := time.Now(), storage.Absent(cfg)
	var queued int
	var firstErr string
	// SourcesInRunOrder already leaves out anything that cannot run — paused,
	// archived, or without paths.
	for _, src := range cfg.SourcesInRunOrder() {
		if foldersMissing(src.Paths) {
			continue
		}
		for _, in := range storage.AtHand(cfg, absent, src) {
			if d, _ := whenDue(cfg, in, last, now); !d.Due && standings.In(in.ID, in.Repo).Last.Worked() {
				continue
			}
			// Already running or waiting is not a failure here: the source is
			// going to be backed up either way. Asked of the queue, not read off
			// the refusal's wording.
			if runner.holdsIn("backup", in.ID, in.Repo) {
				continue
			}
			if msg := a.startCopy(in.ID, in.Repo); msg != "" {
				if firstErr == "" && refusedBackup(in, msg) {
					firstErr = msg
				}
				continue
			}
			queued++
		}
	}
	switch {
	case queued > 0:
		return ""
	case firstErr != "":
		return firstErr
	case len(cfg.AwaitingStorage()) > 0:
		return config.ErrNoStorage.Error() + ", so there is nowhere to back anything up to"
	case runner.busy():
		return "everything due is already running or queued"
	}
	if why := nowhere(cfg); why != "" {
		return why
	}
	return "nothing is due"
}

// comesByItself reports whether the schedule backs a source up without anyone
// asking: when it is next due, or as soon as there is somewhere to.
func comesByItself(src config.Source) bool {
	return src.Backupable() && src.Schedule != "" && !foldersMissing(src.Paths)
}

// foldersMissing reports that none of a source's folders exist on this disk.
// Any other error — a drive that is merely slow, access denied — is not
// "missing", and the backup is left to report it.
//
// It waits for an answer for as long as it takes. A page asks notThere.
func foldersMissing(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// windowWatchEvery is how often every repository's maintenance window is
// looked at between launches. Each look is an SSH login to the storage box
// per repository, so not every minute; an abandoned window is rare, and a
// quarter of an hour bounds how long one stays open.
const windowWatchEvery = 15 * time.Minute

// watchWindows closes any maintenance window left open with nobody holding
// it: at launch, then every windowWatchEvery.
//
// A prune or delete closes its window on every path out of the function, but
// not out of the process: a quit that gave up waiting, a crash, or the power
// going between Open and Close leaves the repository writable. So does a CLI
// prune that died. Looking only at launch left it so until the next one,
// which after a deliberate quit could be days — and at launch it closed a
// window a CLI prune running at that moment was using. The lease each window
// keeps (maintenance.Lease) says who holds it, so one that is held is left
// alone and one that is not can be closed at any time.
func watchWindows(a *App) {
	failing := map[string]string{}
	for {
		closeAbandonedWindows(a, failing)
		time.Sleep(windowWatchEvery)
	}
}

// closeAbandonedWindows looks at each repository's window once. failing is
// the last error seen for each, so that a storage box out of reach is logged
// when it starts and when it ends, not every quarter of an hour.
func closeAbandonedWindows(a *App, failing map[string]string) {
	cfg, err := a.cfg()
	if err != nil {
		return
	}
	for _, r := range cfg.Repos {
		if r.External {
			continue // opened with a login that may delete, so it has no window
		}
		w, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
		if err != nil || w.Direct || w.Validate() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		got, err := w.CloseAbandoned(ctx)
		cancel()
		switch {
		case err != nil && got.WasOpen:
			log.Printf("scheduler: %s's maintenance window was left open and could NOT be closed: %v", r.Name, err)
			notify("Backups can be deleted from this PC",
				fmt.Sprintf("“%s” is unlocked, which nothing on this PC is using, and locking it failed: %v. "+
					"Spareshelf tries again in %d minutes.", r.Name, err, int(windowWatchEvery.Minutes())))
		case err != nil:
			if failing[r.Name] != err.Error() {
				log.Printf("scheduler: could not tell whether %s's maintenance window is open: %v", r.Name, err)
			}
			failing[r.Name] = err.Error()
			continue
		case got.Closed:
			// By a run here that was cut off, or by another PC that uses the same key: which
			// one, this PC can't tell.
			log.Printf("scheduler: closed %s's maintenance window, open with nobody on this PC holding it", r.Name)
			notify("Your backups are locked again",
				fmt.Sprintf("“%s” was unlocked, so that old backups could be deleted, and nothing on this PC was using that. "+
					"It is locked again now, so nothing on this PC can delete what is in it.", r.Name))
		case got.HeldBy != nil && got.HeldBy.ByHand:
			if failing[r.Name] != "by hand" {
				log.Printf("scheduler: %s: %v; left open until it is closed by hand", r.Name, maintenance.HeldError{Lease: *got.HeldBy})
			}
			failing[r.Name] = "by hand"
			continue
		}
		if failing[r.Name] != "" {
			log.Printf("scheduler: %s's maintenance window can be looked at again", r.Name)
			delete(failing, r.Name)
		}
	}
}
