package report

import (
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/schedule"
	"github.com/catualus/spareshelf/internal/storage"
)

// Copy is how one of a folder's backups stands: the one in Repo. A folder has one for
// each storage that it goes to.
type Copy struct {
	// Repo is the storage it is in, by its name: "" where there is none to go to.
	Repo      string    `json:"repo"`
	LastRun   time.Time `json:"lastRun"`
	LastOK    bool      `json:"lastOk"`
	NeverRun  bool      `json:"neverRun"`
	Overdue   bool      `json:"overdue"`
	OverdueBy string    `json:"overdueBy,omitempty"`
	LastError string    `json:"lastError,omitempty"`
	// Partial is a last run that made its snapshot without some of the
	// source: files it could not read, or a folder not on this disk.
	// Skipped is how many items it could not read.
	Partial bool `json:"partial"`
	Skipped int  `json:"skipped,omitempty"`
	// LastGood is when the newest backup that worked was taken, which is
	// how far back a lost disk would take this source. LastRun can be a
	// failure, and then it says nothing about what is safe.
	LastGood time.Time `json:"lastGood"`
	// Deleted is a source whose backups were all deleted. A deleted backup
	// counts as never made in all of the above.
	Deleted bool `json:"deleted,omitempty"`
	// LeftBehind is, of a Deleted one, that nobody deleted anything: its storage has moved,
	// and nothing of the source came along.
	LeftBehind bool `json:"leftBehind,omitempty"`
	// Vanished is that they are gone, or the newest of them if there is a LastGood, without
	// this PC having deleted them. It is until there is a new one.
	Vanished bool `json:"vanished,omitempty"`
	// Waiting is a source that was never tried and will be without anyone
	// asking, as on a PC that was just set up: its first backup is still to
	// come. The application fills it in, since it runs the schedule.
	Waiting bool `json:"waiting,omitempty"`
	// Unread is a source that nothing is known of because what is in the storage has never
	// been read here, as on a PC that has taken another's place and can't get at it yet. It
	// may well have a backup there. The application fills this in as well.
	Unread bool `json:"unread,omitempty"`
	// Absent is the drive it is on, "the drive BACKUP", while that is not plugged in.
	Absent string `json:"absent,omitempty"`
	// Gone is that whoever lent the storage took it back: there is nothing in it, and
	// nothing will be.
	Gone bool `json:"gone,omitempty"`

	// Last and Good are the runs that all of this was read from.
	Last history.Run `json:"-"`
	Good history.Run `json:"-"`

	// apart is the storage of an archived folder that its archive is not in.
	apart bool
}

// fine reports a backup that worked, and is as new as the schedule wants it.
func (c Copy) fine() bool { return c.LastOK && !c.Overdue }

// Look is what has to be known to say how folders stand, read once for all of them.
type Look struct {
	standings history.Standings
	absent    map[string]string // the drive that storage is on, while that is not plugged in
	silent    map[string]bool   // the storage in the network that gives no answer
	gone      map[string]bool   // the storage that was taken back
	now       time.Time
}

// TakeLook reads it. A history that cannot be read has nothing in it. silent is the storage
// in the network that gave no answer when it was last needed, which only the application
// knows: nothing is asked here.
func TakeLook(cfg *config.Config, now time.Time, silent map[string]bool) Look {
	l := Look{absent: storage.Absent(cfg), silent: silent, gone: map[string]bool{}, now: now}
	for _, r := range cfg.Repos {
		if r.TakenBack != nil {
			l.gone[r.Name] = true
		}
	}
	if log, err := history.Default(); err == nil {
		if m, err := log.Standings(); err == nil {
			l.standings = m
		}
	}
	return l
}

// Drawer is how long a drive may be left unplugged before it is worth a word, as long as
// whatever it is for has a good backup somewhere else. One that is kept in a drawer, or at
// somebody else's, is the better for it: what gets into this PC does not get at that.
const Drawer = 30 * 24 * time.Hour

// Away is the same for storage in the network that gives no answer. A NAS at home is out of
// reach for as long as somebody has their laptop with them, which is no fault of its own.
const Away = 7 * 24 * time.Hour

// Of is how a folder stands, given its resolved source, and how each of its backups does. As
// a whole it stands as well as the best of them.
func (l Look) Of(s config.Source) (whole Copy, each []Copy) {
	var best Copy
	for i, in := range s.Each() {
		st := l.standings.In(in.ID, in.Repo)
		c := l.copyOf(in, st.Last, st.Good)
		c.Deleted, c.Absent, c.Gone = st.Deleted, l.absent[in.Repo], l.gone[in.Repo]
		c.Vanished = st.Vanished() && !c.Gone && !s.Archived // of which there are no new ones to be had
		c.LeftBehind = c.Deleted && st.Went.LeftBehind
		c.apart = s.Archived && in.ArchiveSnapshot == ""
		each = append(each, c)
		if i == 0 || c.better(best) {
			best = c
		}
	}
	if best.fine() {
		for i := range each {
			c := &each[i]
			old := l.now.Sub(c.LastGood)
			if c.Gone || c.Absent != "" && (c.LastGood.IsZero() || old <= Drawer) || l.silent[c.Repo] && old <= Away {
				c.Overdue, c.OverdueBy = false, ""
			}
		}
		return best, each
	}
	// The last good one may be in storage that the folder does not go to any more. It is no
	// worse for that, until there is one where the folder goes now.
	good, deleted := l.standings.Anywhere(s.ID)
	last := best.Last
	if last.Started.IsZero() {
		last = good
	}
	whole = l.copyOf(s, last, good)
	whole.Repo, whole.Absent, whole.Gone, whole.Deleted, whole.Vanished = best.Repo, best.Absent, best.Gone, deleted, best.Vanished
	whole.LeftBehind = deleted && best.LeftBehind
	return whole, each
}

// better reports whether a folder is better described by this backup of it than by o.
func (c Copy) better(o Copy) bool {
	rank := func(c Copy) int {
		switch {
		case c.Gone || c.apart: // whatever it once was
			return -1
		case c.fine() && !c.Partial:
			return 3
		case c.fine():
			return 2
		case !c.NeverRun:
			return 1
		}
		return 0
	}
	if r, or := rank(c), rank(o); r != or {
		return r > or
	}
	return c.LastGood.After(o.LastGood)
}

// copyOf reads how a folder stands off its last run and the last that worked.
func (l Look) copyOf(s config.Source, last, good history.Run) Copy {
	c := Copy{Repo: s.Repo, Last: last, Good: good, LastGood: good.Started, NeverRun: last.Started.IsZero()}
	if !c.NeverRun {
		c.LastRun = last.Started
		// Partial made its snapshot, so it is not a failure; it is not protected
		// either, and is counted on its own.
		c.LastOK = last.Worked()
		c.Partial = last.Outcome == history.OutcomePartial
		c.Skipped = last.ErrorCount
		if !c.LastOK || c.Partial {
			c.LastError = last.ErrorMessage
		}
	}
	// A source is overdue when its last good run is further back than its schedule
	// allows: see schedule.OverdueAfter, which the Sources screen and the monitor
	// use too. An archived source is not backed up, so it cannot be late. One with
	// nowhere to go is: that no backup of it can run is why it has none, not a
	// reason to leave it out.
	if !s.Backupable() || s.Schedule == "" {
		return c
	}
	switch {
	case c.NeverRun:
		c.Overdue, c.OverdueBy = true, "never run"
	case !schedule.Overdue(s.Schedule, c.LastGood, l.now):
	case c.LastGood.IsZero():
		c.Overdue, c.OverdueBy = true, "never succeeded"
	default:
		c.Overdue, c.OverdueBy = true, humanAge(l.now.Sub(c.LastGood))
	}
	return c
}
