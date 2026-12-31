package main

import (
	"context"
	"log"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// handed is what a backup of src hands to restic: its own folders and, as restic
// stores a link as a link, what the links in them lead to. followed is those links.
//
// It walks the whole folder, unless that was done lately, and stops when ctx ends.
func handed(ctx context.Context, cfg *config.Config, src config.Source) (paths []string, followed []coverage.Link, err error) {
	if src.FollowLinks != nil && !*src.FollowLinks {
		return src.Paths, nil, nil
	}
	return coverage.Expand(ctx, src.Paths, src.Excludes, files.had(cfg, src.ID))
}

// unreached is why a folder cannot be archived now: what one of the links in it leads to
// is not there, as when its drive is unplugged. The archive is the last backup of the
// folder, and a cleanup deletes the ones from before it, so what the link leads to would
// be in none.
func unreached(followed []coverage.Link) error {
	for _, l := range followed {
		if _, err := os.Stat(l.Target); err != nil {
			return &archive.GoneError{Path: l.Target, Link: l.Path, Err: err}
		}
	}
	return nil
}

// Coverage gaps are computed in the background and cached.
//
// The scan walks every file of every source, which can be hundreds of thousands,
// so doing it on each dashboard render would make the dashboard slow for a
// result that changes about as often as someone creates a junction. It runs at
// startup and after each backup instead, which is soon enough to catch a new
// one and never in the way.
var gaps = struct {
	mu   sync.Mutex
	list []CoverageGap
	// leads is where the links lead that are followed, by the folder's ID.
	leads map[string]leads
	when  time.Time
}{}

// leads is where the first few of a folder's links lead, and how many there are.
type leads struct {
	to  []string
	all int
}

// CoverageGap is data that looks backed up and is not.
type CoverageGap struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	Target string `json:"target"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
	// File is that the link leads to a single file, which is not a folder to add.
	File bool `json:"file,omitempty"`
	// Links is how many links in the folder it is about, where those are too many to name
	// one by one. Path is "" then, and Target names where the first few lead.
	Links int `json:"links,omitempty"`
}

// refreshCoverage rescans and caches. Safe to call from anywhere; it is cheap
// to call often because it does nothing if a scan ran recently.
func refreshCoverage(app *App, force bool) {
	gaps.mu.Lock()
	recent := time.Since(gaps.when) < 30*time.Minute
	gaps.mu.Unlock()
	if recent && !force {
		return
	}

	cfg, err := app.cfg()
	if err != nil {
		return
	}

	followed, open := map[string]leads{}, map[string][]coverage.Link{}
	var ids []string // of those with a gap, in order
	had := func(id string) []string { return files.had(cfg, id) }
	for _, l := range coverage.Scan(cfg, had) {
		if l.Followed {
			f := followed[l.SourceID]
			if f.all++; f.all <= mostNamed {
				f.to = append(f.to, l.Target)
			}
			followed[l.SourceID] = f
		}
		if l.Gap() {
			if open[l.SourceID] == nil {
				ids = append(ids, l.SourceID)
			}
			open[l.SourceID] = append(open[l.SourceID], l)
		}
	}
	var out []CoverageGap
	for _, id := range ids {
		out = append(out, gapsOf(open[id])...)
	}

	gaps.mu.Lock()
	// The list itself, not its length: one gap fixed as another appeared
	// kept the count and never told the dashboard.
	changed := !slices.Equal(out, gaps.list)
	gaps.list, gaps.leads, gaps.when = out, followed, time.Now()
	gaps.mu.Unlock()

	// The scan takes seconds over a hundred thousand files, so the dashboard has
	// usually rendered before it finishes. Without this the warning appears only
	// after a manual refresh, which for "some of your data is not backed up" is
	// close to not showing it at all.
	// Emitted when the list empties too, so a warning about a gap since
	// fixed comes down without a manual refresh.
	if changed {
		if app := application.Get(); app != nil {
			app.Event.Emit("coverage", out)
		}
	}
}

// gapsOf is what Home says of the links in one folder that lead to what nothing backs up. A
// folder can have thousands of them, one for each file of a modified game, say.
func gapsOf(links []coverage.Link) (out []CoverageGap) {
	if len(links) > mostNamed {
		all, to := CoverageGap{Source: links[0].SourceName, Links: len(links)}, make([]string, len(links))
		for i, l := range links {
			all.Files, all.Bytes, to[i] = all.Files+l.Files, all.Bytes+l.Bytes, l.Target
		}
		all.Target = someOf(to)
		log.Printf("coverage: %d links in %s lead to %s, and nothing backs that up — %d files, %s",
			all.Links, all.Source, all.Target, all.Files, humanBytes(all.Bytes))
		return []CoverageGap{all}
	}
	for _, l := range links {
		log.Printf("coverage: %s", l.Describe())
		info, err := os.Stat(l.Target)
		out = append(out, CoverageGap{
			Source: l.SourceName, Path: l.Path, Target: l.Target,
			Files: l.Files, Bytes: l.Bytes, File: err == nil && !info.IsDir(),
		})
	}
	return out
}

// CoverageGaps is what the dashboard shows.
func (a *App) CoverageGaps() []CoverageGap {
	gaps.mu.Lock()
	defer gaps.mu.Unlock()
	return gaps.list
}

// leadsTo is what is backed up along with a folder because links in it lead there, as the
// last scan found it: the first few, and how many there are.
func leadsTo(id string) (to []string, all int) {
	gaps.mu.Lock()
	defer gaps.mu.Unlock()
	return gaps.leads[id].to, gaps.leads[id].all
}

// RescanCoverage forces a fresh scan, for the button that asks for one.
func (a *App) RescanCoverage() []CoverageGap {
	refreshCoverage(a, true)
	return a.CoverageGaps()
}
