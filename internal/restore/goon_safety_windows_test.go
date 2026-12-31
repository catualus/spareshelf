package restore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// leave has a restore of items have been cut off in dir, and says where what came of it is.
func leave(t *testing.T, dir string, n note) string {
	t.Helper()
	at := filepath.Join(dir, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), os.Getpid()))
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := n.write(at); err != nil {
		t.Fatal(err)
	}
	return at
}

func junction(t *testing.T, at, to string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

// restic follows a link that is in its way, and deletes what the backup does not have. What was
// cut off lies there for a week, and somebody else could put one there.
func TestNothingLeadsOutOfWhatIsGoneOnFrom(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed %v", closed), func(t *testing.T) {
			tmp := removable(t)
			repo := localRestic(t, tmp)
			dir, dest, real := filepath.Join(tmp, "in", "Papers"), filepath.Join(tmp, "dest"), filepath.Join(tmp, "real")
			write(t, filepath.Join(dir, "letter.txt"), "as it is in the backup")
			sum, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{}, func(restic.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			item := restic.SnapshotPath(dir)
			permit(t, tmp, "D:(A;OICI;FA;;;WD)", true)
			left := leave(t, dest, note{Items: []string{item}, Snapshot: sum.SnapshotID})
			if closed {
				closeOff(left)
			}
			write(t, filepath.Join(real, "Papers", "letter.txt"), "worked on since")
			write(t, filepath.Join(real, "Papers", "only here.txt"), "nowhere else")
			permit(t, filepath.Join(real, "Papers"), "D:(A;OICI;FA;;;"+myAccount(t)+")(A;OICI;FR;;;BG)", false)
			before := permissions(t, filepath.Join(real, "Papers", "only here.txt"))
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(stagedAt(left, item))), 0o755); err != nil {
				t.Fatal(err)
			}
			junction(t, filepath.Dir(stagedAt(left, item)), real)

			res, err := SaveTo(t.Context(), repo, sum.SnapshotID, []string{item}, dest, FileOptions{Verify: true}, nil)
			if err != nil || len(res.Lost)+len(res.Warnings) > 0 {
				t.Fatalf("%+v, %v", res, err)
			}
			for p, want := range map[string]string{
				filepath.Join(real, "Papers", "letter.txt"):    "worked on since",
				filepath.Join(real, "Papers", "only here.txt"): "nowhere else",
				filepath.Join(dest, "Papers", "letter.txt"):    "as it is in the backup",
			} {
				if !fileExists(p) || read(t, p) != want {
					t.Errorf("%s is not as it was", p)
				}
			}
			if got := permissions(t, filepath.Join(real, "Papers", "only here.txt")); !slices.Equal(got, before) {
				t.Errorf("the permissions there are %q now, and were %q", got, before)
			}
			noneLeft(t, dest)
		})
	}
}

// Tidying up closed folders takes commands that go through links.
func TestTidyingUpDoesNotGoThroughLinks(t *testing.T) {
	tmp := removable(t)
	private, dir := filepath.Join(tmp, "private"), filepath.Join(tmp, stagingName+"1")
	write(t, filepath.Join(private, "in", "diary.txt"), "dear diary")
	permit(t, filepath.Join(private, "in"), theirs(myAccount(t)), true)
	before := permissions(t, filepath.Join(private, "in"))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(dir, "elsewhere"), private)
	resetACLs(dir)
	if got := permissions(t, filepath.Join(private, "in")); !slices.Equal(got, before) {
		t.Errorf("the permissions are %q now, and were %q", got, before)
	}
	if !fileExists(filepath.Join(private, "in", "diary.txt")) {
		t.Error("the file is gone")
	}
}

// What came of something before is not whole for being there. Where the list of its folder is
// damaged restic does not look at it, and half a film counted as restored.
func TestGoingOnWhereAListIsDamaged(t *testing.T) {
	const snap, half = "abcdef1234567890", "half of it"
	sum := `{"message_type":"summary","total_files":2,"files_restored":1}`
	own := strings.Replace(wrong("", noList), `\\C\\films\\`, `\\C\\films`, 1)
	if !strings.Contains(own, `"item":"\\C\\films"`) {
		t.Fatal(own)
	}
	all := []string{"/C/films"}
	for _, c := range []struct {
		what   string
		items  []string
		says   []string
		lost   []string
		placed []string
		stays  bool
	}{
		// Two of them, or restic would begin right in the folder further up.
		{"further up", []string{"/C/films/old", "/C/letters"}, []string{"+C/letters/l.txt", own, sum, "exit 1"},
			[]string{"/C/films/old"}, []string{"letters/l.txt"}, false},
		{"its own", all, []string{own, sum, "exit 1"}, all, nil, true},
		{"a folder in it", all, []string{"+C/films/new.bin", wrong("old", noList), sum, "exit 1"},
			[]string{"/C/films/old"}, []string{"films/a.bin", "films/new.bin"}, false},
		{"all of the storage", all, []string{`!{"message_type":"exit_error","code":1,"message":"Fatal: ` + noList + `"}`, "exit 1"}, all, nil, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			dest := t.TempDir()
			left := leave(t, dest, note{Items: c.items, Snapshot: snap})
			write(t, filepath.Join(left, "C", "films", "a.bin"), half)
			write(t, filepath.Join(left, "C", "films", "old", "b.bin"), half)
			res, err := SaveTo(t.Context(), says(t, c.says...), snap, c.items, dest, FileOptions{}, nil)
			if _, none := errors.AsType[*LostError](err); none != (len(c.placed) == 0) || !none && err != nil {
				t.Fatalf("it ended with %v", err)
			}
			if !slices.Equal(paths(res.Lost), c.lost) {
				t.Errorf("lost: %+v", res.Lost)
			}
			var placed []string
			_ = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
				if rel, _ := filepath.Rel(dest, p); err == nil && !d.IsDir() && !strings.HasPrefix(rel, stagingName) {
					placed = append(placed, filepath.ToSlash(rel))
				}
				return nil
			})
			if !slices.Equal(placed, c.placed) {
				t.Errorf("%q was put in place", placed)
			}
			if exists(left) != c.stays || (res.Left == left) != c.stays {
				t.Errorf("what had come is there: %v, and it says %q", exists(left), res.Left)
			}
			if c.stays && read(t, filepath.Join(left, "C", "films", "a.bin")) != half {
				t.Error("what had come is not what it was")
			}
		})
	}
}

func paths(lost []Lost) (all []string) {
	for _, l := range lost {
		all = append(all, l.Path)
	}
	return all
}

// restic can't always set the date of a file. A file that came with an earlier restore has the
// date of that one then, which looked like its own to the one that went on.
func TestGoingOnKeepsWhatIsNewerHere(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	ownDrive(t)
	dir := filepath.Join(tmp, "Papers")
	at := func(name string) string { return filepath.Join(dir, name) }
	then := time.Now().Add(-30 * 24 * time.Hour)
	write(t, at("letter.txt"), "as it was archived")
	for i := range byName + 1 { // so that all of the folder is fetched, whatever is here
		write(t, at(fmt.Sprintf("%d.txt", i)), "x")
	}
	if err := os.Chtimes(at("letter.txt"), then, then); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	write(t, at("letter.txt"), "changed after that")
	changed, began := then.Add(24*time.Hour), time.Now().Add(-48*time.Hour)
	if err := os.Chtimes(at("letter.txt"), changed, changed); err != nil {
		t.Fatal(err)
	}
	item := restic.SnapshotPath(dir)
	left := leave(t, topOf(dir), note{Items: []string{item}, Snapshot: sum.SnapshotID, Began: began})
	var goesOn bool
	res, err := PutBack(t.Context(), repo, sum.SnapshotID, []string{item}, FileOptions{Conflict: Newer, Fetching: func(at string) {
		goesOn = at == left
	}}, eachDate(t, filepath.Join(stagedAt(left, item), "letter.txt"), began.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, at("letter.txt")); got != "changed after that" || res.Kept != 1 || !goesOn {
		t.Errorf("it has %q, and it went on: %v; %+v", got, goesOn, res)
	}
}

// eachDate has a file have another date than restic gave it, whenever restic says something.
func eachDate(t *testing.T, p string, at time.Time) func(restic.Event) {
	return func(ev restic.Event) {
		if s, ok := ev.(restic.Status); ok && s.BytesDone == s.Bytes || !ok {
			_ = os.Chtimes(p, at, at)
		}
	}
}

// A restore with "keep both" that was cut off had put some in place already, and the next one
// put the same there once more.
func TestWhatIsBesideAlreadyIsNotPutThereAgain(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	ownDrive(t)
	dir := filepath.Join(tmp, "Papers")
	at := func(name string) string { return filepath.Join(dir, name) }
	write(t, at("letter.txt"), "as it is in the backup")
	sum, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	write(t, at("letter.txt"), "another by now")
	asked := time.Now().Add(-time.Hour) // so that it counts as changed since
	for _, c := range []FileOptions{{Conflict: KeepBoth}, {Conflict: KeepBoth}, {Conflict: Replace, Asked: asked}} {
		c.Suffix = "from backup"
		res, err := PutBack(t.Context(), repo, sum.SnapshotID, []string{restic.SnapshotPath(dir)}, c, nil)
		if err != nil || res.Replaced > 0 {
			t.Fatalf("%+v, %v", res, err)
		}
	}
	all, _ := os.ReadDir(dir)
	var got []string
	for _, e := range all {
		got = append(got, e.Name())
	}
	if want := []string{"letter (from backup).txt", "letter.txt"}; !slices.Equal(got, want) || read(t, at("letter.txt")) != "another by now" {
		t.Errorf("there is %q", got)
	}
}

// Whether a restore is at a folder is told by a file that it has open. By the ID in its name it
// was told before, and that is given to another program sooner or later.
func TestWhoHasAFolderIsNotToldByItsName(t *testing.T) {
	const snap = "abcdef1234567890"
	items := []string{"/C/films"}
	dir := t.TempDir()
	at := filepath.Join(dir, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), os.Getppid())) // it is running
	write(t, filepath.Join(at, "C", "films", "a.bin"), "it came")
	if err := (note{Items: items, Snapshot: snap}).write(at); err != nil {
		t.Fatal(err)
	}
	theirs, held, err := lockFolder(at, true)
	if held || err != nil {
		t.Fatalf("held: %v, %v", held, err)
	}
	if len(leftIn(dir, snap, items)) > 0 || inUse.begin(at) || Discard(at) == nil {
		t.Error("another restore has it, and this one takes it")
	}
	old := time.Now().Add(-2 * Kept)
	if err := os.Chtimes(at, old, old); err != nil {
		t.Fatal(err)
	}
	if SweepStaging(dir); !exists(at) {
		t.Fatal("what another restore is at was cleared away")
	}
	inUse.release(theirs)
	if f, err := fetchInto(t.Context(), dir, snap, items); err != nil || !f.again || f.dir != at {
		t.Errorf("it goes on in %+v, %v", f, err)
	} else {
		inUse.end(at)
	}
}

// A restore of more than another was takes over what came of that. One that is given up at once
// has no use of it, and the first is still waited for.
func TestARestoreOfMoreGivesBackWhatItTookOver(t *testing.T) {
	const snap = "abcdef1234567890"
	reading := `{"message_type":"status","total_files":2,"total_bytes":24,"files_skipped":1,"bytes_skipped":12}`
	writing := `{"message_type":"status","total_files":2,"total_bytes":24,"bytes_restored":12}`
	for _, c := range []struct {
		what   string
		says   string
		items  []string
		before bool
	}{
		{"more, given up at once", reading, []string{"/C/films", "/C/letters"}, true},
		{"more, and some came", writing, []string{"/C/films", "/C/letters"}, false},
		{"the same", reading, []string{"/C/films"}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			dest := t.TempDir()
			left := leave(t, dest, note{Items: []string{"/C/films"}, Snapshot: snap, Bytes: 7})
			write(t, filepath.Join(left, "C", "films", "a.bin"), "it came")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			res, err := SaveTo(ctx, says(t, c.says, "wait"), snap, c.items, dest, FileOptions{}, func(ev restic.Event) {
				if _, ok := ev.(restic.Status); ok {
					cancel(errors.New("cancelled"))
				}
			})
			if err == nil || res.Left != left || res.LeftBefore != c.before {
				t.Fatalf("%v; it left %q, as before: %v", err, res.Left, res.LeftBefore)
			}
			want := c.items
			if c.before {
				want = []string{"/C/films"}
			}
			if n, _ := readNote(left); !slices.Equal(n.Items, want) {
				t.Errorf("it is for %q now", n.Items)
			}
		})
	}
}

// Two that do something with one folder at a time end with files missing.
func TestAWholeBackupWaitsForWhatIsBeingDeleted(t *testing.T) {
	dest := t.TempDir()
	const snap = "abcdef1234567890"
	work := filepath.Join(dest, unfinishedName+"backup "+snap[:8])
	write(t, filepath.Join(work, "C", "a.bin"), "it came")
	if !inUse.begin(work) {
		t.Fatal("something else has it")
	}
	defer inUse.end(work)
	_, err := ToFolder(t.Context(), says(t, "+C/a.bin"), snap, dest, Options{}, nil)
	if _, ok := errors.AsType[Refused](err); !ok || !fileExists(filepath.Join(work, "C", "a.bin")) {
		t.Errorf("it ended with %v", err)
	}
}

// Whatever a drive passes on, what is fetched is closed to others until it is where it belongs,
// and then what has no permissions of its own takes those of the folder that it is in.
func TestACopyIsClosedToOthersOnItsWay(t *testing.T) {
	dest := filepath.Join(removable(t), "open to all")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	permit(t, dest, "D:(A;OICI;FA;;;WD)", true)
	var on []string
	sum := `{"message_type":"summary","total_files":1,"files_restored":1}`
	_, err := SaveTo(t.Context(), says(t, "+C/films/a.bin", sum), "abcdef12", []string{"/C/films"}, dest, FileOptions{Fetching: func(dir string) {
		on = permissions(t, dir)
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(on) == 0 || slices.ContainsFunc(on, func(p string) bool { return strings.HasSuffix(p, ";WD") }) {
		t.Errorf("on its way anybody could have changed it: %q", on)
	}
	for _, p := range []string{filepath.Join(dest, "films"), filepath.Join(dest, "films", "a.bin")} {
		if got := permissions(t, p); len(got) != 1 || !strings.HasSuffix(got[0], ";WD") {
			t.Errorf("%s has the permissions %q", p, got)
		}
	}
}
