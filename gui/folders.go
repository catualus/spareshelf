package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
)

// What there is to decide about a folder, and about the categories that folders are in.
//
// All of it was asked once, one question after the other, when a folder was added. What it is
// called and which category it is in stayed as they were from then on, and there was no
// category but the three that a new install starts with.

// FolderChoices is what somebody has decided about a folder that is being added. Whatever is
// left empty comes from its category, and follows that when it changes.
type FolderChoices struct {
	// Name is what Spareshelf calls it, or "" for the folder's own name.
	Name     string `json:"name"`
	Category string `json:"category"`
	// Schedule is as for SetSourceSchedule, and Priority as for SetSourcePriority.
	Schedule string `json:"schedule"`
	Priority string `json:"priority"`
	// Storage is where it goes, or nothing for wherever its category does.
	Storage []string `json:"storage"`
	// Skip and Keep are the answers about what to leave out, as patterns: what was ticked
	// beyond the defaults, and which of the defaults were unticked.
	Skip []string `json:"skip"`
	Keep []string `json:"keep"`
}

// RenameFolder gives a folder another name in Spareshelf. The folder on disk keeps its own, and
// so does every backup of it.
func (a *App) RenameFolder(id, name string) string {
	return a.changed(func(cfg *config.Config) error { return cfg.RenameSource(id, name) })
}

// MoveFolder puts a folder into another category, and has it go by that one in all that it
// was not given itself.
func (a *App) MoveFolder(id, category string) string {
	return a.changed(moving(id, category))
}

// PreviewMoveFolder is what the next prune would remove that it would otherwise have left, if
// a folder were in this category.
func (a *App) PreviewMoveFolder(id, category string) PrunePreview {
	return a.previewPrune("", moving(id, category))
}

// moving puts a folder into a category, unless it is being archived and would go elsewhere
// there. Where that one has gone is written down on it in the end, over what was chosen
// meanwhile: see unlessArchiving.
func moving(id, category string) func(*config.Config) error {
	return stayingPut(func(cfg *config.Config) error { return cfg.MoveSource(id, category) })
}

// NewCategory is what came of adding a category.
type NewCategory struct {
	ID    string `json:"id"`
	Error string `json:"error,omitempty"`
}

// AddCategory adds a category of somebody's own.
func (a *App) AddCategory(name string) NewCategory {
	var added config.Category
	msg := a.changed(func(cfg *config.Config) (err error) {
		added, err = cfg.AddCategory(name)
		return err
	})
	if msg != "" {
		return NewCategory{Error: msg}
	}
	return NewCategory{ID: added.ID}
}

// RenameCategory gives a category another name.
func (a *App) RenameCategory(id, name string) string {
	return a.changed(func(cfg *config.Config) error { return cfg.RenameCategory(id, name) })
}

// RemoveCategory takes a category off the list. The folders that are in it go into another.
func (a *App) RemoveCategory(id, into string) string {
	return a.changed(removing(id, into))
}

// PreviewRemoveCategory is what the next prune would remove that it would otherwise have
// left, if the folders of a category were in another one.
func (a *App) PreviewRemoveCategory(id, into string) PrunePreview {
	return a.previewPrune("", removing(id, into))
}

func removing(id, into string) func(*config.Config) error {
	return stayingPut(func(cfg *config.Config) error { return cfg.RemoveCategory(id, into) })
}

// stayingPut is change, unless it sends a folder elsewhere that is being archived.
func stayingPut(change func(*config.Config) error) func(*config.Config) error {
	return func(cfg *config.Config) error {
		was := map[string][]string{}
		for _, s := range cfg.Sources {
			was[s.ID] = cfg.Resolve(s).Storages()
		}
		if err := change(cfg); err != nil {
			return err
		}
		for _, s := range cfg.Sources {
			if !slices.Equal(was[s.ID], cfg.Resolve(s).Storages()) && runner.holds("archive", s.ID) {
				return fmt.Errorf("%s is being archived. Change where it goes once that has finished.", s.Name)
			}
		}
		return nil
	}
}

// changed makes a change to folders or categories, and has everything that goes by them look
// again: what a page says of them, and what is due.
func (a *App) changed(how func(*config.Config) error) string {
	if err := a.updateCfg(how); err != nil {
		return err.Error()
	}
	storageChanged()
	return ""
}

// likely is the category that a folder is probably meant for, which spares most people the
// question: the one that most of the folders beside it are in, or the one that it is inside
// of. Without either on the list, code goes with the projects, and the rest wherever things
// are of normal importance.
func likely(cfg *config.Config, dir string, code bool) string {
	beside, votes := map[string]int{}, 0
	outer, within := 0, ""
	for _, s := range cfg.Sources {
		if _, ok := cfg.Category(s.Category); !ok {
			continue
		}
		for _, p := range s.Paths {
			p = filepath.FromSlash(p)
			switch {
			case strings.EqualFold(filepath.Dir(filepath.Clean(p)), filepath.Dir(filepath.Clean(dir))):
				beside[s.Category]++
				votes = max(votes, beside[s.Category])
			case config.Covers(p, dir) && len(p) > outer:
				outer, within = len(p), s.Category
			}
		}
	}
	if votes > 0 {
		for _, c := range cfg.Categories {
			if beside[c.ID] == votes {
				return c.ID
			}
		}
	}
	if _, ok := cfg.Category("projects"); ok && code && within == "" {
		return "projects"
	}
	if within != "" || len(cfg.Categories) == 0 {
		return within
	}
	for _, c := range cfg.Categories {
		if c.Priority == config.PriorityNormal || !c.Priority.Valid() {
			return c.ID
		}
	}
	return cfg.Categories[0].ID
}

// around is the folders on the list that dir is inside of, and those that are inside of it, by
// name. Both can be right, and mostly nobody meant it.
func around(cfg *config.Config, dir string) (within, holds []string) {
	within, holds = []string{}, []string{}
	for _, s := range cfg.Sources {
		if s.Archived {
			continue // there is nothing of it here
		}
		switch {
		case slices.ContainsFunc(s.Paths, func(p string) bool { return config.Covers(filepath.FromSlash(p), dir) }):
			within = append(within, s.Name)
		case slices.ContainsFunc(s.Paths, func(p string) bool { return config.Covers(dir, filepath.FromSlash(p)) }):
			holds = append(holds, s.Name)
		}
	}
	return within, holds
}
