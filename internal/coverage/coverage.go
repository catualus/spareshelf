// Package coverage finds data a source appears to contain but does not back up.
//
// It exists because of a specific silent failure. restic stores a symlink or a
// Windows junction as the link itself and does not follow it — which is the
// right default, since following links can duplicate a tree or walk straight
// out of the one you meant to back up. The consequence is that a junction
// inside a backed-up folder looks protected in every listing, in the file
// manager, and in the source's own path, while its contents are not in any
// snapshot.
//
// That is not hypothetical. A trial restore found files behind a junction inside
// a backed-up folder that had been in no snapshot for weeks. Nothing had reported
// a problem: the backups were green, the source was enabled, the files were
// visibly there.
//
// So the job here is narrow — walk each source for links, work out whether the
// target is covered by some source anyway, and report the ones that are not.
package coverage

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
)

// Link is a symlink or junction found inside a source that leads out of it.
type Link struct {
	SourceID   string
	SourceName string
	// Path is the link itself, inside the source.
	Path string
	// Target is where it points.
	Target string
	// Own is one that Windows made. Every C:\Users\<name>\Documents has three of
	// them, “My Music”, “My Pictures” and “My Videos”, which are hidden and lead
	// to the folders beside it.
	Own bool
	// Holds says that there is a file behind it, and Gone that nothing can be
	// found where it leads: its drive is unplugged, locked, or broken.
	Holds, Gone bool
	// Followed is that what it leads to is backed up along with the source.
	Followed bool
	// Covered reports whether Target lies in something that is backed up, in
	// which case this is fine. CoveredBy names the source that does it.
	Covered   bool
	CoveredBy string
	// Files and Bytes describe what is behind a gap, so the report can say how
	// much is at stake rather than only that something is.
	Files int64
	Bytes int64
}

// Gap reports whether this link represents data that nothing backs up.
func (l Link) Gap() bool { return !l.Covered && l.Files > 0 }

// Scan walks the folders on the list looking for links out of what is backed
// up. had is as for Expand, by a folder's ID, and may be nil.
//
// Excluded paths are skipped: a junction inside node_modules is not a gap,
// because nothing was going to back that up anyway.
func Scan(cfg *config.Config, had func(id string) []string) []Link {
	ctx := context.Background()
	held := places{} // everything that is handed to restic, by the folder it is for
	var out []Link
	walk := func(s config.Source, root string) []Link {
		links, err := scanRoot(ctx, root, skipper(s.Excludes))
		if err != nil {
			return nil // an unreadable source is a different problem, reported elsewhere
		}
		for i := range links {
			links[i].SourceID, links[i].SourceName = s.ID, s.Name
		}
		return links
	}

	for _, s := range cfg.SourcesInRunOrder() {
		var links []Link
		for _, p := range s.Paths {
			root := filepath.Clean(p)
			held.add(root, s.Name)
			found := walk(s, root)
			remember(cacheKey(root, s.Excludes), found)
			links = append(links, found...)
		}
		if s.FollowLinks == nil || *s.FollowLinks {
			var stored []string
			if had != nil {
				stored = had(s.ID)
			}
			_, followed := follow(s.Paths, links, stored)
			are := map[string]bool{}
			for _, l := range followed {
				are[l.Path] = true
				held.add(l.Target, s.Name+" (link followed)")
			}
			for i := range links {
				links[i].Followed = are[links[i].Path]
			}
			// Links in there are not followed in turn, so they have to be named.
			for _, l := range followed {
				links = append(links, walk(s, l.Target)...)
			}
		}
		out = append(out, links...)
	}
	// Freeing a folder's space leaves the links in it, and what they lead to,
	// where they are, and from then on no backup of the folder takes them along.
	for _, s := range cfg.Sources {
		if s = cfg.Resolve(s); s.Archived {
			for _, p := range s.Paths {
				out = append(out, walk(s, filepath.Clean(p))...)
			}
		}
	}

	// Asked of what is handed over and not of whether links are followed: a
	// target that Expand passes over is in no backup, however good the reason.
	for i := range out {
		l := &out[i]
		if l.CoveredBy, l.Covered = held.holding(l.Target); !l.Covered && l.Holds && !l.Own {
			l.Files, l.Bytes = measure(ctx, l.Target)
		}
	}
	return out
}

// places are folders and files, each with a name to it. A mod manager can put thousands of
// links into a game's folder, one for each file, and comparing every one of them with all the
// others took minutes.
type places map[string]string

// place is what a path is filed under.
func place(path string) string {
	return strings.ToLower(strings.TrimRight(filepath.Clean(path), string(filepath.Separator)))
}

func (p places) add(path, name string) {
	if at := place(path); !p.has(path) {
		p[at] = name
	}
}

func (p places) has(path string) bool {
	_, ok := p[place(path)]
	return ok
}

// holding is the name of the one that path is or is in, the nearest if there are several.
func (p places) holding(path string) (name string, ok bool) {
	if name, ok = p[place(path)]; ok {
		return name, true
	}
	return p.above(path)
}

// above is holding for what path is in, and not path itself.
func (p places) above(path string) (name string, ok bool) {
	for up := filepath.Dir(path); up != path; path, up = up, filepath.Dir(up) {
		if name, ok = p[place(up)]; ok {
			return name, true
		}
	}
	return "", false
}

// scanRoot stops when ctx ends and returns its error, so a cancelled backup is
// not held for the rest of a walk that can take minutes.
func scanRoot(ctx context.Context, root string, skip func(string) bool) ([]Link, error) {
	var out []Link
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return nil // unreadable subtree; keep going
		}
		if p == root {
			return nil
		}
		// A junction or symlink is never a regular file, and asking Windows
		// about each of some hundred thousand files in turn makes this walk take
		// minutes before every backup of a large source.
		if d.Type().IsRegular() {
			return nil
		}
		// Nor does it need to enter a folder the source excludes: restic never
		// backs it up, so nothing would follow a link inside it — and such folders
		// can hold nearly all the files of a source.
		if skip != nil && skip(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, statErr := os.Lstat(p)
		if statErr != nil {
			return nil
		}
		// A Windows directory junction does NOT set ModeSymlink. Go reports it
		// as ModeIrregular, while os.Readlink still resolves the target. Testing
		// only ModeSymlink therefore misses every junction — the exact mistake
		// that let this gap hide.
		if m := info.Mode(); m&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
			return nil
		}
		target, rlErr := os.Readlink(p)
		if rlErr != nil {
			return nil
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		target = filepath.Clean(strings.TrimPrefix(target, `\??\`))

		// One that stays inside is backed up with the rest, and a folder can have
		// thousands of those: pnpm makes its node_modules out of them.
		if !within(target, root) {
			l := Link{Path: p, Target: target, Own: windowsOwn(info)}
			l.Holds, l.Gone = look(ctx, target)
			out = append(out, l)
		}

		// WalkDir does not go through a link, as restic does not. SkipDir is only
		// for a folder: said of a link, it skips the rest of the folder that the
		// link is in, and every link after the first was in no backup for that.
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return out, err
}

// look says whether there is a file behind a link, or nothing to be found there.
func look(ctx context.Context, target string) (holds, gone bool) {
	if _, err := os.Stat(target); err != nil {
		return false, true
	}
	_ = filepath.WalkDir(target, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || d.IsDir() {
			return nil
		}
		holds = true
		return fs.SkipAll
	})
	return holds, false
}

// measure totals what is behind a link, so a report can say how much is at risk.
func measure(ctx context.Context, root string) (files, bytes int64) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes
}

// within reports whether p is inside root.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Expand returns a source's paths plus the targets of links found inside them.
//
// restic has no option to follow symlinks — not an oversight, a deliberate
// design decision, because following them duplicates trees and walks out of the
// one you meant to back up. So if a junction inside a backed-up folder is to be
// protected at all, its target has to be handed to restic as a path in its own
// right. That is what this does.
//
// The target is backed up under its real path, not under the link. A restore
// therefore puts those files back where they actually live, which is the only
// answer that is correct on a machine where the link may since have moved or
// gone.
//
// What excludes leaves out is not looked into for links. had is the paths that
// the folder's backups have so far, as far as that is known; see follow.
//
// It stops when ctx ends, and then returns the reason along with the folder's
// own paths, and caches nothing from the unfinished walk.
func Expand(ctx context.Context, paths, excludes, had []string) (expanded []string, followed []Link, err error) {
	var links []Link
	for _, p := range paths {
		found, err := scanRootCached(ctx, filepath.Clean(p), excludes)
		// The cause, not ctx.Err(): a job tells a person's Cancel and a quit
		// apart by it, and context.Canceled alone was shown as a failure.
		if ctx.Err() != nil {
			expanded, _ = follow(paths, nil, nil)
			return expanded, nil, context.Cause(ctx)
		}
		if err == nil {
			links = append(links, found...)
		}
	}
	expanded, followed = follow(paths, links, had)
	return expanded, followed, nil
}

// follow decides which of the links found in a folder are followed, and returns
// what is handed to restic: the folder's paths and what those links lead to.
//
// These are passed over, and Scan says so where it means that something is in no
// backup:
//
//   - One that leads to a folder with one of the folder's own paths in it, such
//     as a link to its own parent, which takes in far more than was meant.
//   - One whose target another path already covers, which adds nothing but time.
//   - One with nothing behind it.
//   - Windows' own. “Documents” took all of somebody's music along through one,
//     hundreds of gigabytes that nobody had chosen.
//   - One that lies in the target of another. One level of indirection is a
//     junction someone made on purpose; two is a chain nobody is tracking, and it
//     is how a link to C:\ ends up pulling in the drive.
//
// What a backup of the folder has had stays, though. Whoever has had their music
// backed up like that would lose it from the next backup on without being told,
// and a target that is not there any more has to be missed and named, as a path
// of the folder's own is: a drive that had died went from every backup in silence.
func follow(paths []string, links []Link, had []string) (expanded []string, followed []Link) {
	own, before, taken := places{}, places{}, places{}
	for _, p := range paths {
		expanded = append(expanded, filepath.Clean(p))
		own.add(p, "")
	}
	for _, p := range had {
		before.add(p, "")
	}
	for _, l := range links {
		had := before.has(l.Target)
		if l.Own && !had || !l.Holds && !(l.Gone && had) {
			continue
		}
		if _, covered := own.holding(l.Target); covered || taken.has(l.Target) || wouldRecurse(l.Target, expanded) {
			continue
		}
		taken.add(l.Target, "")
		followed = append(followed, l)
	}
	// The larger of two that lie in one another has both.
	followed = slices.DeleteFunc(followed, func(l Link) bool { _, larger := taken.above(l.Target); return larger })
	for _, l := range followed {
		expanded = append(expanded, l.Target)
	}
	return expanded, followed
}

// wouldRecurse reports whether backing up target would swallow a path that is
// already being backed up — a link pointing at its own ancestor.
func wouldRecurse(target string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return within(p, target) })
}

// Describe renders a gap as a sentence worth putting in front of someone.
func (l Link) Describe() string {
	return fmt.Sprintf("%s is a link to %s, and nothing backs that up — %d files, %s",
		l.Path, l.Target, l.Files, humanBytes(l.Bytes))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

// Each backup expanded its source's links by walking the whole source first,
// so a source was walked twice per backup — once here, once by restic — and
// for a large one the walk here took minutes. Links inside a folder rarely
// change, and the full scan at startup refreshes what is remembered, so a
// recent scan of the same folder is reused instead.
var scanned = struct {
	sync.Mutex
	m map[string]scanResult
}{m: map[string]scanResult{}}

type scanResult struct {
	at    time.Time
	links []Link
}

// rescanAfter bounds how long a newly made junction can go unfollowed.
const rescanAfter = 6 * time.Hour

func remember(key string, links []Link) {
	scanned.Lock()
	scanned.m[key] = scanResult{at: time.Now(), links: append([]Link(nil), links...)}
	scanned.Unlock()
}

func scanRootCached(ctx context.Context, root string, excludes []string) ([]Link, error) {
	key := cacheKey(root, excludes)
	scanned.Lock()
	c, ok := scanned.m[key]
	scanned.Unlock()
	if ok && time.Since(c.at) < rescanAfter {
		return append([]Link(nil), c.links...), nil
	}
	links, err := scanRoot(ctx, root, skipper(excludes))
	if err == nil && ctx.Err() == nil {
		remember(key, links)
	}
	return links, err
}

func cacheKey(root string, excludes []string) string {
	return root + "\x00" + strings.Join(excludes, "\x00")
}

// skipper says which folders a scan need not enter: ones the source excludes.
// It understands the two shapes Spareshelf writes — a folder name anywhere
// ("**/name/**", matched with restic's own case-sensitivity) and a folder's
// full path — and nothing else. A pattern it does not understand only means
// more is walked than had to be, never that a link is missed.
func skipper(excludes []string) func(string) bool {
	names := map[string]bool{}
	full := map[string]bool{}
	for _, p := range excludes {
		if strings.HasPrefix(p, "**/") {
			if n, ok := config.OneFolder(p); ok && !strings.ContainsAny(n, `/\`) {
				names[n] = true
			}
			continue
		}
		if filepath.IsAbs(p) && !strings.ContainsAny(p, "*?[") {
			full[strings.ToLower(filepath.Clean(p))] = true
		}
	}
	if len(names) == 0 && len(full) == 0 {
		return nil
	}
	return func(path string) bool {
		return names[filepath.Base(path)] || full[strings.ToLower(filepath.Clean(path))]
	}
}
