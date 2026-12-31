package main

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
)

// What a folder leaves out of its backups used to be a list of patterns in
// config.json: put there without being shown, with no screen that said what it
// matched and no way to take an entry back out. This measures it, by name, for
// the two moments someone can act on it: before a folder is added, and from
// its ⋯ menu afterwards.

// SkipItem is one thing a folder leaves out of its backups, or could: every
// folder of one name in it, or every file of some kinds.
type SkipItem struct {
	Name string `json:"name"`
	// Patterns are what ticking it adds to the folder's excludes, and what
	// unticking it takes out of them.
	Patterns []string `json:"patterns"`
	// Folder is a folder name, as opposed to kinds of file.
	Folder bool `json:"folder"`
	// Skipped is whether it is left out: as things are now for a folder that
	// has been added, and by default for one that has not.
	Skipped bool `json:"skipped"`
	// Ordinary is a name people give folders of their own, and System is
	// bookkeeping too small to ask about; see config.Skip. Custom is a pattern
	// Spareshelf does not offer: picked in the review, or written by hand.
	Ordinary bool `json:"ordinary"`
	System   bool `json:"system"`
	Custom   bool `json:"custom"`
	// Online is the files that are only online, whatever they are called. The ones that the
	// last backup has stay in the next one, though they count here; see coverage.OnlyOnline.
	Online bool `json:"online"`

	// Folders, Files and Bytes are what is there under that name now.
	Folders int64 `json:"folders"`
	Files   int64 `json:"files"`
	Bytes   int64 `json:"bytes"`
	// Projects is how many of the folders sit beside a code project's own
	// files, which is where build output sits and a person's folder does not.
	Projects int64 `json:"projects"`
	// Where is a few of the folders. Those outside a project come first: they
	// are the ones that may be somebody's own.
	Where []string `json:"where"`
}

// found reports whether anything has that name now.
func (it *SkipItem) found() bool { return it.Folders > 0 || it.Files > 0 }

// SkipsView is what one folder leaves out, and what else in it could be.
type SkipsView struct {
	Name string `json:"name"`
	// Files and Bytes count the whole folder, including what is skipped.
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
	// Items holds everything it skips, whether or not anything has that name
	// now, and everything it could skip that something does.
	Items []SkipItem `json:"items"`
	// Partial says the walk ran out of time, so the figures are a floor and
	// something may be there that is not listed.
	Partial bool   `json:"partial,omitempty"`
	Error   string `json:"error,omitempty"`
}

// skipsLinkLimit and skipsWalkLimit bound the two walks behind “What it
// skips”: finding the folders its links lead to, which is remembered from the
// last backup as a rule, and measuring. A drive-sized folder still answers,
// marked as partial.
const (
	skipsLinkLimit = 10 * time.Second
	skipsWalkLimit = 25 * time.Second
)

// skipsReaders is how many folders are read at once. Measuring is nearly all
// waiting for them to be listed: one at a time, a folder of some hundred thousand
// files runs into the limit above. Eight at a time is about four times as fast,
// and more than eight is no faster.
const skipsReaders = 8

// SourceSkips measures what a source leaves out of its backups. ctx is the
// call's own, cancelled when the page stops waiting for it.
func (a *App) SourceSkips(ctx context.Context, sourceID string) SkipsView {
	cfg, err := a.cfg()
	if err != nil {
		return SkipsView{Error: err.Error()}
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		return SkipsView{Error: config.ErrNoFolder.Error()}
	}
	find, stop := context.WithTimeout(ctx, skipsLinkLimit)
	paths, _, short := handed(find, cfg, src)
	stop()
	ctx, cancel := context.WithTimeout(ctx, skipsWalkLimit)
	defer cancel()
	v := measureSkips(ctx, paths, src.LeftOut())
	v.Name, v.Partial = src.Name, v.Partial || short != nil
	return v
}

// ChangeSkips makes a source skip add and stop skipping remove, from its next
// backup. Earlier backups keep what they hold until they age out.
func (a *App) ChangeSkips(sourceID string, add, remove []string) string {
	err := a.updateCfg(func(cfg *config.Config) error {
		for i := range cfg.Sources {
			if cfg.Sources[i].ID == sourceID {
				cfg.Sources[i].LeaveOut(add, remove)
				return nil
			}
		}
		return config.ErrNoFolder
	})
	if err != nil {
		return err.Error()
	}
	invalidateViews()
	return ""
}

// measureSkips walks paths and adds up, by name, what a backup of them with
// these excludes leaves out, and what is there that it could. They are as
// config.Source.LeftOut has them.
func measureSkips(ctx context.Context, paths, excl []string) SkipsView {
	w := &skipWalk{
		ctx: ctx,
		// Besides the one that starts it.
		readers: make(chan struct{}, skipsReaders-1),
		dirs:    map[string]*SkipItem{}, exts: map[string]*SkipItem{},
		names: map[string]*SkipItem{}, full: map[string]*SkipItem{},
		own: map[*SkipItem][]string{}, built: map[*SkipItem][]string{},
	}
	on := map[string]bool{}
	for _, p := range excl {
		on[p] = true
	}
	for _, s := range config.Skips() {
		skipped := 0
		for _, p := range s.Patterns {
			if on[p] {
				skipped++
			}
		}
		if skipped == 0 || skipped == len(s.Patterns) {
			w.add(SkipItem{Name: s.Name, Patterns: s.Patterns, Folder: s.Folder,
				Skipped: skipped > 0, Ordinary: s.Ordinary, System: s.System})
			continue
		}
		// A list edited by hand can hold part of a group. Shown whole, it
		// would claim the rest of the group is skipped too.
		for _, p := range s.Patterns {
			it := skipOf(p)
			it.Skipped, it.System = on[p], s.System
			w.add(it)
		}
	}
	w.online = w.add(SkipItem{Name: "Files that are only online", Patterns: []string{config.OnlyOnline},
		Skipped: on[config.OnlyOnline], Online: true})
	on[config.OnlyOnline] = false
	for _, p := range excl {
		if _, known := config.SkipFor(p); !known && on[p] {
			on[p] = false // listed once, however often it is in the file
			it := skipOf(p)
			it.Skipped, it.Custom = true, true
			w.add(it)
		}
	}
	for _, p := range paths {
		w.walk(p, "", nil)
	}
	w.reading.Wait()
	return w.view()
}

// skipOf is a pattern on its own, named after what it matches.
func skipOf(pattern string) SkipItem {
	name, folder := config.PatternName(pattern)
	return SkipItem{Name: name, Patterns: []string{pattern}, Folder: folder}
}

// skipWalk is one measurement in progress.
type skipWalk struct {
	ctx   context.Context
	items []*SkipItem
	// What to look for, by the shape of the pattern: a folder's name ("build",
	// or "vendor/bundle" for one inside another), a file's extension, a file's
	// name, and a full path. Case counts, as it does to restic.
	dirs, exts, names, full map[string]*SkipItem
	// And the files that are only online, whatever they are called.
	online *SkipItem

	// readers holds a place for each folder being read beside the first, and
	// reading waits for them all.
	readers chan struct{}
	reading sync.WaitGroup
	partial atomic.Bool

	// mu guards what is added up: the counts in items, and what follows.
	mu           sync.Mutex
	files, bytes int64
	// own and built are example folders for each item: outside a project, and
	// beside one's files.
	own, built map[*SkipItem][]string
}

func (w *skipWalk) add(item SkipItem) *SkipItem {
	it := &item
	w.items = append(w.items, it)
	for _, p := range it.Patterns {
		s, anywhere := strings.CutPrefix(p, "**/")
		dir, isDir := strings.CutSuffix(s, "/**")
		switch {
		case anywhere && isDir:
			w.dirs[dir] = it
		case anywhere:
			w.names[s] = it
		case strings.HasPrefix(p, "*."):
			w.exts[p[1:]] = it
		case filepath.IsAbs(p):
			w.full[filepath.Clean(p)] = it
		}
	}
	return it
}

// subfolder is a folder still to be added up.
type subfolder struct {
	dir, rel string
	in       *SkipItem
}

// walk adds up dir and what is under it. in is what its files count under: nil
// for the part that is backed up.
func (w *skipWalk) walk(dir, rel string, in *SkipItem) {
	if w.ctx.Err() != nil {
		w.partial.Store(true)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, s := range w.tally(dir, rel, in, entries) {
		select {
		case w.readers <- struct{}{}:
			w.reading.Go(func() {
				defer func() { <-w.readers }()
				w.walk(s.dir, s.rel, s.in)
			})
		default:
			w.walk(s.dir, s.rel, s.in)
		}
	}
}

// tally adds up what is straight inside dir, and returns the folders there.
func (w *skipWalk) tally(dir, rel string, in *SkipItem, entries []fs.DirEntry) []subfolder {
	w.mu.Lock()
	defer w.mu.Unlock()
	var subs []subfolder
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if strings.HasPrefix(strings.ToLower(e.Name()), restic.StagingName) {
				continue // what a restore has fetched for now is in no backup
			}
			under := in
			if it := w.folder(filepath.Base(rel), e.Name(), path); counts(it, in) {
				under = it
				it.Folders++
				if hasProjectFile(entries) {
					it.Projects++
					w.built[it] = example(w.built[it], filepath.Join(rel, e.Name()))
				} else {
					w.own[it] = example(w.own[it], filepath.Join(rel, e.Name()))
				}
			}
			subs = append(subs, subfolder{path, filepath.Join(rel, e.Name()), under})
			continue
		}
		// A link is stored as a link, whatever it points at.
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		w.files++
		w.bytes += info.Size()
		under := in
		if it := w.file(e.Name(), path); counts(it, in) {
			under = it
		}
		// A backup downloads it wherever it is, unless it is left out for its name.
		if online.Only(info) && (under == nil || !under.Skipped) {
			under = w.online
		}
		if under != nil {
			under.Files++
			under.Bytes += info.Size()
		}
	}
	return subs
}

// counts reports whether what is inside something counted under in counts
// under it instead. A tool's folder does so inside an ordinary one: with
// "build" backed up and node_modules not, build\node_modules is still left
// out, and saying otherwise would overstate the backup.
func counts(it, in *SkipItem) bool {
	return it != nil && (in == nil || in.Ordinary && !it.Ordinary)
}

// folder is what a folder's name counts under. parent is the folder above it,
// or "." for one straight inside a chosen folder, whose own name never counts.
func (w *skipWalk) folder(parent, name, path string) *SkipItem {
	if it := w.dirs[name]; it != nil {
		return it
	}
	if it := w.dirs[parent+"/"+name]; it != nil {
		return it
	}
	return w.full[path]
}

func (w *skipWalk) file(name, path string) *SkipItem {
	if it := w.names[name]; it != nil {
		return it
	}
	// ".tmp" is a file's whole name, not a kind of file.
	if ext := filepath.Ext(name); ext != name {
		if it := w.exts[ext]; it != nil {
			return it
		}
	}
	return w.full[path]
}

// maxSkipExamples is how many places an item names: enough to recognise a
// folder of one's own, short enough to read.
const maxSkipExamples = 3

// example adds a place to the first few there are, going through the folder
// from the top. They are come across in any order, and naming whichever were
// first would name others each time.
func example(have []string, rel string) []string {
	at, _ := slices.BinarySearchFunc(have, rel, func(a, b string) int {
		return slices.Compare(strings.Split(a, `\`), strings.Split(b, `\`))
	})
	have = slices.Insert(have, at, rel)
	return have[:min(len(have), maxSkipExamples)]
}

// view is what was found, the ordinary names first because they are the ones
// to decide about, then the largest.
func (w *skipWalk) view() SkipsView {
	v := SkipsView{Files: w.files, Bytes: w.bytes, Partial: w.partial.Load(), Items: []SkipItem{}}
	for _, it := range w.items {
		if !it.Skipped && !it.found() {
			continue
		}
		it.Where = append(append([]string{}, w.own[it]...), w.built[it]...)
		if len(it.Where) > maxSkipExamples {
			it.Where = it.Where[:maxSkipExamples]
		}
		v.Items = append(v.Items, *it)
	}
	slices.SortStableFunc(v.Items, func(a, b SkipItem) int {
		if a.Ordinary != b.Ordinary {
			if a.Ordinary {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Bytes, a.Bytes)
	})
	return v
}

// projectFiles are what a code project keeps beside the folder it builds into.
var projectFiles = map[string]bool{
	"package.json": true, "tsconfig.json": true, "cargo.toml": true, "go.mod": true,
	"cmakelists.txt": true, "makefile": true, "meson.build": true, "build.ninja": true,
	"build.gradle": true, "build.gradle.kts": true, "pom.xml": true,
	"pubspec.yaml": true, "setup.py": true, "pyproject.toml": true, "mix.exs": true,
	"composer.json": true, "gemfile": true, "podfile": true, "cartfile": true,
	".sln": true, ".slnx": true, ".csproj": true, ".fsproj": true, ".vcxproj": true, ".sbproj": true,
}

func hasProjectFile(entries []fs.DirEntry) bool {
	for _, e := range entries {
		n := strings.ToLower(e.Name())
		if !e.IsDir() && (projectFiles[n] || projectFiles[filepath.Ext(n)]) {
			return true
		}
	}
	return false
}
