package main

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/storage"
)

// answers is what was found out last about this PC's folders, by whatever was asked about.
//
// Of a folder on a computer that is off, Windows takes most of a minute to say so, and the
// pages show what a backup came to as soon as it is over. So whatever has no answer yet is as
// it was the last time, and the pages are read again once that turns out to be wrong.
type answers struct {
	sync.Mutex
	yes   map[string]bool
	open  map[string]*question
	until map[string]time.Time // when it can be asked again: an answer is good for as long as it took
}

type question struct {
	since time.Time
	done  chan struct{}
	late  bool // somebody went on without the answer
}

func newAnswers() *answers {
	return &answers{yes: map[string]bool{}, open: map[string]*question{}, until: map[string]time.Time{}}
}

// hereWithin is how long a page waits for the answers. Replaceable in tests.
var hereWithin = 3 * time.Second

// about asks for all of them at once, and says which of them it is so of.
func (a *answers) about(keys []string, ask func(key string) bool) map[string]bool {
	var asked []*question
	a.Lock()
	for _, key := range keys {
		q := a.open[key]
		if q == nil {
			if time.Now().Before(a.until[key]) {
				continue
			}
			q = &question{since: time.Now(), done: make(chan struct{})}
			a.open[key] = q
			go func() {
				yes := ask(key)
				a.Lock()
				wrong := q.late && a.yes[key] != yes
				a.yes[key], a.until[key] = yes, time.Now().Add(time.Since(q.since))
				delete(a.open, key)
				close(q.done)
				a.Unlock()
				if wrong {
					learned()
				}
			}()
		}
		asked = append(asked, q)
	}
	a.Unlock()

	for _, q := range asked {
		select {
		case <-q.done:
		case <-time.After(time.Until(q.since.Add(hereWithin))):
		}
	}
	a.Lock()
	defer a.Unlock()
	for _, q := range asked {
		q.late = true // if there is an answer already, nobody looks at this any more
	}
	return maps.Clone(a.yes)
}

// whereabouts is which folders were not there, by their paths.
var whereabouts = newAnswers()

// askFolder asks for a folder. Replaceable in tests.
var askFolder = func(dir string) error { _, err := os.Stat(dir); return err }

// notThere is which of these folders do not exist, by the same test as foldersMissing.
func notThere(paths []string) map[string]bool {
	return whereabouts.about(paths, func(dir string) bool { return errors.Is(askFolder(dir), fs.ErrNotExist) })
}

// missingOf is those of a folder's paths that are among the ones that do not exist, and
// whether that is all of them.
func missingOf(paths []string, gone map[string]bool) (some []string, all bool) {
	for _, dir := range paths {
		if gone[dir] {
			some = append(some, dir)
		}
	}
	return some, len(some) > 0 && len(some) == len(paths)
}

// leftovers is which archived folders have files in them here all the same, by their IDs.
var leftovers = newAnswers()

// lookWithin is how long a folder is looked through for that. It is over at the first file
// that is found, unless there are only ones that it skips.
const lookWithin = 20 * time.Second

// stillInUse is which folders are archived and have files in them on this PC that are not
// ones they skip: whatever changed or was in use as their space was freed, or was saved there
// since. None of it is backed up, and their pages said that nothing was here.
func stillInUse(cfg *config.Config) map[string]bool {
	by, never := map[string]config.Source{}, storage.Never(cfg)
	var ids []string
	for _, s := range cfg.Sources {
		if s.Archived {
			by[s.ID], ids = cfg.Resolve(s), append(ids, s.ID)
		}
	}
	return leftovers.about(ids, func(id string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), lookWithin)
		defer cancel()
		return coverage.HasMore(ctx, by[id].Paths, slices.Concat(by[id].LeftOut(), never))
	})
}
