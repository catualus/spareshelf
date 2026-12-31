package restic

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// scopedExcludes keeps exclude patterns to what is inside the folders being
// backed up.
//
// restic matches a pattern against a file's whole path, not against the part
// of it below the folder it was given. "**/build/**" therefore matched every
// photo in D:\build\Photos because of the folder above them, and everything in
// a chosen folder that is itself called build. restic made a snapshot holding
// no files and exited 0, so the folder went green with nothing stored. Measured
// against restic 0.20.0 on 2026-12-24.
//
// A pattern that would match one of paths is tied to each of them instead:
// D:\build\Photos\**\build\** is "folders called build in here", which is what
// was asked for. Every other pattern is passed on as it is: restic compares each
// file with each of them, and a source can have thousands of paths once its links
// are followed. Most of those are links to files, which have nothing inside.
func scopedExcludes(patterns, paths []string) []string {
	folders := sync.OnceValue(func() []string {
		return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && !info.IsDir()
		})
	})
	out := make([]string, 0, len(patterns))
	for _, p := range patterns {
		names := patternNames(p)
		if !anyHolds(paths, names) {
			out = append(out, p)
			continue
		}
		for _, root := range folders() {
			out = append(out, filepath.Join(anywhereIn(root), strings.TrimPrefix(filepath.ToSlash(p), "**/")))
		}
	}
	return out
}

// anywhereIn is what a pattern begins with that is for one folder, and for everything in it
// however deep.
//
// The two backslashes that the name of a share begins with mean "**" to restic as well, and of
// two of those in a pattern it takes the second to be at least one folder. So what lay right in
// the folder was not left out. Without the backslashes the pattern is for any folder with a path
// that ends so, and there is only the one. Measured against restic 0.20.0 on 2026-12-29.
func anywhereIn(folder string) string {
	return filepath.Join(strings.TrimLeft(LiteralPattern(filepath.Clean(folder)), `\`), "**")
}

// patternNames is the run of names a pattern looks for anywhere in a path:
// "build" for **/build/**, "vendor", "bundle" for **/vendor/bundle/**, "*.tmp"
// for itself. Nil for a pattern that names one place or carves an exception
// out of the others, which mean the same wherever the backup starts, and for
// one with a ** in the middle, which Spareshelf never writes.
func patternNames(p string) []string {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "!") {
		return nil
	}
	names := strings.Split(strings.Trim(filepath.ToSlash(p), "/"), "/")
	for len(names) > 0 && names[0] == "**" {
		names = names[1:]
	}
	for len(names) > 0 && names[len(names)-1] == "**" {
		names = names[:len(names)-1]
	}
	for _, n := range names {
		if n == "" || n == "**" {
			return nil
		}
	}
	return names
}

// anyHolds reports whether the run of names appears in any of paths, or begins
// at the end of one: "vendor/bundle" reaches out of a chosen folder called
// vendor to the bundle in it. Matched as restic does, one glob per folder name,
// case counting.
func anyHolds(paths, names []string) bool {
	if len(names) == 0 {
		return false
	}
	for _, p := range paths {
		parts := strings.Split(filepath.ToSlash(filepath.Clean(p)), "/")
	next:
		for i := range parts {
			for j := 0; j < len(names) && i+j < len(parts); j++ {
				if ok, err := filepath.Match(names[j], parts[i+j]); err != nil || !ok {
					continue next
				}
			}
			return true
		}
	}
	return false
}
