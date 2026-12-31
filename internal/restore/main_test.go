package restore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// saysWhatIsIn names a file, and has this program stand in for restic: told to restore, it
// prints the lines there. Those after "compare" are for when it is told to compare what it has
// restored with the backup, and those after a second "compare" for the next time. Without any,
// it is all the same. Those after "again" are for when it is told to write something once more,
// and those after "first" for when what is restored is on another drive or share as well, for
// which restic is told a second time.
//
// A line that begins with "!" goes where restic has its errors, "+C/films/a.bin" is a file that
// it restores, "wait" is a while in which nothing comes, and "exit 1" ends it. If the first is
// "list", the others are what it says when it is asked what is in a backup. Asked for anything
// else, it finds that the storage is not there if its folder is not, and otherwise fails.
const saysWhatIsIn = "SPARESHELF_TEST_RESTIC_SAYS"

var began = time.Now().UnixNano()

func TestMain(m *testing.M) {
	if script := os.Getenv(saysWhatIsIn); script != "" {
		standIn(script)
	}
	breather = 50 * time.Millisecond
	PCName = func() (string, error) { return fmt.Sprintf("tests %d %d", os.Getpid(), began), nil }
	os.Exit(m.Run())
}

func standIn(script string) {
	data, err := os.ReadFile(script)
	if err != nil {
		os.Exit(99)
	}
	if list, ok := strings.CutPrefix(string(data), "list\n"); ok && slices.Contains(os.Args, "ls") {
		fmt.Print(list)
		os.Exit(0)
	}
	if !slices.Contains(os.Args, "restore") {
		if _, err := os.Stat(os.Args[2]); err != nil { // after -r
			os.Exit(10)
		}
		os.Exit(99)
	}
	// Told to begin in "/C" it has what is in there right in the target, and names it from there.
	_, top, _ := strings.Cut(os.Args[slices.Index(os.Args, "restore")+1], ":")
	target := strings.TrimSuffix(os.Args[slices.Index(os.Args, "--target")+1], filepath.Join(`\`, top))
	named, _ := json.Marshal(filepath.FromSlash(top))
	fromTop := strings.NewReplacer(`"item":`+strings.TrimSuffix(string(named), `"`), `"item":"`)

	// What it has compared before it is now to write something of once more.
	kind, compared := "first", script+".compared"
	if slices.Contains(os.Args, "--dry-run") {
		kind = "compare"
		if os.WriteFile(compared, []byte(target), 0o600) != nil {
			os.Exit(99)
		}
	} else if last, _ := os.ReadFile(compared); string(last) == target {
		kind = "again"
	}
	// How often it has been told to do that.
	f, err := os.OpenFile(script+"."+kind, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(99)
	}
	_, _ = f.WriteString(".")
	info, err := f.Stat()
	if err != nil {
		os.Exit(99)
	}
	_ = f.Close()

	in, times := "first", map[string]int64{"first": 1}
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "compare" || line == "again" || line == "first" {
			in = line
			times[in]++
			continue
		}
		if in != kind || times[in] != info.Size() {
			continue
		}
		code, exit := strings.CutPrefix(line, "exit ")
		file, restored := strings.CutPrefix(line, "+")
		switch {
		case exit:
			n, _ := strconv.Atoi(code)
			os.Exit(n)
		case restored:
			p := filepath.Join(target, filepath.FromSlash(file))
			if os.MkdirAll(filepath.Dir(p), 0o755) != nil || os.WriteFile(p, []byte("restored"), 0o600) != nil {
				os.Exit(99)
			}
		case line == "wait":
			time.Sleep(time.Minute)
		case strings.HasPrefix(line, "!"):
			fmt.Fprintln(os.Stderr, fromTop.Replace(line[1:]))
		default:
			fmt.Println(fromTop.Replace(line))
		}
	}
	if times[kind] < info.Size() {
		fmt.Println(`{"message_type":"summary","total_files":2,"files_restored":0,"files_skipped":2,"total_bytes":0,"bytes_skipped":100}`)
	}
	os.Exit(0)
}

// says is a storage of which restic says just this when something is restored from it.
func says(t *testing.T, lines ...string) *restic.Repo {
	t.Helper()
	script := t.TempDir() + "/says.txt"
	write(t, script, strings.Join(lines, "\n")+"\n")
	t.Setenv(saysWhatIsIn, script)
	return &restic.Repo{Binary: os.Args[0], URL: t.TempDir(), Backend: "local", Connections: 2,
		CacheDir: t.TempDir(), Password: restic.StaticPassword("test")}
}

// eachTime does something whenever what was restored is about to be read back.
func eachTime(do func()) func(restic.Event) {
	return func(ev restic.Event) {
		if _, ok := ev.(restic.ReadingBack); ok {
			do()
		}
	}
}
