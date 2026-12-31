package archive

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/catualus/spareshelf/internal/excludes"
)

// The classification decides what gets deleted without being in any backup, so
// it is tested directly rather than only through a live archive run.
//
// These mirror the loop in Run: a local file is deleted as "excluded" only when
// a pattern demonstrably matches it, and is kept otherwise.
func classify(t *testing.T, root string, patterns []string, files []string) (excludedOut, keptOut []string) {
	t.Helper()
	m := excludes.NewExact(patterns)
	for _, f := range files {
		rel, err := filepath.Rel(root, filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if m.Match(rel) {
			excludedOut = append(excludedOut, f)
		} else {
			keptOut = append(keptOut, f)
		}
	}
	return
}

func TestBuildOutputIsDeletableAndRealFilesAreNot(t *testing.T) {
	root := `C:\proj`
	patterns := []string{"**/node_modules/**", "**/dist/**", "*.pyc"}

	excluded, kept := classify(t, root, patterns, []string{
		"node_modules/react/index.js",
		"dist/bundle.js",
		"src/app.ts",
		"main.pyc",
		"README.md",
		"src/nested/node_modules/x/y.js",
	})

	wantExcluded := map[string]bool{
		"node_modules/react/index.js":    true,
		"dist/bundle.js":                 true,
		"main.pyc":                       true,
		"src/nested/node_modules/x/y.js": true,
	}
	for _, e := range excluded {
		if !wantExcluded[e] {
			t.Errorf("%q would be DELETED and should not be", e)
		}
		delete(wantExcluded, e)
	}
	for missed := range wantExcluded {
		t.Errorf("%q should have been freed but was kept", missed)
	}
	for _, k := range kept {
		if wantExcluded[k] {
			t.Errorf("%q was kept but should be freed", k)
		}
	}
}

// The case the safety rule exists for: a file that is in no snapshot and
// matches no pattern must survive, because that is what a failed upload looks
// like.
func TestAFileMatchingNoPatternIsNeverFreed(t *testing.T) {
	excluded, kept := classify(t, `C:\proj`, []string{"**/node_modules/**"}, []string{
		"important.docx",
		"src/unsaved-work.ts",
	})
	if len(excluded) != 0 {
		t.Errorf("these would be deleted with no pattern matching them: %v", excluded)
	}
	if len(kept) != 2 {
		t.Errorf("expected both kept, got %v", kept)
	}
}

// A pattern the matcher cannot read must not license deleting anything.
func TestUninterpretablePatternsFreeNothing(t *testing.T) {
	m := excludes.NewExact([]string{"src/**/*.generated.ts"})
	if m.Interpreted() {
		t.Fatal("this pattern should be reported as uninterpreted")
	}
	if m.Match("src/a/b.generated.ts") {
		t.Error("an uninterpreted pattern authorised a deletion")
	}
}

// pruneEmptyDirs is what turns "free the space" into an empty tree once the
// excluded files are gone.
func TestPruneEmptyDirsClearsWhatIsNowEmpty(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "node_modules", "pkg", "lib")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	keepDir := filepath.Join(root, "src")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keepDir, "a.ts"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	pruneEmptyDirs(root)

	if _, err := os.Stat(filepath.Join(root, "node_modules")); !os.IsNotExist(err) {
		t.Error("an empty tree was left behind")
	}
	if _, err := os.Stat(filepath.Join(keepDir, "a.ts")); err != nil {
		t.Errorf("a directory with a real file in it was removed: %v", err)
	}
}
