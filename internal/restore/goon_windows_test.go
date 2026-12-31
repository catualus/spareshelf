package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// ownDrive has everything that is put back be fetched into a folder of this test, and not to the
// top of the drive that this PC has its own files on.
func ownDrive(t *testing.T) string {
	t.Helper()
	top := filepath.Join(removable(t), "top")
	if err := os.Mkdir(top, 0o755); err != nil {
		t.Fatal(err)
	}
	was := topOf
	t.Cleanup(func() { topOf = was })
	topOf = func(string) string { return top }
	return top
}

// leftovers is what restores have left in dir.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(dir, stagingName+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// cutOff has the storage go away once restic has fetched all films into a folder in dir but film 2,
// which is damaged. back puts both right again, and then takes from the storage what the other
// films are made of: they came, so another restore has no need of it.
func (f *films) cutOff(t *testing.T, dir string) (emit func(restic.Event), back func()) {
	t.Helper()
	t.Setenv("RESTIC_PROGRESS_FPS", "60") // it says how much has come before it is through with that
	mend := f.spoil(t, f.data["film 2.bin"])
	var once sync.Once
	some := false
	emit = func(ev restic.Event) {
		if s, ok := ev.(restic.Status); ok && s.BytesDone > 0 {
			some = true
		}
		if left := leftovers(t, dir); some && len(left) == 1 {
			if sound, _ := f.here(t, stagedAt(left[0], f.item(""))); len(sound) == 3 {
				once.Do(func() { f.goAway(t) })
			}
		}
	}
	return emit, func() {
		if err := os.Rename(f.URL+" is away", f.URL); err != nil {
			t.Fatal(err)
		}
		mend()
		for _, name := range []string{"film 1.bin", "film 3.bin", "old/clip.bin"} {
			f.lose(t, f.data[name])
		}
	}
}

var allFilms = []string{"film 1.bin", "film 2.bin", "film 3.bin", "old/clip.bin"}

// Everything that had come was thrown away when a restore was cut off, and the next one began
// from nothing.
func TestACopyGoesOnWhereItWasCutOff(t *testing.T) {
	f := filmed(t)
	dest := removable(t)
	emit, back := f.cutOff(t, dest)
	all := []string{f.item("")}
	var told []string
	opt := FileOptions{Verify: true, Fetching: func(dir string) { told = append(told, dir) }}
	res, err := SaveTo(t.Context(), f.Repo, f.snap, all, dest, opt, emit)
	if !errors.Is(err, ErrGone) {
		t.Fatalf("it ended with %v", err)
	}
	left := leftovers(t, dest)
	if len(left) != 1 || res.Left != left[0] || res.LeftBytes <= 0 || !slices.Equal(told, left) {
		t.Fatalf("there is %q, it says %q with %d bytes, and said %q", left, res.Left, res.LeftBytes, told)
	}
	back()
	staged := stagedAt(res.Left, f.item(""))
	write(t, filepath.Join(staged, "stray.txt"), "of another backup")

	// One of these films has no need of the others, and they are waited for.
	if _, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("film 2.bin")}, dest, opt, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(leftovers(t, dest), left) {
		t.Errorf("after a film alone there is %q", leftovers(t, dest))
	}

	var again []bool
	res, err = SaveTo(t.Context(), f.Repo, f.snap, all, dest, opt, func(ev restic.Event) {
		if e, ok := ev.(restic.Fetching); ok {
			again = append(again, e.Again)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, filepath.Join(dest, "Films"), allFilms...)
	noneLeft(t, dest)
	if len(res.Lost) > 0 || len(res.Warnings) > 0 || res.Left != "" || res.Files != 4 || res.Bytes != 6<<20+3*200<<10 || !slices.Equal(again, []bool{true}) {
		t.Errorf("the rest: %+v, and it went on: %v", res, again)
	}
}

// Another PC may still have a FileSync, and this one what a FileSync had fetched, which can be days'
// worth. Each finds what the other left, and sees that it is in use, by these names alone.
func TestTheNamesThatFileSyncKnows(t *testing.T) {
	if stagingName != ".filesync-restore-" || noteName != "filesync-restore.json" || lockName != "filesync-restore.lock" ||
		unfinishedName != "Unfinished restore of " {
		t.Errorf("they are %q, %q, %q and %q now", stagingName, noteName, lockName, unfinishedName)
	}
}

func TestPuttingBackGoesOnWhereItWasCutOff(t *testing.T) {
	f := filmed(t)
	top := ownDrive(t)
	permit(t, top, "D:(A;OICI;FA;;;WD)", true) // as open to others as a drive can be
	emit, back := f.cutOff(t, top)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	all := []string{f.item("")}
	res, err := PutBack(t.Context(), f.Repo, f.snap, all, FileOptions{Verify: true}, emit)
	if !errors.Is(err, ErrGone) {
		t.Fatalf("it ended with %v", err)
	}
	left := leftovers(t, top)
	if len(left) != 1 || res.Left != left[0] || res.LeftBytes <= 0 {
		t.Fatalf("there is %q, and it says %q with %d bytes", left, res.Left, res.LeftBytes)
	}
	if exists(f.dir) {
		t.Error("a part of it was put in place")
	}
	for _, p := range []string{res.Left, stagedAt(res.Left, f.item("film 1.bin"))} {
		if got := permissions(t, p); slices.ContainsFunc(got, func(who string) bool { return strings.HasSuffix(who, ";WD") }) {
			t.Errorf("everybody can get at %s: %q", p, got)
		}
	}
	back()

	// Spareshelf was killed, and is another program now.
	ended := exec.Command("cmd", "/c", "exit")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	killed := filepath.Join(top, fmt.Sprintf("%s%s-%d-9", stagingName, thisPC(), ended.Process.Pid))
	if err := os.Rename(res.Left, killed); err != nil {
		t.Fatal(err)
	}

	res, err = PutBack(t.Context(), f.Repo, f.snap, all, FileOptions{Verify: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, f.dir, allFilms...)
	noneLeft(t, top)
	if exists(killed) || res.Created != 4 || res.Bytes != 6<<20+3*200<<10 || len(res.Warnings) > 0 {
		t.Errorf("the rest: %+v", res)
	}
	// It is as open to others as the folder it is in, and no more closed than that.
	likeItsFolder(t, f.at("film 1.bin"))
}

// An archive that two storages have can come from either, and what the first had given before it
// went away is not fetched from the second once more.
func TestAnotherStorageGoesOnForTheFirst(t *testing.T) {
	f := filmed(t)
	top := ownDrive(t)
	second := localRestic(t, t.TempDir())
	sum, err := second.Backup(t.Context(), []string{f.dir}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	emit, _ := f.cutOff(t, top)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	all := []string{f.item("")}
	if _, err := PutBack(t.Context(), f.Repo, f.snap, all, FileOptions{Verify: true}, emit); !errors.Is(err, ErrGone) {
		t.Fatalf("it ended with %v", err)
	}
	left := leftovers(t, top)
	if len(left) != 1 {
		t.Fatalf("there is %q", left)
	}
	write(t, filepath.Join(stagedAt(left[0], f.item("")), "since deleted.bin"), "only the first had this")

	went := false
	_, err = PutBack(t.Context(), second, sum.SnapshotID, all, FileOptions{Verify: true,
		Fetching: func(dir string) { went = dir == left[0] }}, nil)
	if err != nil || !went {
		t.Fatalf("it ended with %v, and went on from what there was: %v", err, went)
	}
	f.check(t, f.dir, allFilms...)
	noneLeft(t, top)
}

// What was cut off can be of another backup than the one that goes on from it, and then nothing
// of that may be left in the end, whatever became of a name between the two.
func TestGoingOnFromAnotherBackup(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	dir, dest := filepath.Join(tmp, "Papers"), filepath.Join(tmp, "dest")
	at := func(name string) string { return filepath.Join(dir, name) }
	write(t, at("letter.txt"), "as it is in the backup")
	write(t, filepath.Join(at("was a file"), "in it.txt"), "in a folder by now")
	write(t, at("was a folder"), "a file by now")
	write(t, at("closed.txt"), "nobody may change this")
	if err := os.Chmod(at("closed.txt"), 0o400); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	item := restic.SnapshotPath(dir)
	left := filepath.Join(dest, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), os.Getpid()))
	was := func(name string) string { return filepath.Join(stagedAt(left, item), name) }
	write(t, was("letter.txt"), "as it was in another one")
	write(t, was("was a file"), "still a file")
	write(t, filepath.Join(was("was a folder"), "old.txt"), "still in a folder")
	write(t, filepath.Join(was("no longer there"), "old.txt"), "deleted since")
	write(t, was("closed.txt"), "NOBODY MAY CHANGE THIS")
	if err := os.Chmod(was("closed.txt"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := (note{Items: []string{item}, Snapshot: "1234567890abcdef"}).write(left); err != nil {
		t.Fatal(err)
	}

	res, err := SaveTo(t.Context(), repo, sum.SnapshotID, []string{item}, dest, FileOptions{Verify: true}, nil)
	if err != nil || len(res.Lost) > 0 || res.Files != 4 {
		t.Fatalf("%+v, %v", res, err)
	}
	noneLeft(t, dest)
	var got []string
	_ = filepath.WalkDir(filepath.Join(dest, "Papers"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(dest, "Papers"), p)
			if got = append(got, filepath.ToSlash(rel)); read(t, p) != read(t, at(rel)) {
				t.Errorf("%s has %q in it", rel, read(t, p))
			}
		}
		return nil
	})
	if want := []string{"closed.txt", "letter.txt", "was a file/in it.txt", "was a folder"}; !slices.Equal(got, want) {
		t.Errorf("there is %q, and it should be %q", got, want)
	}
}

// Which leftover a restore may go on from.
func TestWhatARestoreGoesOnFrom(t *testing.T) {
	const snap = "abcdef1234567890"
	gone := exec.Command("cmd", "/c", "exit")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	films, letters := "/C/Users/ann/Films", "/C/Users/ann/Letters"
	for _, c := range []struct {
		what   string
		was    note
		pid    int
		items  []string
		goesOn bool
	}{
		{what: "the same", was: note{Items: []string{films}, Snapshot: snap}, items: []string{films}, goesOn: true},
		{what: "of a program that is gone", was: note{Items: []string{films}, Snapshot: snap}, pid: gone.Process.Pid, items: []string{films}, goesOn: true},
		{what: "a short ID", was: note{Items: []string{films}, Snapshot: snap[:8]}, items: []string{films}, goesOn: true},
		{what: "more than there was", was: note{Items: []string{films}, Snapshot: snap}, items: []string{films, letters}, goesOn: true},
		{what: "the folder around it", was: note{Items: []string{films}, Snapshot: snap}, items: []string{"/C/Users/ann"}, goesOn: true},
		{what: "less", was: note{Items: []string{films, letters}, Snapshot: snap}, items: []string{films}},
		{what: "something in it", was: note{Items: []string{films}, Snapshot: snap}, items: []string{films + "/old"}},
		{what: "a name that begins the same", was: note{Items: []string{films + " 2"}, Snapshot: snap}, items: []string{films}},
		{what: "another backup", was: note{Items: []string{films}, Snapshot: "1234567890abcdef"}, items: []string{films}, goesOn: true},
		{what: "no note", pid: gone.Process.Pid, items: []string{films}},
	} {
		t.Run(c.what, func(t *testing.T) {
			dir := t.TempDir()
			if c.pid == 0 {
				c.pid = os.Getpid()
			}
			old := filepath.Join(dir, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), c.pid))
			write(t, filepath.Join(old, "C", "a.bin"), "it came")
			if len(c.was.Items) > 0 {
				c.was.Began = time.Now().Add(-72 * time.Hour)
				if err := c.was.write(old); err != nil {
					t.Fatal(err)
				}
			}
			f, err := fetchInto(t.Context(), dir, snap, c.items)
			if err != nil {
				t.Fatal(err)
			}
			came := fileExists(filepath.Join(f.dir, "C", "a.bin"))
			if f.again != c.goesOn || came != c.goesOn {
				t.Errorf("it goes on: %v, with what came: %v", f.again, came)
			}
			// While that is under way, it is nobody else's to go on from, and to delete.
			if len(leftIn(dir, snap, c.items)) > 0 && c.goesOn {
				t.Error("another restore would go on from the same")
			}
			if n, _ := readNote(f.dir); n.Snapshot != snap || !slices.Equal(n.Items, c.items) {
				t.Errorf("its note is %+v", n)
			} else if before := time.Since(n.Began) > time.Hour; before != (c.goesOn && sameBackup(c.was.Snapshot, snap)) {
				// A later backup can have a file that was changed after that. It is newer all the
				// same, and not one whose date did not come back.
				t.Errorf("it began at %v", n.Began)
			}
			if err := Discard(f.dir); err == nil || !exists(f.dir) {
				t.Errorf("deleting it: %v", err)
			}
		})
	}
}

// What was cut off is there for a week, and not for good.
func TestWhatCameIsKeptForAWeek(t *testing.T) {
	ended := exec.Command("cmd", "/c", "exit")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, pid := range []int{os.Getpid(), ended.Process.Pid} {
		p := filepath.Join(dir, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), pid))
		write(t, filepath.Join(p, "C", "a.bin"), "it came")
		if err := (note{Items: []string{"/C/a.bin"}, Snapshot: "abcdef12"}).write(p); err != nil {
			t.Fatal(err)
		}
		aged := func(days int) {
			then := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
			if err := os.Chtimes(p, then, then); err != nil {
				t.Fatal(err)
			}
		}
		aged(6)
		if SweepStaging(dir); !exists(p) {
			t.Errorf("of %d: it is gone after six days", pid)
			continue
		}
		aged(8)
		inUse.begin(p)
		if SweepStaging(dir); pid == os.Getpid() && !exists(p) {
			t.Error("what a restore was using is gone")
		}
		inUse.end(p)
		aged(8)
		if SweepStaging(dir); exists(p) {
			t.Errorf("of %d: it is there after eight days", pid)
		}
	}
}

// Anybody can make a folder at the top of a drive.
func TestOnlyWhatIsOnesOwnIsGoneOnFrom(t *testing.T) {
	if !mine(t.TempDir()) {
		t.Error("a folder of one's own is not")
	}
	if mine(os.Getenv("SystemRoot")) {
		t.Error("a folder of another account is")
	}
}

// Only what a restore has left may be deleted as that.
func TestDiscardingWhatWasLeft(t *testing.T) {
	dir := t.TempDir()
	for name, goes := range map[string]bool{
		stagingName + "123456-1-1":             true,
		"Unfinished restore of backup abcdef1": true,
		"Films":                                false,
	} {
		p := filepath.Join(dir, name)
		write(t, filepath.Join(p, "a.bin"), "it came")
		if err := Discard(p); (err == nil) != goes || exists(p) == goes {
			t.Errorf("%s: %v, and it is there: %v", name, err, exists(p))
		}
	}
	file := filepath.Join(dir, stagingName+"notes")
	write(t, file, "mine")
	if err := Discard(file); err == nil || !fileExists(file) {
		t.Errorf("a file by such a name: %v", err)
	}
	if err := Discard(filepath.Join(dir, stagingName+"gone")); err != nil {
		t.Errorf("what is gone already: %v", err)
	}
}

// A drive that has room for the rest has room enough, and what others have left makes some.
func TestRoomForGoingOn(t *testing.T) {
	top := ownDrive(t)
	was := freeAt
	t.Cleanup(func() { freeAt = was })
	item, other := "/C/films", "/C/letters"
	leave := func(n int, it string, size int) string {
		p := filepath.Join(top, fmt.Sprintf("%s%s-%d-%d", stagingName, thisPC(), os.Getpid(), n))
		write(t, filepath.Join(stagedAt(p, it), "a.bin"), strings.Repeat("x", size))
		if err := (note{Items: []string{it}, Snapshot: "abcdef12"}).write(p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Nowhere near what somebody's own restores have left on this PC: it deletes that.
	p := part{top: top, first: filepath.Join(top, "films"), take: []string{item}, size: 1000}
	for _, c := range []struct {
		what                string
		free, came, spare   int
		fits, spareStillHas bool
	}{
		{"as much as all of it", 1000, 0, 100, true, true},
		{"less", 900, 0, 0, false, true},
		{"enough for the rest", 400, 600, 100, true, true},
		{"not even for the rest", 300, 600, 0, false, true},
		{"enough without what another left", 300, 600, 100, true, false},
		{"not enough without it either", 200, 600, 100, false, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			mine := leave(1, item, c.came)
			spare := leave(2, other, c.spare)
			t.Cleanup(func() { _, _ = os.RemoveAll(mine), os.RemoveAll(spare) })
			freeAt = func(string) int64 { return int64(c.free) }
			res := &FilesResult{}
			if c.spareStillHas == false {
				// One that is waited for stays, and then there is no room.
				if err := p.room(t.Context(), "abcdef12", []string{item}, func(dir string) bool { return dir == spare }, res); err == nil || !exists(spare) {
					t.Errorf("what is waited for is there: %v; %v", exists(spare), err)
				}
			}
			err := p.room(t.Context(), "abcdef12", []string{item}, nil, res)
			if (err == nil) != c.fits || exists(spare) != c.spareStillHas || !exists(mine) {
				t.Errorf("%v; the other's is there: %v, and its own: %v", err, exists(spare), exists(mine))
			}
			if (len(res.Warnings) > 0) == c.spareStillHas {
				t.Errorf("it says %q", res.Warnings)
			}
		})
	}
}

// A restore that is cancelled leaves what came, and one that filled up the drive does not: the
// room is needed.
func TestWhatEndsARestoreDecidesWhatStays(t *testing.T) {
	const some = `{"message_type":"status","total_files":2,"total_bytes":24,"bytes_restored":12}`
	stop := errors.New("cancelled")
	for _, c := range []struct {
		what  string
		says  []string
		stays bool
	}{
		{"cancelled", []string{"+C/films/a.bin", some, wrong("b.bin", damaged), "wait"}, true},
		{"cancelled before anything came", []string{"+C/films/a.bin", wrong("b.bin", damaged), "wait"}, false},
		{"the line dropped", []string{"+C/films/a.bin", some, `!{"message_type":"exit_error","code":1,"message":"Fatal: ssh command exited: exit status 255"}`, "exit 1"}, true},
		{"the drive is full", []string{"+C/films/a.bin", some, wrong("b.bin", "write: There is not enough space on the disk."), "wait"}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			dest := t.TempDir()
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			res, err := SaveTo(ctx, says(t, c.says...), "abcdef12", []string{"/C/films"}, dest, FileOptions{}, func(ev restic.Event) {
				if e, ok := ev.(restic.ErrorEvent); ok && strings.Contains(e.Message, damaged) {
					cancel(stop)
				}
			})
			if err == nil {
				t.Fatal("it ended well")
			}
			if left := leftovers(t, dest); (len(left) == 1) != c.stays || (res.Left != "") != c.stays {
				t.Errorf("%v; there is %q, and it says %q", err, left, res.Left)
			}
		})
	}
}
