package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

func TestExcludedNamesReadsOnlyThePatternsWeWrite(t *testing.T) {
	got := excludedNames([]string{
		"**/node_modules/**", "**/.venv/**", "*.pyc",
		"**/some*thing/**", "weird pattern", "**/a/b/**",
	})
	for _, want := range []string{"node_modules", ".venv"} {
		if !got[want] {
			t.Errorf("%q should have been read as an excluded directory", want)
		}
	}
	// A pattern this code did not write is not interpreted, so the folder is
	// reported as included — over-reporting rather than hiding it.
	for _, no := range []string{"*.pyc", "some*thing", "weird pattern"} {
		if got[no] {
			t.Errorf("%q was interpreted as a directory name", no)
		}
	}
	if !got["a/b"] {
		t.Error("a two-segment pattern should still be read")
	}
}

// "Review what it backs up" went by the number of files alone. Ten recordings that are nearly
// all of a folder were not on it, and thousands of tiny pictures were.
func TestWhatIsLargeIsOnTheReview(t *testing.T) {
	counts := map[string]*folderAcc{
		"Raw":        {files: 10, bytes: 500 << 30},
		"Thumbnails": {files: 5000, bytes: 100 << 20},
		"Notes":      {files: 40, bytes: 1 << 20},
	}
	var names []string
	for _, f := range rank(counts, 5050, 500<<30+101<<20, t.TempDir(), config.Source{}) {
		names = append(names, fmt.Sprintf("%s %.0f%%", f.Name, f.Share*100))
	}
	if want := []string{"Raw 100%", "Thumbnails 99%"}; !slices.Equal(names, want) {
		t.Errorf("on it are %q, want %q", names, want)
	}
	if got := rank(map[string]*folderAcc{"Empty ones": {files: 3}}, 3, 0, t.TempDir(), config.Source{}); len(got) != 1 {
		t.Errorf("of files with nothing in them: %+v", got)
	}
}

// In a pattern "[2024]" is one digit. So a folder with a bracket in its name went on being backed
// up after it was ticked, and one called "2 Alps" no longer was.
func TestAFolderWithABracketInItsName(t *testing.T) {
	got := rank(map[string]*folderAcc{"[2024] Alps": {files: 9, bytes: 9}}, 9, 9, t.TempDir(), config.Source{})
	if len(got) != 1 {
		t.Fatalf("on the review are %+v", got)
	}
	pattern := got[0].Pattern
	name := strings.TrimSuffix(strings.TrimPrefix(pattern, "**/"), "/**")
	for folder, want := range map[string]bool{"[2024] Alps": true, "2 Alps": false} {
		if is, err := filepath.Match(name, folder); err != nil || is != want {
			t.Errorf("%s leaves out %q: %v, %v", pattern, folder, is, err)
		}
	}
	if !excludedNames([]string{pattern})["[2024] alps"] {
		t.Errorf("once left out by %s, it is still on the review", pattern)
	}
	if excludedNames([]string{"**/[ab]x/**"})["[ab]x"] {
		t.Error("somebody's own pattern was read as a name")
	}
}

// Runs the real analysis over every configured source. This is the thing that
// replaces having to go and look by hand.
func TestAnalyseEverySource(t *testing.T) {
	if os.Getenv("SPARESHELF_AUDIT") == "" {
		t.Skip("set SPARESHELF_AUDIT=1")
	}
	a := &App{}
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Sources {
		r := a.AnalyseSource(context.Background(), s.ID)
		if r.Error != "" {
			t.Logf("%-26s %s", r.Name, r.Error)
			continue
		}
		t.Logf("%-26s %-7s %9s files %10s  (%d excludes)",
			r.Name, r.Basis, comma(r.Files), humanBytes(r.Bytes), r.Excludes)
		for _, f := range r.Folders {
			t.Logf("      %-26s %5.0f%%  %9s files %10s  %s",
				f.Name, f.Share*100, comma(f.Files), humanBytes(f.Bytes), f.Hint)
		}
	}
}

func comma(n int64) string {
	s := fmt.Sprintf("%d", n)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}
