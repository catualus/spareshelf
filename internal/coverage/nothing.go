package coverage

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
)

// NothingStored says why a backup of src that stored no files protects
// nothing, or "" when its folders are simply empty. never is what is kept out
// of every backup on purpose: keys that live on a USB stick only. missed is
// what this one could not get.
//
// To restic, a backup that left out every file is a success like any other.
// The folder was then shown as backed up, with a newest copy minutes old and
// nothing in it. The same goes for one that could read none of them: a partial
// run counts as a good copy.
func NothingStored(src config.Source, paths, never []string, missed Missed) string {
	switch {
	case len(missed.Gone) > 0:
		return (&restic.MissingError{Paths: missed.Gone}).Error()
	case missed.unread() > 0:
		why := "Nothing in " + src.Name + " was stored: " + strings.Join(missed.reasons(false), "; ") + "."
		if missed.inUse.n > 0 {
			why += " Close it, then back up again."
		}
		return why
	}
	name, some := leftOut(paths, src.Excludes, never)
	switch {
	case some && src.SkipOnline && !HasMore(context.Background(), paths, slices.Concat(src.LeftOut(), never)):
		return fmt.Sprintf("Nothing in %s was stored, because everything in it is only online, and it leaves such files out. "+
			"“Edit” in its ⋯ menu changes that.", src.Name)
	case name != "":
		return fmt.Sprintf("Nothing in %s was stored, because it skips everything there, such as “%s”. "+
			"“Edit” in its ⋯ menu changes that.", src.Name, name)
	case some && len(src.Excludes) > 0:
		// Left out by a pattern nothing here can read, written by hand: "*",
		// "*.dw?". Which one cannot be said, only that nothing is in storage.
		return fmt.Sprintf("Nothing in %s was stored, though it has files in it. "+
			"What it leaves out is under “Edit” in its ⋯ menu.", src.Name)
	case some:
		return fmt.Sprintf("Nothing in %s was stored, though it has files in it.", src.Name)
	default:
		return ""
	}
}

// leftOut names something that excl leaves out of paths, or "", and says
// whether they hold any file that should have been stored.
func leftOut(paths, excl, never []string) (name string, some bool) {
	full, names := excludes.Split(excl)
	m := excludes.NewExact(names)
	for _, root := range paths {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil || ofWindows().Match(rel) || underAny(p, never) || restic.Staged(strings.ToLower(rel)) {
				return nil
			}
			some = true
			if excludes.Under(p, full) {
				name = p
				return fs.SkipAll
			}
			if by := m.Which(rel); by != "" {
				name, _ = config.PatternName(by)
				return fs.SkipAll
			}
			return nil
		})
		if name != "" {
			break
		}
	}
	return name, some
}

// HasFiles reports whether path is a file, or a folder with one anywhere below
// it. What Windows leaves in every folder does not count: an empty Desktop
// still has its desktop.ini.
//
// The error is fs.ErrNotExist when path is not there. Any other means part of
// it could not be read and no file was found in the rest, so whether it has
// any is not known.
func HasFiles(path string) (bool, error) {
	found := false
	var unread error
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			if unread == nil {
				unread = err
			}
		case d.Type().IsRegular():
			rel, rerr := filepath.Rel(path, p)
			if p == path || rerr != nil || !ofWindows().Match(rel) {
				found = true
				return fs.SkipAll
			}
		}
		return nil
	})
	if found {
		return true, nil
	}
	return false, unread
}

// HasMore reports whether any of paths has a file in it that a backup would take in: one
// that is neither of Windows nor among what excl leaves out, which is as config.Source.LeftOut
// has it. Folders that are left out are not gone into, and what cannot be read, or was not come
// to by the end of ctx, has none.
func HasMore(ctx context.Context, paths, excl []string) bool {
	notOnline := slices.Contains(excl, config.OnlyOnline)
	full, names := excludes.Split(excl)
	m := excludes.New(names)
	found := false
	for _, root := range paths {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			if err != nil || p == root && d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if d.IsDir() {
				rel = filepath.Join(rel, "x") // a pattern is about what is in it
			}
			if rerr == nil && (ofWindows().Match(rel) || m.Match(rel) || restic.Staged(strings.ToLower(rel))) || underAny(p, full) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				if notOnline {
					if info, err := d.Info(); err == nil && online.Only(info) {
						return nil
					}
				}
				found = true
				return fs.SkipAll
			}
			return nil
		})
		if found {
			break
		}
	}
	return found
}

// ofWindows matches the bookkeeping Windows and macOS leave in folders, in any
// spelling: Windows writes both "desktop.ini" and "Desktop.ini".
var ofWindows = sync.OnceValue(func() *excludes.Matcher {
	var patterns []string
	for _, s := range config.Skips() {
		if s.System {
			patterns = append(patterns, s.Patterns...)
		}
	}
	return excludes.New(patterns)
})

// underAny reports whether path is one of dirs or inside one, as Windows
// compares them.
func underAny(path string, dirs []string) bool {
	path = strings.ToLower(path)
	for _, d := range dirs {
		if excludes.Under(path, []string{strings.ToLower(filepath.Clean(d))}) {
			return true
		}
	}
	return false
}
