package config

import (
	"slices"
	"testing"
)

// A folder nobody has looked through is backed up with the defaults, so a word
// people name their own folders with must never be among them.
func TestDefaultsHoldNoOrdinaryNames(t *testing.T) {
	defaults := DefaultExcludes()
	ordinary := 0
	for _, s := range Skips() {
		for _, p := range s.Patterns {
			if got := slices.Contains(defaults, p); got == s.Ordinary {
				t.Errorf("%s (ordinary: %v) is in the defaults: %v", p, s.Ordinary, got)
			}
		}
		if s.Ordinary {
			ordinary++
		}
	}
	if ordinary == 0 {
		t.Error("no name is offered as an ordinary one")
	}
	for _, src := range Default("restic.exe").Sources {
		for _, p := range src.Excludes {
			if s, _ := SkipFor(p); s.Ordinary {
				t.Errorf("a new install skips %s in %s without having said so", p, src.Name)
			}
		}
	}
}

// Each pattern belongs to one entry, or ticking one box would change another.
func TestEachPatternIsOfferedOnce(t *testing.T) {
	seen := map[string]string{}
	for _, s := range Skips() {
		if len(s.Patterns) == 0 {
			t.Errorf("%s skips nothing", s.Name)
		}
		for _, p := range s.Patterns {
			if other, ok := seen[p]; ok {
				t.Errorf("%s is under both %q and %q", p, other, s.Name)
			}
			seen[p] = s.Name
			if got, ok := SkipFor(p); !ok || got.Name != s.Name {
				t.Errorf("SkipFor(%s) = %q, %v; want %q", p, got.Name, ok, s.Name)
			}
		}
	}
	if s, ok := SkipFor("**/raw-footage/**"); ok {
		t.Errorf("a pattern of someone's own was taken for %q", s.Name)
	}
}

func TestChangeExcludes(t *testing.T) {
	have := []string{"**/node_modules/**", "*.tmp", "*.tmp", "**/mine/**"}
	got := ChangeExcludes(have, []string{"**/build/**", "*.tmp", ""}, []string{"**/node_modules/**", "**/absent/**"})
	if want := []string{"*.tmp", "**/mine/**", "**/build/**"}; !slices.Equal(got, want) {
		t.Errorf("got %q; want %q", got, want)
	}
	if have[0] != "**/node_modules/**" || len(have) != 4 {
		t.Errorf("the list given was changed: %q", have)
	}
	if got := ChangeExcludes(nil, nil, nil); len(got) != 0 {
		t.Errorf("nothing changed into %q", got)
	}
}

func TestPatternName(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		folder        bool
	}{
		{"**/build/**", "build", true},
		{"**/vendor/bundle/**", "vendor/bundle", true},
		{"**/[[]2024] Alps/**", "[2024] Alps", true},
		{"**/desktop.ini", "desktop.ini", false},
		{"*.obj", "*.obj", false},
		{`D:\Photos\raw`, `D:\Photos\raw`, false},
	} {
		if name, folder := PatternName(c.pattern); name != c.name || folder != c.folder {
			t.Errorf("PatternName(%s) = %q, %v; want %q, %v", c.pattern, name, folder, c.name, c.folder)
		}
	}
}
