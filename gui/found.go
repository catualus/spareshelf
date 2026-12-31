package main

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/restic"
)

// unread reports storage in which nobody has looked yet, on this PC, whether there is
// something of its folders. That there is no backup there is not to be said until then.
func unread(cfg *config.Config, repo string) bool {
	r, ok := cfg.Repo(repo)
	return ok && !r.External && r.TakenBack == nil && !files.knows(repo)
}

// unknown reports a backup that this PC knows nothing of, without that saying that there is
// none.
func unknown(cfg *config.Config, c report.Copy) bool {
	return c.NeverRun && !c.Deleted && unread(cfg, c.Repo)
}

// contents is what one storage has in it, by what it said when it was asked.
type contents struct {
	asked  time.Time
	groups []*filesGroup
	ids    map[string]bool // see has
	// movedAt is the config.Repo.MovedAt that it was asked under, which tells whether that was
	// where it is now. moved is that it says this for the first time since: what is missing was
	// not copied there, and nobody deleted it.
	movedAt time.Time
	moved   bool
}

func newContents(asked time.Time, groups []*filesGroup) contents {
	c := contents{asked: asked, groups: groups, ids: map[string]bool{}}
	for _, g := range groups {
		g.Read = asked
		for _, s := range g.Snaps {
			c.ids[short(s.ID)], c.ids[short(s.Original)] = true, true
		}
	}
	return c
}

// has reports whether a backup is in there, whoever's it is by now. One that somebody took
// something out of is, by the ID that it had before.
func (c contents) has(id string) bool { return id != "" && c.ids[short(id)] }

// elsewhere reports that a storage was asked where it no longer is. That is over with, and
// none of what is there now is to be taken for gone, or for back, because of it.
func (c contents) elsewhere(cfg *config.Config, repoName string) bool {
	r, ok := cfg.Repo(repoName)
	return ok && !c.movedAt.Equal(r.MovedAt)
}

// of is what is in there of a folder of this PC, or nil.
func (c contents) of(repoName, id string) *filesGroup {
	for _, g := range c.groups {
		if g.Key == sourceKey(repoName, id) {
			return g
		}
	}
	return nil
}

// folder is the same for one that there may be nothing of: it is then without any backups.
func (c contents) folder(repoName, id string) *filesGroup {
	if g := c.of(repoName, id); g != nil {
		return g
	}
	return &filesGroup{Key: sourceKey(repoName, id), Kind: "source", Repo: repoName, Read: c.asked}
}

// listing is what a storage has, by what ask hears from it of these folders.
//
// Before anything that this PC counts on is called gone, it is asked once more. A share that
// goes away right after restic has opened it has nothing in it, says restic.
func listing(cfg *config.Config, repoName string, sources []config.Source, ask func() ([]restic.Snapshot, error)) (has contents, err error) {
	for range 2 {
		asked := time.Now()
		snaps, err := ask()
		if err != nil {
			return contents{}, err
		}
		has = newContents(asked, groupSnapshots(cfg, repoName, snaps))
		if !has.anyGone(cfg, repoName, sources) {
			break
		}
	}
	return has, nil
}

// newest is the last backup in there of a folder, where it is now.
//
// One without a file in it is no copy of anything: it is what a backup leaves behind that
// could store nothing, which is in the history as one that failed. Nor is one of a folder
// that was somewhere else, which the one here only has its name in common with.
func (c contents) newest(cfg *config.Config, repoName string, src config.Source) (groupSnap, bool) {
	g := c.of(repoName, src.ID)
	if g == nil {
		return groupSnap{}, false
	}
	i := slices.IndexFunc(g.Snaps, func(s groupSnap) bool {
		return !s.Empty && restic.OfFolder(placesOf(cfg, s.Paths), src.Paths)
	})
	if i < 0 {
		return groupSnap{}, false
	}
	return g.Snaps[i], true
}

// last is when the last backup of a folder was that is in there, or zero. The history knows of
// its own ones when nothing had changed since.
func (c contents) last(cfg *config.Config, repoName, sourceID string) (when time.Time) {
	if logf, err := history.Default(); err == nil {
		if runs, err := logf.Recent(0); err == nil {
			there := history.Newest(runs, func(repo, id string) bool { return repo == repoName && c.has(id) })
			when = there[history.Place{Source: sourceID, Repo: repoName}].Started
		}
	}
	src, _ := cfg.Source(sourceID)
	if snap, any := c.newest(cfg, repoName, src); any && snap.Time.After(when) {
		when = snap.Time
	}
	return when
}

// lost reports that what is the last backup of a folder, by the history, is not in there.
// Where that was is not known of each.
func (c contents) lost(repoName string, last history.Run) bool {
	switch {
	case last.Repo != repoName:
		return false
	case last.SnapshotID == "": // nor is which it was
		return c.of(repoName, last.SourceID) == nil
	}
	return !c.has(last.SnapshotID)
}

// anyGone reports whether something that this PC counts on is not in a storage, by what that
// says of these folders: the last backup of one, or its archive. What is known already is not
// news.
func (c contents) anyGone(cfg *config.Config, repoName string, sources []config.Source) bool {
	var known history.Standings
	if logf, err := history.Default(); err == nil {
		if known, err = logf.Standings(); err != nil {
			log.Printf("files: what should be in %s: %v", repoName, err)
		}
	}
	return slices.ContainsFunc(sources, func(s config.Source) bool {
		src := cfg.Resolve(s)
		if !src.Archived {
			return c.lost(repoName, known.In(src.ID, repoName).Good)
		}
		if id := src.ArchiveIn(repoName); id == "" || c.has(id) {
			return false
		}
		was := archiveCopy(cfg, src.In(repoName))
		return !was.Gone && !was.Fallback
	})
}

// now is what a backup is called in there that somebody has taken something out of, or "" where
// it has the name it had, or is not in there.
func (c contents) now(id string) string {
	is := func(of string) bool { return id != "" && short(of) == short(id) }
	for _, g := range c.groups {
		if slices.ContainsFunc(g.Snaps, func(s groupSnap) bool { return is(s.ID) }) {
			return ""
		}
	}
	for _, g := range c.groups {
		if i := slices.IndexFunc(g.Snaps, func(s groupSnap) bool { return is(s.Original) }); i >= 0 {
			return g.Snaps[i].ID
		}
	}
	return ""
}

// followArchives writes down what the archives of this PC's folders are called now. The next
// time that something is taken out of one, nothing leads back to the name it was stored under,
// and it was called gone.
func (a *App) followArchives(byRepo map[string]contents) {
	type name struct{ id, repo, was, now string }
	cfg, err := a.cfg()
	if err != nil {
		return // the scheduler shows this
	}
	var others []name
	for _, s := range cfg.Sources {
		for repoName, has := range byRepo {
			was := cfg.Resolve(s).ArchiveIn(repoName)
			if now := has.now(was); s.Archived && now != "" && !has.elsewhere(cfg, repoName) {
				others = append(others, name{s.ID, repoName, was, now})
			}
		}
	}
	if len(others) == 0 {
		return
	}
	if err := a.updateCfg(func(c *config.Config) error {
		for _, o := range others {
			c.RenameArchive(o.id, o.repo, o.was, o.now)
		}
		return nil
	}); err != nil {
		log.Printf("files: %d archives have another name now, which could not be written down: %v", len(others), err)
	}
}

// takingIn is held while the history is told what is in storage, and while a storage is given
// another place: what was read in the one is not news about the other.
var takingIn sync.Mutex

// takeIn has the history say of this PC's folders what is in storage, and reports whether it
// did not before.
//
// A PC that was set up in the place of another goes on with that one's backups, and starts
// with a history that has nothing in it. Home told whoever had just lost a PC that not one of
// their folders had ever been backed up, and the monitor said so too, until each of them had
// been brought back and backed up again.
//
// The other way round, what this PC stored can be gone, and it was not this PC that deleted
// it: another one can, that uses the same storage, or whoever sets a NAS back to what it was
// a week ago. All pages went on saying that the folder was backed up last night. Nothing in
// it having changed since, it was a week until it was stored again.
func (a *App) takeIn(byRepo map[string]contents) bool {
	takingIn.Lock()
	defer takingIn.Unlock()
	cfg, err := a.cfg()
	if err != nil {
		return false // the scheduler shows this
	}
	logf, err := history.Default()
	if err != nil {
		return false
	}
	// A backup that is being made is in storage for a moment before it is in the history, and
	// one that is being deleted is gone for longer than that.
	underWay := map[history.Place]bool{}
	for repoName := range byRepo {
		for _, s := range cfg.Sources {
			underWay[history.Place{Source: s.ID, Repo: repoName}] = runner.holdsIn("backup", s.ID, repoName) ||
				runner.holds("archive", s.ID) || runner.holds("delete", sourceKey(repoName, s.ID))
		}
	}
	// So is what the command line is at.
	for _, r := range logf.Elsewhere() {
		if r.Action == history.ActionBackup || r.Action == history.ActionDelete {
			underWay[history.Place{Source: r.SourceID, Repo: r.Repo}] = true
		}
	}
	// Read after that: by the time a job is over, what it did is in here.
	runs, err := logf.Recent(0)
	if err != nil {
		log.Printf("files: whether the history knows of all these backups: %v", err)
		return false
	}
	// Whether the answer of a storage goes for what ended after it was asked is not known.
	now := time.Now()
	archives := map[string]bool{} // on record as such, and as no backup
	for _, r := range runs {
		if r.Action == history.ActionOffload && r.SnapshotID != "" {
			archives[r.Repo+"/"+short(r.SnapshotID)] = true
		}
		switch r.Action {
		case history.ActionBackup, history.ActionOffload, history.ActionDelete:
			if r.Started.Add(r.Duration).After(byRepo[r.Repo].asked) && !r.Started.After(now) {
				underWay[history.Place{Source: r.SourceID, Repo: r.Repo}] = true
			}
		}
	}

	known := history.StandingsBy(runs)
	left := history.Newest(runs, func(repo, id string) bool { return byRepo[repo].has(id) })
	passed := func(repoName string) bool { // all of it was taken back, or it is somewhere else by now
		return underWay[history.Place{Source: history.RepoID(repoName), Repo: repoName}] || byRepo[repoName].elsewhere(cfg, repoName)
	}
	settled := false
	for repoName, has := range byRepo {
		for _, s := range cfg.Sources {
			if s.ArchiveGoing[repoName] != "" && !underWay[history.Place{Source: s.ID, Repo: repoName}] && !passed(repoName) {
				a.settle(s.ID, repoName, has)
				settled = true
			}
		}
	}
	if settled { // one that is archived nowhere any more is a folder like the others from here on
		if cfg, err = a.cfg(); err != nil {
			return false
		}
	}
	told := false
	for _, repoName := range slices.Sorted(maps.Keys(byRepo)) {
		if passed(repoName) {
			continue
		}
		for _, s := range cfg.Sources {
			at := history.Place{Source: s.ID, Repo: repoName}
			st := known.In(s.ID, repoName)
			if s.ID == "" || underWay[at] || st.Good.Started.After(now) { // which a wrong clock wrote down
				continue
			}
			underWay[at] = true // should there be another of that ID
			for _, r := range byRepo[repoName].news(cfg, repoName, cfg.Resolve(s), st, left[at]) {
				if r.Action == history.ActionBackup {
					if s.Archived && (archives[repoName+"/"+short(r.SnapshotID)] || short(cfg.Resolve(s).ArchiveIn(repoName)) == short(r.SnapshotID)) {
						continue
					}
					log.Printf("files: %s has a backup of %s from %s that this PC did not count", repoName, s.Name, humanTime(r.Started))
				} else {
					log.Printf("files: %s does not have backup %s of %s any more", repoName, short(r.SnapshotID), s.Name)
					if !r.LeftBehind && cutOffSince(runs, at, st.Good, now) {
						r.Found, r.ErrorMessage = time.Time{}, "What was left by a deletion that did not get to its end."
					}
				}
				recordRun(r)
				told = true
			}
		}
	}
	return told
}

// settle writes down what came of deleting an archive, where the delete could not say so itself.
// has is what there is in the storage now.
func (a *App) settle(sourceID, repoName string, has contents) {
	if err := a.updateCfg(func(c *config.Config) error {
		src, _ := c.Source(sourceID)
		switch {
		case !src.ArchiveLeaves(repoName), has.has(src.ArchiveIn(repoName)):
			return c.ArchiveGoes(sourceID, repoName, false)
		case copyIn(c, src.In(repoName), has.folder(repoName, sourceID)).Gone:
			return c.LoseArchive(sourceID, repoName)
		}
		return c.DropArchive(sourceID, repoName)
	}); err != nil {
		log.Printf("files: that the archive of %s was deleted from %s could not be written down: %v", sourceID, repoName, err)
	}
}

// cutOffSince reports whether a folder's backups were being deleted here after the last that
// the history has of it, without that getting to its end. It can have got to more than it
// could say.
func cutOffSince(runs []history.Run, at history.Place, last history.Run, now time.Time) bool {
	return slices.ContainsFunc(runs, func(d history.Run) bool {
		return d.Action == history.ActionDelete && d.SourceID == at.Source && d.Repo == at.Repo &&
			d.Found.IsZero() && d.Left.IsZero() && !d.Emptied &&
			d.Started.After(last.Started) && d.Started.After(last.Found) && !d.Started.After(now)
	})
}

// news is what the history lacks of a folder to say what is in a storage: that the last
// backup it knows there is gone, that there is one which it does not count, or both. st is how
// the folder stands there by the history, and left the last run on record whose backup is there.
//
// An archived folder is not backed up any more, and what it comes back from is in the settings.
func (c contents) news(cfg *config.Config, repoName string, src config.Source, st history.Standing, left history.Run) []history.Run {
	was := st.Good
	lost := !src.Archived && c.lost(repoName, was)
	snap, any := c.newest(cfg, repoName, src)
	by := func(r history.Run) bool {
		return any && r.SnapshotID != "" && (short(snap.ID) == short(r.SnapshotID) || short(snap.Original) == short(r.SnapshotID))
	}
	run := func(r history.Run) history.Run {
		r.Found, r.Outcome, r.Repo = c.asked, history.OutcomeSuccess, repoName
		r.SourceID, r.SourceName, r.Category = src.ID, src.Name, src.Category
		return r
	}
	found := run(history.Run{Started: snap.Time, Action: history.ActionBackup, SnapshotID: snap.ID, Files: snap.Files, BytesTotal: snap.Bytes})
	if by(left) { // which is on record, and did not count
		found.ErrorMessage = fmt.Sprintf("It was gone from “%s”, and is there again.", repoName)
	}
	switch {
	case any && was.Started.IsZero():
		return []history.Run{found}
	case any && !by(was) && snap.Time.After(was.Started) && (lost || !st.Went.Started.IsZero()):
		// What was gone is back, or there is a newer one than that.
		return []history.Run{found}
	case !lost:
		return nil
	}

	if !left.Started.Before(was.Started) {
		left = history.Run{} // the history counts none of those that are newer than the last it knows
	}
	gone := run(history.Run{Started: c.asked, Action: history.ActionDelete, SnapshotID: was.SnapshotID, Left: left.Started})
	out := []history.Run{}
	if any && !by(left) && snap.Time.After(left.Started) {
		gone.Left, out = snap.Time, append(out, found)
	}
	gone.Emptied = gone.Left.IsZero()
	last := humanTime(gone.Left)
	switch {
	case c.moved && gone.Emptied:
		gone.ErrorMessage = fmt.Sprintf("“%s” is somewhere else now, and there is no backup of %s in it.", repoName, src.Name)
	case c.moved:
		gone.ErrorMessage = fmt.Sprintf("“%s” is somewhere else now, and the newest backups of %s didn't come along. "+
			"The last one there is from %s.", repoName, src.Name, last)
	case gone.Emptied:
		gone.ErrorMessage = fmt.Sprintf("All backups of %s are gone from “%s”, and Spareshelf on this PC didn't delete them.", src.Name, repoName)
	default:
		gone.ErrorMessage = fmt.Sprintf("The newest backups of %s are gone from “%s”, and Spareshelf on this PC didn't delete them. "+
			"The last one left there is from %s.", src.Name, repoName, last)
	}
	if c.moved { // and so did nobody else
		gone.Found, gone.LeftBehind = time.Time{}, true
	}
	return append([]history.Run{gone}, out...)
}
