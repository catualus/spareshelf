package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// Somebody who gave this PC a part of their storage can take it back, and everything in
// it is deleted then. To restic that is a folder with no repository in it, which every
// folder's backup and every check would go on failing at, while Home called the folders
// backed up. The owner's Spareshelf leaves a note there that says what happened.

// whyGone is err, or that the storage a job failed at was taken back by its owner. Then
// everything here is told of it.
func (a *App) whyGone(cfg *config.Config, name string, repo *restic.Repo, err error) error {
	r, ok := cfg.Repo(name)
	if !ok || err == nil || errors.Is(err, errCancelled) {
		return err
	}
	// Its own context: the job's may be what ran out.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err = storage.WhyGone(ctx, r, repo, err)
	if closed, ok := errors.AsType[*storage.ClosedError](err); ok && !(closed.TakenBack && a.tookBack(name)) {
		a.heard(r, 0, true)
	}
	return err
}

// heard has the settings go by what the owner of a storage says of it: how much of it there
// is, and whether nothing more may be stored there. r is the storage as it was when they were
// asked, and limit 0 where they were not asked for that.
//
// They can change both whenever they like. The size was the one from the invitation for good,
// in Settings and on a recovery sheet. And that they had stopped it came out when they turned
// a backup away, which a folder that is archived there never has.
func (a *App) heard(r config.Repo, limit int64, stopped bool) {
	news := func(now config.Repo) bool {
		return now.Name == r.Name && now.URL == r.URL && now.LentID == r.LentID && now.TakenBack == nil &&
			(now.Stopped != stopped || limit > 0 && now.LimitBytes != limit)
	}
	cfg, err := a.cfg()
	if err != nil || !slices.ContainsFunc(cfg.Repos, news) {
		return // mostly they say what they said the last time
	}
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Repos {
			if now := &c.Repos[i]; news(*now) {
				now.Stopped, now.LimitBytes = stopped, cmp.Or(limit, now.LimitBytes)
			}
		}
		return nil
	}); err != nil {
		log.Printf("storage: what the owner of %s says of it could not be written down: %v", r.Name, err)
		return
	}
	log.Printf("storage: the owner of %s says that it has %s, and that it is stopped: %t", r.Name, restic.Size(cmp.Or(limit, r.LimitBytes)), stopped)
}

// StoppedStorage is storage whose owner lets nothing more into it. What is there stays for
// now, and mostly the next thing is that they take it back.
type StoppedStorage struct {
	Name   string `json:"name"`
	LentBy string `json:"lentBy"`
	// Archived is what would be lost with it, because it is there and nowhere else.
	Archived []OnlyThere `json:"archived"`
}

// OnlyThere is a folder that is archived in one storage alone, or without an ID what a folder
// keeps moving to its archive.
type OnlyThere struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

// stoppedStorage is the storage in cfg that is, as far as its owner has been heard of. gone is
// the archives that are not where they were.
func stoppedStorage(cfg *config.Config, gone []LostArchive) []StoppedStorage {
	out := []StoppedStorage{}
	for _, r := range cfg.Repos {
		if !r.Stopped || r.TakenBack != nil {
			continue
		}
		s := StoppedStorage{Name: r.Name, LentBy: r.LentBy, Archived: []OnlyThere{}}
		for _, src := range onlyThere(cfg, gone, r.Name) {
			s.Archived = append(s.Archived, OnlyThere{src.ID, src.Name})
		}
		for _, name := range archivedAway(cfg, r.Name) {
			s.Archived = append(s.Archived, OnlyThere{Name: name})
		}
		out = append(out, s)
	}
	return out
}

// only is what of that somebody has to hear of who may lose it, or "".
func (s StoppedStorage) only() string {
	if len(s.Archived) == 0 {
		return ""
	}
	var names []string
	for _, a := range s.Archived {
		names = append(names, a.Name)
	}
	return ". Archived only there: " + someOf(names) + ". Bring " + plural(len(names), "it", "them") + " back while you can"
}

// takingBack is held while that is written down, so that two jobs that find out at once
// do not both do it.
var takingBack sync.Mutex

// tookBack has the history and the settings go by a storage having been taken back, and
// reports whether they do. No folder has a backup there any more, and one that was
// archived there, and nowhere else, is lost.
func (a *App) tookBack(name string) bool {
	takingBack.Lock()
	defer takingBack.Unlock()
	cfg, err := a.cfg()
	if err != nil {
		return false
	}
	r, ok := cfg.Repo(name)
	if !ok || r.LentBy == "" {
		return false
	}
	if r.TakenBack != nil {
		return true
	}
	repo, err := openRepo(cfg, name)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !storage.Lost(ctx, r, repo) {
		return false
	}

	// The history first. Should the settings not take it, it is found out once more, and
	// is in there twice. The other way round every folder would be called backed up.
	now := time.Now()
	runs, err := history.Default()
	if err == nil {
		err = runs.Append(history.Run{
			Started: now, Action: history.ActionDelete, SourceID: history.RepoID(name), SourceName: name, Repo: name,
			Outcome: history.OutcomeSuccess, Emptied: true, ErrorMessage: takenBack(r) + " and deleted the backups in it.",
		})
	}
	if err == nil {
		err = a.updateCfg(func(c *config.Config) error {
			gone := config.TakenBack{At: now, Archived: archivedAway(c, name)}
			for i := range c.Sources {
				s := &c.Sources[i]
				if !s.Archived || !c.Resolve(*s).GoesTo(name) {
					continue
				}
				if err := c.LoseArchive(s.ID, name); err != nil {
					return err
				}
				if s.Archived { // to other storage as well, and it comes back from there
					continue
				}
				gone.Archived = append(gone.Archived, s.Name)
				// There is nothing left of it to back up, and it would be called late for
				// good. What the archive left behind here is backed up like any other.
				s.Enabled = s.Enabled && !foldersMissing(s.Paths)
				if s.Repo == name && len(s.Also) == 0 { // which kept it with its archive
					s.Repo = ""
				}
			}
			if i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == name }); i >= 0 {
				c.Repos[i].TakenBack = &gone
			}
			return nil
		})
	}
	if err != nil {
		log.Printf("storage: %s was taken back, and that could not be written down: %v", name, err)
		return false
	}
	log.Printf("storage: %s was taken back by its owner", name)
	storageChanged()
	return true
}

// archivedAway is what was moved off this PC into a storage without its folder being
// archived: the old recordings of one, by the name that Files has for them.
//
// What other storage has as well is not lost. The one that was taken back cannot be asked
// for the names of its files any more, so this goes by what the list has of both: a night's
// recordings are as many files and as many bytes wherever they were moved to.
func archivedAway(cfg *config.Config, name string) (out []string) {
	groups := files.snapshotGroups()
	for _, g := range groups {
		if g.Repo != name || !isApart(g.Kind) || g.PC != "" {
			continue
		}
		var others []groupSnap
		for _, o := range groups {
			r, ok := cfg.Repo(o.Repo)
			if ok && r.TakenBack == nil && o.Repo != name && o.Key == o.Repo+strings.TrimPrefix(g.Key, name) {
				others = append(others, o.Snaps...)
			}
		}
		if slices.ContainsFunc(g.Snaps, func(night groupSnap) bool {
			return !night.merged() && !slices.ContainsFunc(others, func(o groupSnap) bool {
				return !o.merged() && night.Files > 0 && o.Files == night.Files && o.Bytes == night.Bytes
			})
		}) {
			out = append(out, g.Name)
		}
	}
	return out
}

// takenBack says of a storage that it was.
func takenBack(r config.Repo) string {
	return fmt.Sprintf("%s has taken back “%s”", r.LentBy, r.Name)
}

// foldersWait is takenBack for one with folders that would still be backed up to it. An older
// backup of theirs can be in other storage, so it does not say that they have none.
func foldersWait(r config.Repo) string { return takenBack(r) + notBackedUp }

const notBackedUp = ", so its folders are no longer backed up"

// LostStorage is storage that its owner took back, and deleted what was in it.
type LostStorage struct {
	Name   string    `json:"name"`
	LentBy string    `json:"lentBy"`
	At     time.Time `json:"at"`
	// Archived are the folders whose only copy was there, and Waiting is that others
	// would still be backed up to it, and have nowhere to go.
	Archived []string `json:"archived"`
	Waiting  bool     `json:"waiting"`
	// Fewer is how many folders went there that are in other storage as well. They lost
	// a copy, and have one left.
	Fewer int `json:"fewer,omitempty"`
}

// lost is the storage in cfg that is. It stays in there until somebody removes it, so
// that nobody misses it.
func lost(cfg *config.Config) []LostStorage {
	out := []LostStorage{}
	wanted := cfg.AwaitingOther()
	for _, r := range cfg.Repos {
		back := r.TakenBack
		if back == nil {
			continue
		}
		l := LostStorage{Name: r.Name, LentBy: r.LentBy, At: back.At,
			Archived: append([]string{}, back.Archived...),
			Waiting:  slices.ContainsFunc(wanted, func(w config.Repo) bool { return w.Name == r.Name })}
		for _, s := range cfg.Sources {
			if rs := cfg.Resolve(s); rs.GoesTo(r.Name) && (cfg.Backupable(s) || rs.Archived) {
				l.Fewer++
			}
		}
		out = append(out, l)
	}
	return out
}

// trouble is what came of that, or "" where nothing here was kept in it, and outside the same
// without its owner's name.
func (l LostStorage) trouble() (text, outside string) {
	came := ""
	if l.Waiting {
		came = notBackedUp
	}
	if len(l.Archived) > 0 {
		came += ". What was archived there is lost: " + someOf(l.Archived)
	}
	if came == "" {
		return "", ""
	}
	return takenBack(config.Repo{Name: l.Name, LentBy: l.LentBy}) + came, "“" + l.Name + "” was taken back by its owner" + came
}

// nowhere is why folders wait that would otherwise be backed up, where that is for want
// of storage to put them in, or "".
func nowhere(cfg *config.Config) string {
	if unplaced(cfg) > 0 {
		return config.ErrNoStorage.Error()
	}
	if gone := cfg.AwaitingOther(); len(gone) > 0 {
		return foldersWait(gone[0])
	}
	if wait := cfg.AwaitingSheet(); len(wait) > 0 {
		return needsSheet(wait[0])
	}
	return ""
}
