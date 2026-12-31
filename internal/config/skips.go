package config

import (
	"slices"
	"strings"
)

// Skip is something Spareshelf knows how to leave out of a backup: every folder
// of one name, or every file of some kinds, wherever it is in the tree.
type Skip struct {
	// Name is what a person is shown: the folder's own name, or what the
	// files are.
	Name string
	// Patterns are what restic is given for it.
	Patterns []string
	// Folder is a folder name, as opposed to kinds of file.
	Folder bool
	// Ordinary is a name that build tools use and people use too. "build" is a
	// compiler's output in one folder and the plans for a house in the next;
	// "*.obj" is compiled code or a 3D model. These are offered with what was
	// found under them, and are never skipped unless someone ticks them.
	Ordinary bool
	// System is the bookkeeping Windows and macOS leave in folders: skipped,
	// and too small to be worth a question.
	System bool
}

// toolDirs are folder names only a program makes: dependency trees, caches and
// build output, all of which can be made again. Nobody calls a folder of their
// own "node_modules", which is what makes these safe to skip in a folder
// nobody has looked through.
//
// Kept as names rather than only as patterns so the interface can also count
// what each one leaves out.
var toolDirs = []string{
	// JavaScript and its build tools.
	"node_modules", "bower_components",
	".next", ".nuxt", ".svelte-kit", ".astro", ".angular", ".docusaurus",
	".vite", ".parcel-cache", ".turbo", ".webpack", ".rollup.cache",
	".nyc_output", ".sass-cache",

	// Python.
	".venv", "venv", "__pycache__", ".tox", ".mypy_cache", ".pytest_cache",
	".ruff_cache", ".ipynb_checkpoints",

	// Dart and Flutter, where nearly every file of a built project can be build
	// output.
	".dart_tool", ".pub-cache", ".flutter-plugins",

	// Godot. Unity's equivalents — Library, Temp and Logs — are in neither
	// list: they are ordinary words that nearly every PC has a folder of, and
	// "Temp" alone once excluded everything under AppData\Local\Temp, for a
	// snapshot holding one directory and no files at all.
	".godot", ".import",

	// s&box / Source 2, and .NET. "packages" is in neither list for the same
	// reason as Temp: pnpm and yarn workspaces keep real source in it.
	".sbox", ".vs",

	// Apple toolchains.
	"DerivedData",

	// JVM and other toolchains.
	".gradle", ".m2/repository", ".stack-work", ".dub",

	".cache", ".terraform",
}

// ordinaryDirs are names build tools use for their output that are ordinary
// words as well.
//
// They used to be skipped like the rest, on the grounds that the person was
// shown them first. They were not: the built-in Documents, Desktop and
// Pictures carried the whole list without a word, and adding a folder named
// only what was in it that day. House\build, Insurance\coverage and
// Sales\target were left out of every backup, and restic called each of those
// backups a success.
var ordinaryDirs = []string{
	"dist", "build", "out", "_build", "target", "coverage",
	"vendor/bundle",    // Ruby gems
	"ephemeral",        // Flutter
	"Pods", "Carthage", // Apple dependency managers
}

// Skips is everything Spareshelf knows how to leave out of a backup.
func Skips() []Skip {
	out := make([]Skip, 0, len(toolDirs)+len(ordinaryDirs)+4)
	for _, d := range toolDirs {
		out = append(out, Skip{Name: d, Patterns: []string{FolderPattern(d)}, Folder: true})
	}
	for _, d := range ordinaryDirs {
		out = append(out, Skip{Name: d, Patterns: []string{FolderPattern(d)}, Folder: true, Ordinary: true})
	}
	return append(out,
		Skip{Name: "*.obj", Patterns: []string{"*.obj"}, Ordinary: true},
		Skip{Name: "Compiled code beside its source", Patterns: []string{
			"*.pyc", "*.pyo", "*.class", "*.o", "*.rmeta", "*.rlib",
			// Toolchain output that is only noise in its build modes.
			"**/bin/Debug/**", "**/bin/Release/**", "**/obj/Debug/**", "**/obj/Release/**",
			// Incremental-build caches that sit beside real files.
			"*.tsbuildinfo", "*.eslintcache",
		}},
		Skip{Name: "Temporary files and unfinished downloads", Patterns: []string{
			"*.tmp", "*.crdownload", "*.part",
		}},
		Skip{Name: "Thumbnails and folder settings", System: true, Patterns: []string{
			"**/Thumbs.db", "**/desktop.ini", "**/.DS_Store", "**/__MACOSX/**",
		}},
	)
}

// FolderPattern is the pattern that skips every folder called name.
func FolderPattern(name string) string { return "**/" + name + "/**" }

// PatternName is what a pattern looks for, as a person would name it, and
// whether that is a folder: "build" for "**/build/**". A bracket in a name is "[[]" in a pattern
// (restic.LiteralPattern).
func PatternName(pattern string) (name string, folder bool) {
	s, ok := strings.CutPrefix(pattern, "**/")
	if !ok {
		return pattern, false
	}
	return strings.CutSuffix(strings.ReplaceAll(s, "[[]", "["), "/**")
}

// OneFolder is the name in a pattern that leaves out the folders of that one name, wherever they
// are, and false for every other pattern.
func OneFolder(pattern string) (name string, ok bool) {
	name, ok = PatternName(pattern)
	return name, ok && name != "" && !strings.ContainsAny(strings.ReplaceAll(pattern[len("**/"):len(pattern)-len("/**")], "[[]", ""), "*?[")
}

// DefaultExcludes is what a newly added folder skips unless told otherwise.
//
// This exists because of a real miss: the built-in sources had these patterns
// but a folder added through the interface got none at all, so adding a web
// project meant uploading many thousand files of node_modules to back up a
// hundred of actual code. Defaults that only apply to the examples are not defaults.
//
// It holds no ordinary words (see Skip.Ordinary). Those are the person's to
// tick, for a folder whose contents they have just been shown.
func DefaultExcludes() []string {
	var out []string
	for _, s := range Skips() {
		if !s.Ordinary {
			out = append(out, s.Patterns...)
		}
	}
	return out
}

// SkipFor is what a pattern belongs to, or false for one Spareshelf did not
// write: a folder picked in the review, or an edit by hand.
func SkipFor(pattern string) (Skip, bool) {
	for _, s := range Skips() {
		for _, p := range s.Patterns {
			if p == pattern {
				return s, true
			}
		}
	}
	return Skip{}, false
}

// ChangeExcludes is have with remove taken out and add put in, each pattern
// once and in its old place.
func ChangeExcludes(have, add, remove []string) []string {
	drop := map[string]bool{}
	for _, p := range remove {
		drop[p] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range have {
		if !drop[p] && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range add {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// OnlyOnline stands among the patterns for the files that are only online. No name tells those,
// so it is a setting of its own, SkipOnline, and never gets to restic.
const OnlyOnline = "only-online:"

// LeaveOut changes what a folder leaves out of its backups, with OnlyOnline among the
// patterns or not.
func (s *Source) LeaveOut(add, remove []string) {
	pattern := func(ps []string) []string {
		return slices.DeleteFunc(slices.Clone(ps), func(p string) bool { return p == OnlyOnline })
	}
	s.SkipOnline = slices.Contains(add, OnlyOnline) || s.SkipOnline && !slices.Contains(remove, OnlyOnline)
	s.Excludes = ChangeExcludes(s.Excludes, pattern(add), pattern(remove))
}

// LeftOut is what a folder leaves out, with OnlyOnline among the patterns where that is so.
func (s Source) LeftOut() []string {
	if s.SkipOnline {
		return append(slices.Clone(s.Excludes), OnlyOnline)
	}
	return s.Excludes
}
