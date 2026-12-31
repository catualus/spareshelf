package restic

import (
	"cmp"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// SnapshotPath converts a Windows path into the form restic stores inside a
// snapshot, which is what --include and `restic ls` operate on.
//
// restic rewrites `C:\Program Files (x86)\App` as `/C/Program Files (x86)/App`:
// the drive letter becomes the first path component, the colon is dropped and
// separators become forward slashes. Passing the original Windows path to
// --include silently matches nothing — a restore that "succeeds" having
// restored zero files, which is the worst possible failure mode for a backup
// tool. Verified against a real snapshot on 2026-09-17.
//
// What is on a server has the whole name of its share for a first component, with the
// backslashes in it: `\\nas\photos\2024` is `/\\nas\photos/2024`. Spareshelf had it as
// "/nas/photos/2024", by which restic finds nothing, so a folder that was added by the name of
// a share was backed up and could not be brought back. Measured against restic 0.20.0 on
// 2026-12-29.
//
// A snapshot's own Paths field comes back in Windows form on Windows, so it has
// to be converted before being used as a filter: passing it straight through
// gets "All path filters must be absolute, starting with a forward slash".
func SnapshotPath(p string) string {
	if p == "" {
		return ""
	}
	if share, rest := shareOf(p); share != "" { // in this form already
		return share + strings.TrimSuffix(path.Clean("/"+rest), "/")
	}
	p = filepath.Clean(p)
	vol := filepath.VolumeName(p)
	rest := strings.ReplaceAll(p[len(vol):], `\`, "/")
	switch {
	case strings.HasPrefix(vol, `\\`):
		return "/" + vol + strings.TrimSuffix(rest, "/")
	case len(vol) == 2 && vol[1] == ':':
		out := "/" + strings.ToUpper(vol[:1])
		if rest = strings.TrimPrefix(rest, "/"); rest != "" {
			out += "/" + rest
		}
		return out
	}

	// Already relative or already in snapshot form.
	return strings.ReplaceAll(p, `\`, "/")
}

// shareOf takes a path of a snapshot apart that is on a server: "/\\nas\photos/2024/a.jpg" is
// the share "/\\nas\photos" and "/2024/a.jpg" in it. share is "" for any other path.
func shareOf(p string) (share, rest string) {
	if !strings.HasPrefix(p, `/\\`) {
		return "", p
	}
	if end := strings.Index(p[1:], "/"); end >= 0 {
		return p[:1+end], p[1+end:]
	}
	return p, ""
}

// OnShare reports whether a path of a snapshot, or one that it was made of, is that of something
// on a server by the name of its share.
func OnShare(p string) bool {
	share, _ := shareOf(SnapshotPath(p))
	return share != ""
}

// topOf takes a path of a snapshot apart that is on a drive or a share: "/C/Users/ann" is "/C"
// and "/Users/ann" there. top is "" for any other, of a PC without either.
func topOf(p string) (top, rest string) {
	if share, rest := shareOf(p); share != "" {
		return share, rest
	}
	if len(p) >= 2 && p[0] == '/' && (p[1] >= 'A' && p[1] <= 'Z' || p[1] >= 'a' && p[1] <= 'z') &&
		(len(p) == 2 || p[2] == '/') {
		return p[:2], p[2:]
	}
	return "", p
}

// Tops is the drives and the shares that a snapshot of paths has something of. Restoring these
// restores all of it, also what is on a share; see Repo.restore.
func Tops(paths []string) (tops []string) {
	for _, p := range paths {
		p = TreePath(p)
		top, _ := topOf(p)
		if top = cmp.Or(top, p); !slices.Contains(tops, top) {
			tops = append(tops, top)
		}
	}
	return tops
}

// Base is what a file or folder of a snapshot is called, as path.Base has it. A share is called
// what comes after the server: "photos" for "/\\nas\photos".
func Base(p string) string {
	base := path.Base(p)
	if strings.HasPrefix(base, `\\`) {
		return base[strings.LastIndex(base, `\`)+1:]
	}
	return base
}

// TreePath is p as it sits in a snapshot's tree, with the drive letter in the
// case it was given when backed up. restic keeps that case — "c:\x" is stored
// under /c/x — so snapshot:path and --include, which match exactly, need it
// as recorded. SnapshotPath upper-cases the letter, which suits comparing
// paths but not naming one to restic. p should come from the snapshot's own
// list of paths.
func TreePath(p string) string {
	s := SnapshotPath(p)
	if vol := filepath.VolumeName(filepath.Clean(p)); len(vol) == 2 && vol[1] == ':' && len(s) >= 2 {
		s = "/" + vol[:1] + s[2:]
	}
	return s
}

// LiteralPattern turns a snapshot path into a restic filter pattern that
// matches that path and nothing else.
//
// restic's --include and find take glob patterns, not paths, and a file name
// is free to contain glob syntax. "a [x].txt" is a pattern in which "[x]" is a
// character class matching the letter x — so restoring it restored "a x.txt",
// a different file, and reported success. Verified against restic 0.19.1 on
// 2026-09-23. Backslash escaping is not available: on Windows restic matches
// with filepath.Match, which treats a backslash as a separator. Wrapping each
// metacharacter in a class of its own is what does work.
func LiteralPattern(p string) string {
	if !strings.ContainsAny(p, "[*?") {
		return p
	}
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '[', '*', '?':
			b.WriteByte('[')
			b.WriteRune(r)
			b.WriteByte(']')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// LocalPath is the inverse of SnapshotPath: "/C/Users/x" becomes "C:\Users\x".
//
// It exists so that a file listed inside a snapshot can be found again on disk.
// Anything that deletes local files based on what a snapshot contains depends
// on this being exact, so a path that is neither on a drive nor on a share is
// returned untouched rather than guessed at.
func LocalPath(p string) string {
	if p == "" {
		return ""
	}
	if share, rest := shareOf(p); share != "" {
		return share[1:] + filepath.FromSlash(rest)
	}
	p = strings.TrimPrefix(p, "/")
	// A single leading letter segment is the drive.
	if len(p) >= 1 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		if len(p) == 1 {
			return strings.ToUpper(p) + `:\`
		}
		if p[1] == '/' {
			return strings.ToUpper(p[:1]) + ":" + filepath.FromSlash(p[1:])
		}
	}
	return filepath.FromSlash("/" + p)
}

// IsMetadataError reports whether a restore error concerns only file metadata
// (timestamps, attributes, ACLs) rather than file contents.
//
// This matters because restic exits non-zero for these. Restoring into a
// directory other than the original reliably produces
// "failed to restore timestamp of ...: Access is denied" — restic applies the
// source ACLs and then cannot touch the directory it just locked. Every byte is
// present and correct, so treating that exit code as data loss would send the
// user chasing a failure that did not happen.
func IsMetadataError(msg string) bool {
	m := strings.ToLower(msg)
	for _, frag := range []string{
		"failed to restore timestamp",
		"failed to restore metadata",
		"failed to set permissions",
		"failed to restore security descriptor",
		"failed to restore extended attributes",
		// restic 0.20's wording when restoring over an existing folder.
		"error restoring creation time",
		"error restoring file attributes",
	} {
		if strings.Contains(m, frag) {
			return true
		}
	}
	return false
}

// FinalPath is what Windows really calls path: short 8.3 names expanded, a
// subst letter or a junction followed to its target, each name in its true
// case. A path that does not exist resolves as far as its deepest existing
// folder does, with the rest kept as given; one that cannot be resolved at
// all comes back cleaned and otherwise as it was.
//
// Two spellings of one file give the same FinalPath. That is what matters for
// a key kept off every online backup: the exclude for it is a literal path,
// and restic matches it against the paths as the source spells them.
func FinalPath(path string) string {
	p := filepath.Clean(path)
	var rest []string
	for {
		if f, ok := finalPath(p); ok {
			return filepath.Join(append([]string{f}, rest...)...)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Clean(path)
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
}

// Spellings is every way a backup of targets would name each of guarded: the
// guarded paths as given, then each again as it lies under every target that
// holds it, spelt the way that target is — the spelling restic records, and
// so the one a literal exclude has to use.
//
// A source added as C:\Users\ANNEXA~1\Keys, through a subst letter, or as a
// junction to the folder backs up recovery.key under that name, and an
// exclude for C:\Users\Ann Example\Keys\recovery.key never matches it. A target
// that lies inside a guarded folder is itself the spelling to keep out.
func Spellings(guarded, targets []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if k := strings.ToLower(filepath.Clean(p)); !seen[k] {
			seen[k] = true
			out = append(out, filepath.Clean(p))
		}
	}
	for _, g := range guarded {
		if strings.TrimSpace(g) != "" {
			add(g)
		}
	}
	if len(guarded) == 0 {
		return out
	}
	finals := make([]string, len(guarded))
	for i, g := range guarded {
		if strings.TrimSpace(g) != "" {
			finals[i] = FinalPath(g)
		}
	}
	for _, t := range targets {
		if strings.TrimSpace(t) == "" {
			continue
		}
		t = filepath.Clean(t)
		ft := FinalPath(t)
		for _, fg := range finals {
			switch {
			case fg == "":
			case within(ft, fg):
				rel := fg[len(ft):]
				add(filepath.Join(t, strings.TrimLeft(rel, `\/`)))
			case within(fg, ft):
				add(t)
			}
		}
	}
	return out
}

// within reports whether path is root or lies beneath it, ignoring case as
// Windows does. It is config.Covers, which this package cannot import.
func within(root, path string) bool {
	r := strings.ToLower(filepath.Clean(root))
	p := strings.ToLower(filepath.Clean(path))
	if r == p {
		return true
	}
	if !strings.HasSuffix(r, `\`) {
		r += `\`
	}
	return strings.HasPrefix(p, r)
}
