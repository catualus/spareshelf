package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/storage"
)

// App is the single service bound into the frontend.
//
// Every method that could touch the network takes a bounded context, because a
// storage box that stops answering must leave the window responsive — a status
// screen that hangs is indistinguishable from a broken backup.
type App struct{}

func (a *App) cfg() (*config.Config, error) {
	return config.LoadOrNew()
}

// ---------------------------------------------------------------- dashboard

// DashboardView adds locally-derived figures to the aggregated report.
type DashboardView struct {
	report.Dashboard
	LocalDisks      []LocalDisk `json:"localDisks"`
	ReclaimableByes int64       `json:"reclaimableBytes"`
	Error           string      `json:"error,omitempty"`
	// Loading is true while a refresh is in flight and these figures are either
	// absent or from the previous run.
	Loading bool `json:"loading"`
	// Loaded is false until the first fetch has completed. Without it the zero
	// value is indistinguishable from a real answer of zero.
	Loaded bool `json:"loaded"`
	// ResticNote warns that the installed restic is outside the versions
	// Spareshelf was tested with.
	ResticNote string `json:"resticNote,omitempty"`
	// ConfigNote says the settings file could not be read this run and an
	// older copy of it is in use.
	ConfigNote string `json:"configNote,omitempty"`
	// NewVersion is a newer Spareshelf than this one, or "", and Version this one.
	NewVersion string `json:"newVersion,omitempty"`
	Version    string `json:"version"`
	// NoStorage is a PC that has not been given anywhere to back up to, as on
	// SourcesView, SheetsDue the storage whose recovery sheet nobody has kept
	// yet, SheetsAmiss that whose sheet won't do as it was kept, Damaged what turned out to
	// be damaged, and Unchecked what no check has got through for weeks. All of them are as
	// they are now, whenever the rest was read.
	NoStorage   bool                `json:"noStorage"`
	SheetsDue   []string            `json:"sheetsDue"`
	SheetsAmiss []config.AmissSheet `json:"sheetsAmiss"`
	Damaged     []DamagedStorage    `json:"damaged"`
	Unchecked   []UncheckedStorage  `json:"unchecked"`
	// Lost is the storage that whoever lent it has taken back, Stopped that where they let
	// nothing more in, and Spaces what is the matter with the parts of this PC's storage
	// that others were given. So are these.
	Lost    []LostStorage    `json:"lost"`
	Stopped []StoppedStorage `json:"stopped"`
	Spaces  []SpaceDue       `json:"spaces"`
	// LostArchives is the archived folders whose archive is gone, and so is this.
	LostArchives []LostArchive `json:"lostArchives"`
	// Restores is those that were cut off and can go on.
	Restores []HalfRestore `json:"restores"`
	// Movable is the storage that Spareshelf can go on with somewhere else, should it be there
	// that it does not answer from where it was.
	Movable []string `json:"movable"`
	// Copies is how many copies there are of each folder, and where.
	Copies []CopiesRow `json:"copies"`
}

// DamagedStorage is storage that a check or a restore found something wrong with, and
// that no check has found sound since.
type DamagedStorage struct {
	Name  string    `json:"name"`
	Found time.Time `json:"found"`
	// LentBy is whose storage it is, where somebody gave this PC a part of
	// theirs. What is in an External one is another machine's.
	LentBy   string `json:"lentBy,omitempty"`
	External bool   `json:"external,omitempty"`
	// Repairable is that Spareshelf here can repair it. Checking is that it did, and that the checks
	// have not looked at all of it since. Mended is the same where no check comes by itself.
	Repairable bool `json:"repairable,omitempty"`
	Checking   bool `json:"checking,omitempty"`
	Mended     bool `json:"mended,omitempty"`
	// Lost is what a repair could not put back.
	Lost *history.Missing `json:"lost,omitempty"`
}

// damaged is the storage in cfg that is.
func damaged(cfg *config.Config) ([]DamagedStorage, error) {
	known, err := lastDamaged()
	if err != nil {
		return nil, err
	}
	repairs, err := lastRepairs()
	if err != nil {
		return nil, err
	}
	checks, err := lastChecks(cfg)
	if err != nil {
		return nil, err
	}
	out := []DamagedStorage{}
	for _, r := range cfg.Repos {
		if d, ok := known[r.Name]; ok && r.TakenBack == nil {
			x := DamagedStorage{Name: r.Name, Found: d.Found, LentBy: r.LentBy, External: r.External,
				Repairable: noRepair(cfg, r) == "", Lost: lostOfRepair(d, repairs[r.Name])}
			x.Checking, x.Mended = afterRepair(cfg, d, repairs[r.Name], checks[r.Name])
			out = append(out, x)
		}
	}
	return out, nil
}

// unsound is that storage by its name, for whatever would rely on it.
func unsound(cfg *config.Config) map[string]bool {
	out := map[string]bool{}
	all, err := damaged(cfg)
	if err != nil {
		log.Printf("whether any storage is damaged: %v", err)
	}
	for _, d := range all {
		out[d.Name] = true
	}
	return out
}

// fromHere is the part that this PC can answer by itself, and at once.
func (v *DashboardView) fromHere(cfg *config.Config) {
	v.NoStorage, v.SheetsDue, v.SheetsAmiss = cfg.FirstBackupRepo() == "", cfg.SheetsDue(), cfg.SheetsAmiss()
	v.Lost, v.LostArchives, v.Spaces = lost(cfg), lostArchives(cfg), spacesDue(cfg, time.Now())
	v.Restores = cutOffRestores(cfg)
	v.Stopped, v.Movable = stoppedStorage(cfg, v.LostArchives), []string{}
	for _, r := range cfg.Repos {
		if movable(r) {
			v.Movable = append(v.Movable, r.Name)
		}
	}
	// Whoever lent this PC storage may have said something else since its figures were read.
	v.Repos = slices.Clone(v.Repos)
	for i := range v.Repos {
		if r, ok := cfg.Repo(v.Repos[i].Name); ok && r.LentBy != "" {
			v.Repos[i].LimitBytes, v.Repos[i].Stopped = r.LimitBytes, r.Stopped
		}
	}
	var err error
	if v.Damaged, err = damaged(cfg); err != nil {
		log.Printf("dashboard: whether any storage is damaged: %v", err)
	}
	if v.Unchecked, err = unchecked(cfg, time.Now()); err != nil {
		log.Printf("dashboard: whether all storage has been checked: %v", err)
	}
}

// folders adds to how every folder stands whether it is on this PC at all, whether its first
// backup comes by itself, and how many copies there are of it. Finding out where it is can
// take a while, so it is not for the call that the window waits for. gone is which of the
// folders are not here: see notThere.
func (v *DashboardView) folders(cfg *config.Config) (gone map[string]bool) {
	gone = notThere(expected(cfg))
	for i := range v.Protection {
		p := &v.Protection[i]
		src, ok := cfg.Source(p.SourceID)
		if !ok || !src.Backupable() {
			continue
		}
		switch away, all := missingOf(src.Paths, gone); {
		case all:
			p.Missing = report.AllMissing
		case len(away) > 0:
			p.Missing = report.SomeMissing
		default:
			p.Missing = ""
		}
		comes := src.Schedule != "" && p.Missing != report.AllMissing
		p.Waiting = p.NeverRun && comes
		p.Unread = false
		for j := range p.Copies {
			c := &p.Copies[j]
			c.Waiting, c.Unread = c.NeverRun && comes, unknown(cfg, *c)
			p.Unread = p.Unread || p.NeverRun && c.Unread
		}
	}
	v.Copies = copies(cfg, v.Protection)
	return gone
}

// expected is where every folder is that has not been archived.
func expected(cfg *config.Config) (paths []string) {
	for _, s := range cfg.Sources {
		if !s.Archived {
			paths = append(paths, s.Paths...)
		}
	}
	return paths
}

// standing is what Home shows with how the folders stand brought up to date, and the figures
// of the storage as they were read last.
func (a *App) standing(v DashboardView) DashboardView {
	if cfg, err := a.cfg(); err == nil {
		v.FromHistory(cfg, silent(cfg))
		v.folders(cfg)
	}
	return v
}

func (a *App) loadDashboard() DashboardView { return a.buildDashboard(false) }

// buildDashboard reads everything the dashboard shows. offline leaves the
// storage box out and serves the remembered figures for it, which takes
// milliseconds rather than a minute.
func (a *App) buildDashboard(offline bool) DashboardView {
	var v DashboardView
	cfg, err := a.cfg()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.fromHere(cfg)

	// Sizing a repository walks every snapshot in it, which can take a minute
	// with some hundreds of them. A limit of 45 seconds cut it off about half
	// the time. This runs behind the screen, which already shows remembered
	// figures, so it can afford to wait.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	v.Dashboard = report.Build(ctx, cfg, report.Options{Last: lastStorage(), Offline: offline, Silent: silent(cfg)})
	if !offline {
		rememberStorage(v.Dashboard)
		for _, u := range v.Repos {
			if r, ok := cfg.Repo(u.Name); ok && r.LentBy != "" && u.Reachable {
				a.heard(r, u.LimitBytes, u.Stopped)
			}
		}
		v.Repos = slices.DeleteFunc(v.Repos, func(u report.RepoUsage) bool { return u.TakenBack && a.tookBack(u.Name) })
	}
	gone := v.folders(cfg)

	v.LocalDisks = localDisks(cfg)
	v.ReclaimableByes = reclaimable(cfg, gone)
	v.ResticNote = resticVersionNote(cfg.ResticBinary)
	v.ConfigNote = config.Recovered()
	return v
}

// reclaimable is the disk that archiving would free, across every source. gone is which of
// their folders are not here.
//
// Sizes come from each source's last backup rather than from walking the disk.
// A walk of a hundred thousand files is exactly the cost the dashboard cache
// exists to avoid, and for "roughly how much could I get back?" the figure
// restic recorded last night is close enough to be useful and honest.
func reclaimable(cfg *config.Config, gone map[string]bool) int64 {
	var total int64

	last := map[string]history.Run{}
	if log, err := history.Default(); err == nil {
		if m, err := log.LastGoodBySource(history.ActionBackup); err == nil {
			last = m
		}
	}
	hurt := unsound(cfg)
	for _, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		// A folder that isn't on this PC (an unplugged drive) has nothing
		// here to free, and the Free up space page leaves it out too.
		if ok, _ := archivable(cfg, hurt, rs); !ok {
			continue
		}
		if _, all := missingOf(rs.Paths, gone); all {
			continue
		}
		total += last[rs.ID].BytesTotal
	}
	return total
}

// systemDrive is the drive Windows is on, which the dashboard lists first:
// "C:\" unless SystemDrive says otherwise.
func systemDrive() string {
	if d := os.Getenv("SystemDrive"); d != "" {
		return d + `\`
	}
	return `C:\`
}

// ---------------------------------------------------------------- sources

// SourceView is one row in the Sources list.
type SourceView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Category  string   `json:"category"`
	CatName   string   `json:"catName"`
	CatColour string   `json:"catColour"`
	Paths     []string `json:"paths"`
	Tags      []string `json:"tags"`
	Priority  string   `json:"priority"`
	// OwnPriority is the importance given to this folder itself, "" when it
	// follows its category, and Keep how much of its history that keeps.
	// OwnKeep is a history written on the folder, which goes before both.
	OwnPriority string           `json:"ownPriority"`
	Keep        config.Retention `json:"keep"`
	OwnKeep     bool             `json:"ownKeep"`
	Schedule    string           `json:"schedule"`
	// ScheduleLabel is the schedule in words ("hourly", "daily at 04:00"),
	// rendered by the same code that parses it so the interface cannot describe
	// a schedule differently from how it behaves.
	ScheduleLabel string `json:"scheduleLabel"`
	// Inherits is a source that takes its category's schedule, which is
	// CatSchedule, in words CatScheduleLabel. The row says so, and the
	// schedule dialog offers the way back to it once the source has its own.
	Inherits         bool   `json:"inherits"`
	CatSchedule      string `json:"catSchedule"`
	CatScheduleLabel string `json:"catScheduleLabel"`
	Enabled          bool   `json:"enabled"`

	// CopyView is how it is backed up: as well as the best of its backups is.
	CopyView
	// Copies is every one of them, one for each storage that it goes to, and
	// OwnStorage that this was chosen for the folder itself and not its category.
	Copies     []CopyView `json:"copies"`
	OwnStorage bool       `json:"ownStorage"`

	// Missing: none of the source's folders is on this disk. Shown as that
	// rather than as a failure, and not retried until the folder is back.
	Missing bool `json:"missing"`
	// MissingPaths is the folders that are not on this disk when others of
	// the source's are. Those runs go ahead and are partial, which alone
	// reads as healthy; this is what says a drive has been left unplugged.
	MissingPaths []string `json:"missingPaths,omitempty"`
	// LeadsTo is what is backed up along with it, because links in it lead there: the
	// first few of Leads places.
	LeadsTo []string `json:"leadsTo,omitempty"`
	Leads   int      `json:"leads,omitempty"`

	// NextRun is when the scheduler will next pick this source up, and
	// DueReason is why it would run right now. Showing both turns the schedule
	// from a stored string into something the user can check.
	NextRun   string `json:"nextRun,omitempty"`
	DueNow    bool   `json:"dueNow"`
	DueReason string `json:"dueReason,omitempty"`

	// Archived means the files are stored remotely and no longer on disk.
	Archived   bool   `json:"archived"`
	ArchivedAt string `json:"archivedAt,omitempty"`
	// ArchivedIn is the storage that it can be brought back from. There may be none, for
	// one that was archived before Spareshelf wrote that down.
	ArchivedIn []string `json:"archivedIn"`
	// Lost is that its archive is gone from some of that, or from all of it.
	Lost *LostArchive `json:"lost,omitempty"`
	// InUse is an archived folder that has files in it on this PC all the same. None of them
	// is backed up for as long as it is archived. See stillInUse.
	InUse bool `json:"inUse,omitempty"`
	// AgeOut says which files are moved off the disk after each backup.
	AgeOut string `json:"ageOut,omitempty"`
	// CanArchive is whether "free the space" is offered, with Blocker saying
	// why when it is not.
	CanArchive bool   `json:"canArchive"`
	Blocker    string `json:"blocker,omitempty"`
	// Bytes and Files are how big the folder was at its last good backup:
	// what archiving it would roughly free, the same figure the dashboard's
	// "reclaimable" adds up. A failed run records no size, so it can't be
	// the last one that ended.
	Bytes int64 `json:"bytes"`
	Files int64 `json:"files"`

	// CanDelete is whether the stored copies can be destroyed from this row:
	// not before there is anywhere for one to be.
	CanDelete bool `json:"canDelete"`
}

// CopyView is how one of a folder's backups stands: the one in Repo.
type CopyView struct {
	// Repo is the storage it goes to, and LentBy whose that is, where it is a part
	// of somebody else's. Stopped is that they let nothing more into it for now, and
	// TakenBack that they have taken it back, so that this is no backup any more.
	Repo      string `json:"repo"`
	LentBy    string `json:"lentBy,omitempty"`
	Stopped   bool   `json:"stopped,omitempty"`
	TakenBack bool   `json:"takenBack,omitempty"`
	// Absent is the drive it is on, "the drive BACKUP", while that is not plugged in, and
	// Damaged is that some of what is there is, so that it may be missing some of its files.
	Absent  string `json:"absent,omitempty"`
	Damaged bool   `json:"damaged,omitempty"`

	LastRun  string `json:"lastRun"`
	LastOK   bool   `json:"lastOk"`
	NeverRun bool   `json:"neverRun"`
	// Unread is one that this PC has not made, without knowing yet whether there is one:
	// nobody has looked into that storage here. See report.Copy.
	Unread bool `json:"unread,omitempty"`
	// Deleted is a source whose backups were all deleted. A deleted backup
	// counts as never made in everything here, and this is why there is none.
	// LeftBehind is that they are where the storage was before it moved, and
	// Vanished that they are gone, or the newest of them, without this PC having
	// deleted them. See report.Copy.
	Deleted    bool   `json:"deleted,omitempty"`
	LeftBehind bool   `json:"leftBehind,omitempty"`
	Vanished   bool   `json:"vanished,omitempty"`
	Overdue    bool   `json:"overdue"`
	LastError  string `json:"lastError,omitempty"`
	// LastSuccess is when it was last backed up, given when that is not the
	// last run: a run that failed says when it failed, and this says how
	// long the source has gone unprotected. "Never" when no run has worked.
	LastSuccess string `json:"lastSuccess,omitempty"`
	// Partial is a last run that made its snapshot without some of the
	// source; Skipped is how many items it could not read. LastError says
	// what they were.
	Partial bool `json:"partial"`
	Skipped int  `json:"skipped,omitempty"`
}

func copyView(cfg *config.Config, on devices, c report.Copy) CopyView {
	v := CopyView{Repo: c.Repo, Absent: c.Absent, Damaged: on.damaged[c.Repo], LastOK: c.LastOK, NeverRun: c.NeverRun,
		Deleted: c.Deleted, LeftBehind: c.LeftBehind, Vanished: c.Vanished, Unread: unknown(cfg, c),
		Overdue: c.Overdue, LastError: c.LastError, Partial: c.Partial, Skipped: c.Skipped}
	if r, ok := cfg.Repo(c.Repo); ok {
		v.LentBy, v.TakenBack = r.LentBy, r.TakenBack != nil
		v.Stopped = r.Stopped && !v.TakenBack
	}
	if c.NeverRun {
		return v
	}
	v.LastRun = humanSince(c.LastRun)
	switch {
	case c.LastGood.IsZero():
		v.LastSuccess = "never"
	case !c.LastGood.Equal(c.LastRun):
		v.LastSuccess = humanSince(c.LastGood)
	}
	return v
}

// SourcesView is the Sources screen.
type SourcesView struct {
	Categories []SourceCategory `json:"categories"`
	Sources    []SourceView     `json:"sources"`
	AllTags    []string         `json:"allTags"`
	// Targets is the storage that a folder can be sent to.
	Targets []Target `json:"targets"`
	// NoStorage is a PC that has not been given anywhere to back up to. It is
	// one thing to say about all of its folders, not something wrong with each.
	NoStorage bool   `json:"noStorage"`
	Error     string `json:"error,omitempty"`
}

// SourceCategory is a category as the questions about a folder need it.
type SourceCategory struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Priority string `json:"priority"`
	Schedule string `json:"schedule"`
	// To is the storage that a folder in it is backed up to.
	To []GoesTo `json:"to"`
	// Keeps is how much history a folder in it keeps at each importance.
	Keeps map[config.Priority]config.Retention `json:"keeps"`
}

// GoesTo is one of the storages that something goes to. LentBy is whose that is, where
// it is a part of somebody else's, Stopped that they let nothing more into it for now, and
// TakenBack that they have taken that back, so that nothing is backed up there any more.
// With is one of those before it that is on the same device, so that a fault there takes
// both. Absent is the drive it is on, "the drive BACKUP", while that is not plugged in.
type GoesTo struct {
	Repo      string `json:"repo"`
	LentBy    string `json:"lentBy,omitempty"`
	Stopped   bool   `json:"stopped,omitempty"`
	TakenBack bool   `json:"takenBack,omitempty"`
	With      string `json:"with,omitempty"`
	Absent    string `json:"absent,omitempty"`
}

// goesTo is where a resolved source goes, the first one first.
func goesTo(cfg *config.Config, on devices, src config.Source) []GoesTo {
	to := []GoesTo{}
	for _, name := range src.Storages() {
		r, _ := cfg.Repo(name)
		g := GoesTo{Repo: name, LentBy: r.LentBy, TakenBack: r.TakenBack != nil, Absent: on.absent[name]}
		g.Stopped = r.Stopped && !g.TakenBack
		for _, before := range to {
			if g.With == "" && !g.TakenBack && !before.TakenBack && on.same(before.Repo, name) {
				g.With = before.Repo
			}
		}
		to = append(to, g)
	}
	return to
}

func (a *App) Sources() SourcesView {
	var v SourcesView
	cfg, err := a.cfg()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	on := devicesOf(cfg)
	for _, c := range cfg.Categories {
		if !c.Priority.Valid() {
			c.Priority = config.PriorityNormal
		}
		sc := SourceCategory{ID: c.ID, Name: c.Name, Priority: string(c.Priority), Schedule: c.Schedule,
			To:    goesTo(cfg, on, cfg.Resolve(config.Source{Category: c.ID})),
			Keeps: map[config.Priority]config.Retention{}}
		for _, p := range []config.Priority{config.PriorityCritical, config.PriorityNormal, config.PriorityBulk} {
			sc.Keeps[p] = c.Keeps(p)
		}
		v.Categories = append(v.Categories, sc)
	}
	v.AllTags, v.Targets = cfg.Tags(), targets(cfg, on)
	v.NoStorage = cfg.FirstBackupRepo() == ""

	// One timestamp for the whole screen, so two rows cannot disagree about
	// what "now" was when their next-run times were worked out.
	now, absent := time.Now(), on.absent

	// Three views of the history: the last run of any kind, which is what the
	// scheduler decides from; how each source stands, which is what a status
	// should report — a cancel must not hide a failure, nor a backup count that
	// was deleted; and the last good run, deleted or not, for a source's size.
	var last history.ByPlace
	look := report.TakeLook(cfg, now, silent(cfg))
	good := map[string]history.Run{}
	if log, err := history.Default(); err == nil {
		if m, err := log.LastByPlace(history.ActionBackup); err == nil {
			last = m
		}
		if m, err := log.LastGoodBySource(history.ActionBackup); err == nil {
			good = m
		}
	}

	// Of all of them at once: with a computer off that they are on, one after the other kept
	// the page waiting for minutes.
	var gone, inUse map[string]bool
	var asking sync.WaitGroup
	asking.Go(func() { gone = notThere(expected(cfg)) })
	asking.Go(func() { inUse = stillInUse(cfg) })
	asking.Wait()
	missing := map[string]*LostArchive{}
	for _, l := range lostArchives(cfg) {
		missing[l.ID] = &l
	}

	for _, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		sv := SourceView{
			ID: rs.ID, Name: rs.Name, Kind: string(rs.Kind),
			Category: rs.Category, Paths: rs.Paths, Tags: rs.Tags,
			Priority: string(rs.Priority), OwnPriority: string(s.Priority),
			Keep: rs.Retention, OwnKeep: !s.Retention.IsZero(),
			Schedule: rs.Schedule, ScheduleLabel: schedule.Describe(rs.Schedule),
			Enabled: rs.Enabled, OwnStorage: s.Repo != "",
		}
		if cat, ok := cfg.Category(rs.Category); ok {
			sv.CatName, sv.CatColour = cat.Name, cat.Colour
			sv.CatSchedule, sv.CatScheduleLabel = cat.Schedule, schedule.Describe(cat.Schedule)
			sv.Inherits = s.Schedule == ""
		}
		whole, each := look.Of(rs)
		sv.CopyView = copyView(cfg, on, whole)
		for _, c := range each {
			sv.Copies = append(sv.Copies, copyView(cfg, on, c))
			sv.Unread = sv.Unread || sv.NeverRun && unknown(cfg, c)
		}

		// What the scheduler would decide about this source right now. Derived
		// from the same function the scheduler calls, so the row cannot claim
		// something different from what will actually happen.
		// Backupable rather than Enabled: an archived source has paths and is
		// enabled, and showing it as due meant the screen said "1 due" about a
		// folder that is deliberately not on this disk.
		if rs.Backupable() {
			if sv.MissingPaths, sv.Missing = missingOf(rs.Paths, gone); sv.Missing {
				sv.MissingPaths = nil
			}
			sv.LeadsTo, sv.Leads = leadsTo(rs.ID)
		}
		// The scheduler skips a missing folder and one with nowhere to go, so
		// neither row may promise a next run.
		if !sv.Missing && cfg.Backupable(rs) {
			var next time.Time
			for i, in := range storage.AtHand(cfg, absent, rs) {
				d, st := whenDue(cfg, in, last, now)
				if i == 0 || d.Due && !sv.DueNow {
					sv.DueNow, sv.DueReason = d.Due, d.Reason
				}
				if n, err := schedule.NextAttempt(in.Schedule, st, now); err == nil && (next.IsZero() || n.Before(next)) {
					next = n
				}
			}
			if !next.IsZero() {
				sv.NextRun = humanUntil(next, now)
			}
		}

		sv.Archived, sv.ArchivedIn = rs.Archived, []string{}
		if rs.Archived {
			sv.ArchivedIn, sv.Lost, sv.InUse = append(sv.ArchivedIn, rs.ArchiveKept()...), missing[rs.ID], inUse[rs.ID]
		}
		if !rs.ArchivedAt.IsZero() {
			sv.ArchivedAt = humanSince(rs.ArchivedAt)
		}
		if ao := rs.AgeOut; ao != nil && ao.Days > 0 && len(ao.Extensions) > 0 {
			sv.AgeOut = fmt.Sprintf("%s over %d days old are archived after each backup, then removed from disk",
				ageOutWhat(ao.Extensions), ao.Days)
			// Every storage has to have them first, and nothing else says why they are still here.
			for _, name := range rs.Storages() {
				if on.damaged[name] {
					sv.AgeOut += ". That waits until a check finds “" + name + "” sound again"
					break
				}
				if drive := absent[name]; drive != "" {
					sv.AgeOut += ". That waits until " + drive + " is plugged in"
					break
				}
			}
		}
		sv.CanArchive, sv.Blocker = archivable(cfg, on.damaged, rs)
		sv.Bytes, sv.Files = good[rs.ID].BytesTotal, good[rs.ID].Files
		sv.CanDelete = rs.Repo != "" && slices.ContainsFunc(sv.Copies, func(c CopyView) bool { return !c.TakenBack })

		v.Sources = append(v.Sources, sv)
	}

	sort.SliceStable(v.Sources, func(i, j int) bool {
		return v.Sources[i].Category < v.Sources[j].Category
	})
	return v
}

// SetSourceEnabled toggles a source without opening an editor.
func (a *App) SetSourceEnabled(id string, enabled bool) string {
	err := a.updateCfg(func(cfg *config.Config) error {
		for i := range cfg.Sources {
			if cfg.Sources[i].ID == id {
				cfg.Sources[i].Enabled = enabled
				return nil
			}
		}
		return config.ErrNoFolder
	})
	if err != nil {
		return err.Error()
	}
	return ""
}

// RemoveSource deletes a source. It never touches the repository: snapshots
// already taken stay, because removing a source from the list is a statement
// about future runs, not a request to destroy history.
func (a *App) RemoveSource(id string) string {
	err := a.updateCfg(func(cfg *config.Config) error {
		if !cfg.Remove(id) {
			return config.ErrNoFolder
		}
		return nil
	})
	if err != nil {
		return err.Error()
	}
	return ""
}

// FolderPick is what the chooser came back with, plus what is worth knowing
// about the folder before deciding how to treat it.
type FolderPick struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// Files and Bytes let the dialog say how large this is, which is what makes
	// "hourly or daily?" answerable rather than a guess. They count the whole
	// tree, including what would be skipped.
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`

	// Skips is what a backup of it would leave out by default, and what else
	// could be. Shown before adding, because the difference is often the whole
	// decision: a web project is typically 99% node_modules, and the person
	// should see that number rather than discover it in a progress bar.
	Skips []SkipItem `json:"skips"`

	// Beside is the storage that is on the folder's own drive. With its backups
	// in there no space is to be freed, so that is not offered.
	Beside []string `json:"beside"`

	// OneDrive is as ArchivePreview has it.
	OneDrive bool `json:"oneDrive"`
	// Free is the room there is on the folder's drive, for what has to be downloaded before it
	// can be backed up, or 0 when Windows doesn't say.
	Free int64 `json:"free"`

	// Within is the folders on the list that this one is inside of, and Holds
	// those that are inside of it, by name.
	Within []string `json:"within"`
	Holds  []string `json:"holds"`
	// Category is the one that it is probably meant for.
	Category string `json:"category"`

	// Listed is the folder on the list that this one is, by its ID there, and
	// Refused why it can't be added. All the questions about it used to come
	// first, and that it had been on the list all along after the last of them.
	Listed  string `json:"listed,omitempty"`
	Refused string `json:"refused,omitempty"`

	// Partial says the walk ran out of time, so the totals are a floor.
	Partial bool   `json:"partial,omitempty"`
	Error   string `json:"error,omitempty"`
}

// pickWalkLimit keeps picking something enormous from holding up the first
// question about it.
const pickWalkLimit = 4 * time.Second

// PickFolder opens the native chooser and reports what was picked. It adds
// nothing: the questions about how to treat the folder are asked first.
func (a *App) PickFolder() FolderPick {
	dir, err := choose(openDialog().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		SetTitle("Choose a folder to back up"))
	if err != nil {
		return FolderPick{Error: err.Error()}
	}
	if dir == "" {
		return FolderPick{} // cancelled
	}
	return a.pickedFolder(dir)
}

// PickThat is PickFolder with a folder that Home has named instead of the chooser: one that a
// link leads to and that is in no backup.
func (a *App) PickThat(dir string) FolderPick { return a.pickedFolder(dir) }

// pickedFolder is what there is to know of a folder that was picked.
func (a *App) pickedFolder(dir string) FolderPick {
	pick := FolderPick{Path: dir, Name: filepathBase(dir), Beside: []string{}, Within: []string{}, Holds: []string{}}
	cfg, err := a.cfg()
	if err != nil {
		pick.Refused = err.Error()
		return pick
	}
	if s, ok := onList(cfg, []string{dir}); ok {
		pick.Listed, pick.Name = s.ID, s.Name
		return pick
	}
	pick.Within, pick.Holds = around(cfg, dir)
	for _, r := range cfg.Repos {
		if !r.External && keptBeside(cfg, config.Source{Paths: []string{dir}, Repo: r.Name}) {
			pick.Beside = append(pick.Beside, r.Name)
		}
	}
	// Whatever else is in the way of adding it is in the way in any category, so
	// it is tried in one, on these settings, which are saved nowhere.
	if was := cfg.Sources; len(cfg.Categories) > 0 {
		if err := adding(dir, FolderChoices{Category: cfg.Categories[0].ID}, nil)(cfg); err != nil {
			pick.Refused = err.Error()
			return pick
		}
		cfg.Sources = was
	}

	ctx, cancel := context.WithTimeout(context.Background(), pickWalkLimit)
	defer cancel()
	v := measureSkips(ctx, []string{dir}, config.DefaultExcludes())
	pick.Files, pick.Bytes, pick.Skips, pick.Partial = v.Files, v.Bytes, v.Items, v.Partial
	pick.OneDrive = storage.InOneDrive(dir)
	pick.Free, _ = storage.Space(dir)
	pick.Category = likely(cfg, dir, slices.ContainsFunc(v.Items, func(it SkipItem) bool { return it.Projects > 0 }))
	return pick
}

// AddFolder puts a folder on the list once the user has said how it should be
// treated, and backs it up.
//
// Splitting this from PickFolder is the point: choosing a folder used to add it
// immediately, with a category guessed from whatever happened to be first and a
// schedule inherited from that, and no way to see or change either without
// editing the row afterwards. The decisions belong at the moment of adding,
// while the person still has the folder in mind.
func (a *App) AddFolder(dir string, as FolderChoices) string {
	_, msg := a.addFolder(dir, as)
	return msg
}

// AddFolderAndFree adds a folder as AddFolder does and queues freeing its space
// behind the first backup. The ID is only known here: the interface used to
// work it out for itself, and got it wrong whenever the name had no ASCII
// letters or was already taken.
//
// free is asked separately from what to skip: see StartArchiveSource. Skipping
// build output means it is in no backup, and deleting it as well used to follow
// from that one answer, without the person ever being asked about deleting it.
func (a *App) AddFolderAndFree(dir string, as FolderChoices, free []string) string {
	id, msg := a.addFolder(dir, as)
	if msg != "" {
		return msg
	}
	if m := a.StartArchiveSource(id, free); m != "" {
		return "Added and backing up, but freeing the space did not start: " + m
	}
	return ""
}

func (a *App) addFolder(dir string, as FolderChoices) (string, string) {
	if dir == "" {
		return "", "no folder given"
	}
	if !schedule.Valid(as.Schedule) {
		return "", fmt.Sprintf("%q is not a schedule", as.Schedule)
	}

	var src config.Source
	var nowhere bool
	err := a.updateCfg(func(cfg *config.Config) error {
		if err := adding(dir, as, &src)(cfg); err != nil {
			return err
		}
		nowhere = cfg.Resolve(src).Repo == ""
		return nil
	})
	if err != nil {
		return "", err.Error()
	}
	if nowhere {
		// Not that its first backup did not start: none can, and pressing Back
		// up, which is what that goes on to suggest, would only say so again.
		return src.ID, "Added, but nothing backs it up yet, because " + config.ErrNoStorage.Error() + "."
	}

	// Back it up straight away. Choosing to sync a folder is a statement that it
	// should be protected, and leaving it merely listed means it is unprotected
	// until the next scheduled run — which is precisely the window in which
	// someone believes they are covered and is not.
	if msg := a.StartBackup(src.ID); msg != "" {
		return src.ID, fmt.Sprintf("Added, but the first backup did not start: %s. "+
			"Use Back up on its row when you are ready.", msg)
	}
	return src.ID, ""
}

// newFolder is a folder as the answers about it have it, not on the list yet.
func newFolder(dir string, as FolderChoices) config.Source {
	src := config.Source{Name: filepathBase(dir), Kind: config.KindFolder, Category: as.Category, Paths: []string{dir},
		Schedule: as.Schedule, Priority: config.Priority(as.Priority), Enabled: true,
		// Without the defaults a folder added here got no excludes at all, while
		// the built-in sources got the full list — so adding a web project uploaded
		// thousands of files of node_modules to protect a few dozen of actual code.
		Excludes: config.DefaultExcludes()}
	src.LeaveOut(as.Skip, as.Keep)
	// Empty means inherit from the category, which is the right default; the
	// picker sends an explicit "manual", stored as the sentinel so it survives
	// inheritance. Empty used to be turned into manual here, so "whatever the
	// category says" saved a folder that never ran on its own.
	if strings.EqualFold(strings.TrimSpace(as.Schedule), config.ScheduleManual) {
		src.Schedule = config.ScheduleManual
	}
	if len(as.Storage) > 0 {
		src.Repo, src.Also = as.Storage[0], as.Storage[1:]
	}
	return src
}

// adding puts a folder on the list, under an ID of its own, and sets put to
// what it is there, unless that is nil.
//
// Two folders can share a name — D:\Projects and E:\Projects — and the same ID
// would have Upsert replace the first with the second, silently ending its
// backups.
func adding(dir string, as FolderChoices, put *config.Source) func(*config.Config) error {
	return func(cfg *config.Config) error {
		src := newFolder(dir, as)
		if s, ok := onList(cfg, src.Paths); ok {
			// Not "backed up": it may be paused, or have nowhere to go.
			return fmt.Errorf("That folder is already on the list, as %q.", s.Name)
		}
		if _, ok := cfg.Category(src.Category); !ok {
			return config.ErrNoCategory
		}
		if err := canGoTo(cfg, as.Storage); err != nil {
			return err
		}
		src.ID = files.freeID(cfg, src)
		cfg.Upsert(src)
		if as.Name != "" {
			if err := cfg.RenameSource(src.ID, as.Name); err != nil {
				return err
			}
		}
		if len(as.Storage) > 0 {
			if err := sending(src.ID, as.Storage)(cfg); err != nil {
				return err
			}
		}
		// Asked with the folder on the list, since storage on another computer
		// is only looked for when something on the list is there too.
		for _, kept := range storage.Folders(cfg) {
			if slices.ContainsFunc(src.Paths, func(p string) bool { return config.Covers(kept, p) }) {
				return errors.New("That folder is where Spareshelf keeps the backups themselves, so it is not backed up.")
			}
		}
		if put != nil {
			*put = cfg.Sources[slices.IndexFunc(cfg.Sources, func(s config.Source) bool { return s.ID == src.ID })]
		}
		return nil
	}
}

// onList is the folder on the list that is at one of paths, if any is.
func onList(cfg *config.Config, paths []string) (config.Source, bool) {
	for _, s := range cfg.Sources {
		if restic.OfFolder(s.Paths, paths) {
			return s, true
		}
	}
	return config.Source{}, false
}

// ---------------------------------------------------------------- snapshots

// SnapshotView is one snapshot row.
type SnapshotView struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	// Label is what the snapshot is a backup of — the source's name, or the
	// game's — rather than the tags it is filed under.
	Label string   `json:"label"`
	When  string   `json:"when"`
	Unix  int64    `json:"unix"`
	Ago   string   `json:"ago"`
	Tags  []string `json:"tags"`
	Paths []string `json:"paths"`
}

// RepoError is a repository a listing could not read.
//
// Kept says the rows shown for it are the ones it gave the last time it
// answered, rather than none at all.
//
// Unplugged is that it is on a drive which is not there, as one is that is kept in a
// drawer. Nothing is wrong with it.
type RepoError struct {
	Repo      string `json:"repo,omitempty"`
	Error     string `json:"error"`
	Kept      bool   `json:"kept,omitempty"`
	Unplugged bool   `json:"unplugged,omitempty"`
}

// snapshotList is what the Snapshots cache holds: the rows, and the
// repositories that could not be read for them.
type snapshotList struct {
	snaps  []SnapshotView
	errors []RepoError
}

// lastListed is each repository's most recent successful snapshot listing.
//
// A listing that fails is a statement about the link, not the repository. The
// screens used to treat it as the latter: with the box offline, a password
// missing or a timeout, Snapshots said "No snapshots yet". So a failed
// repository keeps what it last said, and the screen says that is what it is
// showing.
var lastListed = struct {
	sync.Mutex
	m map[string][]restic.Snapshot
}{m: map[string][]restic.Snapshot{}}

// listSnapshots lists one repository, falling back to its last good listing
// when it cannot be read. kept reports that the fallback was used.
func listSnapshots(ctx context.Context, cfg *config.Config, r config.Repo) (snaps []restic.Snapshot, kept bool, err error) {
	key := r.Name + "\x00" + r.URL
	repo, err := storage.Open(cfg, r)
	if err == nil {
		snaps, err = repo.Snapshots(ctx)
	}
	lastListed.Lock()
	defer lastListed.Unlock()
	if err == nil {
		lastListed.m[key] = snaps
		return snaps, false, nil
	}
	old, ok := lastListed.m[key]
	return old, ok, err
}

func (a *App) loadSnapshots() snapshotList {
	var out snapshotList
	cfg, err := a.cfg()
	if err != nil {
		out.errors = append(out.errors, RepoError{Error: "the settings can't be read: " + err.Error()})
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// One SSH round trip per repository, and they do not depend on each other,
	// so they run together rather than one after the other.
	per := make([][]SnapshotView, len(cfg.Repos))
	errs := make([]*RepoError, len(cfg.Repos))
	var wg sync.WaitGroup
	for i, r := range cfg.Repos {
		// Another machine's snapshots, with that machine's paths: nothing here
		// can be restored to where it came from. Settings shows the repository.
		// What its owner took back has none left.
		if r.External || r.TakenBack != nil {
			continue
		}
		wg.Add(1)
		go func(i int, r config.Repo) {
			defer wg.Done()
			snaps, kept, err := listSnapshots(ctx, cfg, r)
			if err != nil {
				// Should its owner have taken it back, this list is read again without it.
				if repo, _ := openRepo(cfg, r.Name); repo != nil {
					err = a.whyGone(cfg, r.Name, repo, err)
				}
				errs[i] = &RepoError{Repo: r.Name, Error: text(err), Kept: kept}
				if _, errs[i].Unplugged = errors.AsType[*storage.AbsentError](err); !errs[i].Unplugged {
					log.Printf("backups: %s: %v", r.Name, err)
				}
			}
			for _, s := range snaps {
				if s.Mending() {
					continue // a repair keeps files in it until it is done
				}
				per[i] = append(per[i], SnapshotView{
					ID: s.ShortID, Repo: r.Name, Label: snapshotLabel(cfg, r.Name, s),
					When: humanTime(s.Time), Unix: s.Time.Unix(),
					Ago:   humanSince(s.Time),
					Tags:  s.Tags,
					Paths: s.Paths,
				})
			}
		}(i, r)
	}
	wg.Wait()

	for i, p := range per {
		out.snaps = append(out.snaps, p...)
		if errs[i] != nil {
			out.errors = append(out.errors, *errs[i])
		}
	}
	// Newest first by the exact time, then by repository and ID. When is
	// only to the minute, and the repositories are read in parallel, so
	// sorting on it let snapshots from the same minute swap places on every
	// refresh.
	slices.SortFunc(out.snaps, func(a, b SnapshotView) int {
		if c := cmp.Compare(b.Unix, a.Unix); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// ---------------------------------------------------------------- activity

// ActivityQuery picks which runs Activity returns. Empty fields match
// everything.
type ActivityQuery struct {
	// Source is a source's ID, or "repo:<name>" for a repository's upkeep.
	Source string `json:"source"`
	Action string `json:"action"`
	// Outcome is an outcome, or "problems" for failed and partial runs,
	// "stopped" for cancelled and interrupted ones, or "unchanged".
	Outcome string `json:"outcome"`
	// Offset and Limit page through what matches, newest first.
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

// ActivitySource is one entry in Activity's source filter.
type ActivitySource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Repo is set for a repository's upkeep rather than a source.
	Repo bool `json:"repo,omitempty"`
}

// ActivityView is one page of the run history, or why it could not be read.
type ActivityView struct {
	Runs []history.Run `json:"runs"`
	// Total is how many runs match, so the page can say how many more
	// there are.
	Total int `json:"total"`
	// Sources is everything the history can be filtered by.
	Sources []ActivitySource `json:"sources"`
	Error   string           `json:"error,omitempty"`
}

// activityPage is how many runs a page holds when the query does not say.
const activityPage = 200

// Activity is the run history, filtered and a page at a time. It used to be
// the newest hundred runs and nothing else, so "every failure of this source
// this month" could not be asked, and a week of hourly backups pushed last
// month out of reach.
//
// An unreadable log is said as such: returning no runs made the screen say
// "No runs recorded yet", which for a log that exists and cannot be read is
// the opposite of the truth.
func (a *App) Activity(q ActivityQuery) ActivityView {
	log, err := history.Default()
	if err != nil {
		return ActivityView{Error: err.Error()}
	}
	runs, err := log.Recent(0)
	if err != nil {
		return ActivityView{Error: err.Error()}
	}
	view := ActivityView{Sources: activitySources(a, runs)}
	var matched []history.Run
	for _, r := range runs {
		if (q.Source == "" || activitySource(r) == q.Source) &&
			(q.Action == "" || string(r.Action) == q.Action) &&
			outcomeIs(r, q.Outcome) {
			matched = append(matched, r)
		}
	}
	// Folded after filtering, so that a run of unchanged checks broken only
	// by runs filtered out is still one row.
	matched = history.Quiet(matched, 0)
	view.Total = len(matched)
	limit := q.Limit
	if limit <= 0 {
		limit = activityPage
	}
	from := min(max(q.Offset, 0), len(matched))
	view.Runs = matched[from:min(from+limit, len(matched))]
	return view
}

// activitySource is what a run is filed under in Activity's source filter:
// the source it was a backup, archive or restore of, or the repository it
// was upkeep of. A restore of a whole snapshot names no source.
func activitySource(r history.Run) string {
	id := r.SourceID
	// A restore from Files is filed under its group, "<repo>/source:<id>".
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	for _, p := range []string{"source:", "aged:", "rest:"} {
		if rest, ok := strings.CutPrefix(id, p); ok {
			return rest
		}
	}
	if strings.HasPrefix(id, "snapshot:") {
		return ""
	}
	return id
}

// outcomeIs reports whether a run matches an outcome filter.
func outcomeIs(r history.Run, want string) bool {
	// Storage that was taken back is a deletion that went well, for whoever owns it. Who
	// had their backups there looks for it among what went wrong, and so for any that were
	// found to be gone, or stayed behind when their storage moved.
	lost := r.Action == history.ActionDelete && (strings.HasPrefix(r.SourceID, history.RepoID("")) || !r.Found.IsZero() || r.LeftBehind)
	switch want {
	case "":
		return true
	case "problems":
		return lost || !r.Interrupted && (r.Outcome == history.OutcomeFailed || r.Outcome == history.OutcomePartial)
	case "stopped":
		return r.Interrupted || r.Outcome == history.OutcomeCancelled
	case "unchanged":
		return r.Unchanged
	}
	return !lost && !r.Interrupted && string(r.Outcome) == want
}

// activitySources lists everything in the history that can be filtered by:
// sources under their current names, sources since removed under the last
// name they ran with, then repositories.
func activitySources(a *App, runs []history.Run) []ActivitySource {
	names := map[string]string{}
	if cfg, err := a.cfg(); err == nil {
		for _, s := range cfg.Sources {
			names[s.ID] = s.Name
		}
	}
	seen := map[string]bool{}
	var sources, repos []ActivitySource
	for _, r := range runs { // newest first, so a removed source gets its last name
		id := activitySource(r)
		if id == "" || seen[id] {
			continue
		}
		if rest, ok := strings.CutPrefix(id, "repo:"); ok {
			seen[id] = true
			repos = append(repos, ActivitySource{ID: id, Name: rest, Repo: true})
			continue
		}
		if strings.HasPrefix(id, spaceJob("")) { // a part of a repository that somebody else had
			seen[id] = true
			repos = append(repos, ActivitySource{ID: id, Name: r.SourceName, Repo: true})
			continue
		}
		name := names[id]
		if name == "" {
			// A restore from Files is named after what it restored, not the
			// source; wait for a run that names the source itself.
			if r.SourceID != id {
				continue
			}
			name = r.SourceName
		}
		seen[id] = true
		sources = append(sources, ActivitySource{ID: id, Name: name})
	}
	byName := func(a, b ActivitySource) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	}
	slices.SortFunc(sources, byName)
	slices.SortFunc(repos, byName)
	return append(sources, repos...)
}

// ---------------------------------------------------------------- settings

// SettingsView bundles preferences with the repositories they apply to.
type SettingsView struct {
	Settings config.Settings `json:"settings"`
	Storage  []StorageView   `json:"storage"`
	// Targets is the part of it that a category's folders can be sent to.
	Targets []Target `json:"targets"`
	// NoStorage is none of those being one to back up to, as on SourcesView.
	NoStorage bool `json:"noStorage"`
	// Spaces is how many spaces were given away here, those too that were taken back and
	// are still on the list.
	Spaces int `json:"spaces"`
	// NeedsMaintenanceKey is any of them taking that key to delete from.
	NeedsMaintenanceKey bool `json:"needsMaintenanceKey"`
	// ConfigNote is DashboardView's. A slip in a change made to the file by hand
	// puts it back as it was, which on its own looks like nothing was written.
	ConfigNote string `json:"configNote,omitempty"`
	// Categories are the defaults sources start from, editable here.
	Categories []CategoryView `json:"categories"`
	Restic     string         `json:"restic"`
	Schedule   ScheduleStatus `json:"schedule"`
	// ExePath and Portable answer "which copy of this am I looking at".
	// Portable means it is one that nobody installed, as in a build directory,
	// which is exactly the state that made autostart point at a file every
	// rebuild replaced.
	ExePath  string `json:"exePath,omitempty"`
	Portable bool   `json:"portable"`
	// NewVersions is nil in a Spareshelf that does not look for any.
	NewVersions *NewVersions `json:"newVersions,omitempty"`
	Error       string       `json:"error,omitempty"`
}

// CategoryView is one category's defaults, as the Settings screen edits them.
type CategoryView struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Colour        string           `json:"colour"`
	Schedule      string           `json:"schedule"`
	ScheduleLabel string           `json:"scheduleLabel"`
	Priority      string           `json:"priority"`
	Retention     config.Retention `json:"retention"`
	// Sources is how many sources are in it, and Inheriting how many of
	// those run on its schedule rather than one of their own: who a change
	// here actually moves.
	Sources    int `json:"sources"`
	Inheriting int `json:"inheriting"`
	// Storage is where its folders are backed up to, the first one first.
	Storage []string `json:"storage"`
}

// StorageView is one storage, as the Settings screen lists it.
type StorageView struct {
	Name          string `json:"name"`
	Where         string `json:"where"`
	CapacityBytes int64  `json:"capacityBytes,omitempty"`
	External      bool   `json:"external"`
	// SignIn is what it is signed in to with, as whoever runs it calls that, or
	// "" where nobody signs in or a key does it. KeyID is what goes with one of
	// S3 storage.
	SignIn string `json:"signIn,omitempty"`
	KeyID  string `json:"keyId,omitempty"`
	// Guarded is storage that lets nothing be deleted until the maintenance key
	// opens it for a moment. A cleanup says so before it starts.
	Guarded bool `json:"guarded"`
	// SheetDue is its recovery sheet not having been kept yet, and SheetAmiss what is
	// wrong with the one that was, see config.Repo.
	SheetDue   bool   `json:"sheetDue"`
	SheetAmiss string `json:"sheetAmiss,omitempty"`
	// LentBy is whose storage it is, where somebody gave this PC a part of theirs,
	// LimitBytes how much of it, and Stopped that they let nothing more in.
	LentBy     string `json:"lentBy,omitempty"`
	LimitBytes int64  `json:"limitBytes,omitempty"`
	Stopped    bool   `json:"stopped,omitempty"`
	// TakenBack is when they took it back, or nil.
	TakenBack *time.Time `json:"takenBack,omitempty"`
	// Given is what others were given of it.
	Given []config.Space `json:"given"`
	// Away is whether it is somewhere else than this PC, see storage.Away.
	Away bool `json:"away"`
	// OverInternet is that the limit for uploads counts for it.
	OverInternet bool `json:"overInternet"`
	// Movable is that Spareshelf can go on with it where it is now, once it has moved.
	Movable bool `json:"movable"`
}

func (a *App) Settings() SettingsView {
	exe, _ := os.Executable()
	cfg, err := a.cfg()
	if err != nil {
		// Which Spareshelf this is can be the very reason.
		return SettingsView{Error: err.Error(), Schedule: a.ScheduleStatus(), ExePath: exe, Portable: !installedPath(exe)}
	}
	on := devicesOf(cfg)
	v := SettingsView{
		Settings: cfg.Settings, Storage: []StorageView{}, Targets: targets(cfg, on), Restic: restic.Program(cfg.ResticBinary),
		NoStorage: cfg.FirstBackupRepo() == "", ConfigNote: config.Recovered(), Spaces: len(cfg.Spaces),
		NeedsMaintenanceKey: maintenance.NeedsKey(cfg.Repos),
		Schedule:            a.ScheduleStatus(),
		ExePath:             exe,
		Portable:            !installedPath(exe),
		NewVersions:         versions.view(),
	}
	amiss := map[string]string{}
	for _, s := range cfg.SheetsAmiss() {
		amiss[s.Name] = s.Why
	}
	for _, r := range cfg.Repos {
		sv := StorageView{Name: r.Name, Where: storage.Place(r), CapacityBytes: r.CapacityBytes, External: r.External,
			Guarded: maintenance.NeedsKey([]config.Repo{r}), SheetDue: r.SheetDue && r.TakenBack == nil, SheetAmiss: amiss[r.Name],
			LentBy: r.LentBy, LimitBytes: r.LimitBytes, Stopped: r.Stopped, Given: cfg.Given(r.Name), Away: on.away(r),
			OverInternet: storage.OverNetwork(r) && on.away(r), Movable: movable(r)}
		if r.TakenBack != nil {
			sv.TakenBack, sv.Stopped = &r.TakenBack.At, false
		}
		if r.Account != "" {
			sv.SignIn = storage.SecretWords(r)
		}
		if r.Backend == "s3" {
			sv.KeyID = r.Account
		}
		v.Storage = append(v.Storage, sv)
	}
	for _, c := range cfg.Categories {
		cv := CategoryView{
			ID: c.ID, Name: c.Name, Colour: c.Colour,
			Schedule: c.Schedule, ScheduleLabel: schedule.Describe(c.Schedule),
			Priority: string(c.Priority), Retention: c.Retention,
			Storage: append([]string{}, cfg.Resolve(config.Source{Category: c.ID}).Storages()...),
		}
		if !c.Priority.Valid() {
			cv.Priority = string(config.PriorityNormal)
		}
		if c.Retention.IsZero() {
			cv.Retention = config.DefaultFor(config.Priority(cv.Priority))
		}
		for _, src := range cfg.Sources {
			if src.Category == c.ID {
				cv.Sources++
				if src.Schedule == "" {
					cv.Inheriting++
				}
			}
		}
		v.Categories = append(v.Categories, cv)
	}
	return v
}

// SaveSettings persists preferences, clamping the connection count.
//
// The ceiling is 8 because throughput stops improving well before it: see
// restic.SeedConnections.
//
// It is *not* about the 10 connections that a Hetzner Storage Box allows per
// account. Over SFTP each stream really is a connection of its own, but through
// rclone a whole repository is served over one multiplexed SSH channel: three
// operations at once, against two repositories, held exactly one ssh process
// between them.
func (a *App) SaveSettings(s config.Settings) string {
	if msg := checkMonitorURL(s.HealthchecksURL); msg != "" {
		return msg
	}
	s.HealthchecksURL = strings.TrimSpace(s.HealthchecksURL)
	if s.Connections < 1 {
		s.Connections = 1
	}
	if s.Connections > 8 {
		s.Connections = 8
	}
	// Beyond about 16 the queue depth stops helping and just multiplies memory
	// use, since each concurrent reader holds a chunk buffer.
	if s.ReadConcurrency < 1 {
		s.ReadConcurrency = 8
	}
	if s.ReadConcurrency > 16 {
		s.ReadConcurrency = 16
	}
	// Zero is a real answer for both of these — "never verify" and "never
	// prune" — so they are only bounded from above, where a typo could
	// otherwise schedule something a century out and look like it worked.
	if s.CheckEveryDays < 0 {
		s.CheckEveryDays = 0
	}
	if s.CheckEveryDays > 365 {
		s.CheckEveryDays = 365
	}
	if s.PruneEveryDays < 0 {
		s.PruneEveryDays = 0
	}
	if s.PruneEveryDays > 365 {
		s.PruneEveryDays = 365
	}
	s.UploadLimit = min(max(s.UploadLimit, 0), 10_000) // more than any line at home has
	newLimit := false
	err := a.updateCfg(func(cfg *config.Config) error {
		// The pause flag is owned by SetSchedulePaused and the tray menu, not by
		// this form. Taking it from the payload would mean that opening Settings,
		// pausing from the tray, then pressing Save silently resumed the schedule —
		// a stale field in a form quietly undoing a deliberate action.
		s.SchedulePaused = cfg.Settings.SchedulePaused
		// Sessions has no field on the form, so the payload always carries zero;
		// taking it would reset a hand-set value on every save.
		s.Sessions = cfg.Settings.Sessions

		newLimit = s.UploadLimit != cfg.Settings.UploadLimit
		cfg.Settings = s
		return nil
	})
	if err != nil {
		return err.Error()
	}
	if newLimit {
		a.reroute()
	}
	// The gaming throttle, the schedule and the maintenance key all live here, so
	// re-evaluate rather than leaving the status stale until the next tick.
	sched.retry()
	// A new or changed monitoring URL hears from Spareshelf at once, not in
	// half an hour.
	beat.poke()
	versions.again()
	return ""
}

// ---------------------------------------------------------------- helpers

// humanTime is a date and time as the screens show them.
func humanTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2 Jan 2006, 15:04")
}

func humanSince(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// humanUntil describes a moment in the near future.
//
// It says "tomorrow 04:00" rather than "in 14 h 12 min" because the question
// being asked of a schedule is "when", not "how long" — and a relative figure
// forces the reader to do the arithmetic the interface should have done.
func humanUntil(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case d <= 0:
		return "due"
	case d < time.Minute:
		return "in under a minute"
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()))
	}
	return humanWhen(t, now)
}

// humanWhen names a future moment by its day: "today 04:00", "tomorrow
// 04:00", "Mon 04:00" within the week, "2 Jan 04:00" beyond it, and the year
// too when it is not this one.
//
// It counts calendar days. It used to compare day-of-year numbers, which
// called anything in another year "tomorrow" — a weekly run on 3 January
// read as tomorrow from late December — and anything from 2 to 365 days away
// "Mon 15:04", as though it were this week.
func humanWhen(t, now time.Time) string {
	t = t.In(now.Location())
	// Noon on each date, so a daylight-saving change cannot tip the
	// difference across a whole number of days.
	day := func(x time.Time) time.Time { return time.Date(x.Year(), x.Month(), x.Day(), 12, 0, 0, 0, x.Location()) }
	days := int(math.Round(day(t).Sub(day(now)).Hours() / 24))
	switch {
	case days <= 0:
		return "today " + t.Format("15:04")
	case days == 1:
		return "tomorrow " + t.Format("15:04")
	case days < 7:
		return t.Format("Mon 15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan 15:04")
	default:
		return t.Format("2 Jan 2006 15:04")
	}
}

func filepathBase(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '\\' || p[i] == '/' {
			if i == len(p)-1 {
				return filepathBase(p[:i])
			}
			return p[i+1:]
		}
	}
	return p
}

// installedPath reports whether the executable is an installed one: where the
// installer puts it by itself, or beside the uninstaller it leaves in the folder
// it was told to use instead.
//
// Used only to tell the user which copy they are looking at. A build in
// gui\bin works perfectly well; the distinction matters because that directory
// is gitignored and replaced on every build, so a sign-in entry pointing into
// it breaks without saying anything.
func installedPath(exe string) bool {
	if exe == "" {
		return false
	}
	dir := filepath.Dir(exe)
	if local := os.Getenv("LOCALAPPDATA"); local != "" && config.Covers(filepath.Join(local, "Programs", "Spareshelf"), dir) {
		return true
	}
	beside, _ := os.ReadDir(dir)
	return slices.ContainsFunc(beside, func(e os.DirEntry) bool {
		name := strings.ToLower(e.Name())
		return strings.HasPrefix(name, "unins") && strings.HasSuffix(name, ".exe")
	})
}

// ageOutWhat names a set of file types the way a person would.
func ageOutWhat(exts []string) string {
	video := map[string]bool{".mp4": true, ".mkv": true, ".mov": true, ".avi": true, ".webm": true, ".m4v": true, ".wmv": true}
	var names []string
	all := true
	for _, e := range exts {
		e = strings.ToLower(e)
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		all = all && video[e]
		names = append(names, strings.ToUpper(strings.TrimPrefix(e, ".")))
	}
	if all {
		return "Videos"
	}
	return strings.Join(names, ", ") + " files"
}
