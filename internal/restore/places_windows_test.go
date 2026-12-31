package restore

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/procgroup"
	"github.com/catualus/spareshelf/internal/restic"
)

// One film is missing out of four. The other three were fetched with it, and on a drive without
// room for all of them that one was refused.
func TestOnlyWhatIsMissingIsFetched(t *testing.T) {
	was := freeAt
	t.Cleanup(func() { freeAt = was })
	f := filmed(t)
	drive := filepath.VolumeName(f.dir) + `\`
	for _, c := range []struct {
		name    string
		missing []string
		free    int64
		created int64
		says    string
	}{
		{"one of them", []string{"film 1.bin"}, 300 << 10, 1, ""},
		{"none of them", nil, 1, 0, ""},
		{"two, in a folder and beside it", []string{"film 1.bin", "old/clip.bin"}, 400 << 10, 2, ""},
		{"the large one", []string{"film 2.bin"}, 300 << 10, 0,
			" has 300 KiB free, and this needs 6.0 MiB, so it was given up. Make room there, or restore less at once."},
	} {
		for _, name := range c.missing {
			if err := os.Remove(f.at(name)); err != nil {
				t.Fatal(err)
			}
		}
		freeAt = func(string) int64 { return c.free }
		fetched := false
		res, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{Verify: true}, func(ev restic.Event) {
			_, reading := ev.(restic.ReadingBack)
			fetched = fetched || reading
		})
		freeAt = was
		if c.says != "" {
			if want := GaveUp(filepath.VolumeName(f.dir) + c.says); !errors.Is(err, want) || res.Files != 3 {
				t.Errorf("%s: %+v, %v", c.name, res, err)
			}
			if _, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{}, nil); err != nil {
				t.Fatal(err)
			}
		} else if err != nil || res.Created != c.created || res.Same != 4-c.created || fetched != (c.created > 0) {
			t.Errorf("%s: %+v, %v, and something was fetched: %v", c.name, res, err, fetched)
		}
		f.check(t, f.dir, "film 1.bin", "film 2.bin", "film 3.bin", "old/clip.bin")
		noneLeft(t, drive)
	}

	// Nor is one that stays as it is here.
	mine := f.at("film 3.bin")
	write(t, mine, "cut anew")
	freeAt = func(string) int64 { return 1 }
	for mode, want := range map[Conflict]FilesResult{Skip: {Skipped: 1}, Newer: {Result: Result{Kept: 1}}} {
		res, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{Conflict: mode, Verify: true}, func(ev restic.Event) {
			if _, ok := ev.(restic.ReadingBack); ok {
				t.Errorf("%s: something was fetched", mode)
			}
		})
		if err != nil || res.Same != 3 || res.Skipped != want.Skipped || res.Kept != want.Kept || read(t, mine) != "cut anew" {
			t.Errorf("%s: %+v, %v", mode, res, err)
		}
	}
}

// A new PC has its user by another name, and OneDrive may look after Documents there. "Put back"
// went to C:\Users\<old name>, where nobody but an administrator may make a folder: a folder that
// was archived on the old PC could not be brought back at all.
func TestWhatAnotherPCBackedUpGoesWhereItBelongsHere(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	was, home := filepath.Join(tmp, "sam"), filepath.Join(tmp, "samantha")
	docs, now := filepath.Join(was, "Documents"), filepath.Join(home, "OneDrive", "Documents")
	notes := filepath.Join(was, "notes.txt")
	all := map[string]string{`letter.txt`: "dear all", `taxes\2025.txt`: "nothing", `taxes\old\2019.txt`: "a lot"}
	for name, text := range all {
		write(t, filepath.Join(docs, name), text)
	}
	write(t, notes, "milk")
	sum, err := repo.Backup(t.Context(), []string{docs, notes}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(now), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(docs, now); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(was); err != nil {
		t.Fatal(err)
	}
	repo.Here = func(p string) string {
		for from, to := range map[string]string{docs: now, notes: filepath.Join(home, "notes.txt")} {
			if rest, in := strings.CutPrefix(p, from); in {
				return to + rest
			}
		}
		return p
	}
	came := func(how string) {
		t.Helper()
		for name, text := range all {
			if got := read(t, filepath.Join(now, name)); got != text {
				t.Errorf("%s: %s has %q", how, name, got)
			}
		}
		if got := read(t, filepath.Join(home, "notes.txt")); got != "milk" {
			t.Errorf("%s: the notes have %q", how, got)
		}
		if fileExists(was) {
			t.Errorf("%s: a folder was made for a user who is not on this PC", how)
		}
	}
	clear := func() {
		t.Helper()
		for _, p := range []string{filepath.Join(now, "letter.txt"), filepath.Join(home, "notes.txt")} {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
	}

	items := []string{restic.SnapshotPath(docs), restic.SnapshotPath(notes)}
	clear()
	for i, want := range []FilesResult{{Created: 2, Same: 2}, {Same: 4}} {
		res, err := PutBack(t.Context(), repo, sum.SnapshotID, items, FileOptions{Verify: true}, nil)
		if err != nil || res.Created != want.Created || res.Same != want.Same || len(res.Warnings)+len(res.Lost) > 0 {
			t.Fatalf("time %d: %+v, %v", i+1, res, err)
		}
		if to := now + ", " + filepath.Join(home, "notes.txt"); res.Target != to {
			t.Errorf("it says that they went to %s", res.Target)
		}
		came("put back")
	}

	clear()
	write(t, filepath.Join(now, "taxes", "2026.txt"), "not in any backup")
	res, err := ToOriginal(t.Context(), repo, sum.SnapshotID, []string{docs, notes}, Options{Verify: true}, nil)
	if err != nil || res.Files != 4 || len(res.Warnings) > 0 || !strings.HasPrefix(res.Target, now) {
		t.Fatalf("all of it: %+v, %v", res, err)
	}
	came("all of it")
	if read(t, filepath.Join(now, "taxes", "2026.txt")) != "not in any backup" {
		t.Error("what was not in the backup is gone")
	}
	noneLeft(t, topOf(now))
}

// restic looks for every file that there is among the names that it is given, which takes hours
// with thousands of them. A folder is fetched with what of it is here then.
func TestNotTooManyAreAskedForByName(t *testing.T) {
	dir := t.TempDir()
	lines, items := []string{"list"}, []string{}
	for _, missing := range []int{byName + 1, byName - 200, byName - 300} {
		at := filepath.Join(dir, strconv.Itoa(missing))
		write(t, filepath.Join(at, "here.txt"), "the same")
		info, err := os.Stat(filepath.Join(at, "here.txt"))
		if err != nil {
			t.Fatal(err)
		}
		item := restic.SnapshotPath(at)
		items = append(items, item)
		lines = append(lines, entry("dir", item, 0, time.Now()), entry("file", item+"/here.txt", info.Size(), info.ModTime()))
		for i := range missing {
			lines = append(lines, entry("file", fmt.Sprintf("%s/%d.txt", item, i), 10, time.Now()))
		}
	}
	res := &FilesResult{}
	parts, err := plan(t.Context(), says(t, lines...), "abcdef12", items, FileOptions{Conflict: Skip}, res)
	if err != nil || len(parts) != 1 {
		t.Fatalf("%d parts, %v", len(parts), err)
	}
	// The first has too many missing by itself, and the second with the third.
	take := parts[0].take
	if len(take) != 2+byName-300 || take[0] != items[0] || take[1] != items[1] || take[2] != items[2]+"/0.txt" {
		t.Errorf("it asks for %d by name, from %q on", len(take), take[:3])
	}
	if want := int64(len("the same")*2 + (byName+1+byName-200+byName-300)*10); parts[0].size != want || res.Same != 1 {
		t.Errorf("which are %d bytes, and %d are here; want %d, and one", parts[0].size, res.Same, want)
	}
}

// entry is how restic lists something that is in a backup.
func entry(kind, p string, size int64, changed time.Time) string {
	return fmt.Sprintf(`{"type":%q,"path":%q,"size":%d,"mtime":%q}`, kind, p, size, changed.Format(time.RFC3339Nano))
}

// A file that is here by the name of a folder is left alone, so nothing of that folder is fetched.
func TestAFileThatHasTheNameOfAFolder(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "old"), "a file")
	item, now := restic.SnapshotPath(dir), time.Now()
	repo := says(t, "list", entry("dir", item, 0, now), entry("dir", item+"/old", 0, now), entry("file", item+"/old/a.txt", 1, now),
		entry("dir", item+"/old/older", 0, now), entry("file", item+"/old/older/b.txt", 20, now), entry("file", item+"/c.txt", 300, now))
	res := &FilesResult{}
	parts, err := plan(t.Context(), repo, "abcdef12", []string{item}, FileOptions{Conflict: Replace}, res)
	if err != nil || len(parts) != 1 || !slices.Equal(parts[0].take, []string{item + "/c.txt"}) || parts[0].size != 300 {
		t.Errorf("it fetches %+v, %v", parts, err)
	}
	want := []string{fileHere(filepath.Join(dir, "old"))}
	if res.Skipped != 2 || !slices.Equal(res.Warnings, want) {
		t.Errorf("left alone are %d files, and it says %q", res.Skipped, res.Warnings)
	}

	// Nor is one that was made there while the folder was being fetched touched.
	staging := filepath.Join(dir, "staging")
	staged(t, staging, filepath.Join(dir, "old", "a.txt"), "as backed up", now)
	res = &FilesResult{}
	merge(staging, item, FileOptions{Conflict: Replace}, res)
	if read(t, filepath.Join(dir, "old")) != "a file" || res.Skipped != 1 || len(res.Lost) > 0 || !slices.Equal(res.Warnings, want) {
		t.Errorf("with the folder fetched: %+v", res)
	}
}

// A virus scanner can take a file away as soon as it is there, which is not the backup's doing.
func TestAFileThatIsTakenAwayAtOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.bin")
	repo := says(t, "list", entry("file", restic.SnapshotPath(p), 8, time.Now()))
	res, err := PutBack(t.Context(), repo, "abcdef12", []string{restic.SnapshotPath(p)}, FileOptions{}, nil)
	if want := Refused("something on this PC removed it again, such as a virus scanner"); !errors.Is(err, want) || len(res.Absent) > 0 ||
		!slices.Equal(names(res.Lost), []string{"a.bin"}) {
		t.Errorf("%+v, %v", res, err)
	}
}

// A file that cannot be replaced is left as it was, and if it was read-only it still is.
func TestAReadOnlyFileThatIsInUse(t *testing.T) {
	was := perFile
	t.Cleanup(func() { perFile = was })
	perFile = 200 * time.Millisecond
	tmp := t.TempDir()
	staging, f := filepath.Join(tmp, "staging"), filepath.Join(tmp, "live", "ro.txt")
	write(t, f, "now")
	if err := os.Chmod(f, 0o444); err != nil {
		t.Fatal(err)
	}
	staged(t, staging, f, "then", time.Now().Add(-time.Hour))
	letGo := lock(t, f)
	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(f), FileOptions{Conflict: Replace, wait: newPatience(t.Context())}, res)
	letGo()
	info, err := os.Stat(f)
	if err != nil || info.Mode().Perm()&0o200 != 0 || read(t, f) != "now" || !slices.Equal(names(res.Lost), []string{"ro.txt"}) {
		t.Errorf("it is %v (%v), and %+v", info.Mode(), err, res)
	}
}

// Of what goes to two drives, each has its files fetched to the top of it. That there is no room on
// the second turned out when the first was through, and that nothing may be written to it was the
// end of all of it.
func TestARestoreToTwoDrives(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	one, two := filepath.Join(tmp, "one"), filepath.Join(tmp, "two")
	a, b := filepath.Join(one, "a.txt"), filepath.Join(two, "b.txt")
	write(t, a, "for the first")
	write(t, b, "for the second")
	sum, err := repo.Backup(t.Context(), []string{one, two}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	items := []string{restic.SnapshotPath(one), restic.SnapshotPath(two)}
	wasTop, wasFree := topOf, freeAt
	t.Cleanup(func() { topOf, freeAt = wasTop, wasFree })
	tops := map[string]string{one: filepath.Join(tmp, "drive one"), two: filepath.Join(tmp, "drive two")}
	topOf = func(p string) string {
		for dir, top := range tops {
			if under(filepath.ToSlash(p), filepath.ToSlash(dir)) {
				return top
			}
		}
		return wasTop(p)
	}
	putBack := func() (*FilesResult, error) {
		t.Helper()
		for _, p := range []string{a, b} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		return PutBack(t.Context(), repo, sum.SnapshotID, items, FileOptions{Verify: true}, nil)
	}
	for _, top := range tops {
		if err := os.Mkdir(top, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if res, err := putBack(); err != nil || res.Created != 2 || read(t, a) != "for the first" || read(t, b) != "for the second" {
		t.Errorf("with room on both: %+v, %v", res, err)
	}

	freeAt = func(dir string) int64 {
		if dir == tops[two] {
			return 3
		}
		return 1 << 30
	}
	if res, err := putBack(); !strings.Contains(fmt.Sprint(err), " has 3 B free, and this needs 14 B, so it was given up.") || res.Files != 0 || fileExists(a) {
		t.Errorf("without room on the second: %+v, %v", res, err)
	}
	freeAt = wasFree

	// Neither at the top nor in the folder itself.
	if err := os.Remove(tops[two]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	permit(t, two, "D:(D;;0x6;;;WD)(A;OICI;FA;;;"+myAccount(t)+")", true)
	res, err := putBack()
	if err != nil || res.Created != 1 || read(t, a) != "for the first" || fileExists(b) {
		t.Errorf("with one that is closed: %+v, %v", res, err)
	} else if len(res.Lost) != 1 || res.Lost[0].Unsound || res.Lost[0].Reason() != "Access is denied" || res.Lost[0].Path != items[1] && res.Lost[0].Path != restic.SnapshotPath(b) {
		t.Errorf("with one that is closed, lost is %+v", res.Lost)
	}
	_, err = PutBack(t.Context(), repo, sum.SnapshotID, items[1:], FileOptions{}, nil)
	if want := Refused("Windows does not let Spareshelf write to " + filepath.VolumeName(tmp) + ", so nothing was restored: Access is denied."); !errors.Is(err, want) {
		t.Errorf("with nothing else to restore: %v", err)
	}
	for _, dir := range []string{tops[one], one, two} {
		noneLeft(t, dir)
	}
}

// Another drive can be mounted in a folder, and a link can lead to one. Windows moves nothing
// there, so it is copied.
func TestAFileThatGoesToAnotherDrive(t *testing.T) {
	tmp := removable(t)
	letter, rest, _ := strings.Cut(tmp, ":")
	there := `\\localhost\` + letter + `$` + rest // which counts as another one
	if _, err := os.Stat(there); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	src, dst := filepath.Join(tmp, "from", "letter.txt"), filepath.Join(there, "letter.txt")
	write(t, src, "dear all")
	day := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(src, day, day); err != nil {
		t.Fatal(err)
	}
	if err := move(src, dst, nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, dst) != "dear all" || !info.ModTime().Equal(day) || fileExists(src) || fileExists(dst+".spareshelf-part") {
		t.Errorf("%q is there, of %v, and where it was before: %v", read(t, dst), info.ModTime(), fileExists(src))
	}
}

func TestADriveThatIsNotThere(t *testing.T) {
	was := topOf
	t.Cleanup(func() { topOf = was })
	topOf = func(string) string { return `\\?\Volume{00000000-0000-0000-0000-000000000000}\` }
	// A path like this has no folder above it that could be there.
	_, err := stagingFor(`\\?\Volume{00000000-0000-0000-0000-000000000000}\films`, newStaging)
	if want := `\ is not there right now, so nothing was restored to it`; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("it says %v", err)
	}
}

// Windows does not rename a folder with an open file in it. That is most often a virus scanner's,
// for a moment. Where it is not, it is that file which does not arrive.
func TestACopyWithAFileInUse(t *testing.T) {
	was := perFile
	t.Cleanup(func() { perFile = was })
	for _, c := range []struct {
		name string
		wait time.Duration // for a file
		lost []string
		want []string
	}{
		{"for a moment", 10 * time.Second, nil, []string{"a.txt", "b.txt", "sub/c.txt"}},
		{"for good", 500 * time.Millisecond, []string{"b.txt"}, []string{"a.txt", "sub/c.txt"}},
	} {
		perFile = c.wait
		dest := t.TempDir()
		staging := filepath.Join(dest, ".filesync-restore-x")
		for _, name := range []string{"a.txt", "b.txt", "sub/c.txt"} {
			staged(t, staging, `C:\src\`+filepath.FromSlash(name), name, time.Now())
		}
		letGo := lock(t, filepath.Join(staging, "C", "src", "b.txt"))
		if c.lost == nil {
			time.AfterFunc(time.Second, letGo)
		}
		res := &FilesResult{}
		placeFlat(staging, []string{"/C/src"}, dest, FileOptions{wait: newPatience(t.Context())}, res)
		if c.lost != nil {
			letGo()
		}
		if !slices.Equal(names(res.Lost), c.lost) || !slices.Equal(res.Placed, []string{filepath.Join(dest, "src")}) {
			t.Errorf("%s: placed %q, and lost is %+v", c.name, res.Placed, res.Lost)
		}
		var got []string
		_ = filepath.WalkDir(filepath.Join(dest, "src"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(filepath.Join(dest, "src"), p)
				got = append(got, filepath.ToSlash(rel))
			}
			return nil
		})
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: there is %q, want %q", c.name, got, c.want)
		}
	}
}

// Two folders by the same name are two, and the same one from two backups is one.
func TestFoldersByTheSameName(t *testing.T) {
	dest := t.TempDir()
	staging := filepath.Join(dest, ".filesync-restore-x")
	place := func(opt FileOptions, items ...string) []string {
		t.Helper()
		for _, it := range items {
			staged(t, staging, restic.LocalPath(it)+`\`+filepath.Base(filepath.Dir(restic.LocalPath(it)))+".txt", "x", time.Now())
		}
		res := &FilesResult{}
		placeFlat(staging, items, dest, opt, res)
		if len(res.Lost)+len(res.Warnings) > 0 {
			t.Errorf("%q: %+v", items, res)
		}
		var at []string
		for _, p := range res.Placed {
			at = append(at, filepath.Base(p))
		}
		return at
	}
	opt := FileOptions{Into: map[string]string{}}
	if got := place(opt, "/C/a/src", "/C/b/src"); !slices.Equal(got, []string{"src", "src (2)"}) {
		t.Errorf("two of them are in %q", got)
	}
	if got := place(opt, "/C/a/src"); got != nil {
		t.Errorf("the same from another backup is in %q as well", got)
	}
	if got := place(FileOptions{}, "/C/a/v1.2"); !slices.Equal(got, []string{"v1.2"}) {
		t.Errorf("a name with a point is %q", got)
	}
	if got := place(FileOptions{}, "/C/b/v1.2"); !slices.Equal(got, []string{"v1.2 (2)"}) {
		t.Errorf("and the next is %q", got)
	}
}

// restic may set no date on what it restores, and then a file seems to be as new as the
// restore. Newer has nothing to go by, and what is on disk stays.
func TestNewerThanADateThatCouldNotBeSet(t *testing.T) {
	tmp := t.TempDir()
	staging, live := filepath.Join(tmp, "staging"), filepath.Join(tmp, "live", "letter.txt")
	write(t, live, "what is here")
	hour := time.Now().Add(-time.Hour)
	if err := os.Chtimes(live, hour, hour); err != nil {
		t.Fatal(err)
	}
	began := time.Now().Add(-time.Minute)
	staged(t, staging, live, "as backed up", time.Now())
	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(live), FileOptions{Conflict: Newer, began: began}, res)
	if read(t, live) != "what is here" || res.Kept != 1 {
		t.Errorf("%q is there, and %+v", read(t, live), res)
	}
}

// Before it can restore anything restic reads what holds the storage together. If that is
// damaged, no file is to be had from there, and another storage may have all of them.
func TestStorageOfWhichNothingCanBeRead(t *testing.T) {
	repo := says(t, `!{"message_type":"exit_error","code":1,"message":"LoadRaw(\u003cindex/548424cd02\u003e): invalid data returned"}`, "exit 1")
	_, err := SaveTo(t.Context(), repo, "abcdef12", []string{"/C/films"}, t.TempDir(), FileOptions{Verify: true}, nil)
	if none, ok := errors.AsType[*LostError](err); !ok || !none.Lost[0].Unsound || none.Lost[0].Path != "/C/films" {
		t.Errorf("it ends with %v", err)
	}
}

// Windows has the same words for a server that is gone, whether it has the backups or is where
// they are restored to.
func TestWhichServerIsGone(t *testing.T) {
	const gone = "The specified network name is no longer available."
	for msg, want := range map[string]bool{
		`write \\nas\photos\.filesync-restore-1\C\films\a.bin: ` + gone:                            true,
		`open \\?\UNC\NAS\photos\.filesync-restore-1\C\films\a.bin: ` + gone:                       true,
		`write \\nas\music\a.bin: ` + gone:                                                         false,
		`ReadFull(<data/d2b0c2b385>): read \\nas\photos\.filesync-restore-1\data\d2\d2b0: ` + gone: false,
		gone: false,
	} {
		if got := ofTarget(`\\nas\photos\.filesync-restore-1`, msg); got != want {
			t.Errorf("%s: it is where the files go: %v", msg, got)
		}
	}
	if got := outOfReach(`\\nas\photos\.filesync-restore-1`).Error(); got != `\\nas\photos can no longer be reached, so this was given up. Restore once more when it is back.` {
		t.Errorf("it says %q", got)
	}
}

// What a restore was cut off with is cleared away by the next one there, and not while it is in
// use, by this Spareshelf, another one, or one on another PC.
func TestWhatIsLeftOfEarlierRestoresIsClearedAway(t *testing.T) {
	ended := exec.Command("cmd", "/c", "exit")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	week := time.Now().Add(-8 * 24 * time.Hour)
	for name, c := range map[string]struct {
		old   bool
		stays bool
	}{
		fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), os.Getpid()):       {stays: true},
		fmt.Sprintf("%s%s-%d-2", stagingName, thisPC(), ended.Process.Pid): {},
		fmt.Sprintf("%s%s-%d-3", stagingName, "123456", ended.Process.Pid): {stays: true}, // another PC's
		fmt.Sprintf("%s%s-%d-4", stagingName, "123456", ended.Process.Pid): {old: true},
		stagingName + "1234567":              {stays: true}, // as they were called before
		stagingName + "7654321":              {old: true},
		"a folder of somebody's":             {old: true, stays: true},
		"my .filesync-restore-1234 folder":   {old: true, stays: true},
		"Unfinished restore of backup abcde": {old: true, stays: true},
	} {
		p := filepath.Join(dir, name)
		write(t, filepath.Join(p, "C", "film.bin"), "half of it")
		if c.old {
			if err := os.Chtimes(p, week, week); err != nil {
				t.Fatal(err)
			}
		}
		SweepStaging(dir)
		if fileExists(p) != c.stays {
			t.Errorf("%s: it is there: %v", name, !c.stays)
		}
	}
	// Somebody else on this PC may be restoring to the same drive. Windows does not let one look
	// at the other's program, and that was taken for one that has ended.
	defer func(is func(int) procgroup.State) { stateOf = is }(stateOf)
	stateOf = func(int) procgroup.State { return procgroup.Hidden }
	theirs := filepath.Join(dir, fmt.Sprintf("%s%s-%d-5", stagingName, thisPC(), ended.Process.Pid))
	write(t, filepath.Join(theirs, "C", "film.bin"), "half of it")
	if SweepStaging(dir); !fileExists(theirs) {
		t.Error("what somebody else is restoring was cleared away")
	}
	if err := os.Chtimes(theirs, week, week); err != nil {
		t.Fatal(err)
	}
	if SweepStaging(dir); fileExists(theirs) {
		t.Error("what somebody else left there a week ago stays for good")
	}
	// A file by that name is nobody's leftover.
	write(t, filepath.Join(dir, stagingName+"notes"), "mine")
	_ = os.Chtimes(filepath.Join(dir, stagingName+"notes"), week, week)
	SweepStaging(dir)
	if !fileExists(filepath.Join(dir, stagingName+"notes")) {
		t.Error("a file was deleted")
	}
}
