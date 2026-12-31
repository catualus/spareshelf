package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// realRunEvery is the longest a source goes without restic actually running,
// however unchanged it looks. The comparison below is restic's own test —
// size and modification time — made against the index rather than the
// repository, and it cannot see what that test cannot: a file rewritten
// within the same second at the same size, or an exclude pattern read
// differently. A weekly real run bounds what either could cost.
const realRunEvery = 7 * 24 * time.Hour

// unchanged reports whether a scheduled backup of src, to the one storage that
// it is for, would store nothing new, so restic need not run at all.
//
// Most scheduled runs of most sources find nothing changed, and restic still
// has to open the repository, load its index over the link and walk the
// whole tree to say so — a minute or more for a large source, every hour.
// Walking the folder locally and comparing it with the index of the last
// backup answers the same question in a fraction of a second, without
// touching the storage box.
//
// Every doubt resolves to running restic: no index of the last backup, a
// pattern the comparison cannot interpret, a folder it cannot read, or any
// difference at all.
func (a *App) unchanged(src config.Source, now time.Time) (snapshotID string, why string) {
	logf, err := history.Default()
	if err != nil {
		return "", "no history"
	}
	last, err := logf.LastSettledByPlace(history.ActionBackup)
	if err != nil {
		return "", "no history"
	}
	run := last.In(src.ID, src.Repo)
	if run.Started.IsZero() {
		return "", "never backed up there"
	}
	if run.Outcome != history.OutcomeSuccess || run.SnapshotID == "" {
		return "", "the last backup did not succeed"
	}
	if run.Repo != src.Repo {
		return "", "its last backup does not say where it is"
	}
	stored, err := logf.LastStored()
	if err != nil || now.Sub(stored.In(src.ID, src.Repo).Started) > realRunEvery {
		return "", "due its weekly full run"
	}
	if !files.has(run.SnapshotID) {
		return "", "the last backup is not indexed yet"
	}
	x := files.index(run.SnapshotID)
	if x == nil {
		return "", "the last backup is not indexed yet"
	}

	cfg, err := a.cfg()
	if err != nil {
		return "", err.Error()
	}
	paths, _, err := handed(context.Background(), cfg, src)
	if err != nil {
		return "", err.Error()
	}
	// A key kept on USB only is left out of every backup (restic.Repo.Never),
	// so it is never in the index either. Without skipping it here, a source
	// holding one would never compare as unchanged and would run every time.
	// So would one with the storage in it, which every backup changes.
	// Likewise the files a key's password or restore leaves beside it,
	// which every backup leaves out (restic.Repo.Aside): one such leftover
	// made the source "new" on every tick until someone deleted it.
	aside := restic.Spellings(cfg.LeftoverGuards(), paths)
	if same, why := sameAsIndexSkipping(x, paths, src.LeftOut(), storage.Never(cfg), aside); !same {
		return "", why
	}
	// The index of a deleted backup outlives it for as long as someone was just
	// looking at it in Files. Asked last, since a deletion can go on beside the
	// walk, and in this order: a deletion is recorded before its job ends.
	if runner.holds("delete", sourceKey(src.Repo, src.ID)) {
		return "", "its backups are being deleted"
	}
	if deleted, err := logf.DeletedSince(run); err != nil || deleted {
		return "", "its last backup was deleted"
	}
	return run.SnapshotID, ""
}

// sameAsIndex compares the folders on disk with an index of their last
// backup: the same folders, the same files, each at the same size and
// modification time.
//
// What it skips has to be exactly what restic left out, with case counting as
// restic counts it. The source's own patterns go to restic as --exclude, which
// respects case; the USB-only keys in never go as --iexclude, which ignores it.
// Skipping a new "Build" folder because "**/build/**" is excluded said nothing
// had changed when restic would have stored it — and once a real run had, the
// walk never counted it, so the source never compared as unchanged again.
func sameAsIndex(x *catalog.Index, paths, excl, never []string) (bool, string) {
	return sameAsIndexSkipping(x, paths, excl, never, nil)
}

// sameAsIndexSkipping is sameAsIndex that also skips what a key left beside it
// under another name (restic.LeftBesideKey), for the guarded paths in aside.
func sameAsIndexSkipping(x *catalog.Index, paths, excl, never, aside []string) (bool, string) {
	if !samePaths(catalog.NewLayout(paths).Roots, x.Roots) {
		return false, "the folders backed up have changed"
	}
	// The walk below compares what is inside each root and never the root
	// itself, so a root that is a file — a source naming one, or the target
	// of a file link — would always compare as unchanged however it was
	// edited. Those go to restic.
	for _, p := range paths {
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			return false, p + " is a file, which only restic can compare"
		}
	}

	walk := asRestic(excl, never, aside)
	if !walk.rel.Interpreted() {
		return false, "an exclude pattern cannot be compared: " + strings.Join(walk.rel.Unknown, ", ")
	}

	want := entriesOf(x)
	seen := 0
	for _, root := range paths {
		err := walk.each(root, func(p, r string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			w, ok := want[entryName(p)]
			if !ok && walk.leaves(d) {
				return nil
			}
			if !ok {
				return fmt.Errorf("%s is new", r)
			}
			seen++
			switch {
			case d.IsDir():
				if w.kind != catalog.Dir {
					return fmt.Errorf("%s is now a folder", r)
				}
			case d.Type().IsRegular():
				if w.kind != catalog.File {
					return fmt.Errorf("%s is now a file", r)
				}
				info, ierr := d.Info()
				if ierr != nil {
					return ierr
				}
				if info.Size() != w.size || info.ModTime().Unix() != w.mtime {
					return fmt.Errorf("%s has changed", r)
				}
			default:
				// A link or junction: restic stores the link itself, and only
				// its target would show a change. Present on both sides is
				// what can be checked.
				if w.kind == catalog.Dir {
					return fmt.Errorf("%s is no longer a folder", r)
				}
			}
			return nil
		})
		if err != nil {
			return false, err.Error()
		}
	}
	if seen != len(want) {
		return false, fmt.Sprintf("%d item(s) were removed", len(want)-seen)
	}
	return true, ""
}

// entry is what the index of a backup has about a file or folder.
type entry struct {
	kind  catalog.Kind
	size  int64
	mtime int64
}

// entriesOf is everything in an index but its roots, by entryName.
func entriesOf(x *catalog.Index) map[string]entry {
	all := make(map[string]entry, x.Len())
	roots := map[string]bool{}
	for _, r := range x.Roots {
		roots[strings.ToLower(r)] = true
	}
	x.EachPath(func(i int32, sp string) {
		if sp = strings.ToLower(sp); !roots[sp] {
			all[sp] = entry{x.Kind[i], x.Size[i], x.MTime[i]}
		}
	})
	return all
}

// filesIn is coverage.StoredIn, and asks the storage only about what may be as it was, where
// Spareshelf has an index of the backup. That has the times to the second.
func filesIn(repo *restic.Repo) coverage.Stored {
	ask := coverage.StoredIn(repo)
	return func(ctx context.Context, snapshot string, of []coverage.OnlineFile, do func(coverage.OnlineFile)) error {
		if files.has(snapshot) {
			if x := files.index(snapshot); x != nil {
				has := entriesOf(x)
				of = slices.DeleteFunc(slices.Clone(of), func(f coverage.OnlineFile) bool {
					e, ok := has[strings.ToLower(f.Path)]
					if ok = ok && e.kind == catalog.File; ok {
						do(coverage.OnlineFile{Path: f.Path, Loosely: true})
					}
					return !ok || e.size != f.Size || e.mtime != f.Changed.Unix()
				})
			}
		}
		if len(of) == 0 {
			return nil
		}
		return ask(ctx, snapshot, of, do)
	}
}

func entryName(p string) string { return strings.ToLower(restic.SnapshotPath(p)) }

// folderWalk goes through a folder as restic does for a backup, passing over what that
// leaves out.
type folderWalk struct {
	rel   *excludes.Matcher
	abs   []string // by the source's own patterns, where case counts
	never []string // in lower case, like aside
	aside []string
	// notOnline is that what is only online is left out, unless the last backup has it.
	notOnline bool
}

// leaves reports whether a file that is not in the last backup is left out of the next one as
// well, for being only online; see coverage.OnlyOnline.
func (w folderWalk) leaves(d fs.DirEntry) bool {
	if !w.notOnline || d.IsDir() {
		return false
	}
	info, err := d.Info()
	return err == nil && online.Only(info)
}

// asRestic is a walk past what a source's patterns exclude, as its LeftOut has them, what never
// goes into any backup, and what a key left beside it at the paths in aside.
func asRestic(excl, never, aside []string) folderWalk {
	lower := func(paths []string) []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = strings.ToLower(filepath.Clean(p))
		}
		return out
	}
	abs, rel := excludes.Split(excl)
	patterns := slices.DeleteFunc(rel, func(p string) bool { return p == config.OnlyOnline })
	return folderWalk{rel: excludes.NewExact(patterns), abs: abs, never: lower(never), aside: lower(aside),
		notOnline: slices.Contains(excl, config.OnlyOnline)}
}

// each calls do for what restic stores of root: with its path, that path from root, and what
// it is, or with the error of what could not be read. root itself is among them only where it
// is a file. It stops at the first error that do gives.
func (w folderWalk) each(root string, do func(p, rel string, d fs.DirEntry, err error) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return do(p, "", d, err)
		}
		if p == root && d.IsDir() {
			return nil
		}
		r, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		lp := strings.ToLower(p)
		if excludes.Under(p, w.abs) || excludes.Under(lp, w.never) || restic.LeftBesideKey(lp, w.aside) ||
			strings.HasPrefix(filepath.Base(lp), restic.StagingName) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() && w.rel.Match(r+"/|") {
			// A folder pattern such as **/node_modules/** leaves out the
			// folder itself, not only what is in it. "|" cannot be a file
			// name, so this asks whether anything at all inside it would
			// match — and if so, the folder is not in the backup.
			return fs.SkipDir
		}
		if w.rel.Match(r) {
			return nil
		}
		return do(p, r, d, nil)
	})
}

// shortUpTo is how much a backup may have to read and send to be soon done, which is a few
// minutes over most lines. A test sets it lower. Each file counts for eachFile at least, since
// a hundred thousand small ones take their time as well.
var shortUpTo int64 = 1 << 30

const eachFile = 16 << 10

// short reports whether a backup of src, to the one storage that it is for, is soon done:
// whether little is new in it or has changed since the last one there. Without one, that is
// all of it. No storage is asked for that. In doubt it is not, and the backup waits its turn.
func (a *App) short(src config.Source) (yes bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("backup: finding out how much of %s is new: recovered from %v", src.Name, r)
			yes = false
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg, err := a.cfg()
	if err != nil {
		return false
	}
	paths, _, err := handed(ctx, cfg, src)
	if err != nil {
		return false
	}
	var stored map[string]entry
	if logf, err := history.Default(); err == nil {
		if stand, err := logf.Standings(); err == nil {
			if id := stand.In(src.ID, src.Repo).Good.SnapshotID; id != "" && files.has(id) {
				if x := files.index(id); x != nil {
					stored = entriesOf(x)
				}
			}
		}
	}
	walk := asRestic(src.LeftOut(), storage.Never(cfg), restic.Spellings(cfg.LeftoverGuards(), paths))
	much := int64(0)
	for _, root := range paths {
		err := walk.each(root, func(p, _ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					was, ok := stored[entryName(p)]
					if !ok && walk.leaves(d) {
						return ctx.Err()
					}
					if !ok || was.kind != catalog.File || was.size != info.Size() || was.mtime != info.ModTime().Unix() {
						much += max(info.Size(), eachFile)
					}
				}
			}
			if much > shortUpTo {
				return errTooMuch
			}
			return ctx.Err()
		})
		if err != nil {
			return false
		}
	}
	return true
}

var errTooMuch = errors.New("too much of it is new")
