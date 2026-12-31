package maintenance

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/schedule"
)

// Policy is what a cleanup of a repository keeps: for every folder of this PC
// that backs up to it, as much history as that folder is said to keep.
//
// It used to be one history for the whole repository, the deepest any folder
// in it asked for, which restic then applied to everything stored there. So
// what a folder was said to keep made no difference, and two PCs sharing the
// storage thinned each other's backups by their own settings.
//
// Backups it has no rule for are left alone: those of a folder that was
// removed from Spareshelf, recordings archived out of one, whatever another PC
// or a person at a command line put there. So are the ones a folder left
// behind when it moved, on this PC or to other storage: nothing adds to them
// any more. Each stays until someone deletes it, which is what removing a
// folder says will happen.
type Policy struct {
	// Folders is what it goes by for each folder, by source ID.
	Folders map[string]Folder
	// Mine reports whether a backup stored under a PC's name is this one's.
	Mine func(host string) bool
	// Made is how each backup this PC made went, by ID; see history.Log.Made.
	Made map[string]history.Outcome
}

// Folder is one folder a cleanup thins: where it is, and how much of its
// history it keeps.
type Folder struct {
	Paths []string
	Keep  config.Retention
}

// PolicyFor reads the policy for one repository from the settings, with made
// the record of the backups this PC has stored. A repository nothing backs up
// to has no upkeep to do, and is an error.
//
// An archived folder has no rule. Its files are nowhere but in its backups,
// and a cleanup once removed the one they had to come back from: it dated from
// before archives were tagged, so nothing told it from the backups on either
// side of it. Nor has one that was written into the settings file with no ID:
// its backups are filed like those that somebody made of it by hand.
func PolicyFor(cfg *config.Config, repoName string, made map[string]history.Outcome) (Policy, error) {
	p := Policy{Folders: map[string]Folder{}, Made: made, Mine: func(host string) bool { return cfg.Mine(repoName, host) }}
	used, archived := false, map[string]bool{}
	for _, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		if !rs.GoesTo(repoName) {
			continue
		}
		used = true
		archived[rs.ID] = archived[rs.ID] || rs.Archived
		// Two folders with one ID, as a file edited by hand can have them,
		// keep what either asks for: nothing tells their backups apart.
		f := p.Folders[rs.ID]
		p.Folders[rs.ID] = Folder{Paths: slices.Concat(f.Paths, rs.Paths), Keep: f.Keep.Deeper(rs.Retention)}
	}
	if !used {
		return Policy{}, fmt.Errorf("no folder backs up to %s, so nothing says how much history to keep in it", repoName)
	}
	maps.DeleteFunc(p.Folders, func(id string, _ Folder) bool { return id == "" || archived[id] })
	return p, nil
}

// standing is how good a copy of its folder a backup is. A cleanup counts each
// apart, so that a backup only ever makes room for one at least as good. The
// newest of a day was what stayed, whatever was in it, and where a folder keeps
// one backup, that was then all there was.
type standing int

const (
	// whole holds everything the folder had, but for what it skips.
	whole standing = iota
	// partial had to leave something out: a file that was open, a drive that
	// was unplugged.
	partial
	// empty holds no file at all.
	empty
	// elsewhere is not in this PC's record of what it made. A PC that replaces
	// another carries on under its name, and its first backup is of whatever
	// the folder holds on the first day, which is often next to nothing.
	elsewhere
	// ahead is dated in the future, by a clock that was wrong, and would be the
	// newest there is until that day comes.
	ahead
)

func (p Policy) standing(s restic.Snapshot, now time.Time) standing {
	how, here := p.Made[s.ID]
	switch {
	case s.Time.After(now.Add(schedule.ClockSlack)):
		return ahead
	case s.Empty():
		return empty
	case !here:
		return elsewhere
	case how != history.OutcomeSuccess:
		return partial
	}
	return whole
}

// Plan is what a cleanup does to what is stored, worked out before any of it
// is touched.
type Plan struct {
	// Remove is every backup that goes, oldest first.
	Remove []restic.Snapshot
	// Folders counts what stays and what goes, by source ID.
	Folders map[string]Tally
	// Others is how many backups another PC made, and Apart how many of this
	// one's no rule covers. Neither is touched.
	Others, Apart int
}

// Tally is one folder's part in a Plan.
type Tally struct{ Keep, Remove int }

// Plan works out what the policy removes from a repository holding snaps.
//
// What goes is settled here, by name, and nowhere else, so what was checked and
// shown is what is removed. A folder's history is counted per set of paths, as
// restic counts it: a folder that had a second path until last spring keeps
// the last backups that have it. And it is counted per standing.
func (p Policy) Plan(snaps []restic.Snapshot) Plan {
	plan := Plan{Folders: map[string]Tally{}}
	type set struct {
		source, paths string
		standing      standing
	}
	sets := map[set][]restic.Snapshot{}
	now := time.Now()
	for _, s := range snaps {
		if !p.Mine(s.Hostname) {
			plan.Others++
			continue
		}
		// By the folder's paths as well as the ID it is filed under. A folder
		// that is taken off the list leaves its backups behind, and one added
		// later could come by the same ID.
		id := restic.SourceOf(s.Tags)
		if f, ok := p.Folders[id]; !ok || !restic.OfFolder(s.Paths, f.Paths) {
			plan.Apart++
			continue
		}
		k := set{id, strings.Join(slices.Sorted(slices.Values(s.Paths)), "\n"), p.standing(s, now)}
		sets[k] = append(sets[k], s)
	}
	for k, of := range sets {
		keep := p.Folders[k.source].Keep
		if k.standing == elsewhere && !keep.IsZero() {
			// How those went is not known here, and a PC is often replaced
			// because it was failing, its last backups with it. So however few
			// the folder keeps, not only the last of them.
			keep = keep.Deeper(config.DefaultFor(config.PriorityNormal))
		}
		gone := thin(of, keep)
		t := plan.Folders[k.source]
		plan.Folders[k.source] = Tally{Keep: t.Keep + len(of) - len(gone), Remove: t.Remove + len(gone)}
		plan.Remove = append(plan.Remove, gone...)
	}
	slices.SortFunc(plan.Remove, func(a, b restic.Snapshot) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return plan
}

// thin is which of one folder's backups a history has no room for: all but the
// newest of each of that many days, weeks and months, not counting days with
// no backup.
//
// An archive stays whatever the history says. It was made to delete the files it
// holds, and the folder being back on this PC does not mean all of them are. It
// takes no other backup's place: in the history of this PC the last one is still
// the backup made that morning, which was gone once the archive stood for its day.
//
// Of the rest this is restic's own `forget --keep-daily --keep-weekly
// --keep-monthly`, down to keeping the oldest backup for as long as there is
// room, so that a young history reaches back to its beginning. restic
// applies one policy at a time, to whatever a filter matches, and here every
// folder has its own; TestThinningAgreesWithRestic holds the two together.
func thin(snaps []restic.Snapshot, keep config.Retention) []restic.Snapshot {
	// A history nobody has set keeps everything too.
	if keep.IsZero() || keep.Unlimited() {
		return nil
	}
	type bucket struct {
		left, last int
		of         func(time.Time) int
	}
	buckets := []bucket{
		{keep.Daily, -1, func(t time.Time) int { return t.Year()*10000 + int(t.Month())*100 + t.Day() }},
		{keep.Weekly, -1, func(t time.Time) int { y, w := t.ISOWeek(); return y*100 + w }},
		{keep.Monthly, -1, func(t time.Time) int { return t.Year()*100 + int(t.Month()) }},
	}
	newest := slices.DeleteFunc(slices.Clone(snaps), func(s restic.Snapshot) bool { return slices.Contains(s.Tags, restic.ArchiveTag) })
	slices.SortStableFunc(newest, func(a, b restic.Snapshot) int { return b.Time.Compare(a.Time) })

	var gone []restic.Snapshot
	for i, s := range newest {
		kept := false
		for j := range buckets {
			b := &buckets[j]
			if b.left <= 0 {
				continue
			}
			if at := b.of(s.Time); at != b.last || i == len(newest)-1 {
				b.last = at
				b.left--
				kept = true
			}
		}
		if !kept {
			gone = append(gone, s)
		}
	}
	return gone
}
