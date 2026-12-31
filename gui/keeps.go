package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// How much history each folder keeps: changing it, and what that removes.
// Whatever is past it is deleted from storage by the next prune, a month later
// and with nobody watching, so the question that shortens it says what goes.

// SetSourcePriority sets how important one folder is: critical, normal or
// bulk, or "" for the same as the rest of its category.
//
// How much of the folder's history is kept follows from that (see
// config.Category.Keeps), so a history written on the folder itself, which
// would outrank it, goes.
func (a *App) SetSourcePriority(id, priority string) string {
	if err := a.updateCfg(ofSource(id, priority)); err != nil {
		return err.Error()
	}
	sched.kick()
	return ""
}

// ofSource changes one folder's importance.
func ofSource(id, priority string) func(*config.Config) error {
	return func(cfg *config.Config) error {
		p := config.Priority(priority)
		if p != "" && !p.Valid() {
			return fmt.Errorf("%q is not a priority; use critical, normal or bulk", priority)
		}
		for i := range cfg.Sources {
			if cfg.Sources[i].ID == id {
				cfg.Sources[i].Priority, cfg.Sources[i].Retention = p, config.Retention{}
				return nil
			}
		}
		return config.ErrNoFolder
	}
}

// ofCategory changes one category's importance and how much it keeps.
func ofCategory(id string, p config.Priority, keep config.Retention) func(*config.Config) error {
	return func(cfg *config.Config) error {
		for i := range cfg.Categories {
			if cfg.Categories[i].ID == id {
				cfg.Categories[i].Priority, cfg.Categories[i].Retention = p, keep
				return nil
			}
		}
		return config.ErrNoCategory
	}
}

// PrunePreview is what the next prune would remove, by the list the Files
// screen has of what is stored.
type PrunePreview struct {
	// Known is false until the storage in question has been read since Spareshelf
	// started: a count made from last time's list would be a guess.
	Known   bool `json:"known"`
	Removes int  `json:"removes"`
	// Folders is how many of each folder's, the most first.
	Folders []FolderPruned `json:"folders"`
	// Fewer names the folders a change has keeping less history than now,
	// whether or not anything stored is past it yet.
	Fewer []string `json:"fewer"`
	// From is the storage that they go from, by name. Where it is not known what goes, it
	// is all the storage that less is kept in.
	From []string `json:"from"`
}

// FolderPruned is how many backups of one folder a prune would remove.
type FolderPruned struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// PreviewPrune is what a prune of one repository would remove now. Right after a backup, that
// was one fewer than then went: the list of what is stored is read again a little later.
func (a *App) PreviewPrune(repoName string) PrunePreview {
	files.catchUp(countWait)
	return a.previewPrune(repoName, nil)
}

// countWait is how long that takes at most, for whoever has pressed the button. Replaceable
// in tests.
var countWait = 10 * time.Second

// PreviewSourcePriority is what the next prune would remove that it would
// otherwise have left, if a folder's importance were this.
func (a *App) PreviewSourcePriority(id, priority string) PrunePreview {
	return a.previewPrune("", ofSource(id, priority))
}

// PreviewCategory is the same for a category's importance and history.
func (a *App) PreviewCategory(id, priority string, keep config.Retention) PrunePreview {
	return a.previewPrune("", ofCategory(id, config.Priority(priority), keep))
}

// PreviewAddFolder is the same for putting a folder on the list. It had
// backups if it was on it before, and those stayed while it was not.
func (a *App) PreviewAddFolder(dir string, as FolderChoices) PrunePreview {
	return a.previewPrune("", adding(dir, as, nil))
}

// PreviewSourceStorage is the same for sending a folder to these storages. What it left
// in one that it did not go to any more has all stayed. Sent there again, the folder
// brings its history along, and the next prune thins those backups like its others: a
// second storage cost a folder 41 of the 42 that were in it from years before, and the
// question that sent it there said that what is stored stays.
func (a *App) PreviewSourceStorage(id string, names []string) PrunePreview {
	files.waitRead(names, readWait)
	return a.previewPrune("", sending(id, names))
}

// PreviewCategoryStorage is the same for sending the folders of some categories, by the
// category's ID.
func (a *App) PreviewCategoryStorage(to map[string][]string) PrunePreview {
	var all []string
	for _, names := range to {
		all = append(all, names...)
	}
	files.waitRead(all, readWait)
	return a.previewPrune("", func(cfg *config.Config) error {
		for id, names := range to {
			if err := cfg.SendCategory(id, names); err != nil {
				return err
			}
		}
		return nil
	})
}

// readWait is how long a question about storage waits for that to be read. It has just
// been added then, and is being read already.
const readWait = 20 * time.Second

// previewPrune works out a prune of one repository, or of all of them. With a
// change, it is only what the change adds.
func (a *App) previewPrune(repoName string, change func(*config.Config) error) PrunePreview {
	p := PrunePreview{Folders: []FolderPruned{}, Fewer: []string{}, From: []string{}}
	cfg, err := a.cfg()
	if err != nil {
		return p
	}
	made, merr := madeHere()
	if merr != nil {
		made = map[string]history.Outcome{}
	}
	groups, listed := files.listedNow()
	groups = slices.DeleteFunc(groups, func(g *filesGroup) bool { return repoName != "" && g.Repo != repoName })
	gone := prunedFrom(cfg, groups, made)
	// The repositories the answer depends on.
	from := []string{repoName}
	if change != nil {
		from = nil
		already, before := gone, map[string]config.Source{}
		for _, s := range cfg.Sources {
			before[s.ID] = cfg.Resolve(s)
		}
		// Made to the copy just read, which is never saved.
		if err := change(cfg); err != nil {
			return p
		}
		for _, s := range cfg.Sources {
			rs := cfg.Resolve(s)
			if rs.Archived {
				continue // all that is stored of it stays
			}
			was, had := before[s.ID]
			fewer := had && !was.Retention.Within(rs.Retention)
			var less []string // where it keeps less than it did
			if fewer {
				less = rs.Storages()
			}
			for i, g := range groups {
				if g.Kind != "source" || g.PC != "" || groupID(g) != s.ID || !rs.GoesTo(g.Repo) || was.GoesTo(g.Repo) {
					continue
				}
				// It was not on the list, or did not go there, so all it has there stayed.
				if !rs.Retention.Unlimited() && !slices.Contains(less, g.Repo) {
					less = append(less, g.Repo)
				}
				// One that waits to be asked for may have nothing new there by the next prune.
				if !had || rs.Enabled && rs.Schedule != "" {
					groups[i] = backedUpNow(g, s.Name, made)
				}
			}
			if fewer || len(less) > 0 {
				p.Fewer = append(p.Fewer, s.Name)
				from = append(from, less...)
			}
		}
		gone = prunedFrom(cfg, groups, made)
		maps.DeleteFunc(gone, func(id string, _ pruned) bool { _, went := already[id]; return went })
	}
	// Nor is there a count without the run log, which says which backups are
	// whole. No prune runs without it either, but it can be back by the next.
	//
	// With no storage there is nothing to have read, and nothing in it to go. Nor is
	// there in storage that its owner took back.
	unread := func(repo string) bool {
		r, ok := cfg.Repo(repo)
		return repo != "" && !listed[repo] && !(ok && r.TakenBack != nil)
	}
	inOrder := func(repos []string) []string {
		out := []string{}
		for _, r := range cfg.Repos {
			if slices.Contains(repos, r.Name) {
				out = append(out, r.Name)
			}
		}
		return out
	}
	if merr != nil || slices.ContainsFunc(from, unread) {
		p.From = inOrder(from)
		return p
	}

	p.Known, p.Removes = true, len(gone)
	counts := map[string]int{}
	var repos []string
	for _, b := range gone {
		counts[b.folder]++
		repos = append(repos, b.repo)
	}
	p.From = inOrder(repos)
	for name, n := range counts {
		p.Folders = append(p.Folders, FolderPruned{Name: name, Count: n})
	}
	slices.SortFunc(p.Folders, func(a, b FolderPruned) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	return p
}

// backedUpNow is what a storage has of a folder once it goes there again under
// that name, with one more backup that went well, which made is told of. It is
// backed up as soon as it is added, or due there, and that one takes the place
// of the newest there was: where one is kept, none of the old ones stays.
func backedUpNow(g *filesGroup, name string, made map[string]history.Outcome) *filesGroup {
	const id = "the first after it is added"
	made[id] = history.OutcomeSuccess
	with := *g
	with.Name = name
	with.Snaps = slices.Insert(slices.Clone(g.Snaps), 0, groupSnap{ID: id, Time: time.Now(), Paths: g.latest().Paths})
	return &with
}

// pruned is a backup that a prune removes: the folder that it is of, by name, and the
// storage that it is in.
type pruned struct{ folder, repo string }

// prunedFrom is which of the listed backups a prune would remove, by ID. It asks
// the policy the prune itself goes by.
func prunedFrom(cfg *config.Config, groups []*filesGroup, made map[string]history.Outcome) map[string]pruned {
	gone := map[string]pruned{}
	for _, g := range groups {
		if g.Kind != "source" || g.PC != "" {
			continue // no folder's history decides about these
		}
		policy, err := maintenance.PolicyFor(cfg, g.Repo, made)
		if err != nil {
			continue // never pruned
		}
		snaps := make([]restic.Snapshot, 0, len(g.Snaps))
		for _, s := range g.Snaps {
			snap := restic.Snapshot{ID: s.ID, Time: s.Time, Paths: s.Paths, Hostname: cfg.NameIn(g.Repo), Tags: []string{g.Tag}}
			if s.Archive {
				snap.Tags = append(snap.Tags, restic.ArchiveTag)
			}
			if s.Empty {
				snap.Summary = &restic.SnapshotSummary{}
			}
			snaps = append(snaps, snap)
		}
		for _, s := range policy.Plan(snaps).Remove {
			gone[s.ID] = pruned{g.Name, g.Repo}
		}
	}
	return gone
}
