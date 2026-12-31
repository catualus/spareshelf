// Package excludes decides whether a local file was left out of a backup on
// purpose.
//
// This exists for one question, and it is a question about deletion: when a
// folder is archived to free space, the files in the snapshot are deleted and
// everything else is kept. That is the right rule for a file that failed to
// upload, and the wrong one for node_modules — the folder ends up gone from
// use while still occupying most of the disk it was meant to give back.
//
// Telling those apart is the whole job here. A file that an exclude pattern
// matched was declared disposable when the pattern was written; a file that is
// missing from the snapshot for any other reason was not, and must survive.
//
// The matcher is deliberately narrow. It understands exactly the pattern shapes
// this application writes, and anything else is reported as uninterpretable
// rather than guessed at — because a wrong "yes" here deletes data that is in
// no backup.
package excludes

import (
	"path/filepath"
	"strings"
)

// Matcher classifies paths against a set of exclude patterns.
//
// Each shape maps what it looks for to the pattern that asked for it, so a
// caller can say which one left a file out.
type Matcher struct {
	dirs  map[string]string // **/name/**
	pairs []pair            // **/a/b/**
	exts  map[string]string // *.ext
	names map[string]string // **/filename

	// Unknown holds patterns that were not interpreted. Their presence means
	// this matcher under-reports, which is the safe direction.
	Unknown []string

	// fold ignores case, as Windows does.
	fold bool
}

// pair is a folder inside another: "**/vendor/bundle/**".
type pair struct{ outer, inner, pattern string }

// New builds a matcher. Patterns it cannot interpret are collected in Unknown
// and match nothing.
//
// It ignores case, because this runs on Windows, where two spellings of the
// same path are the same file, and spaces around a pattern, which nobody means.
func New(patterns []string) *Matcher {
	return build(patterns, true)
}

// NewExact builds a matcher that takes patterns as restic does when they are
// given to it as --exclude. Case counts: "**/build/**" there leaves out "build"
// and not "Build". So do spaces: " *.tmp" leaves out no file but one whose name
// begins with a space. A caller asking "did restic leave this out?" needs
// restic's answer, and a looser one would say yes to files restic stored.
func NewExact(patterns []string) *Matcher {
	return build(patterns, false)
}

func build(patterns []string, fold bool) *Matcher {
	m := &Matcher{fold: fold}
	m.forget()
	lower := strings.ToLower
	if !fold {
		lower = func(s string) string { return s }
	}
	var read []string // the patterns interpreted so far
	for _, p := range patterns {
		if fold {
			p = strings.TrimSpace(p)
		}
		if strings.TrimSpace(p) == "" {
			continue
		}
		// An exception, "!keep.tmp", takes files back from the patterns before
		// it: which ones is more than this can work out, so what any of those
		// left out is no longer known. The ones after it stand.
		if strings.HasPrefix(p, "!") {
			m.Unknown = append(append(m.Unknown, read...), p)
			m.forget()
			read = nil
			continue
		}
		unknown := len(m.Unknown)
		switch {
		// **/something/** — a directory at any depth, or a nested pair. Not
		// "**/**", where the two overlap.
		case len(p) > len("**/**") && strings.HasPrefix(p, "**/") && strings.HasSuffix(p, "/**"):
			inner := strings.Trim(p[3:len(p)-3], "/")
			if inner == "" || strings.ContainsAny(inner, "*?[") {
				m.Unknown = append(m.Unknown, p)
				continue
			}
			switch seg := strings.Split(inner, "/"); len(seg) {
			case 1:
				m.dirs[lower(seg[0])] = p
			case 2:
				m.pairs = append(m.pairs, pair{lower(seg[0]), lower(seg[1]), p})
			default:
				m.Unknown = append(m.Unknown, p)
			}

		// **/name — a filename at any depth.
		case strings.HasPrefix(p, "**/"):
			name := p[3:]
			if name == "" || strings.ContainsAny(name, "*?[/") {
				m.Unknown = append(m.Unknown, p)
				continue
			}
			m.names[lower(name)] = p

		// *.ext — an extension anywhere.
		case strings.HasPrefix(p, "*.") && !strings.ContainsAny(p[2:], "*?[/"):
			m.exts[lower(p[1:])] = p

		default:
			m.Unknown = append(m.Unknown, p)
		}
		if len(m.Unknown) == unknown {
			read = append(read, p)
		}
	}
	return m
}

// forget drops every pattern taken in so far.
func (m *Matcher) forget() {
	m.dirs, m.exts, m.names, m.pairs = map[string]string{}, map[string]string{}, map[string]string{}, nil
}

// Match reports whether path, taken relative to the backup root, was excluded.
// Case counts or not as the matcher was built: New ignores it, NewExact does
// not.
func (m *Matcher) Match(rel string) bool { return m.Which(rel) != "" }

// Which is Match that says which pattern excluded path, or "" if none did.
func (m *Matcher) Which(rel string) string {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	if rel == "" {
		return ""
	}
	if m.fold {
		rel = strings.ToLower(rel)
	}
	seg := strings.Split(rel, "/")
	base := seg[len(seg)-1]

	if p := m.names[base]; p != "" {
		return p
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		if p := m.exts[base[i:]]; p != "" {
			return p
		}
	}

	// Only the directory components count for a directory pattern: a *file*
	// called "build" is not build output, and deleting it because a pattern
	// named a directory would be exactly the wrong reading.
	dirSeg := seg[:len(seg)-1]
	for i, s := range dirSeg {
		if p := m.dirs[s]; p != "" {
			return p
		}
		if i+1 < len(dirSeg) {
			for _, pr := range m.pairs {
				if s == pr.outer && dirSeg[i+1] == pr.inner {
					return pr.pattern
				}
			}
		}
	}
	return ""
}

// Interpreted reports whether every pattern was understood. When false, the
// matcher misses some exclusions, so a caller deleting on its say-so is
// deleting less than it could rather than more.
func (m *Matcher) Interpreted() bool { return len(m.Unknown) == 0 }

// Split separates the patterns that are one folder's full path, which leave
// out that folder and everything in it, from the ones that match a name
// anywhere, which are the shapes a Matcher knows.
func Split(patterns []string) (full, names []string) {
	for _, p := range patterns {
		if filepath.IsAbs(p) && !strings.ContainsAny(p, "*?[") {
			full = append(full, filepath.Clean(p))
		} else {
			names = append(names, p)
		}
	}
	return full, names
}

// Under reports whether path is one of dirs or inside one.
func Under(path string, dirs []string) bool {
	for _, d := range dirs {
		if path == d || strings.HasPrefix(path, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
