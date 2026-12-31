package main

import (
	"errors"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// A command that is given something it doesn't have does nothing at all. An option was read by
// whoever looked for it, and nobody looked at the others: "maintain --dryrun" cleaned up.
func TestWhatACommandDoesNotTakeIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	for _, c := range []struct{ line, want string }{
		{"backup src-docs --froce", "not defined: -froce"},
		{"backup --read-concurrency src-docs", "-read-concurrency"},
		{"backup src-docs --read-concurrency", "needs an argument: -read-concurrency"},
		{"backup src-docs --read-concurrency -4", "-read-concurrency"},
		{"backup src-docs src-photos", `"src-photos" is one too many`},
		{"backup", "something is missing"},
		{"snapshots", "something is missing"},
		{"restore NAS latest D:\\out --in-plaec", "not defined: -in-plaec"},
		{"restore NAS latest --fast", "nor --in-place"},
		{"restore NAS latest D:\\out --in-place", "--in-place puts everything back where it was"},
		{"restore NAS latest D:\\My Files", `"Files" is one too many. A path with a space in it goes into quotes`},
		{"check NAS 5% --read", "not defined: -read"},
		{"check NAS 5", `"5" is not how much to read back`},
		{"check NAS 9/8", `"9/8" is not how much to read back`},
		{"check NAS 0%", `"0%" is not how much to read back`},
		{"stats NAS --all", "not defined: -all"},
		{"snapshot-size NAS", "something is missing"},
		{"snapshot-size", "something is missing"},
		{"forget NAS --prnue", "not defined: -prnue"},
		{"forget NAS --tag", "needs an argument: -tag"},
		{"forget NAS --tag=", "there is nothing in it"},
		{"forget NAS --snapshots=", "there is nothing in it"},
		{"forget NAS --tag a --snapshots 12", "either --tag or --snapshots"},
		{"forget NAS --archives", "--archives goes with"},
		{"forget --prune", "something is missing"},
		{"maintain NAS --dryrun", "not defined: -dryrun"},
		{"--dry-run maintain NAS", "unknown command"},
		{"unlock NAS --al", "not defined: -al"},
		{"window NAS open --force", "not defined: -force"},
		{"coverage NAS", `"NAS" is one too many`},
		{"setup --force", "not defined: -force"},
		{"sources", "unknown command"},
	} {
		_, err := hear(t, func() error { return run(t.Context(), strings.Fields(c.line)...) })
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want it to say %q", c.line, err, c.want)
			continue
		}
		if name, _, _ := strings.Cut(c.line, " "); !strings.Contains(c.want, "unknown") && !strings.Contains(err.Error(), "\n  "+name) {
			t.Errorf("%s: it does not say how %s goes: %v", c.line, name, err)
		}
	}

	// And with what it does take, an option anywhere, it gets as far as the settings.
	for _, line := range []string{
		"backup --force src-docs --read-concurrency 4", "restore NAS --fast latest D:\\out", "restore --in-place NAS latest",
		"forget NAS --prune --tag=source=src-docs --archives", "maintain --dry-run NAS", "unlock --all NAS", "window NAS",
	} {
		if _, err := hear(t, func() error { return run(t.Context(), strings.Fields(line)...) }); !errors.Is(err, config.ErrNoConfig) {
			t.Errorf("%s: %v", line, err)
		}
	}
	for _, line := range []string{"help", "--help", "forget --help"} {
		if said, err := hear(t, func() error { return run(t.Context(), strings.Fields(line)...) }); err != nil || !strings.Contains(said, "--archives") {
			t.Errorf("%s: %q, %v", line, said, err)
		}
	}
}

// The usage has every command with its options, and none that is not there.
func TestTheUsageIsWhole(t *testing.T) {
	names := []string{}
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z-]+)`).FindAllStringSubmatch(usage, -1) {
		names = append(names, m[1])
	}
	if len(names) != 12 {
		t.Errorf("it has %q", names)
	}
	for _, name := range names {
		opts := flag.NewFlagSet(name, flag.ContinueOnError)
		do, _, _ := command(name, opts)
		if do == nil {
			t.Errorf("there is no %s", name)
		}
		var has, says []string
		opts.VisitAll(func(f *flag.Flag) { has = append(has, f.Name) })
		for _, m := range regexp.MustCompile(`(?m)^    --([a-z-]+)`).FindAllStringSubmatch(usageOf(name), -1) {
			says = append(says, m[1])
		}
		slices.Sort(says)
		if !slices.Equal(has, says) {
			t.Errorf("%s takes %q, and the usage has %q", name, has, says)
		}
	}
}

func TestHowItEnds(t *testing.T) {
	lacks := lacksError{"C:\\a could not be read"}
	other := errors.New("no route to host")
	for _, c := range []struct {
		err  error
		want int
	}{
		{lacks, 3},
		{fmt.Errorf("NAS: %w", lacks), 3},
		{errors.Join(fmt.Errorf("NAS: %w", lacks), fmt.Errorf("USB: %w", lacks)), 3},
		{errors.Join(fmt.Errorf("NAS: %w", lacks), other), 1},
		{errors.Join(other), 1},
		{other, 1},
	} {
		if got := exitCode(c.err); got != c.want {
			t.Errorf("%q ends with %d; want %d", c.err, got, c.want)
		}
	}
}
