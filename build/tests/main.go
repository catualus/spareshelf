// Command tests runs every test, several at once, and says which of them failed.
//
//	go run ./build/tests                          all of them
//	go run ./build/tests ./gui ./internal/vault   those of some packages
//	go run ./build/tests -run Restore ./gui       some of those
//	go run ./build/tests -real                    with the restic that people get, but for gui
//	go run ./build/tests -real ./gui              and those of gui with it
//	go run ./build/tests -part 2/3                the second of three parts, for as many machines
//	go run ./build/tests -race ./internal/...     looking for data races, which needs a C compiler
//
// `go test ./...` runs the same tests with the same result, and takes far longer. Two things make
// the difference.
//
// Most of the time went into restic making passwords slow to guess, at every single call. That
// is right for a backup and of no use to a test, so restic's own tests go without. These do so
// too, with a restic built for it from the same release (build/quickrestic). It never gets
// into an installer: build.ps1 takes only the one with the right checksum. With -real nothing is
// swapped, which is for before a release. Only gui keeps the quick one then, unless it is asked
// for by name: it has most of the time, and gets to restic through the packages that don't.
//
// And the tests of a package can't run side by side in one process, since many have a user
// profile of their own, which is in the environment. So they are shared out to several. What
// took long the last time goes first and alone, and the short ones go together.
//
// No test can get lost on the way: each that a package has must say how it ended.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	short    = 2.0  // seconds: a test that takes less goes together with others
	together = 10.0 // seconds that those take at most, by what they took the last time
	unknown  = 5.0  // what a new one is taken for
)

// pkg is a package that has tests, and what those get to see.
type pkg struct {
	path, dir, exe string
	env            []string
}

// lot is some tests that one process runs.
type lot struct {
	of    pkg
	tests []string
	last  float64
}

// result is how a test ended. said is what its process had to say, for one that failed.
type result struct {
	name, how, said string
	seconds         float64
}

// how is what to run, and in which way.
type how struct {
	real, race bool
	only       string
	part       part
	at         int
	limit      time.Duration
	which      []string
}

func main() {
	var h how
	flag.BoolVar(&h.real, "real", false, "use the restic that people get, which takes far longer")
	flag.BoolVar(&h.race, "race", false, "look for data races meanwhile")
	flag.StringVar(&h.only, "run", "", "only tests whose name matches this")
	flag.Var(&h.part, "part", "only this part of them, as in 2/3 for the second of three")
	flag.IntVar(&h.at, "at", min(8, max(2, runtime.NumCPU()/2)), "how many processes at once")
	flag.DurationVar(&h.limit, "timeout", 0, "how long one process may take (5m, and 20m with -real or -race)")
	flag.Parse()
	h.which = flag.Args()
	if h.limit == 0 {
		h.limit = 5 * time.Minute
		if h.real || h.race {
			h.limit = 20 * time.Minute
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	good, err := run(ctx, h)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tests:", err)
	}
	if err != nil || !good {
		os.Exit(1)
	}
}

// part is one of several equal parts of all tests, and the zero value all of them.
type part struct{ nr, of int }

func (p *part) String() string {
	if p.of == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", p.nr, p.of)
}

func (p *part) Set(s string) error {
	nr, of, _ := strings.Cut(s, "/")
	n, err := strconv.Atoi(nr)
	m, err2 := strconv.Atoi(of)
	if err != nil || err2 != nil || n < 1 || n > m {
		return errors.New("it has to be like 2/3")
	}
	*p = part{n, m}
	return nil
}

// has says whether the test with that number, from 0 on, is in this part. It goes by the number
// alone and not by how long a test took, so that machines that know nothing of each other agree.
func (p part) has(i int) bool { return p.of == 0 || i%p.of == p.nr-1 }

func run(ctx context.Context, h how) (good bool, err error) {
	real, which := h.real, h.which
	began := time.Now()
	matches, err := regexp.Compile(h.only)
	if err != nil {
		return false, err
	}
	calmDown()
	if err := beLikePeople(); err != nil {
		return false, fmt.Errorf("the rights that people have: %w", err)
	}
	clean, err := ownTemp()
	if err != nil {
		return false, fmt.Errorf("a folder for the tests: %w", err)
	}
	defer clean()
	root, err := output(ctx, "", "go", "list", "-m", "-f", "{{.Dir}}")
	if err != nil {
		return false, err
	}
	// Beside what else is built here and not kept. Its timings are, until somebody deletes them.
	out := filepath.Join(strings.TrimSpace(root), "bin", "tests")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return false, err
	}
	named := len(which) > 0
	if !named {
		which = []string{"./..."}
	}
	pkgs, err := compile(ctx, out, h.race, which)
	if err != nil {
		return false, err
	}
	envs := map[bool][]string{} // by whether it is the restic that people get
	for i, p := range pkgs {
		genuine := real && (named || !quickAnyway(p.path))
		if envs[genuine] == nil {
			if envs[genuine], err = environment(ctx, strings.TrimSpace(root), out, genuine); err != nil {
				return false, err
			}
		}
		pkgs[i].env = envs[genuine]
		if quickAnyway(p.path) && !genuine {
			ready, err := readyStorage(ctx, out, pkgs[i])
			if err != nil {
				return false, err
			}
			defer os.RemoveAll(ready)
			pkgs[i].env = append(slices.Clip(envs[genuine]), "TEST_READY="+ready)
		}
	}

	timings := filepath.Join(out, "seconds.json")
	if real {
		timings = filepath.Join(out, "seconds-real.json")
	}
	took := map[string]float64{}
	if data, err := os.ReadFile(timings); err == nil {
		_ = json.Unmarshal(data, &took) // without them it only takes longer
	}

	var queue []lot
	i := -1
	for _, p := range pkgs {
		names, err := list(ctx, p)
		if err != nil {
			return false, err
		}
		names = slices.DeleteFunc(names, func(n string) bool {
			if !matches.MatchString(n) {
				return true
			}
			i++
			return !h.part.has(i)
		})
		queue = append(queue, share(p, names, took)...)
	}
	slices.SortStableFunc(queue, func(a, b lot) int { return cmp.Compare(b.last, a.last) })
	fmt.Printf("built in %.0f s\n", time.Since(began).Seconds())

	done := map[string]result{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan lot)
	for range h.at {
		wg.Go(func() {
			for l := range next {
				for _, r := range runLot(ctx, l, h.limit) {
					mu.Lock()
					done[l.of.path+"."+r.name] = r
					mu.Unlock()
					if r.how == "FAIL" {
						fmt.Printf("FAIL %s.%s\n", l.of.path, r.name)
					}
				}
			}
		})
	}
	for _, l := range queue {
		next <- l
	}
	close(next)
	wg.Wait()
	if ctx.Err() != nil {
		return false, errors.New("stopped before the end")
	}

	for name, r := range done {
		took[name] = r.seconds
	}
	if data, err := json.MarshalIndent(took, "", " "); err == nil {
		_ = os.WriteFile(timings, data, 0o644)
	}
	return report(done, time.Since(began)), nil
}

// report says how it all went, and what those that failed had to say.
func report(done map[string]result, all time.Duration) (good bool) {
	how := map[string]int{}
	names := make([]string, 0, len(done))
	for name, r := range done {
		how[r.how]++
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int { return int(1000 * (done[b].seconds - done[a].seconds)) })
	said := map[string]bool{}
	for _, name := range names {
		if r := done[name]; r.how == "FAIL" && !said[r.said] {
			said[r.said] = true // once for all of one process
			fmt.Printf("\n==== %s\n%s\n", name, r.said)
		}
	}
	fmt.Printf("%d passed, %d skipped, %d failed, in %.0f s\n", how["PASS"], how["SKIP"], how["FAIL"], all.Seconds())
	for _, name := range names[:min(5, len(names))] {
		fmt.Printf("  %5.1f s  %s\n", done[name].seconds, name)
	}
	return how["FAIL"] == 0 && how["PASS"] > 0
}

// quickAnyway says whether a package keeps the quick restic when all are tested with -real.
func quickAnyway(path string) bool { return strings.HasSuffix(path, "/gui") }

// readyStorage has the tests of gui make the storage that most of them only need to be there, which
// they then copy. See gui/ready_test.go. It is made anew for each run, by the program as it is.
func readyStorage(ctx context.Context, out string, gui pkg) (dir string, err error) {
	if dir, err = os.MkdirTemp(out, "ready-"); err != nil {
		return "", err
	}
	c := withPlainRights(exec.CommandContext(ctx, gui.exe))
	c.Dir, c.Env = gui.dir, append(slices.Clip(gui.env), "TEST_MAKE_READY="+dir)
	if said, err := c.CombinedOutput(); err != nil {
		return "", errors.Join(fmt.Errorf("storage for the tests of gui: %w\n%s", err, said), os.RemoveAll(dir))
	}
	return dir, nil
}

// environment is what the tests get to see: the restic that they are to use, where they look for
// it. Nothing goes in that has them work on the real storage, which is asked for by name.
func environment(ctx context.Context, root, out string, real bool) ([]string, error) {
	env := slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "SPARESHELF_") })
	if real {
		return env, installed(os.Getenv("LOCALAPPDATA"))
	}
	bin, err := quickRestic(ctx, root, out)
	if err != nil {
		return nil, fmt.Errorf("the restic for tests: %w", err)
	}
	local := filepath.Join(filepath.Dir(bin), "local")
	links := filepath.Join(local, "Microsoft", "WinGet", "Links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(links, "restic.exe")); errors.Is(err, fs.ErrNotExist) {
		if err := os.Link(bin, filepath.Join(links, "restic.exe")); err != nil {
			return nil, err
		}
	}
	cache, err := output(ctx, "", "go", "env", "GOCACHE") // which is in the folder that is swapped here
	if err != nil {
		return nil, err
	}
	return append(env, "LOCALAPPDATA="+local, "GOCACHE="+strings.TrimSpace(cache),
		"PATH="+links+string(os.PathListSeparator)+os.Getenv("PATH")), nil
}

// installed says so if restic isn't where the tests look for it. They would skip whatever needs it,
// and all would seem well.
func installed(local string) error {
	at := filepath.Join(local, "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(at); err != nil {
		return fmt.Errorf("the tests need restic at %s, and would leave out a great deal without it; "+
			"see Prerequisites in INSTALL.md: %w", at, err)
	}
	return nil
}

// consoleOf is what says whether each restic gets a console of its own.
const consoleOf = "github.com/catualus/spareshelf/internal/restic.console"

// compile builds the tests of all packages that have any.
func compile(ctx context.Context, out string, race bool, which []string) ([]pkg, error) {
	const has = `{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}|{{.Dir}}{{end}}`
	said, err := output(ctx, "", "go", append([]string{"list", "-f", has}, which...)...)
	if err != nil {
		return nil, err
	}
	var pkgs []pkg
	paths := []string{"test", "-c", "-p", "8", "-ldflags", "-X " + consoleOf + "=shared", "-o", out + string(filepath.Separator)}
	if race {
		paths = append(paths, "-race")
	}
	for line := range strings.Lines(said) {
		path, dir, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		pkgs = append(pkgs, pkg{path: path, dir: dir, exe: filepath.Join(out, filepath.Base(path)+".test.exe")})
		paths = append(paths, path)
	}
	if len(pkgs) == 0 {
		return nil, errors.New("there are no tests in that")
	}
	_, err = output(ctx, "", "go", paths...)
	return pkgs, err
}

func list(ctx context.Context, p pkg) ([]string, error) {
	c := exec.CommandContext(ctx, p.exe, "-test.list", ".")
	c.Dir, c.Env = p.dir, p.env
	said, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("the tests of %s: %w", p.path, err)
	}
	var names []string
	for line := range strings.Lines(string(said)) {
		if name := strings.TrimSpace(line); isTest.MatchString(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// Not the benchmarks. Fuzz tests and examples run with the tests as well.
var isTest = regexp.MustCompile(`^(Test|Fuzz|Example)`)

// share puts the tests of a package into lots.
func share(p pkg, names []string, took map[string]float64) (lots []lot) {
	small := lot{of: p}
	for _, name := range names {
		last, known := took[p.path+"."+name]
		if !known {
			last = unknown
		}
		if last >= short {
			lots = append(lots, lot{of: p, tests: []string{name}, last: last})
			continue
		}
		if small.last+last > together {
			lots = append(lots, small)
			small = lot{of: p}
		}
		small.tests, small.last = append(small.tests, name), small.last+last
	}
	if len(small.tests) > 0 {
		lots = append(lots, small)
	}
	return lots
}

func runLot(ctx context.Context, l lot, limit time.Duration) []result {
	c := withPlainRights(exec.CommandContext(ctx, l.of.exe, "-test.run=^("+strings.Join(l.tests, "|")+")$", "-test.v",
		"-test.count=1", "-test.timeout="+limit.String()))
	c.Dir, c.Env = l.of.dir, l.of.env
	said, err := c.CombinedOutput()
	return ended(l.tests, string(said), err)
}

var end = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (\w+) \(([\d.]+)s\)`)

// ended reads how each of some tests ended out of what they said. One that says nothing of it has
// failed, and so have all where the process did and none of them admits to it.
func ended(tests []string, said string, err error) []result {
	found := map[string]result{}
	bad := false
	for _, m := range end.FindAllStringSubmatch(said, -1) {
		seconds, _ := strconv.ParseFloat(m[3], 64)
		found[m[2]] = result{name: m[2], how: m[1], seconds: seconds}
		bad = bad || m[1] == "FAIL"
	}
	why := strings.TrimSpace(said)
	if err != nil {
		why += "\n" + err.Error()
	}
	missing := slices.ContainsFunc(tests, func(name string) bool { return found[name].name == "" })
	none := err != nil && !bad && !missing
	results := make([]result, 0, len(tests))
	for _, name := range tests {
		r := found[name]
		if r.name == "" || none {
			r.name, r.how = name, "FAIL"
		}
		if r.how == "FAIL" {
			r.said = why
		}
		results = append(results, r)
	}
	return results
}

// output is what a program prints, and its complaint if it fails.
func output(ctx context.Context, dir, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	var said, wrong bytes.Buffer
	c.Dir, c.Stdout, c.Stderr = dir, &said, &wrong
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", name, args[0], err, wrong.String())
	}
	return said.String(), nil
}
