package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/storage"
)

// The heartbeat tells a dead-man's-switch monitor (healthchecks.io) whether
// backups are healthy, and — by arriving at all — that Spareshelf is running.
//
// It used to ping per run: /start as a scheduled backup began, then success or
// failure as it ended, each from its own goroutine. That produced alerts about
// a machine that was fine, four ways:
//
//   - Start and success were fired 20 ms apart on separate connections, so the
//     success often landed first. The monitor then sat in "started" with
//     nothing to close it, and went down once its grace time ran out.
//   - Any backup longer than the grace time went down while still uploading.
//   - A cancelled run sent /start and never anything after it.
//   - One check is shared by every source, so source A failing and source B
//     succeeding a minute later flipped it down and up again; and a ping lost
//     to the network still being down after wake was never sent again.
//
// It now reports state rather than events. Each report is the verdict on every
// scheduled source together, sent by one goroutine — so reports cannot overtake
// one another — retried with backoff, and repeated on a timer while the
// application runs. No /start is ever sent, so nothing can be left open.
//
// What it still alerts on, which is the point of having it: no ping at all (the
// application or the machine is not running), a source failing repeatedly, a
// source refused for an hour, a source overdue for its schedule, and a PC that
// was never given anywhere to put its backups.

// heartbeatEvery is how often state is re-sent with nothing new to say. Set
// the monitor's period well above this — a day — so only real absence alerts.
const heartbeatEvery = 30 * time.Minute

// The retry backoff for a report that did not arrive. It spans the half hour or
// so a network can take to come back after wake, and is abandoned early when a
// newer report is wanted.
var heartbeatBackoff = []time.Duration{15 * time.Second, time.Minute, 3 * time.Minute, 10 * time.Minute, 20 * time.Minute}

// Tolerances, chosen so a blip does not page anyone.
const (
	// failStreak is how many failed runs in a row make a source failing. The
	// scheduler retries a failure after half an hour, and one failure from a
	// link that was down for a minute is not worth an email.
	failStreak = 2
	// refusedFor is how long a source may be refused before it is reported.
	refusedFor = time.Hour
	// warmUp holds back "overdue" after launch or a resume, so a machine that
	// was off for a week gets its catch-up runs before the monitor is told
	// anything is late. It is not told that all is well either. On a PC that is
	// never on for as long as this, all was well for ever.
	warmUp = 2 * time.Hour
	// patience is how many days a backup that is under way, or waits for its turn, may take
	// to get done. Until then it is only said that there is none yet, or how old the last one
	// is. A first upload can take a fortnight of evenings, but some never get there: each
	// time the PC goes off they were not done, and nobody was ever told.
	patience = 14 * 24 * time.Hour
	// catchUp is how long a copy in a second storage may take to be made good once it is behind
	// and the storage is there. A drive that lay in a drawer for as long as it may was an alarm
	// as soon as somebody plugged it in, for each folder that waited for its turn.
	catchUp = 24 * time.Hour
	// leftOutFor is for how long every backup has to leave something out before that is worth
	// a word. A document that is open today is in tomorrow's. A program's own file that it
	// has open whenever the PC is on is in none.
	leftOutFor = 3 * 24 * time.Hour
)

type heartbeat struct {
	app     *App
	started time.Time
	pokeC   chan struct{}

	mu      sync.Mutex
	refused map[history.Place]refusal // when a backup was first refused, and why
	last    heartbeatStatus

	// notified is the set of problems already raised as a notification, by
	// problem.id, so each is raised once. It is kept on disk (statePath), so a
	// restart neither raises them again nor, during warm-up, forgets them.
	notified  map[string]bool
	statePath string
	// waited is how long each problem that waits out the warm-up has been known
	// with this PC on, and counted is until when. It adds up over restarts, for
	// somebody who has their PC on for an hour at a time to hear of it as well.
	waited  map[string]time.Duration
	counted time.Time
	// since is when each problem that there is was first known, by the clock.
	since map[string]time.Time

	// without is what it means that the settings could not be read the last time, or "". Only
	// the loop uses it, and told: the problems that Home was last read again for.
	without string
	told    []string
}

// problem is one source's trouble: id says which source and what kind, so a
// change of kind is news, and text is the sentence shown.
type problem struct {
	id, text string
	// outside is what the monitor is told of it. That is a service somewhere else, which
	// keeps it and mails it. It gets the names that folders and storage were given and what
	// kind of trouble there is, and no path, no other person's name and no error's own words.
	outside string
	// waits is lateness that may be about to be caught up, which nobody is alerted to yet.
	waits bool
	// mild is what is worth a word in the tray and in the report, and is no alarm; aloud that
	// it is worth one notification all the same.
	mild, aloud bool
}

// heartbeatStatus is the last report and whether it arrived, for the log and
// the interface.
type heartbeatStatus struct {
	At      time.Time
	Result  health.Result
	Message string
	Err     string
}

var beat = &heartbeat{pokeC: make(chan struct{}, 1)}

func (h *heartbeat) start(a *App) {
	h.app = a
	h.started = time.Now()
	if at, err := home.Local("heartbeat.json"); err == nil {
		h.statePath = at
		h.loadRaised()
	}
	go h.loop()
	h.poke()
}

// heartbeatFile is what survives a restart: the problems already raised, how
// long the others have waited, and since when each is known.
type heartbeatFile struct {
	Raised []string                 `json:"raised"`
	Waited map[string]time.Duration `json:"waited,omitempty"`
	Since  map[string]time.Time     `json:"since,omitempty"`
}

func (h *heartbeat) loadRaised() {
	b, err := os.ReadFile(h.statePath)
	if err != nil {
		return
	}
	var f heartbeatFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	h.mu.Lock()
	h.notified = map[string]bool{}
	for _, id := range f.Raised {
		h.notified[id] = true
	}
	h.waited, h.since = f.Waited, f.Since
	h.mu.Unlock()
}

func (h *heartbeat) saveRaised(ids map[string]bool, waited map[string]time.Duration, since map[string]time.Time) {
	if h.statePath == "" {
		return
	}
	f := heartbeatFile{Raised: []string{}, Waited: waited, Since: since}
	for id := range ids {
		f.Raised = append(f.Raised, id)
	}
	sort.Strings(f.Raised)
	b, _ := json.Marshal(f)
	tmp := h.statePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		if err := os.Rename(tmp, h.statePath); err != nil {
			log.Printf("heartbeat: could not save raised problems: %v", err)
		}
	}
}

// poke asks for a report soon. It never blocks; pokes that arrive while one is
// pending are the same request.
func (h *heartbeat) poke() {
	select {
	case h.pokeC <- struct{}{}:
	default:
	}
}

// noteRefusal records that a scheduled backup could not start. Only the first
// refusal's time is kept, so "refused for an hour" means continuously.
func (h *heartbeat) noteRefusal(at history.Place, why string) {
	h.mu.Lock()
	if h.refused == nil {
		h.refused = map[history.Place]refusal{}
	}
	if r, ok := h.refused[at]; ok {
		r.why = why
		h.refused[at] = r
	} else {
		h.refused[at] = refusal{at: time.Now(), why: why}
	}
	h.mu.Unlock()
	h.poke()
}

// accepted is called when a backup is accepted onto the queue, whoever asked:
// a source that is running or waiting its turn is no longer being refused, and
// an upload that takes hours must not be reported as "not able to start".
func (h *heartbeat) accepted(at history.Place) {
	h.mu.Lock()
	_, was := h.refused[at]
	delete(h.refused, at)
	h.mu.Unlock()
	if was {
		h.poke()
	}
}

// ran is called whenever a backup run is recorded, whoever started it.
func (h *heartbeat) ran(at history.Place) {
	h.mu.Lock()
	delete(h.refused, at)
	h.mu.Unlock()
	h.poke()
}

func (h *heartbeat) loop() {
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-h.pokeC:
		case <-t.C:
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("heartbeat: recovered from %v", r)
				}
			}()
			h.report()
		}()
	}
}

// report assesses and sends, retrying until it arrives, the backoff runs out,
// or a poke asks for a fresher report — which is then assessed and sent in its
// place, since an older verdict is no longer worth delivering.
//
// The verdict is shown in the tray, and a new problem raised as a Windows
// notification, whether or not a monitor is configured: the monitor is for
// when nobody is at the machine, the tray for when somebody is.
func (h *heartbeat) report() {
	for attempt := 0; ; attempt++ {
		st, sent := h.once()
		if !sent || st.Err == "" {
			return
		}
		log.Printf("heartbeat: %s (attempt %d)", st.Err, attempt+1)
		if attempt >= len(heartbeatBackoff) {
			return
		}
		select {
		case <-time.After(heartbeatBackoff[attempt]):
		case <-h.pokeC:
			// Newer state; the next attempt assesses it.
		}
	}
}

// once assesses, updates the tray and notifications, and sends one ping. sent
// is false when there was no monitor to send to, or nothing to tell it yet.
func (h *heartbeat) once() (st heartbeatStatus, sent bool) {
	cfg, err := h.settings()
	if err != nil {
		// Without them there is no monitor to tell either, which hears nothing
		// and raises the alarm by itself.
		if why := noSettings(err); h.without != why {
			h.without = why
			log.Printf("heartbeat: %s: %v", why, err)
			h.told = []string{settingsID}
			dashboardCache.invalidate()
			dashboardCache.tell()
		}
		trayStatus.setHealth(false, h.without)
		h.announce([]problem{{id: settingsID, text: capital(h.without) + ". Home says what to do"}})
		time.AfterFunc(time.Minute, h.poke)
		return heartbeatStatus{}, false
	}
	h.without = ""
	res, msg, problems := h.assessNow(cfg)
	trayStatus.setHealth(trayVerdict(cfg, res, problems))
	h.announce(problems)
	// Something can turn bad while nothing happens at all, such as a backup that never comes.
	// Home says the same as the tray, also where it has been open since yesterday.
	ids := make([]string, 0, len(problems))
	for _, p := range problems {
		ids = append(ids, p.id)
	}
	if slices.Sort(ids); !slices.Equal(ids, h.told) {
		if slices.Contains(h.told, settingsID) {
			dashboardCache.invalidate() // it says that they can't be read
			dashboardCache.tell()
		}
		h.told = ids
		dashboardCache.renew()
	}

	url := strings.TrimSpace(cfg.Settings.HealthchecksURL)
	if url == "" || res == health.Wait {
		return heartbeatStatus{}, false
	}
	err = health.Ping(context.Background(), url, res, msg)
	st = heartbeatStatus{At: time.Now(), Result: res, Message: msg}
	if err != nil {
		st.Err = err.Error()
	}
	h.mu.Lock()
	prev := h.last
	h.last = st
	h.mu.Unlock()
	if err == nil && (prev.Err != "" || prev.Result != res || prev.At.IsZero()) {
		log.Printf("heartbeat: reported %s — %s", resultName(res), firstLine(msg))
	}
	return st, true
}

// settings reads the settings, with a little patience: see readAgain.
func (h *heartbeat) settings() (cfg *config.Config, err error) {
	for try := range 3 {
		if try > 0 {
			time.Sleep(readAgain)
		}
		if cfg, err = h.app.cfg(); err == nil {
			break
		}
	}
	return cfg, err
}

// noSettings is what it means that the settings can't be read, in one line. The error has
// the rest, which is for Home.
func noSettings(err error) string {
	if _, ok := errors.AsType[*config.NewerError](err); ok {
		return "nothing is backed up, because the settings are from a newer Spareshelf"
	}
	return "nothing is backed up, because the settings can't be read"
}

// trayVerdict is the verdict as the tray shows it.
//
// The notification and the monitor wait out the warm-up before they mention
// lateness or storage, so nobody is alerted about a PC that is catching up, or
// that they are in the middle of setting up. The tray does not wait: "backups
// healthy" is not so even then. Where nothing is wrong, the summary is what there
// is to know all the same, if anything.
func trayVerdict(cfg *config.Config, res health.Result, problems []problem) (healthy bool, summary string) {
	if why := nowhere(cfg); why != "" {
		return false, why
	}
	var own, elsewhere, notes []string
	for _, p := range problems {
		switch {
		case p.mild:
			notes = append(notes, p.text)
		case slices.ContainsFunc(graveIDs, func(id string) bool { return strings.HasPrefix(p.id, id) }):
			return false, p.text // whatever the sources are doing
		case strings.HasPrefix(p.id, behindID):
			elsewhere = append(elsewhere, p.text)
		default:
			own = append(own, p.text)
		}
	}
	switch {
	case len(own) == 0 && len(elsewhere) > 0:
		return false, elsewhere[0] // every source has a good backup, though not in all of its storages
	case res == health.Wait && len(own) == 1:
		return false, own[0]
	case res == health.Wait:
		return false, fmt.Sprintf("%d folders are behind schedule", len(own))
	case res != health.Success:
		return false, healthSummary(len(own))
	case len(notes) > 1:
		return true, fmt.Sprintf("%s (and %d more)", notes[0], len(notes)-1)
	}
	return true, strings.Join(notes, "")
}

// awakeSince is the later of launch and the last resume.
func (h *heartbeat) awakeSince() time.Time {
	if r := wake.resumedAt(); r.After(h.started) {
		return r
	}
	return h.started
}

// announce raises a notification for each problem that was not there at the
// previous verdict — once, not every half hour for as long as it lasts.
func (h *heartbeat) announce(problems []problem) {
	awake, at := h.awakeSince(), time.Now()
	h.mu.Lock()
	seen, before, first := h.notified, h.waited, h.since
	if h.counted.After(awake) {
		awake = h.counted
	}
	now, waited, since := map[string]bool{}, map[string]time.Duration{}, map[string]time.Time{}
	// While the history or the settings can't be read, nothing is known of any other problem.
	// They stay as they were, or each of them would be news again right after.
	blind := slices.ContainsFunc(problems, func(p problem) bool { return p.id == unreadableID || p.id == settingsID })
	if blind {
		maps.Copy(now, seen)
		maps.Copy(waited, before)
		maps.Copy(since, first)
	}
	var fresh []string
	alarms := 0
	for _, p := range problems {
		if since[p.id] = first[p.id]; since[p.id].IsZero() || since[p.id].After(at) {
			since[p.id] = at.Round(0)
		}
		switch {
		case p.waits:
			waited[p.id] = before[p.id] + at.Round(0).Sub(awake.Round(0))
			continue
		case p.mild && !p.aloud:
			// Something is being done about it, so it doesn't wait on. How long it had
			// waited is kept, for a backup that is cut off every evening.
			if was, ok := before[p.id]; ok {
				waited[p.id] = was
			}
			// Nor is it news again when that comes to nothing. A backup that was tried every half
			// hour raised its alarm each time.
			if seen[p.id] {
				now[p.id] = true
			}
			continue
		}
		now[p.id] = true
		if !seen[p.id] {
			fresh = append(fresh, p.text)
			if !p.mild {
				alarms++
			}
		}
	}
	changed := len(now) != len(seen) || len(fresh) > 0 || !maps.Equal(waited, before) || !maps.EqualFunc(since, first, time.Time.Equal)
	h.notified, h.waited, h.since = now, waited, since
	if !blind {
		h.counted = at
	}
	h.mu.Unlock()
	if changed {
		h.saveRaised(now, waited, since)
	}

	if len(fresh) == 0 {
		return
	}
	title := "Backup problem"
	switch {
	case alarms == 0:
		title = "Worth a look"
	case len(fresh) > 1:
		title = fmt.Sprintf("%d backup problems", len(fresh))
	}
	body := strings.Join(fresh, "\n")
	if len(fresh) > 3 {
		body = strings.Join(fresh[:3], "\n") + fmt.Sprintf("\n…and %d more — see Spareshelf", len(fresh)-3)
	}
	raise(title, body)
}

// raise is notify, replaceable in tests so they do not pop real toasts.
var raise = notify

// readAgain is how long there is between two tries to read the history. A virus scanner or
// another backup program can have the file open, and is done with it in a moment.
var readAgain = 2 * time.Second

// whatRan is every run there was, newest first, and the storage that something was found
// wrong with.
func whatRan(cfg *config.Config) (runs []history.Run, broken []DamagedStorage, err error) {
	for try := range 3 {
		if try > 0 {
			time.Sleep(readAgain)
		}
		var logf *history.Log
		if logf, err = history.Default(); err != nil {
			continue
		}
		if runs, err = logf.Recent(0); err != nil {
			continue
		}
		if broken, err = damaged(cfg); err == nil {
			return runs, broken, nil
		}
	}
	return nil, nil, err
}

func (h *heartbeat) assessNow(cfg *config.Config) (health.Result, string, []problem) {
	runs, broken, err := whatRan(cfg)
	if err != nil {
		const says = "The history of your backups could not be read, so Spareshelf can't tell how they stand"
		return health.Fail, says, []problem{{id: unreadableID, text: says + ": " + err.Error(), outside: says}}
	}
	now := time.Now()
	in := healthInput{
		damaged:   broken,
		now:       now,
		paused:    cfg.Settings.SchedulePaused,
		refused:   map[history.Place]refusal{},
		raised:    map[string]bool{},
		since:     map[string]time.Time{},
		running:   map[history.Place]bool{},
		unread:    map[history.Place]bool{},
		absent:    map[string]bool{},
		unplugged: storage.Absent(cfg),
		silent:    silent(cfg),
		unplaced:  map[string]bool{},
		lost:      lost(cfg),
		stopped:   map[string]StoppedStorage{},
		archives:  lostArchives(cfg),
		orphaned:  map[string]string{},
		full:      map[string]string{},
		waiting:   sched.waits(),
	}
	for _, r := range cfg.Repos {
		in.full[r.Name] = runner.inTheWay(wayTo(cfg, r))
	}
	for _, s := range stoppedStorage(cfg, in.archives) {
		in.stopped[s.Name] = s
	}
	if in.unchecked, err = unchecked(cfg, now); err != nil {
		log.Printf("heartbeat: whether all storage has been checked: %v", err)
	}
	h.mu.Lock()
	for k, v := range h.refused {
		in.refused[k] = v
	}
	for k := range h.notified {
		in.raised[k] = true
	}
	for k, d := range h.waited {
		if d >= warmUp {
			in.raised[k] = true
		}
	}
	maps.Copy(in.since, h.since)
	h.mu.Unlock()
	taken := map[string]bool{}
	for _, l := range in.lost {
		taken[l.Name] = true
	}

	var sources []config.Source
	for _, raw := range cfg.Sources {
		s := cfg.Resolve(raw)
		// An unscheduled source is never run by the scheduler, so it cannot
		// be late. Neither can one that is paused or archived — by its own
		// state, not by whether a backup of it could run: one that has nowhere
		// to go is in no backup, and was reported as healthy for it.
		if s.Schedule == "" || !s.Backupable() {
			if !s.Archived {
				in.idle = append(in.idle, s)
			}
			continue
		}
		// It stands by what it has in the storage that is left. Going by the first alone,
		// nobody heard of a folder any more once that was taken back, however long the other
		// failed; and where it was not the first, nothing was ever well again.
		all := s.Storages()
		switch left := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return taken[name] }); {
		case len(all) == 0:
			in.unplaced[s.ID] = true
		case len(left) == 0:
			in.orphaned[s.ID] = s.Repo
		default:
			s.Repo, s.Also = left[0], left[1:]
		}
		// One whose folders are all gone is not run either — but that is
		// the unplugged drive the monitor exists to notice, so it is kept.
		if foldersMissing(s.Paths) {
			in.absent[s.ID] = true
		}
		for _, repo := range s.Storages() {
			if runner.holdsIn("backup", s.ID, repo) {
				in.running[history.Place{Source: s.ID, Repo: repo}] = true
			}
			if unread(cfg, repo) {
				in.unread[history.Place{Source: s.ID, Repo: repo}], in.unread[history.Place{Source: s.ID}] = true, true
			}
		}
		sources = append(sources, s)
	}
	// "Up" counts from the later of launch and the last resume, so a machine
	// that slept for a week gets its catch-up runs before anything is late.
	in.uptime = now.Round(0).Sub(h.awakeSince().Round(0))
	return assessHealth(sources, runs, in)
}

// healthInput is everything besides the sources and their runs that the
// verdict depends on.
type healthInput struct {
	now    time.Time
	uptime time.Duration // since launch or the last resume
	paused bool
	// refused is the backups refused at start, and since when.
	refused map[history.Place]refusal
	// raised is the problems already reported, or that have waited for long
	// enough. During warm-up only new lateness is held back; one already
	// reported stays reported, so a restart or a resume does not send "up" and
	// then "down" again.
	raised map[string]bool
	// since is when each problem was first known, by its id.
	since map[string]time.Time
	// running is the backups that run or wait in the queue. Nobody is alerted
	// to them while they are getting there — a first upload can take days —
	// though it is said that there is none yet. See patience.
	running map[history.Place]bool
	// unread is where nobody has looked yet, on this PC, whether a source has a backup there.
	// Without a storage it is that of a source with any such place.
	unread map[history.Place]bool
	// absent is the sources none of whose folders exist.
	absent map[string]bool
	// unplugged is the storage on a drive that is not there now, and that drive, and silent
	// the storage in the network that gave no answer when it was last needed.
	unplugged map[string]string
	silent    map[string]bool
	// unplaced is the sources there is no storage for.
	unplaced map[string]bool
	// lost is the storage that its owner has taken back, and orphaned the sources that
	// went there and nowhere else, with its name.
	lost     []LostStorage
	orphaned map[string]string
	// idle is the sources that the scheduler leaves alone, which are never late, and archives
	// those whose archive is gone.
	idle     []config.Source
	archives []LostArchive
	// stopped is the storage whose owner lets nothing more into it, by its name.
	stopped map[string]StoppedStorage
	// full is the storage that no backup could start to now, and what it would wait for. A
	// source that was never backed up there goes as soon as one is done, and is not late
	// until then either. waiting is the backups that are due, and do wait for that.
	full    map[string]string
	waiting map[history.Place]bool
	// damaged is the storage that something was found wrong with. What is there may
	// be lost however new it is, so sources that all went well do not make up for it.
	damaged []DamagedStorage
	// unchecked is the storage that no check has got through for weeks.
	unchecked []UncheckedStorage
}

// These are the problems that are not a source's own. The name of the storage
// follows on all but the first three, and on behindID after the kind of trouble. On archiveID
// it is the source.
const (
	settingsID   = "settings:unreadable"
	unreadableID = "history:unreadable"

	noStorageID = "storage:none"
	damagedID   = "storage damaged:"
	uncheckedID = "storage unchecked:"
	lostID      = "storage taken back:"
	stoppedID   = "storage stopped:"
	behindID    = "storage behind:"
	goneID      = "backups gone:"
	newestID    = "newest backups gone:"
	archiveID   = "archive gone:"
)

// graveIDs is those that the tray names whatever else there is.
var graveIDs = []string{unreadableID, damagedID, lostID, stoppedID, goneID, archiveID}

// tally is how the backups went of one source to one of the storages it goes to.
type tally struct {
	src    config.Source // as it is for that storage
	only   bool          // it goes to no other
	last   history.Run   // newest run that was not cancelled
	good   time.Time     // when the newest that protects it began
	went   history.Run   // the last deletion that got to any which are newer than that
	streak int           // failed runs in a row, newest first
	broken bool          // streak ended
	// whole is the newest run that stored every one of the source's
	// paths; a newer run with paths missing is an unplugged drive.
	whole time.Time
	// missingFrom is the oldest of the newest runs in a row that had
	// paths missing: how long they have been gone, when no run before
	// them was whole.
	missingFrom   time.Time
	missingBroken bool
	// leftFrom and leftTo are the oldest and the newest of the newest backups in a row that
	// had files in them which could not be read.
	leftFrom, leftTo time.Time
	leftBroken       bool
	// silent is that the last try found no way to the storage, which is no run of its own.
	// Nor is reopened: that its owner turned the last one away, and has let it in again since.
	silent, reopened bool
}

// add counts a run, given newest first. deletion is what got to its backup, if anything did.
// Apart from that there is none, it says as much of the source as ever.
func (t *tally) add(r, deletion history.Run) {
	if t.last.Started.IsZero() {
		t.last = r
	}
	switch {
	case !t.good.IsZero() || !r.Worked():
	case deletion.Started.IsZero():
		t.good = r.Started
	case deletion.Started.After(t.went.Started):
		t.went = deletion
	}
	if t.whole.IsZero() && len(r.Missing) == 0 && r.Worked() {
		t.whole = r.Started
	}
	if !t.missingBroken {
		if len(r.Missing) > 0 {
			t.missingFrom = r.Started
		} else {
			t.missingBroken = true
		}
	}
	if !t.leftBroken && r.Worked() {
		// Folders that are not on disk count among what could not be read, and are missing
		// besides. Of a great many only so many are written down.
		if n := len(r.Missing); r.ErrorCount > n && n < history.MostMissing {
			t.leftFrom, t.leftTo = r.Started, later(t.leftTo, r.Started)
		} else {
			t.leftBroken = true
		}
	}
	if !t.broken {
		if r.Outcome == history.OutcomeFailed {
			t.streak++
		} else {
			t.broken = true
		}
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// goneKind is the trouble that all backups of a source are gone from a storage, and that this
// PC did not delete them. It is said of all the sources at once that it is so with there.
const goneKind = "gone"

// trouble is what is wrong with a backup, or nothing if it has no kind.
type trouble struct {
	kind, text string
	outside    string // where that is not text: see problem
	// late is trouble that waits out the warm-up unless it was reported before it.
	late bool
	// patience is for how long it may be known before it is an alarm. Until then it is only
	// worth a word, unless there was an alarm about it before. first is that this makes no
	// difference: nothing was ever stored, and now something is on its way.
	patience time.Duration
	first    bool
	// note is that it never is an alarm, and is worth one notification all the same. quiet is
	// that it is not worth that either.
	note, quiet bool
}

// trouble is what the monitor has against the backups in t. beside is that the source
// has a good one in other storage. Then it is said of the backups in this one alone.
func (t *tally) trouble(in healthInput, beside bool) trouble {
	s, now := t.src, in.now
	at := history.Place{Source: s.ID, Repo: s.Repo}
	what := s.Name
	if beside {
		what = s.Name + "'s backup to “" + s.Repo + "”"
	}
	// Whatever is stored there already, nothing comes after it. That is said of the storage.
	if in.stopped[s.Repo].Name != "" {
		return trouble{kind: "stopped"}
	}
	if r, ok := in.refused[at]; ok && now.Sub(r.at) >= refusedFor {
		text := what + " has not been able to start for " + roughly(now.Sub(r.at))
		return trouble{kind: "refused", text: text + ": " + r.why, outside: text}
	}
	if t.streak >= failStreak {
		text := fmt.Sprintf("%s failed %d times in a row, last at %s", what, t.streak, t.last.Started.Format("Mon 15:04"))
		return trouble{kind: "failing", text: text + ": " + t.last.ErrorMessage, outside: text}
	}
	w, last := t.late(in, beside)
	if w.kind == goneKind {
		return w // that a new one is being made does not say where the others are
	}
	running := in.running[at]
	if !beside { // in whichever storage it is
		for p := range in.running {
			running = running || p.Source == s.ID
		}
	}
	// One that failed is tried again within the hour, and one that was turned away at once.
	again := t.reopened || t.last.Outcome == history.OutcomeFailed && now.Sub(t.last.Started.Add(t.last.Duration)) < refusedFor
	if w.kind == "" || !running && !again {
		return w
	}
	// It may be about to be put right. It was passed over for as long as the backup ran, so
	// a folder whose first one never got done before the PC went off was healthy for ever.
	w.patience, w.first = max(w.patience, patience), t.good.IsZero()
	if !running {
		return w
	}
	to, there := "", ""
	if beside {
		to, there = " to “"+s.Repo+"”", " there"
	}
	w.outside = ""
	if last.IsZero() {
		w.text = s.Name + " is being backed up" + to + ", and has no complete backup" + there + " yet"
	} else {
		w.text = s.Name + " is being backed up" + to + ", and its last complete backup" + there + " is " + roughly(now.Sub(last)) + " old"
	}
	return w
}

// late is that the newest backup in t is older than its schedule allows, or that there is
// none, and when the last complete one was made.
//
// With a good one in other storage, that of storage which is not there now may be older. A
// drive may be in a drawer for a month (see report.Drawer), and a NAS is out of reach for as
// long as somebody has their laptop with them: see report.Away.
func (t *tally) late(in healthInput, beside bool) (w trouble, last time.Time) {
	s, now := t.src, in.now
	look, to, where := history.Place{Source: s.ID}, "", "its storage"
	if beside {
		look, to, where = history.Place{Source: s.ID, Repo: s.Repo}, " to “"+s.Repo+"”", "that"
	}
	// Why nothing can get there now.
	drive, silent := in.unplugged[s.Repo], in.silent[s.Repo] || t.silent
	why, outside, grace := "", "", time.Duration(0)
	switch {
	case !beside && !t.only: // that is not why there is no newer one in the others
	case drive != "":
		why, outside, grace = ": "+drive+" is not plugged in", ": the drive with “"+s.Repo+"” is not plugged in", report.Drawer
	case silent:
		why, grace = ": “"+s.Repo+"” gives no answer", report.Away
		outside = why
	}
	stale := func(text string) trouble {
		return trouble{kind: "stale", late: true, text: text + why, outside: text + outside}
	}

	// Folders that are not on disk: some of them, as the newest run
	// recorded, or all of them, which the scheduler does not even try.
	gone, what := t.last.Missing, "Some of "+s.Name
	if in.absent[s.ID] {
		gone, what = s.Paths, s.Name
	}
	since := t.whole
	if since.IsZero() {
		since = t.missingFrom
	}
	never := t.last.Started.IsZero()
	switch {
	case t.good.IsZero() && !t.went.Found.IsZero() && t.went.Repo == s.Repo: // and not where it went before
		return trouble{kind: goneKind}, last
	// That is so for every one of its storages, and said of the source. What is old in one of
	// them is so whatever the last backup there was without.
	case !beside && len(gone) > 0 && !since.IsZero(), beside && in.absent[s.ID] && !(never && in.unread[look]):
		if !beside && schedule.Overdue(s.Schedule, since, now) {
			ago := roughly(now.Sub(since))
			return trouble{kind: "missing", late: true,
				text:    fmt.Sprintf("%s: %s not on disk for %s, so not backed up", s.Name, someOf(gone), ago),
				outside: what + " has not been on this PC for " + ago + ", so it is not backed up",
			}, t.whole
		}
	// It has its turn as soon as one of the others is done.
	case never && in.full[s.Repo] != "" && drive == "" && !silent && !in.paused && !in.absent[s.ID]:
		return trouble{kind: "stale", late: true, patience: patience, first: true,
			text: s.Name + " has not been backed up" + to + " yet, and waits for " + in.full[s.Repo] + " to finish"}, last
	case beside && drive != "" && t.good.IsZero(), beside && !t.good.IsZero() && now.Sub(t.good) <= grace:
	case never && in.unread[look]:
		w = trouble{kind: "unread", late: true, text: "It is not known whether " + s.Name + " has been backed up" + to +
			", because Spareshelf could not look into " + where + " yet"}
	case never:
		w = stale(s.Name + " has never been backed up" + to)
	case t.good.IsZero() && !t.went.Started.IsZero():
		// Whoever deleted them knows, or moved the storage, and it has its turn as always.
		in, there := "", ""
		if beside {
			in, there = " in “"+s.Repo+"”", " there"
		}
		happened := "its backups" + there + " were deleted"
		if t.went.LeftBehind {
			happened = "“" + t.went.Repo + "” moved without its older ones"
		}
		w = stale(fmt.Sprintf("%s has had no backup%s for %s, since %s", s.Name, in, roughly(now.Sub(t.went.Started)), happened))
		w.kind, w.quiet = "deleted", !schedule.Overdue(s.Schedule, t.went.Started, now)
	case t.good.IsZero():
		w = stale(s.Name + " has never been backed up" + to + " successfully")
	// Late by the same rule as the dashboard's and the Sources screen's
	// "overdue", which follows the source's own schedule. Newer ones may have been deleted
	// since, and it is not late for that.
	case schedule.Overdue(s.Schedule, later(t.good, t.went.Started), now):
		if others := in.full[s.Repo]; others != "" && why == "" && in.waiting[history.Place{Source: s.ID, Repo: s.Repo}] {
			why = ": it waits for " + others + " to finish"
			outside = why
		}
		w = stale(fmt.Sprintf("%s has not been backed up%s for %s", s.Name, to, roughly(now.Sub(t.good))))
	}
	switch {
	case beside && t.good.IsZero():
		w.patience = grace // which can't be counted from the last one
	case beside && drive == "" && !silent && w.late:
		w.patience = catchUp
	}
	return w, t.good
}

// assessHealth is the verdict on every scheduled source, as one report. runs
// are newest first, as history.Recent returns them.
//
// A source that goes to several storages is in trouble when none of its backups is
// good. Otherwise what is wrong with one of them is a matter of that storage, and is
// one problem for every source that it is wrong with there.
func assessHealth(sources []config.Source, runs []history.Run, in healthInput) (health.Result, string, []problem) {
	now, uptime, paused := in.now, in.uptime, in.paused

	// The backups of each source in each of its storages, and the same again with what
	// is in storage that it does not go to any more.
	by, besides := map[string][]*tally{}, map[string][]*tally{}
	for _, s := range slices.Concat(sources, in.idle) {
		each := s.Each()
		for _, one := range each {
			by[s.ID] = append(by[s.ID], &tally{src: one, only: len(each) == 1})
			besides[s.ID] = append(besides[s.ID], &tally{src: one, only: len(each) == 1})
		}
	}
	taken := map[string]bool{}
	for _, l := range in.lost {
		taken[l.Name] = true
	}
	deletionOf := history.TakenBy(runs)
	for _, r := range runs {
		if r.Action != history.ActionBackup || r.Outcome == history.OutcomeCancelled || r.Interrupted {
			continue
		}
		// However well it went, what it stored is deleted.
		if taken[r.Repo] {
			continue
		}
		// A run dated in the future was recorded while the clock was ahead;
		// taken as the newest it would hide every real run after it.
		if r.Started.After(now.Add(schedule.ClockSlack)) {
			continue
		}
		own := by[r.SourceID]
		if own == nil {
			continue // no longer on the list, or archived
		}
		// A failure that says only that the box could not be reached is
		// the network's state, not the source's: it neither counts towards
		// a failing streak nor ends one. Where the storage was stopped, that is
		// said with its owner's name, which can be anything. It is as little the
		// source's, and as it is now the settings know.
		if r.Outcome == history.OutcomeFailed && (r.Stopped || restic.Offline(r.ErrorMessage)) {
			for i, t := range own {
				if r.Repo == t.src.Repo && t.last.Started.IsZero() { // and there was nothing since
					t.silent, t.reopened = t.silent || !r.Stopped, t.reopened || r.Stopped
					besides[r.SourceID][i].silent, besides[r.SourceID][i].reopened = t.silent, t.reopened
				}
			}
			continue
		}
		// Nor is a failure in storage that the source does not go to any more: that
		// may be why it was moved. What went well there is what there is of it, until
		// it has a backup where it goes now. A run that does not say where it was can
		// have been anywhere.
		gone := r.Repo != "" && !slices.ContainsFunc(own, func(t *tally) bool { return t.src.Repo == r.Repo })
		if gone && r.Outcome == history.OutcomeFailed {
			continue
		}
		deletion, _ := deletionOf(r)
		for i, t := range own {
			here := r.Repo == "" || r.Repo == t.src.Repo
			if here {
				t.add(r, deletion)
			}
			if here || gone {
				besides[r.SourceID][i].add(r, deletion)
			}
		}
	}

	var problems []problem
	// say notes trouble about these sources, which is reported unless it is
	// lateness that waits out the warm-up. What is only worth a word is not
	// counted as trouble.
	var lines, notes []string
	troubled, noted := map[string]bool{}, map[string]bool{}
	// A word about something that can get worse has an ID of its own. Under the same one nobody
	// was told when it did: that the last copy of an archive was gone as well.
	apart := func(id string, w trouble) string {
		if w.note {
			id += ":note"
		}
		return id
	}
	say := func(id string, w trouble, about ...string) {
		p := problem{id: id, text: w.text, outside: cmp.Or(w.outside, w.text), aloud: w.note}
		known := in.since[id]
		if known.IsZero() || known.After(now) {
			known = now
		}
		of := troubled
		switch {
		case w.note, w.quiet, now.Sub(known) < w.patience && (w.first || !in.raised[id]):
			p.mild, of = true, noted
			notes = append(notes, p.outside)
		case w.late && uptime < warmUp && !in.raised[id]:
			p.waits = true
		default:
			lines = append(lines, p.outside)
		}
		problems = append(problems, p)
		if !p.waits {
			for _, source := range about {
				of[source] = true
			}
		}
	}
	// What is wrong with backups whose sources have a good one besides, by storage
	// and kind.
	type matter struct {
		trouble
		sources []string
	}
	behind := map[string]*matter{}
	// The sources that storage turned away since its owner stopped it, and how many
	// of those have no good backup besides.
	type stop struct {
		sources []string
		alone   int
	}
	shut := map[string]*stop{}
	well := func(t *tally) bool { return t.trouble(in, false).kind == "" }
	var newest time.Time
	for _, s := range sources {
		for _, t := range besides[s.ID] {
			newest = later(newest, t.good)
		}
		if in.unplaced[s.ID] || in.orphaned[s.ID] != "" {
			continue // said for all of them at once, below
		}
		all, fine := by[s.ID], slices.ContainsFunc(by[s.ID], well)
		if !fine {
			all = besides[s.ID]
			if slices.ContainsFunc(all, well) {
				continue // it was moved, and has what it had until its next backup
			}
		}
		var best *tally // of those that are all in trouble, the one with the newest backup
		for _, t := range all {
			switch w, repo := t.trouble(in, fine), t.src.Repo; {
			case w.kind == "stopped":
				at := shut[repo]
				if at == nil {
					at = &stop{}
					shut[repo] = at
				}
				at.sources = append(at.sources, s.ID)
				if !fine {
					at.alone++
				}
			case w.kind == goneKind: // said for all of them at once as well
			case !fine:
				if best == nil || t.good.After(best.good) {
					best = t
				}
			case w.kind != "":
				id := behindID + w.kind + ":" + repo
				m := behind[id]
				if m == nil {
					m = &matter{trouble: w}
					behind[id] = m
				} else if w.patience < m.patience { // which is the graver one
					m.trouble = w
				}
				m.sources = append(m.sources, s.ID)
			}
		}
		if best != nil {
			w := best.trouble(in, false)
			say(s.ID+":"+w.kind, w, s.ID)
		} else if since := leftOutSince(all); fine && !since.IsZero() {
			say(s.ID+":left out", trouble{note: true, text: fmt.Sprintf("Some files in %s have been left out of every backup since %s",
				s.Name, since.Local().Format("2 January"))}, s.ID)
		}
	}

	// One cause however many sources it holds up, so it is one problem that
	// counts for all of them. It waits out the warm-up as lateness does.
	if len(in.unplaced) > 0 {
		say(noStorageID, trouble{late: true, text: "No storage has been set up yet, so nothing on this PC is backed up"},
			slices.Collect(maps.Keys(in.unplaced))...)
	}
	for _, d := range in.damaged {
		say(damagedID+d.Name, trouble{text: fmt.Sprintf("Some of what is stored in %s is damaged, which was found on %s",
			d.Name, d.Found.Format("2 Jan at 15:04"))})
	}
	for _, u := range in.unchecked {
		says := fmt.Sprintf("No check of “%s” has got to its end yet", u.Name)
		if u.Last != nil {
			says = fmt.Sprintf("No check of “%s” has got to its end since %s", u.Name, u.Last.Local().Format("2 January"))
		}
		say(uncheckedID+u.Name, trouble{note: true, text: says})
	}
	for _, l := range in.lost {
		if text, outside := l.trouble(); text != "" {
			var went []string
			for source, name := range in.orphaned {
				if name == l.Name {
					went = append(went, source)
				}
			}
			say(lostID+l.Name, trouble{text: text, outside: outside}, went...)
		}
	}
	for name, s := range in.stopped {
		at, means, note := shut[name], "", false
		switch {
		case at == nil && len(s.Archived) > 0:
			at = &stop{}
		case at == nil: // nor does any folder go there by itself
			if !slices.ContainsFunc(in.idle, func(src config.Source) bool { return src.GoesTo(name) }) {
				continue
			}
			at, note, means = &stop{}, true, ", so nothing more can be stored there"
		case at.alone == len(at.sources):
			means = ", so its folders are no longer backed up"
		case at.alone == 0:
			means = ", so its folders go only to your other storage now"
		default:
			means = ", so some of its folders are no longer backed up"
		}
		means += s.only()
		w := trouble{note: note, text: s.LentBy + " has stopped “" + name + "”" + means,
			outside: "“" + name + "” was stopped by its owner" + means}
		say(apart(stoppedID+name, w), w, at.sources...)
	}
	// What is gone from each storage: all backups of these sources, or only the newest.
	type loss struct{ names, scheduled []string }
	losses := map[string]*loss{}
	for i, s := range slices.Concat(sources, in.idle) {
		for _, t := range by[s.ID] {
			if t.went.Found.IsZero() {
				continue
			}
			id := goneID + t.src.Repo
			if !t.good.IsZero() {
				id = newestID + t.src.Repo
			}
			if losses[id] == nil {
				losses[id] = &loss{}
			}
			l := losses[id]
			l.names = append(l.names, s.Name)
			if i < len(sources) {
				l.scheduled = append(l.scheduled, s.ID)
			}
		}
	}
	for id, l := range losses {
		which, repo, all := "The newest", strings.TrimPrefix(id, newestID), strings.HasPrefix(id, goneID)
		if all {
			which, repo = "All", strings.TrimPrefix(id, goneID)
		}
		w := trouble{note: !all || len(l.scheduled) == 0, text: fmt.Sprintf("%s backups of %s are gone from “%s”, and Spareshelf on this PC didn't delete them",
			which, someOf(l.names), repo)}
		say(apart(id, w), w, l.scheduled...)
	}
	for _, l := range in.archives {
		say(apart(archiveID+l.ID, l.trouble()), l.trouble())
	}
	for id, m := range behind {
		if more := len(m.sources) - 1; more > 0 {
			as := ". " + count(more, "more folder that goes there is", "more folders that go there are") + " behind as well"
			if m.kind == "unread" {
				as = ". " + count(more, "more folder goes", "more folders go") + " there as well"
			}
			m.outside = cmp.Or(m.outside, m.text) + as
			m.text = strings.TrimRight(m.text, ".") + as
		}
		say(id, m.trouble, m.sources...)
	}

	sort.Slice(problems, func(i, j int) bool { return problems[i].text < problems[j].text })
	sort.Strings(lines)
	sort.Strings(notes)
	all := count(len(sources), "scheduled folder", "scheduled folders")
	if len(lines) > 0 {
		head := fmt.Sprintf("%d of %s %s attention", len(troubled), all, plural(len(troubled), "needs", "need"))
		if len(troubled) == 0 {
			head = "The storage needs attention"
		}
		if paused {
			head += " (the schedule is paused)"
		}
		return health.Fail, strings.Join(slices.Concat([]string{head}, lines, notes), "\n"), problems
	}
	if slices.ContainsFunc(problems, func(p problem) bool { return p.waits }) {
		return health.Wait, "what is late may be about to be caught up", problems
	}

	msg := "Spareshelf is running; "
	switch {
	case len(sources) == 0:
		msg += "no folder has a schedule"
	case len(noted) > 0:
		msg += fmt.Sprintf("%d of %s healthy", len(sources)-len(noted), all)
	default:
		msg += all + " healthy"
	}
	if !newest.IsZero() {
		msg += "; newest backup " + roughly(now.Sub(newest)) + " ago"
	}
	if paused {
		msg += "; the schedule is paused"
	}
	return health.Success, strings.Join(slices.Concat([]string{msg}, notes), "\n"), problems
}

// leftOutSince is since when every backup of a source had files in it that could not be read,
// in each of the storages it goes to. Zero is that they had none, or not for long: what was
// open in another program is in the next one.
func leftOutSince(all []*tally) (since time.Time) {
	for _, t := range all {
		if t.leftTo.Sub(t.leftFrom) < leftOutFor {
			return time.Time{}
		}
		since = later(since, t.leftFrom)
	}
	return since
}

// roughly is a duration as a person would say it: minutes in the first hour, hours up to two
// days, then days. "71h0m0s" is not how anyone reads an alert.
func roughly(d time.Duration) string {
	switch {
	case d < time.Hour:
		return count(int(d.Minutes()), "minute", "minutes")
	case d < 48*time.Hour:
		return count(int(d.Round(time.Hour).Hours()), "hour", "hours")
	}
	return count(int(d.Hours()/24), "day", "days")
}

func resultName(r health.Result) string {
	switch r {
	case health.Fail:
		return "failing"
	case health.Start:
		return "started"
	case health.Wait:
		return "waiting"
	}
	return "healthy"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
