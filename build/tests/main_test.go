package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A test that nobody hears of has not passed, however its process ended.
func TestEveryTestSaysHowItEnded(t *testing.T) {
	const passed = "=== RUN   TestA\n    --- PASS: TestA/one (0.10s)\n--- PASS: TestA (1.25s)\n"
	failed := errors.New("exit status 1")
	for name, c := range map[string]struct {
		said string
		err  error
		want string
	}{
		"both":                 {passed + "--- SKIP: TestB (0.00s)\nPASS\n", nil, "PASS SKIP"},
		"one fails":            {passed + "--- FAIL: TestB (0.00s)\nFAIL\n", failed, "PASS FAIL"},
		"one isn't heard of":   {passed + "PASS\n", nil, "PASS FAIL"},
		"it breaks down":       {passed + "=== RUN   TestB\npanic: no\n", failed, "PASS FAIL"},
		"only a part passes":   {passed + "    --- PASS: TestB/one (0.10s)\n", failed, "PASS FAIL"},
		"none admits to it":    {passed + "--- PASS: TestB (0.00s)\nPASS\nexit in TestMain\n", failed, "FAIL FAIL"},
		"it says nothing":      {"", failed, "FAIL FAIL"},
		"nothing, all is well": {"", nil, "FAIL FAIL"},
	} {
		var how []string
		for _, r := range ended([]string{"TestA", "TestB"}, c.said, c.err) {
			how = append(how, r.how)
		}
		if got := strings.Join(how, " "); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestEveryTestIsInOneLot(t *testing.T) {
	names := []string{"TestNew", "TestLong"}
	took := map[string]float64{"p.TestLong": 60}
	for i := range 30 {
		names = append(names, "TestShort"+string(rune('A'+i)))
		took["p."+names[len(names)-1]] = 1
	}
	lots := share(pkg{path: "p"}, names, took)
	var all []string
	for _, l := range lots {
		all = append(all, l.tests...)
		if l.of.path != "p" || len(l.tests) > 1 && l.last > together {
			t.Errorf("a lot is %+v", l)
		}
	}
	slices.Sort(all)
	slices.Sort(names)
	if !slices.Equal(all, names) {
		t.Errorf("%q went into lots, of %q", all, names)
	}
	if len(lots) != 5 { // the long one, the new one, and three with the others
		t.Errorf("there are %d lots", len(lots))
	}
}

// Several machines share the tests, and none of those may be left to another one that hasn't it.
func TestThePartsAreAllOfThem(t *testing.T) {
	for _, s := range []string{"", "0/2", "3/2", "2", "a/b", "1/0", "-1/2"} {
		if err := new(part).Set(s); err == nil {
			t.Errorf("%q passes for a part", s)
		}
	}
	for i := range 20 {
		if !(part{}).has(i) {
			t.Errorf("without parts, test %d is left out", i)
		}
		in := 0
		for _, s := range []string{"1/3", "2/3", "3/3"} {
			var p part
			if err := p.Set(s); err != nil || p.String() != s {
				t.Fatalf("%s became %s: %v", s, p.String(), err)
			}
			if p.has(i) {
				in++
			}
		}
		if in != 1 {
			t.Errorf("test %d is in %d of three parts", i, in)
		}
	}
}

// Without restic, most tests that are about backups are skipped, which looks as if all were well.
func TestAMissingResticIsSaid(t *testing.T) {
	local := t.TempDir()
	if err := installed(local); err == nil || !strings.Contains(err.Error(), local) {
		t.Errorf("without restic: %v, want an error that says where it should be", err)
	}
	links := filepath.Join(local, "Microsoft", "WinGet", "Links")
	if err := errors.Join(os.MkdirAll(links, 0o755), os.WriteFile(filepath.Join(links, "restic.exe"), nil, 0o755)); err != nil {
		t.Fatal(err)
	}
	if err := installed(local); err != nil {
		t.Errorf("with restic: %v", err)
	}
}

// Before a release, whatever starts restic itself is tested with the one that people get.
func TestOnlyTheInterfaceKeepsTheQuickRestic(t *testing.T) {
	said, err := output(t.Context(), filepath.Join("..", ".."), "go", "list", "./...")
	if err != nil {
		t.Fatal(err)
	}
	var quick []string
	for path := range strings.Lines(said) {
		if path = strings.TrimSpace(path); quickAnyway(path) {
			quick = append(quick, path)
		}
	}
	if len(quick) != 1 || !strings.HasSuffix(quick[0], "/gui") {
		t.Errorf("%q would keep the quick restic, and only gui may", quick)
	}
}

// The restic for tests is the release that people get, or they would be about another one.
func TestTheQuickResticIsTheSameRelease(t *testing.T) {
	root := filepath.Join("..", "..")
	script, err := os.ReadFile(filepath.Join(root, "build.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join(root, "build", "quickrestic", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	theirs := regexp.MustCompile(`(?m)^\$resticVersion = '([\d.]+)'`).FindSubmatch(script)
	ours := regexp.MustCompile(`(?m)^\s*(?:require )?github\.com/restic/restic v([\d.]+)`).FindSubmatch(mod)
	if theirs == nil || ours == nil || string(theirs[1]) != string(ours[1]) {
		t.Errorf("the installer brings restic %s, and the tests have %s", theirs, ours)
	}
}
