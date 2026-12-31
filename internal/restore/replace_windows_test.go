package restore

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// at has something happen at one moment of the replacing, and counts how often that came.
func at(t *testing.T, moment string, do func(p string)) *int {
	t.Helper()
	was, times := meanwhile, 0
	t.Cleanup(func() { meanwhile = was })
	meanwhile = func(when, p string) {
		if when != moment {
			return
		}
		if times++; times == 1 {
			do(p)
		}
	}
	return &times
}

// letter is a file on the PC, of which a restore has fetched another version. put has that one
// replace it.
func letter(t *testing.T) (live string, put func() *FilesResult) {
	t.Helper()
	was := perFile
	perFile = 300 * time.Millisecond
	t.Cleanup(func() { perFile = was })
	tmp := t.TempDir()
	staging, live := filepath.Join(tmp, "staging"), filepath.Join(tmp, "live", "letter.txt")
	then := time.Now().Add(-24 * time.Hour)
	staged(t, staging, live, "backed up", then)
	write(t, live, "on the PC")
	if err := os.Chtimes(live, then.Add(time.Hour), then.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	asked := time.Now()
	time.Sleep(20 * time.Millisecond)
	return live, func() *FilesResult {
		res := &FilesResult{}
		merge(staging, restic.SnapshotPath(live), FileOptions{Conflict: Replace, Suffix: "from backup", Asked: asked}, res)
		return res
	}
}

// has checks that these files are in the folder of p, with that in them, and no others.
func has(t *testing.T, p string, want map[string]string) {
	t.Helper()
	all, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range all {
		got[e.Name()] = read(t, filepath.Join(filepath.Dir(p), e.Name()))
	}
	if !maps.Equal(got, want) {
		t.Errorf("there is %q, want %q", got, want)
	}
}

// Many programs write what they save beside the file, and put that in its place.
func saveBeside(p, content string) error {
	if err := os.WriteFile(p+".tmp", []byte(content), 0o600); err != nil {
		return err
	}
	err := os.Rename(p+".tmp", p)
	if err != nil {
		_ = os.Remove(p + ".tmp")
	}
	return err
}

func saveInto(p, content string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// A program can let everybody else do what they like with a file that it writes to.
func saveSharing(p, content string) error {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.TRUNCATE_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	var n uint32
	return errors.Join(windows.WriteFile(h, []byte(content), &n, nil), windows.CloseHandle(h))
}

// Or it puts what was there out of the way first.
func saveAnew(p, content string) error {
	if err := os.Rename(p, p+".bak"); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(p, []byte(content), 0o600), os.Remove(p+".bak"))
}

// The file was looked at and then replaced. What was saved between the two was gone, and nobody
// was told.
func TestWhatIsSavedAtTheLastMomentStays(t *testing.T) {
	both := map[string]string{"letter.txt": "saved just now", "letter (from backup).txt": "backed up"}
	replaced := map[string]string{"letter.txt": "backed up"}
	for how, save := range map[string]func(p, content string) error{
		"into the file": saveInto, "beside it": saveBeside, "sharing it": saveSharing, "anew": saveAnew,
	} {
		t.Run("before it is held, "+how, func(t *testing.T) {
			live, put := letter(t)
			came := at(t, "before it is held", func(p string) {
				if err := save(p, "saved just now"); err != nil {
					t.Error(err)
				}
			})
			if res := put(); *came != 1 || res.Since != 1 || res.Replaced != 0 || len(res.Warnings) > 0 {
				t.Errorf("%d: %+v", *came, res)
			}
			has(t, live, both)
		})

		// The program is told that it can't, for this moment.
		t.Run("while it is held, "+how, func(t *testing.T) {
			live, put := letter(t)
			came := at(t, "while it is held", func(p string) {
				if save(p, "saved just now") == nil {
					t.Error("it could be saved right before it was replaced")
				}
			})
			if res := put(); *came != 1 || res.Replaced != 1 || len(res.Warnings) > 0 {
				t.Errorf("%d: %+v", *came, res)
			}
			has(t, live, replaced)
		})
	}

	t.Run("before it is held, just as long as it was", func(t *testing.T) {
		live, put := letter(t)
		at(t, "before it is held", func(p string) { write(t, p, "by my PC!") })
		if res := put(); res.Since != 1 || res.Replaced != 0 || len(res.Warnings) > 0 {
			t.Errorf("%+v", res)
		}
		has(t, live, map[string]string{"letter.txt": "by my PC!", "letter (from backup).txt": "backed up"})
	})

	t.Run("once it is aside", func(t *testing.T) {
		live, put := letter(t)
		came := at(t, "once it is aside", func(p string) { write(t, p, "saved just now") })
		if res := put(); *came != 1 || res.Since != 1 || res.Replaced != 0 || len(res.Warnings) > 0 {
			t.Errorf("%d: %+v", *came, res)
		}
		has(t, live, both)
	})

	t.Run("where nothing was", func(t *testing.T) {
		live, put := letter(t)
		if err := os.Remove(live); err != nil {
			t.Fatal(err)
		}
		came := at(t, "where nothing is", func(p string) { write(t, p, "saved just now") })
		if res := put(); *came != 2 || res.Since != 1 || res.Created != 0 || len(res.Warnings) > 0 { // and beside it
			t.Errorf("%d: %+v", *came, res)
		}
		has(t, live, both)
	})

	t.Run("deleted before it is held", func(t *testing.T) {
		live, put := letter(t)
		at(t, "before it is held", func(p string) {
			if err := os.Remove(p); err != nil {
				t.Error(err)
			}
		})
		if res := put(); res.Replaced != 1 || len(res.Warnings) > 0 {
			t.Errorf("%+v", res)
		}
		has(t, live, replaced)
	})
}

// The same with everything or nothing, where what is newer is to stay. Of two files, the other
// comes back all the same.
func TestWhatIsSavedAsAllOfItComesBackStays(t *testing.T) {
	tmp := t.TempDir()
	from, to := filepath.Join(tmp, "from"), filepath.Join(tmp, "to")
	then := time.Now().Add(-24 * time.Hour)
	for _, name := range []string{"a.txt", "b.txt"} {
		write(t, filepath.Join(from, name), "backed up")
		write(t, filepath.Join(to, name), "on the PC")
		if err := errors.Join(os.Chtimes(filepath.Join(from, name), then, then),
			os.Chtimes(filepath.Join(to, name), then.Add(-time.Hour), then.Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	came := at(t, "before it is moved aside", func(p string) { write(t, p, "saved just now") })
	m, err := mergeIn(from, to, "s", true)
	if err != nil || *came != 2 || m.kept != 1 {
		t.Fatalf("%d, %+v, %v", *came, m, err)
	}
	if said := m.finish(); said != "" {
		t.Error(said)
	}
	has(t, filepath.Join(to, "a.txt"), map[string]string{"a.txt": "saved just now", "b.txt": "backed up"})

	// Once what was there is aside, even what is to be replaced whatever it is: this one is new.
	for _, keepNewer := range []bool{true, false} {
		write(t, filepath.Join(from, "a.txt"), "backed up")
		write(t, filepath.Join(from, "b.txt"), "backed up")
		if err := errors.Join(os.Chtimes(filepath.Join(to, "a.txt"), then.Add(-time.Hour), then.Add(-time.Hour)),
			os.Chtimes(filepath.Join(to, "b.txt"), then.Add(-time.Hour), then.Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
		beside := "a (from backup).txt"
		_ = os.Remove(filepath.Join(to, beside))
		at(t, "once it is moved aside", func(p string) {
			if filepath.Base(p) == "a.txt" {
				write(t, p, "saved just now")
			}
		})
		m, err := mergeIn(from, to, "s", keepNewer)
		if err != nil || m.kept != 0 || len(m.warnings) != 1 || !strings.Contains(m.warnings[0], beside) {
			t.Fatalf("%+v, %v", m, err)
		}
		if said := m.finish(); said != "" {
			t.Error(said)
		}
		has(t, filepath.Join(to, "a.txt"), map[string]string{"a.txt": "saved just now", beside: "backed up", "b.txt": "backed up"})
	}
}

// asides is what all restores into p have put aside and not deleted, by name.
func asides(t *testing.T, p string) map[string]string {
	t.Helper()
	all := map[string]string{}
	dirs, err := filepath.Glob(p + oldSuffix + "-*")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				all[d.Name()] = read(t, p)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// Everything or nothing, and it ends in nothing: what somebody saved meanwhile is in no backup,
// and what was there before that is not lost either.
func TestWhatIsSavedStaysWhenAllIsUndone(t *testing.T) {
	setup := func(t *testing.T) (from, to string) {
		tmp := t.TempDir()
		from, to = filepath.Join(tmp, "from"), filepath.Join(tmp, "to")
		for _, name := range []string{"a.txt", "b.txt"} {
			write(t, filepath.Join(from, name), "backed up")
			write(t, filepath.Join(to, name), "on the PC")
		}
		write(t, filepath.Join(from, "c", "x.txt"), "backed up")
		return from, to
	}

	t.Run("in its place", func(t *testing.T) {
		from, to := setup(t)
		at(t, "once it is moved aside", func(p string) {
			if filepath.Base(p) == "a.txt" {
				write(t, p, "") // by a program that misses it
			}
		})
		unlock := lock(t, filepath.Join(to, "b.txt"))
		_, err := mergeIn(from, to, "s", false)
		unlock()
		if err == nil || !strings.Contains(err.Error(), "a.txt") {
			t.Errorf("it says %v", err)
		}
		has(t, filepath.Join(to, "a.txt"), map[string]string{"a.txt": "", "b.txt": "on the PC"})
		if got := asides(t, to); !maps.Equal(got, map[string]string{"a.txt": "on the PC"}) {
			t.Errorf("put aside is %q", got)
		}
	})

	t.Run("over what came back", func(t *testing.T) {
		from, to := setup(t)
		m, err := mergeIn(from, to, "s", false)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(to, "a.txt"), "saved just now")
		write(t, filepath.Join(to, "c", "mine.txt"), "saved just now")
		said := m.undo()
		for _, name := range []string{filepath.Join(to, "a.txt"), filepath.Join(to, "c")} {
			if !strings.Contains(said, name) {
				t.Errorf("%s is not in %q", name, said)
			}
		}
		if strings.Contains(said, filepath.Join(to, "b.txt")) {
			t.Errorf("it says %q", said)
		}
		if read(t, filepath.Join(to, "a.txt")) != "saved just now" || read(t, filepath.Join(to, "b.txt")) != "on the PC" ||
			read(t, filepath.Join(to, "c", "mine.txt")) != "saved just now" {
			t.Error("what was saved is gone")
		}
		if got := asides(t, to); !maps.Equal(got, map[string]string{"a.txt": "on the PC"}) {
			t.Errorf("put aside is %q", got)
		}
	})

	t.Run("in what came back where nothing was", func(t *testing.T) {
		from, to := setup(t)
		if err := os.RemoveAll(to); err != nil {
			t.Fatal(err)
		}
		m, err := mergeIn(from, to, "s", false)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(to, "mine.txt"), "saved just now")
		if said := m.undo(); !strings.Contains(said, to) || read(t, filepath.Join(to, "mine.txt")) != "saved just now" {
			t.Errorf("it says %q", said)
		}
	})

	// A folder that is moved there has nothing in it that was changed just now.
	t.Run("moved into what came back", func(t *testing.T) {
		for _, all := range []bool{true, false} {
			from, to := setup(t)
			if all {
				if err := os.RemoveAll(to); err != nil {
					t.Fatal(err)
				}
			}
			mine := filepath.Join(filepath.Dir(to), "photos")
			write(t, filepath.Join(mine, "one.jpg"), "mine")
			m, err := mergeIn(from, to, "s", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(mine, filepath.Join(to, "c", "photos")); err != nil {
				t.Fatal(err)
			}
			if said := m.undo(); !strings.Contains(said, to) || read(t, filepath.Join(to, "c", "photos", "one.jpg")) != "mine" {
				t.Errorf("it says %q", said)
			}
		}
	})

	t.Run("an empty folder", func(t *testing.T) {
		from, to := setup(t)
		m, err := mergeIn(from, to, "s", false)
		if err != nil {
			t.Fatal(err)
		}
		mine := filepath.Join(to, "c", "for later")
		if err := os.Mkdir(mine, 0o755); err != nil {
			t.Fatal(err)
		}
		if said := m.undo(); !strings.Contains(said, filepath.Join(to, "c")) || !fileExists(mine) {
			t.Errorf("it says %q", said)
		}
	})

	// And something that only marks a file has saved nothing.
	t.Run("marked and not saved", func(t *testing.T) {
		from, to := setup(t)
		m, err := mergeIn(from, to, "s", false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if err := os.Chmod(filepath.Join(to, "c", "x.txt"), 0o444); err != nil {
			t.Fatal(err)
		}
		if said := m.undo(); said != "" || fileExists(filepath.Join(to, "c")) {
			t.Errorf("it says %q", said)
		}
		has(t, filepath.Join(to, "a.txt"), map[string]string{"a.txt": "on the PC", "b.txt": "on the PC"})
	})
}

// What is a folder here and a file in the backup, or the other way round, is no older one of
// the same.
func TestAFolderWhereTheBackupHasAFile(t *testing.T) {
	for _, keepNewer := range []bool{true, false} {
		tmp := t.TempDir()
		from, to := filepath.Join(tmp, "from"), filepath.Join(tmp, "to")
		write(t, filepath.Join(from, "a"), "backed up")
		write(t, filepath.Join(from, "b.txt"), "backed up")
		write(t, filepath.Join(from, "c", "x.txt"), "backed up")
		write(t, filepath.Join(to, "a", "only here.txt"), "on the PC")
		write(t, filepath.Join(to, "c"), "on the PC")
		old := time.Now().Add(-24 * time.Hour)
		if err := os.Chtimes(filepath.Join(from, "c"), old, old); err != nil {
			t.Fatal(err)
		}
		m, err := mergeIn(from, to, "s", keepNewer)
		if err != nil {
			t.Fatal(err)
		}
		if said := m.finish(); said != "" {
			t.Error(said)
		}
		want := []string{folderHere(filepath.Join(to, "a"))}
		if keepNewer {
			want = append(want, fileHere(filepath.Join(to, "c")))
			if got := read(t, filepath.Join(to, "c")); got != "on the PC" {
				t.Errorf("c is %q", got)
			}
		} else if got := read(t, filepath.Join(to, "c", "x.txt")); got != "backed up" {
			t.Errorf("in c is %q", got)
		}
		if !slices.Equal(m.warnings, want) || m.missed != int64(len(want)) || m.missedBytes != m.missed*int64(len("backed up")) {
			t.Errorf("it says %q, and %d files with %d bytes are not back", m.warnings, m.missed, m.missedBytes)
		}
		if read(t, filepath.Join(to, "a", "only here.txt")) != "on the PC" || read(t, filepath.Join(to, "b.txt")) != "backed up" {
			t.Error("the folder is not as it was, or the rest not back")
		}
	}
}

// The PC went off in the moment in which a file had only the other name.
func TestWhatWasPutAsideWhenThePCWentOffIsNamed(t *testing.T) {
	live, put := letter(t)
	if err := os.Rename(live, live+oldSuffix); err != nil {
		t.Fatal(err)
	}
	if res := put(); res.Created != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], live+oldSuffix) {
		t.Errorf("%+v", res)
	}
	has(t, live, map[string]string{"letter.txt": "backed up", "letter.txt" + oldSuffix: "on the PC"})
}

// Two may want the same free name at once.
func TestAFreeNameThatIsTakenByThen(t *testing.T) {
	live, put := letter(t)
	now := time.Now()
	if err := os.Chtimes(live, now, now); err != nil {
		t.Fatal(err)
	}
	came := at(t, "where nothing is", func(p string) { write(t, p, "somebody's own") })
	if res := put(); *came != 2 || res.Renamed != 1 || res.Since != 1 || len(res.Warnings) > 0 {
		t.Errorf("%d: %+v", *came, res)
	}
	all, err := os.ReadDir(filepath.Dir(live))
	if err != nil || len(all) != 3 || read(t, filepath.Join(filepath.Dir(live), "letter (from backup).txt")) != "somebody's own" {
		t.Errorf("there is %v, %v", all, err)
	}
}

// Read-only is what the file was, and not what somebody has saved in its place.
func TestReplacingAReadOnlyFile(t *testing.T) {
	long := basicInfo{changed: filetime(time.Now().Add(-22 * time.Hour))}
	live, put := letter(t)
	if err := os.Chmod(live, 0o444); err != nil {
		t.Fatal(err)
	}
	setTimes(live, long) // it was read-only all along
	at(t, "once it is aside", func(p string) { write(t, p, "saved just now") })
	if res := put(); res.Since != 1 || len(res.Warnings) > 0 {
		t.Errorf("%+v", res)
	}
	has(t, live, map[string]string{"letter.txt": "saved just now", "letter (from backup).txt": "backed up"})
	if err := saveInto(live, "saved again"); err != nil {
		t.Errorf("it can't be saved again: %v", err)
	}

	live, put = letter(t)
	if err := os.Chmod(live, 0o444); err != nil {
		t.Fatal(err)
	}
	setTimes(live, long)
	if res := put(); res.Replaced != 1 || len(res.Warnings) > 0 {
		t.Errorf("%+v", res)
	}
	has(t, live, map[string]string{"letter.txt": "backed up"})
}

// Where the folder lets somebody delete a file that itself lets them do nothing, such as one of
// the Windows that was here before, it can be replaced and not be held.
func TestReplacingAFileThatIsClosedToOneself(t *testing.T) {
	for _, only := range []string{"D:(A;;FA;;;SY)", "D:"} {
		live, put := letter(t)
		permit(t, filepath.Dir(live), "D:(A;OICI;FA;;;"+myAccount(t)+")", true)
		permit(t, live, only, true)
		began := time.Now()
		if res := put(); res.Replaced != 1 || len(res.Warnings) > 0 || len(res.Lost) > 0 {
			t.Errorf("%s: %+v", only, res)
		}
		if took := time.Since(began); took > perFile/2 {
			t.Errorf("%s: it took %v", only, took)
		}
	}
}

// It has the date on which it was made, and not that of the one before. And one of which the
// date can't be right is as it was, too.
func TestTheDatesOfWhatReplacesAndIsReplaced(t *testing.T) {
	for _, written := range []windows.Filetime{{LowDateTime: 10_000_000}, {HighDateTime: 0x7f000000}, filetime(time.Now().Add(-48 * time.Hour))} {
		live, put := letter(t)
		staged := filepath.Join(filepath.Dir(filepath.Dir(live)), "staging", filepath.FromSlash(restic.SnapshotPath(live)))
		made := time.Date(2001, 5, 6, 7, 8, 9, 0, time.UTC)
		setTimes(staged, basicInfo{created: filetime(made)})
		setTimes(live, basicInfo{created: filetime(made.AddDate(14, 0, 0)), written: written, changed: filetime(made.AddDate(15, 0, 0))})
		if res := put(); res.Replaced != 1 || res.Since != 0 {
			t.Errorf("of %v: %+v", written, res)
		}
		h, err := grab(live, windows.FILE_SHARE_READ)
		if err != nil {
			t.Fatal(err)
		}
		h.close()
		if got := time.Unix(0, h.created.Nanoseconds()); !got.Equal(made) {
			t.Errorf("it was made on %v, not %v", got, made)
		}
	}
}

// Windows lets a program that is running be moved, and not be deleted. It stays as it is, and
// the next try does not take it for somebody's work.
func TestAProgramThatRunsIsNotReplaced(t *testing.T) {
	live, put := letter(t)
	dll := filepath.Join(os.Getenv("SystemRoot"), "System32", "version.dll")
	data, err := os.ReadFile(dll)
	if err != nil {
		t.Fatal(err)
	}
	write(t, live, string(data))
	day := time.Now().Add(-23 * time.Hour)
	if err := os.Chtimes(live, day, day); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-22 * time.Hour)
	made := filetime(time.Now().Add(-400 * 24 * time.Hour))
	setTimes(live, basicInfo{created: made, changed: filetime(long)})
	h, err := windows.LoadLibraryEx(live, 0, windows.DONT_RESOLVE_DLL_REFERENCES)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("and somebody puts a new one there", func(t *testing.T) {
		live, put := letter(t)
		write(t, live, string(data))
		if err := os.Chtimes(live, day, day); err != nil {
			t.Fatal(err)
		}
		setTimes(live, basicInfo{changed: filetime(long)})
		h, err := windows.LoadLibraryEx(live, 0, windows.DONT_RESOLVE_DLL_REFERENCES)
		if err != nil {
			t.Fatal(err)
		}
		at(t, "once it is aside", func(p string) { write(t, p, "the new version") })
		res := put()
		if res.Since != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], live+oldSuffix) {
			t.Errorf("%+v", res)
		}
		has(t, live, map[string]string{"letter.txt": "the new version", "letter (from backup).txt": "backed up", "letter.txt" + oldSuffix: string(data)})
		if err := windows.FreeLibrary(h); err != nil {
			t.Fatal(err)
		}
	})
	came := at(t, "once it is aside", func(string) {})
	res := put()
	if *came == 0 || res.Replaced != 0 || len(res.Lost) != 1 || !strings.Contains(res.Lost[0].Why, "replace "+live) {
		t.Errorf("%d: %+v", *came, res)
	}
	has(t, live, map[string]string{"letter.txt": string(data)})
	if got := arrived(live); got.Sub(long).Abs() > time.Second {
		t.Errorf("it counts as changed at %v, not %v", got, long)
	}
	if g, err := grab(live, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE); err != nil {
		t.Error(err)
	} else {
		g.close()
		if g.created != made {
			t.Errorf("it was made on %v, not %v", time.Unix(0, g.created.Nanoseconds()), time.Unix(0, made.Nanoseconds()))
		}
	}
	if err := windows.FreeLibrary(h); err != nil {
		t.Fatal(err)
	}
	if res := put(); res.Replaced != 1 || res.Since != 0 {
		t.Errorf("once it has ended: %+v", res)
	}
	has(t, live, map[string]string{"letter.txt": "backed up"})
}

// What a restore that was cut off had put aside is not written over, and a name that is as long
// as can be leaves no room for putting it aside.
func TestReplacingWhereTheNameIsTakenOrTooLong(t *testing.T) {
	live, put := letter(t)
	write(t, live+oldSuffix, "from when the power went")
	came := at(t, "once it is aside", func(string) {})
	if res := put(); *came != 1 || res.Replaced != 1 || len(res.Warnings) > 0 {
		t.Errorf("%d: %+v", *came, res)
	}
	has(t, live, map[string]string{"letter.txt": "backed up", "letter.txt" + oldSuffix: "from when the power went"})

	tmp := t.TempDir()
	src, dst := filepath.Join(tmp, "new.txt"), filepath.Join(tmp, strings.Repeat("n", 250)+".txt")
	write(t, src, "backed up")
	write(t, dst, "on the PC")
	have, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := moveOver(src, dst, have, nil); err != nil {
		t.Fatal(err)
	}
	has(t, dst, map[string]string{filepath.Base(dst): "backed up"})
}

// Windows says nothing of a file to who asks with memory that begins in the wrong place. Where Go
// put it was luck: with the search for data races it was wrong, and a file that somebody had
// changed counted as one that nobody had.
func TestWhereWindowsPutsItsAnswer(t *testing.T) {
	var info basicInfo
	if size, at := unsafe.Sizeof(info), unsafe.Alignof(info); size != 40 || at != 8 {
		t.Errorf("it is %d bytes long and begins at each multiple of %d", size, at)
	}
	p := filepath.Join(t.TempDir(), "letter.txt")
	write(t, p, "dear all")
	if ago := time.Since(arrived(p)); ago.Abs() > time.Minute {
		t.Errorf("a new file has been there for %v", ago)
	}
}

// A path that is longer than Windows once allowed is replaced just the same.
func TestReplacingFarDown(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(append([]string{tmp}, slices.Repeat([]string{strings.Repeat("d", 60)}, 5)...)...)
	src, dst := filepath.Join(tmp, "new.txt"), filepath.Join(dir, "letter.txt")
	write(t, src, "backed up")
	write(t, dst, "on the PC")
	have, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	came := at(t, "once it is aside", func(string) {})
	if err := moveOver(src, dst, have, nil); err != nil || *came != 1 {
		t.Fatalf("%d, %v", *came, err)
	}
	has(t, dst, map[string]string{"letter.txt": "backed up"})
	if _, err := os.Lstat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it is still at %s: %v", src, err)
	}
}
