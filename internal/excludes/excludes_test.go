package excludes

import (
	"slices"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// A wrong "yes" here deletes a file that is in no backup, so the cases that
// must NOT match matter more than the ones that must.
func TestMatchesDirectoriesAtAnyDepth(t *testing.T) {
	m := New([]string{"**/node_modules/**", "**/.venv/**"})

	for _, in := range []string{
		"node_modules/a.js",
		"src/node_modules/deep/b.js",
		"a/b/c/node_modules/d/e/f.ts",
		"NODE_MODULES/x.js", // Windows: case is not identity
		".venv/lib/thing.py",
	} {
		if !m.Match(in) {
			t.Errorf("%q should be excluded", in)
		}
	}
	for _, in := range []string{
		"src/index.ts",
		"node_modules",             // the directory itself is not a file
		"docs/node_modules.md",     // a file that merely mentions it
		"src/my_node_modules/a.js", // a different name
	} {
		if m.Match(in) {
			t.Errorf("%q must NOT be excluded", in)
		}
	}
}

// A file named like an excluded directory is not build output.
func TestAFileNamedLikeADirectoryIsNotMatched(t *testing.T) {
	m := New([]string{"**/build/**", "**/dist/**"})
	if m.Match("scripts/build") {
		t.Error("a file called \"build\" was treated as build output")
	}
	if !m.Match("build/app.js") {
		t.Error("a file inside build/ should be excluded")
	}
}

func TestMatchesNestedPairsOnlyWhenAdjacent(t *testing.T) {
	m := New([]string{"**/vendor/bundle/**", "**/bin/Debug/**"})
	if !m.Match("vendor/bundle/gems/a.rb") {
		t.Error("vendor/bundle should match")
	}
	if !m.Match("src/bin/debug/app.pdb") {
		t.Error("bin/Debug should match case-insensitively")
	}
	// vendor alone is not noise — that is why the pattern names the pair.
	if m.Match("vendor/mylib/a.go") {
		t.Error("a plain vendor/ directory must not match vendor/bundle")
	}
	if m.Match("bin/Release/app.exe") {
		t.Error("bin/Release must not match the bin/Debug pattern")
	}
}

func TestMatchesExtensionsAndBareNames(t *testing.T) {
	m := New([]string{"*.pyc", "**/Thumbs.db", "*.tmp"})
	for _, in := range []string{"a/b/c.pyc", "Thumbs.db", "deep/dir/thumbs.db", "x.tmp"} {
		if !m.Match(in) {
			t.Errorf("%q should be excluded", in)
		}
	}
	for _, in := range []string{"a/b/c.py", "thumbs.db.bak", "notes.txt"} {
		if m.Match(in) {
			t.Errorf("%q must NOT be excluded", in)
		}
	}
}

// An uninterpretable pattern must match nothing and say so, rather than being
// guessed at.
func TestUnknownPatternsMatchNothingAndAreReported(t *testing.T) {
	m := New([]string{"**/node_modules/**", "src/**/*.generated.ts", "/absolute/thing", "a[bc]d"})
	if m.Interpreted() {
		t.Error("patterns it cannot read should make Interpreted false")
	}
	if len(m.Unknown) != 3 {
		t.Errorf("expected 3 uninterpreted patterns, got %v", m.Unknown)
	}
	if m.Match("src/a/b.generated.ts") {
		t.Error("an uninterpreted pattern matched something")
	}
	if !m.Match("node_modules/a.js") {
		t.Error("the interpretable pattern stopped working")
	}
}

// Every pattern the application offers must be understood by its own matcher,
// or archiving would leave behind exactly the files they exist to skip, and
// Which could not say what left a file out.
func TestEverySkipOnOfferIsUnderstood(t *testing.T) {
	for _, s := range config.Skips() {
		m := New(s.Patterns)
		if !m.Interpreted() {
			t.Errorf("%s has patterns the matcher cannot read: %v", s.Name, m.Unknown)
		}
		if !s.Folder {
			continue
		}
		probe := "a/" + s.Name + "/some/file.txt"
		if got := m.Which(probe); got != s.Patterns[0] {
			t.Errorf("%q is left out by %q; want %q", probe, got, s.Patterns[0])
		}
	}
}

// Which names the pattern, so what is about to be deleted for good can be
// listed by name instead of as "build output and caches".
func TestWhichNamesThePattern(t *testing.T) {
	m := New([]string{"**/build/**", "*.tmp", "**/Thumbs.db", "**/vendor/bundle/**"})
	for in, want := range map[string]string{
		"House/build/plan.pdf": "**/build/**",
		"House/BUILD/plan.pdf": "**/build/**", // Windows: case is not identity
		"notes.tmp":            "*.tmp",
		"pics/thumbs.db":       "**/Thumbs.db",
		"vendor/bundle/a.rb":   "**/vendor/bundle/**",
		"vendor/mine/a.rb":     "",
		"House/plan.pdf":       "",
	} {
		if got := m.Which(in); got != want {
			t.Errorf("Which(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestEmptyMatcherMatchesNothing(t *testing.T) {
	m := New(nil)
	if m.Match("anything/at/all.txt") {
		t.Error("a matcher with no patterns excluded something")
	}
	if !m.Interpreted() {
		t.Error("no patterns means nothing was misread")
	}
}

// The defaults must not match paths that any ordinary Windows or macOS folder
// sits under.
//
// This exists because "Temp" was added to the defaults for Unity's sake, and
// it matched C:\Users\<name>\AppData\Local\Temp — so a source anywhere beneath
// that produced a snapshot containing one directory and no files whatsoever,
// reported as a successful backup. A default exclude is applied to folders
// nobody has inspected, so an ordinary English word is not safe to use as one.
func TestDefaultsDoNotMatchOrdinaryPathsPeopleActuallyUse(t *testing.T) {
	m := New(config.DefaultExcludes())

	// Paths relative to a source root, as the matcher sees them.
	mustKeep := []string{
		// A source living under a temp or library directory.
		"AppData/Local/Temp/project/src/main.go",
		"Temp/notes.txt",
		"Library/Application Support/thing.json",
		"Logs/2026-09-18.txt",
		// Monorepo workspaces keep real source in packages/.
		"packages/core/src/index.ts",
		"packages/ui/Button.tsx",
		// Ordinary documents.
		"Documents/tax/2025.pdf",
		"Pictures/holiday/DSC_0001.jpg",
		"src/main.rs",
		"README.md",
		// Folders of a person's own that a build tool uses the name of too.
		// All of these were left out, by a backup that called itself complete.
		"House/build/plans.pdf",
		"Insurance/coverage/policy.pdf",
		"Sales/target/2026.xlsx",
		"Letters/out/bank.docx",
		"Music/dist/master.wav",
		"Models/chair.obj",
	}
	for _, p := range mustKeep {
		if m.Match(p) {
			t.Errorf("a default exclude matches %q — an ordinary path", p)
		}
	}

	// And what only a program makes still goes.
	mustSkip := []string{
		"node_modules/react/index.js",
		".venv/lib/x.py",
		".next/server/app.js",
		".dart_tool/package_config.json",
		".sbox/cache.bin",
		"DerivedData/Build/x.o",
	}
	for _, p := range mustSkip {
		if !m.Match(p) {
			t.Errorf("%q should be excluded by the defaults", p)
		}
	}
}

// NewExact answers as restic does for --exclude patterns, which respect case.
func TestExactRespectsCase(t *testing.T) {
	m := NewExact([]string{"**/build/**", "*.tmp", "**/Thumbs.db", "**/bin/Debug/**"})
	for _, in := range []string{"build/a.js", "src/x.tmp", "pics/Thumbs.db", "app/bin/Debug/a.pdb"} {
		if !m.Match(in) {
			t.Errorf("%q should be excluded", in)
		}
	}
	for _, in := range []string{"Build/a.js", "src/X.TMP", "pics/thumbs.db", "app/bin/debug/a.pdb"} {
		if m.Match(in) {
			t.Errorf("%q must NOT be excluded: restic stores it", in)
		}
	}
}

// "!keep.tmp" takes files back from the patterns before it, and a file the
// list keeps was called skipped: archived on a day it could not be read, it was
// deleted, and it was in no backup.
func TestAnExceptionLeavesWhatCameBeforeItUnknown(t *testing.T) {
	list := []string{"*.tmp", "**/build/**", "**/Thumbs.db", "**/vendor/bundle/**", "!keep.tmp", "*.bak"}
	for name, m := range map[string]*Matcher{"New": New(list), "NewExact": NewExact(list)} {
		for _, in := range []string{"keep.tmp", "other.tmp", "build/a.js", "Thumbs.db", "vendor/bundle/a.rb"} {
			if by := m.Which(in); by != "" {
				t.Errorf("%s: %q counts as left out by %q, with an exception after it", name, in, by)
			}
		}
		if !m.Match("old.bak") {
			t.Errorf("%s: a pattern after the exception stopped working", name)
		}
		if m.Interpreted() || !slices.Equal(m.Unknown, list[:5]) {
			t.Errorf("%s: not read: %q; want the exception and all before it", name, m.Unknown)
		}
	}
}

// restic takes the spaces in a pattern as meant.
func TestExactCountsSpaces(t *testing.T) {
	for _, p := range []string{" *.tmp", "*.tmp ", "**/build/** ", " **/build/**", "**/build /**", "**/ build/**", "**/Thumbs.db "} {
		m := NewExact([]string{p})
		for _, in := range []string{"a.tmp", "build/a.js", "Thumbs.db"} {
			if m.Match(in) {
				t.Errorf("%q must NOT be excluded by %q: restic stores it", in, p)
			}
		}
	}
	if !New([]string{" *.tmp "}).Match("a.tmp") {
		t.Error("New no longer reads a pattern with spaces around it as it was meant")
	}
	if m := NewExact([]string{"", "  "}); !m.Interpreted() {
		t.Errorf("an empty pattern leaves nothing out, and counts as not read: %q", m.Unknown)
	}
}

// "**/**" is short enough for its two ends to be the same slash, and took the
// app down with it.
func TestShortPatternsDoNotCrash(t *testing.T) {
	for _, p := range []string{"**/**", "**//**", "**/", "/**", "**", "*", "*.", "!", "/", "//", "**/*/**"} {
		for name, build := range map[string]func([]string) *Matcher{"New": New, "NewExact": NewExact} {
			if m := build([]string{p}); m.Match("a/b.txt") {
				t.Errorf("%s: %q counts as leaving out a/b.txt, without having been read", name, p)
			}
		}
	}
}
