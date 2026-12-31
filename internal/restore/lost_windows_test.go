package restore

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// films is a folder with four of them, and what storage has of it.
type films struct {
	*restic.Repo
	dir, snap string
	text      map[string]string    // what each film is made of, by its path in dir
	when      map[string]time.Time // and when it was changed last
	data      map[string]string    // the file in storage that it is in
	lists     map[string]string    // the one with the lists of folders of the backup that brought it
	index     map[string]string    // and that backup's index
}

// filmed backs up the films one after another, so that none shares a file in storage with
// another. The list of the folder "old" is only in the first backup's.
func filmed(t *testing.T) *films {
	t.Helper()
	tmp := removable(t)
	f := &films{Repo: localRestic(t, tmp), dir: filepath.Join(tmp, "Films"), text: map[string]string{},
		when: map[string]time.Time{}, data: map[string]string{}, lists: map[string]string{}, index: map[string]string{}}
	src := rand.New(rand.NewPCG(1, 2))
	for _, name := range []string{"old/clip.bin", "film 1.bin", "film 2.bin", "film 3.bin"} {
		b := make([]byte, 200<<10)
		if name == "film 2.bin" {
			// restic stores this one in several parts. With one of them damaged the others come
			// back, in a file of the right name, size and date.
			b = make([]byte, 6<<20)
		}
		for i := range b {
			b[i] = byte(src.Uint32())
		}
		f.text[name] = string(b)
		write(t, f.at(name), f.text[name])
		info, err := os.Stat(f.at(name))
		if err != nil {
			t.Fatal(err)
		}
		f.when[name] = info.ModTime()
		before := f.stored(t)
		sum, err := f.Backup(t.Context(), []string{f.dir}, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		f.snap = sum.SnapshotID
		for p, size := range f.stored(t) {
			if _, was := before[p]; was {
				continue
			}
			switch kind, _, _ := strings.Cut(p, `\`); {
			case kind == "index":
				f.index[name] = p
			case kind == "data" && size >= 200<<10:
				f.data[name] = p
			case kind == "data":
				f.lists[name] = p
			}
		}
	}
	if len(f.data) != 4 || len(f.lists) != 4 || len(f.index) != 4 {
		t.Fatalf("which file in storage is what cannot be told: %v, %v, %v", f.data, f.lists, f.index)
	}
	f.forget(t)
	return f
}

// stored is each file in storage with its size.
func (f *films) stored(t *testing.T) map[string]int64 {
	t.Helper()
	all := map[string]int64{}
	for _, dir := range []string{"data", "index"} {
		_ = filepath.WalkDir(filepath.Join(f.URL, dir), func(p string, d os.DirEntry, err error) error {
			if info, ierr := d.Info(); err == nil && ierr == nil && !d.IsDir() {
				rel, _ := filepath.Rel(f.URL, p)
				all[rel] = info.Size()
			}
			return nil
		})
	}
	return all
}

// forget has this PC read again what restic keeps a copy of here.
func (f *films) forget(t *testing.T) {
	t.Helper()
	f.CacheDir = filepath.Join(filepath.Dir(f.dir), fmt.Sprintf("cache %d", time.Now().UnixNano()))
}

func (f *films) at(name string) string { return filepath.Join(f.dir, filepath.FromSlash(name)) }

func (f *films) item(name string) string { return restic.SnapshotPath(f.at(name)) }

// spoil changes a few bytes in the middle of a file in storage, and returns what puts it right.
func (f *films) spoil(t *testing.T, file string) (mend func()) {
	t.Helper()
	p := filepath.Join(f.URL, file)
	sound, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	put := func(b []byte) {
		if err := errors.Join(os.Chmod(p, 0o600), os.WriteFile(p, b, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	bad := slices.Clone(sound)
	copy(bad[len(bad)/2:], "this is not what was stored")
	put(bad)
	return func() { put(sound) }
}

// lose deletes a file in storage.
func (f *films) lose(t *testing.T, file string) {
	t.Helper()
	p := filepath.Join(f.URL, file)
	if err := errors.Join(os.Chmod(p, 0o600), os.Remove(p)); err != nil {
		t.Fatal(err)
	}
}

// goAway takes the storage away, as if its drive were pulled out.
func (f *films) goAway(t *testing.T) {
	t.Helper()
	away := f.URL + " is away"
	t.Cleanup(func() { _ = os.Rename(away, f.URL) })
	for range 100 { // restic may be reading in it
		if os.Rename(f.URL, away) == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("the storage could not be taken away")
}

// here is which of the films are in a folder and are what was backed up, and what else is there.
func (f *films) here(t *testing.T, dir string) (sound, other []string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if rel = filepath.ToSlash(rel); f.text[rel] != "" && read(t, p) == f.text[rel] {
			sound = append(sound, rel)
		} else {
			other = append(other, rel)
		}
		return nil
	})
	return sound, other
}

func (f *films) check(t *testing.T, dir string, want ...string) {
	t.Helper()
	if sound, other := f.here(t, dir); !slices.Equal(sound, want) || len(other) > 0 {
		t.Errorf("in %s are %q as they were backed up, and besides %q; it should be %q and nothing else", dir, sound, other, want)
	}
}

func names(lost []Lost) []string {
	var all []string
	for _, l := range lost {
		all = append(all, l.Name())
	}
	return all
}

// noneLeft checks that nothing of a restore is left in a folder, or at the root of a drive. What
// other tests have there, or whoever runs these, is of a PC by another name (see TestMain).
func noneLeft(t *testing.T, dir string) {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, stagingName+thisPC()+"-*"))
	for _, p := range m {
		t.Errorf("left behind: %s", p)
	}
}

// Of four films, one is damaged in storage. None came back then, and the reason given was that
// Windows had refused access.
func TestADamagedFileKeepsNoOtherFromComingBack(t *testing.T) {
	f := filmed(t)
	f.spoil(t, f.data["film 2.bin"])
	all := []string{f.item("")}
	sound := []string{"film 1.bin", "film 3.bin", "old/clip.bin"}
	const size = 3 * 200 << 10 // of those
	lost := []string{"film 2.bin"}
	drive := filepath.VolumeName(f.dir) + `\`

	t.Run("a copy in a folder", func(t *testing.T) {
		dest := t.TempDir()
		res, err := SaveTo(t.Context(), f.Repo, f.snap, all, dest, FileOptions{Verify: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.check(t, filepath.Join(dest, "Films"), sound...)
		noneLeft(t, dest)
		if res.Files != 3 || res.Bytes != size || !slices.Equal(names(res.Lost), lost) || !res.Lost[0].Unsound || res.Lost[0].Path != f.item("film 2.bin") {
			t.Errorf("%d files with %d bytes came back, and lost is %+v", res.Files, res.Bytes, res.Lost)
		}
		if res.Doubt != "" || len(res.Warnings) > 0 {
			t.Errorf("in doubt %q, and there was more to say: %q", res.Doubt, res.Warnings)
		}
	})

	t.Run("that one alone", func(t *testing.T) {
		dest := t.TempDir()
		res, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("film 2.bin")}, dest, FileOptions{}, nil)
		none, ok := errors.AsType[*LostError](err)
		if !ok || !slices.Equal(names(none.Lost), lost) || len(res.Unsound) != 1 {
			t.Errorf("ended with %v, and unsound is %+v", err, res.Unsound)
		}
		if in, _ := os.ReadDir(dest); len(in) > 0 {
			t.Errorf("%v was left there", in)
		}
		res2, err := ToFolder(t.Context(), f.Repo, f.snap, removable(t), Options{Include: []string{f.item("film 2.bin")}}, nil)
		if none, ok := errors.AsType[*LostError](err); !ok || !slices.Equal(names(none.Lost), lost) || res2.Files != 0 {
			t.Errorf("in its folders, it ended with %v, and %d files", err, res2.Files)
		}
	})

	t.Run("the whole backup", func(t *testing.T) {
		dest := removable(t)
		res, err := ToFolder(t.Context(), f.Repo, f.snap, dest, Options{Verify: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.check(t, inside(dest, f.item("")), sound...)
		if res.Files != 3 || res.Bytes != size || !slices.Equal(names(res.Lost), lost) || len(res.Unsound) != 1 || res.Doubt != "" || len(res.Warnings) > 0 {
			t.Errorf("%d files with %d bytes, lost is %+v, unsound %+v, in doubt %q, and it says %q",
				res.Files, res.Bytes, res.Lost, res.Unsound, res.Doubt, res.Warnings)
		}
		noneUnfinished(t, dest)

		// What somebody has done there since stays theirs, also with a film that is damaged by now.
		write(t, inside(dest, f.item("film 1.bin")), "my own work")
		write(t, inside(dest, f.item("film 2.bin")), f.text["film 2.bin"])
		res, err = ToFolder(t.Context(), f.Repo, f.snap, dest, Options{Verify: true, Paths: []string{f.dir}, Name: "once more"}, nil)
		if err != nil || res.Target != filepath.Join(dest, "once more") {
			t.Fatalf("restored into %s, and %v", res.Target, err)
		}
		f.check(t, inside(res.Target, f.item("")), sound...)
		if read(t, inside(dest, f.item("film 1.bin"))) != "my own work" || read(t, inside(dest, f.item("film 2.bin"))) != f.text["film 2.bin"] {
			t.Error("what was there from before is not there any more")
		}
	})

	t.Run("in place, all or nothing", func(t *testing.T) {
		write(t, f.at("film 1.bin"), "changed since")
		res, err := ToOriginal(t.Context(), f.Repo, f.snap, []string{f.dir}, Options{}, nil)
		none, ok := errors.AsType[*LostError](err)
		if !ok || none.Lost[0].Path != f.item("film 2.bin") || len(res.Unsound) != 1 {
			t.Errorf("ended with %v, and unsound is %+v", err, res.Unsound)
		}
		if read(t, f.at("film 1.bin")) != "changed since" {
			t.Error("a part of it was put in place")
		}
		noneLeft(t, drive)
	})

	t.Run("back in an empty place", func(t *testing.T) {
		if err := os.RemoveAll(f.dir); err != nil {
			t.Fatal(err)
		}
		heard := map[string]int{}
		res, err := PutBack(t.Context(), f.Repo, f.snap, all, FileOptions{Verify: true}, func(ev restic.Event) {
			if e, ok := ev.(restic.ErrorEvent); ok && !restic.IsMetadataError(e.Message) {
				heard[e.Item]++
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		f.check(t, f.dir, sound...)
		noneLeft(t, drive)
		if res.Files != 3 || res.Bytes != size || res.Created != 3 || !slices.Equal(names(res.Lost), lost) || res.Doubt != "" || len(res.Warnings) > 0 {
			t.Errorf("%d files with %d bytes, %d of them brought back, in doubt %q, lost is %+v, and it says %q",
				res.Files, res.Bytes, res.Created, res.Doubt, res.Lost, res.Warnings)
		}
		if len(heard) != 1 || heard[f.item("film 2.bin")] != 1 {
			t.Errorf("of what is lost was heard %v; once is enough", heard)
		}
	})

	// What is on disk there is never exchanged for something damaged. Whether the file is
	// missed goes by what would have become of it, and it is only fetched then.
	f.putBackOver(t, "", 3, func(res *FilesResult, missed bool) bool { return (len(res.Unsound) == 1) == missed })

	// Without the list of one of the folders restic cannot say what there is, so all of it is
	// fetched, and what is missed comes out afterwards.
	f.lose(t, f.lists["old/clip.bin"])
	f.forget(t)
	f.putBackOver(t, "without a list: ", 2, func(res *FilesResult, _ bool) bool { return len(res.Unsound) == 2 })
}

// putBackOver puts the films back over what is there, with film 2.bin damaged in storage and all
// the others there as they were. That many of them are known to be the same.
func (f *films) putBackOver(t *testing.T, how string, same int64, unsound func(res *FilesResult, missed bool) bool) {
	t.Helper()
	for _, c := range []struct {
		name    string
		content string
		changed time.Duration
		mode    Conflict
		same    int64
		skipped int64
		kept    int
	}{
		{name: "the same is there", content: f.text["film 2.bin"], mode: Replace, same: 1},
		{name: "another is there, and stays", content: "another", changed: time.Hour, mode: Skip, skipped: 1},
		{name: "a newer one is there, and stays", content: "newer", changed: time.Hour, mode: Newer, kept: 1},
		{name: "an older one is there", content: "older", changed: -time.Hour, mode: Newer},
		{name: "another is there, and was to go", content: "another", changed: time.Hour, mode: Replace},
		{name: "another is there, and both were wanted", content: "another", changed: time.Hour, mode: KeepBoth},
	} {
		t.Run(how+c.name, func(t *testing.T) {
			write(t, f.at("film 2.bin"), c.content)
			at := f.when["film 2.bin"].Add(c.changed)
			if err := os.Chtimes(f.at("film 2.bin"), at, at); err != nil {
				t.Fatal(err)
			}
			res, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{Conflict: c.mode}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if read(t, f.at("film 2.bin")) != c.content {
				t.Error("what was on disk is not there any more")
			}
			if in, _ := os.ReadDir(f.dir); len(in) != 4 {
				t.Errorf("in the folder is now %v", in)
			}
			missed := c.same+c.skipped+int64(c.kept) == 0
			if res.Same != same+c.same || res.Skipped != c.skipped || res.Kept != c.kept || missed != slices.Contains(names(res.Lost), "film 2.bin") {
				t.Errorf("the same %d, left %d, kept %d, and lost is %+v", res.Same, res.Skipped, res.Kept, res.Lost)
			}
			if !unsound(res, missed) {
				t.Errorf("damaged there is %+v", res.Unsound)
			}
		})
	}
}

// A file that is gone from storage is as lost as one that was changed. With the list of a
// folder, everything in it is.
func TestWhatElseCanBeLostInStorage(t *testing.T) {
	f := filmed(t)
	f.lose(t, f.data["film 1.bin"])
	f.lose(t, f.lists["old/clip.bin"])
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	res, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{Verify: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, f.dir, "film 2.bin", "film 3.bin")
	if fileExists(f.at("old")) {
		t.Error("a folder was made that nothing could come back into")
	}
	got := names(res.Lost)
	if slices.Sort(got); !slices.Equal(got, []string{"film 1.bin", "the folder old"}) || len(res.Unsound) != 2 {
		t.Errorf("lost is %+v, and unsound %+v", res.Lost, res.Unsound)
	}

	// Something in that folder, and one that is there, chosen together.
	dest := t.TempDir()
	res, err = SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("old/clip.bin"), f.item("film 3.bin")}, dest, FileOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, dest, "film 3.bin")
	if len(res.Lost) != 1 || res.Lost[0].Path != f.item("old/clip.bin") || !res.Lost[0].Unsound || len(res.Warnings) > 0 {
		t.Errorf("lost is %+v, and there was more to say: %q", res.Lost, res.Warnings)
	}

	// Without one of its indexes restic does not begin at all.
	f.lose(t, f.index["film 3.bin"])
	f.forget(t)
	res, err = SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{}, nil)
	none, ok := errors.AsType[*LostError](err)
	if !ok || !slices.Equal(names(none.Lost), []string{"Films"}) || !none.Lost[0].Unsound || len(res.Unsound) != 1 {
		t.Errorf("without an index it ended with %v, and unsound is %+v", err, res.Unsound)
	}
	f.check(t, dest, "film 3.bin") // from before
	noneLeft(t, dest)
}

// What restic says of storage that is not there any more is what it says of a disk that
// loses one file after another.
func TestStorageThatGoesInTheMiddleHasLostNothing(t *testing.T) {
	f := filmed(t)
	f.spoil(t, f.data["film 2.bin"])
	dest := t.TempDir()
	var once sync.Once
	res, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{Verify: true}, func(ev restic.Event) {
		if e, ok := ev.(restic.ErrorEvent); ok && !restic.IsMetadataError(e.Message) {
			once.Do(func() { f.goAway(t) })
		}
	})
	if !errors.Is(err, ErrGone) || len(res.Unsound) > 0 || len(res.Lost) > 0 {
		t.Errorf("ended with %v, unsound is %+v, and lost %+v", err, res.Unsound, res.Lost)
	}
	// What did come is there to go on from, if anything did before that.
	if in := leftovers(t, dest); strings.Join(in, ", ") != res.Left {
		t.Errorf("%q was left there, and it says %q", in, res.Left)
	}
}

// A drive that is about to die takes nothing any more, not even the lock that restic asks of it
// first, and gives back all that it has. Until it was asked without one, nothing came back.
func TestStorageThatCanOnlyBeRead(t *testing.T) {
	f := filmed(t)
	locks := filepath.Join(f.URL, "locks") // in which no file can be made then
	if err := errors.Join(os.RemoveAll(locks), os.WriteFile(locks, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	all := []string{f.item("")}
	dest, whole := t.TempDir(), removable(t)
	for _, c := range []struct {
		what, in string
		do       func(emit func(restic.Event)) (*Result, error)
	}{
		{"a copy in a folder", filepath.Join(dest, "Films"), func(emit func(restic.Event)) (*Result, error) {
			res, err := SaveTo(t.Context(), f.Repo, f.snap, all, dest, FileOptions{Verify: true}, emit)
			return &res.Result, err
		}},
		{"the whole backup", inside(whole, f.item("")), func(emit func(restic.Event)) (*Result, error) {
			return ToFolder(t.Context(), f.Repo, f.snap, whole, Options{Verify: true}, emit)
		}},
		{"in place", f.dir, func(emit func(restic.Event)) (*Result, error) {
			write(t, f.at("film 1.bin"), "changed since")
			return ToOriginal(t.Context(), f.Repo, f.snap, []string{f.dir}, Options{Verify: true}, emit)
		}},
		{"back in an empty place", f.dir, func(emit func(restic.Event)) (*Result, error) {
			if err := os.RemoveAll(f.dir); err != nil {
				t.Fatal(err)
			}
			res, err := PutBack(t.Context(), f.Repo, f.snap, all, FileOptions{Verify: true}, emit)
			return &res.Result, err
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			asked := 0
			res, err := c.do(func(ev restic.Event) {
				if _, ok := ev.(restic.Unlocked); ok {
					asked++
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			f.check(t, c.in, "film 1.bin", "film 2.bin", "film 3.bin", "old/clip.bin")
			if res.Files != 4 || len(res.Lost) > 0 || res.Doubt != "" || len(res.Warnings) > 0 {
				t.Errorf("%d files came back, lost is %+v, in doubt %q, and it says %q", res.Files, res.Lost, res.Doubt, res.Warnings)
			}
			if asked != 1 {
				t.Errorf("it was asked for a lock %d times", asked)
			}
		})
	}

	// What was changed there is damage. What is not there another PC may just have deleted, which
	// nothing kept from cleaning up.
	f.lose(t, f.data["film 1.bin"])
	f.spoil(t, f.data["film 2.bin"])
	res, err := SaveTo(t.Context(), f.Repo, f.snap, all, t.TempDir(), FileOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lost, unsound := names(res.Lost), names(res.Unsound)
	if slices.Sort(lost); !slices.Equal(lost, []string{"film 1.bin", "film 2.bin"}) || !slices.Equal(unsound, []string{"film 2.bin"}) {
		t.Errorf("lost is %+v, and damaged %+v", res.Lost, res.Unsound)
	}
}

// Over a slow connection a large film comes in several goes. Of one that did not come whole, the
// next restore into the same folder fetches only what it lacks: here storage does not even have
// the rest any more.
func TestAFileThatCameInPart(t *testing.T) {
	f := filmed(t)
	// Where restic divides it is another place in each storage. Of a shorter one the first half was
	// all one piece now and then, which the whole film has nothing of.
	b := make([]byte, 14<<20)
	src := rand.New(rand.NewPCG(3, 4))
	for i := range b {
		b[i] = byte(src.Uint32())
	}
	film, came := string(b), len(b)/2
	store := func(content string) (snapshot, pack string) {
		t.Helper()
		before := f.stored(t)
		write(t, f.at("film 4.bin"), content)
		sum, err := f.Backup(t.Context(), []string{f.dir}, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		for p, size := range f.stored(t) {
			if _, was := before[p]; !was && size > 1<<20 {
				pack = p
			}
		}
		return sum.SnapshotID, pack
	}
	_, first := store(film[:came])
	snap, _ := store(film)
	f.forget(t)
	f.lose(t, first)
	info, err := os.Stat(f.at("film 4.bin"))
	if err != nil {
		t.Fatal(err)
	}

	for _, there := range []bool{false, true} {
		dest := t.TempDir()
		at := func(dir string) string { return inside(dir, f.item("film 4.bin")) }
		if there {
			// restic gives a file its full size as soon as it begins with it, and in the end its
			// date too, whether all of it came or not.
			half := at(filepath.Join(dest, "Unfinished restore of backup "+snap[:8]))
			write(t, half, film[:came]+strings.Repeat("\x00", len(film)-came))
			if err := os.Chtimes(half, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		res, err := ToFolder(t.Context(), f.Repo, snap, dest, Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if whole := fileExists(at(dest)) && read(t, at(dest)) == film; whole != there || (len(res.Lost) == 0) != there {
			t.Errorf("with half of it there %v: it came back whole %v, and lost is %+v", there, whole, res.Lost)
		}
	}
}

// Once everything has come back, the storage is only needed to compare that with. What there is
// of it stays if the storage goes then, and it is said that it was not compared.
func TestStorageThatGoesOnceEverythingHasComeBack(t *testing.T) {
	f := filmed(t)
	f.spoil(t, f.data["film 2.bin"])
	dest := t.TempDir()
	res, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{Verify: true}, eachTime(func() { f.goAway(t) }))
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, filepath.Join(dest, "Films"), "film 1.bin", "film 3.bin", "old/clip.bin")
	if !slices.Equal(names(res.Lost), []string{"film 2.bin"}) || !strings.HasPrefix(res.Doubt, "what came back could not be compared with the backup: ") {
		t.Errorf("lost is %+v, and in doubt %q", res.Lost, res.Doubt)
	}
}

// Whoever has it set gets what came back compared with the backup, and set right if it is not
// the same. Under C:\Users that never happened, because of a date there that nobody may set.
func TestWhatCameBackIsReadBack(t *testing.T) {
	f := filmed(t)
	spoils := func(times int, away bool, dest string) (func(restic.Event), *int) {
		read := 0
		return eachTime(func() {
			if read++; read > times {
				return
			}
			m, _ := filepath.Glob(filepath.Join(dest, ".filesync-restore-*", filepath.FromSlash(f.item("film 2.bin"))))
			if len(m) != 1 {
				t.Errorf("what was restored is not where it was expected: %v", m)
				return
			}
			if away {
				if err := os.Remove(m[0]); err != nil {
					t.Error(err)
				}
				return
			}
			info, err := os.Stat(m[0])
			if err != nil {
				t.Error(err)
				return
			}
			bad := []byte(f.text["film 2.bin"])
			copy(bad[len(bad)/2:], "not what was restored")
			if err := errors.Join(os.WriteFile(m[0], bad, 0o600), os.Chtimes(m[0], info.ModTime(), info.ModTime())); err != nil {
				t.Error(err)
			}
		}), &read
	}
	all := []string{"film 1.bin", "film 2.bin", "film 3.bin", "old/clip.bin"}
	others := []string{"film 1.bin", "film 3.bin", "old/clip.bin"}
	for _, c := range []struct {
		name          string
		verify        bool
		spoilt, reads int
		away          bool // it is taken away each time, and not spoilt
		came          []string
		says          string
	}{
		{name: "all is well", verify: true, reads: 1, came: all},
		{name: "one did not end up as it should", verify: true, spoilt: 1, reads: 2, came: all},
		{name: "a disk that is failing", verify: true, spoilt: 9, reads: 3, came: others,
			says: "film 2.bin could not be written here: what is written to the disk here does not read back the same, so that disk may be failing"},
		{name: "one is taken away once", verify: true, spoilt: 1, away: true, reads: 2, came: all},
		{name: "one is taken away each time", verify: true, spoilt: 9, away: true, reads: 3, came: others,
			says: "film 2.bin could not be written here: something on this PC removed it again, such as a virus scanner"},
		{name: "nobody asked for it", verify: false, came: all},
	} {
		t.Run(c.name, func(t *testing.T) {
			dest := t.TempDir()
			emit, reads := spoils(c.spoilt, c.away, dest)
			res, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{Verify: c.verify}, emit)
			if err != nil {
				t.Fatal(err)
			}
			f.check(t, filepath.Join(dest, "Films"), c.came...)
			says := ""
			if len(res.Lost) > 0 {
				says = Without(res.Lost)
			}
			if *reads != c.reads || res.Doubt != "" || says != c.says || len(res.Unsound)+len(res.Warnings) > 0 {
				t.Errorf("read back %d times, in doubt %q, lost %+v, and it says %q", *reads, res.Doubt, res.Lost, res.Warnings)
			}
		})
	}

	// What is on disk is not exchanged for something that nobody can read back.
	old := f.when["film 2.bin"].Add(-time.Hour)
	write(t, f.at("film 2.bin"), "an older one")
	if err := os.Chtimes(f.at("film 2.bin"), old, old); err != nil {
		t.Fatal(err)
	}
	emit, reads := spoils(9, false, filepath.VolumeName(f.dir)+`\`)
	put, err := PutBack(t.Context(), f.Repo, f.snap, []string{f.item("")}, FileOptions{Verify: true, Conflict: Replace}, emit)
	if err != nil || *reads != 3 || put.Same != 3 || put.Replaced != 0 || !slices.Equal(names(put.Lost), []string{"film 2.bin"}) {
		t.Errorf("read back %d times, and it ended with %+v, %v", *reads, put, err)
	}
	if got := read(t, f.at("film 2.bin")); got != "an older one" {
		t.Errorf("in place of the older one are %d bytes", len(got))
	}

	// What could not be had the first time is asked for once more.
	mend := f.spoil(t, f.data["film 3.bin"])
	dest := t.TempDir()
	res, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{Verify: true}, eachTime(mend))
	if err != nil {
		t.Fatal(err)
	}
	size := int64(0)
	for _, text := range f.text {
		size += int64(len(text))
	}
	if f.check(t, filepath.Join(dest, "Films"), all...); len(res.Lost) > 0 || res.Doubt != "" || res.Bytes != size {
		t.Errorf("lost is %+v, in doubt %q, and %d of %d bytes came back", res.Lost, res.Doubt, res.Bytes, size)
	}
}

// A file that something has open is looked at again before anything is said of it.
func TestReadingBackWhatIsInUse(t *testing.T) {
	const all = `{"message_type":"summary","total_files":1,"files_restored":1,"total_bytes":8,"bytes_restored":8}`
	one := []string{"compare", differs("restored", "a.bin"), all}
	for _, c := range []struct {
		name  string
		until int // it is read back so often
		says  []string
		doubt string
		heard int
	}{
		{"for a moment", 2, one, "", 2},
		{"for good", 9, slices.Concat(one, one, one), "what came back could not all be opened to compare it with the backup: a.bin", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := says(t, slices.Concat([]string{"+C/films/a.bin", all, "exit 0"}, c.says)...)
			target, heard := t.TempDir(), 0
			var letGo func()
			came, err := run(t.Context(), repo, "abcdef12", target, Options{Verify: true}, eachTime(func() {
				heard++
				if heard == 1 {
					letGo = lock(t, filepath.Join(target, "C", "films", "a.bin"))
				} else if heard == c.until {
					letGo()
				}
			}))
			if heard < c.until {
				letGo()
			}
			if err != nil || len(came.lost) > 0 || came.doubt != c.doubt || heard != c.heard {
				t.Errorf("it was read back %d times and ended with %v, lost is %+v, and in doubt %q", heard, err, came.lost, came.doubt)
			}
		})
	}
}

// How far along the reading is goes by what there is to read. restic has nothing left to do
// then, and so it would be at nothing of nothing.
func TestReadingBackGetsFromNothingToAll(t *testing.T) {
	f := filmed(t)
	dest := t.TempDir()
	t.Setenv("RESTIC_PROGRESS_FPS", "60")
	all := int64(0)
	for _, text := range f.text {
		all += int64(len(text))
	}
	reading := false
	var last restic.Status
	_, err := SaveTo(t.Context(), f.Repo, f.snap, []string{f.item("")}, dest, FileOptions{Verify: true}, func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.ReadingBack:
			reading = true
		case restic.Status:
			if !reading {
				return
			}
			if last = e; e.Bytes != all || e.Percent < 0 || e.Percent > 1 || e.FilesDone > e.Files {
				t.Errorf("while reading back: %+v", e)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reading {
		t.Error("nothing was read back")
	}
	t.Logf("last heard: %+v", last)
}

// permitAlone gives a folder these permissions, and leaves what is in it with those it has.
func permitAlone(t *testing.T, dir, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(strings.Replace(sddl, "D:", "D:P", 1))
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, sd); err != nil {
		t.Fatal(err)
	}
}

// The files of a user of another PC are closed to whoever restores them until they are given
// to them. restic could not read them back then, and fetched every one of them again.
func TestReadingBackWhatBelongedToAnotherAccount(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	home := filepath.Join(tmp, "Anna")
	docs := filepath.Join(home, "Documents")
	write(t, filepath.Join(docs, "letter.txt"), "dear all")
	// What is in it can be read here, to back it up, for as long as it has what it got from the
	// folder before. Once restored it gets what the folder has now, and is closed.
	permit(t, home, theirs(anotherAccount)+"(A;OICI;0x1200a9;;;"+myAccount(t)+")", true)
	permitAlone(t, home, theirs(anotherAccount))
	sum, err := repo.Backup(t.Context(), []string{docs}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	resetACLs(home)
	if err := os.RemoveAll(docs); err != nil {
		t.Fatal(err)
	}
	if locked(home) {
		t.Fatal("the place to restore to is closed itself")
	}

	reads := 0
	count := eachTime(func() { reads++ })
	for name, restored := range map[string]func() (*Result, string, error){
		"back in place": func() (*Result, string, error) {
			res, err := PutBack(t.Context(), repo, sum.SnapshotID, []string{restic.SnapshotPath(docs)}, FileOptions{Verify: true}, count)
			return &res.Result, docs, err
		},
		"a copy in a folder": func() (*Result, string, error) {
			dest := removable(t)
			res, err := SaveTo(t.Context(), repo, sum.SnapshotID, []string{restic.SnapshotPath(docs)}, dest, FileOptions{Verify: true}, count)
			return &res.Result, filepath.Join(dest, "Documents"), err
		},
		"the whole backup": func() (*Result, string, error) {
			dest := removable(t)
			res, err := ToFolder(t.Context(), repo, sum.SnapshotID, dest, Options{Verify: true}, count)
			return res, inside(dest, restic.SnapshotPath(docs)), err
		},
	} {
		reads = 0
		res, at, err := restored()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if reads != 1 || res.Doubt != "" || len(res.Warnings) > 0 {
			t.Errorf("%s: read back %d times, in doubt %q, and it says %q", name, reads, res.Doubt, res.Warnings)
		}
		letter := filepath.Join(at, "letter.txt")
		if locked(at) || read(t, letter) != "dear all" {
			t.Errorf("%s: what came back cannot be used", name)
		}
	}
	likeItsFolder(t, filepath.Join(docs, "letter.txt"))
}

// A disk without the room for it is found out as soon as restic knows how much there is to
// restore, and not when hours of fetching have filled it. One can also fill up on the way, and
// then restic would go on with all the other files.
func TestARestoreThatThereIsNoRoomFor(t *testing.T) {
	was := freeAt
	t.Cleanup(func() { freeAt = was })
	const (
		begun = `{"message_type":"status","percent_done":0,"total_files":4,"total_bytes":819200}`
		done  = `{"message_type":"summary","total_files":4,"files_restored":4,"total_bytes":819200,"bytes_restored":819200}`
		full  = `!{"message_type":"error","error":{"message":"write C:\\r\\C\\films\\a.bin: There is not enough space on the disk."},"during":"restore","item":"\\C\\films\\a.bin"}`
	)
	for _, c := range []struct {
		name  string
		free  int64
		lines []string
		says  string
	}{
		{"too little", 300 << 10, []string{begun, "wait", "exit 1"},
			" has 300 KiB free, and this needs 800 KiB, so it was given up. Make room there, or restore less at once."},
		{"full on the way", 900 << 10, []string{begun, full, "wait", "exit 1"},
			" is full, so this was given up. Make room there, or restore less at once."},
		{"just enough", 800 << 10, []string{begun, done, "exit 0"}, ""},
		{"nobody knows", 0, []string{begun, done, "exit 0"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := says(t, c.lines...)
			dest, asked := t.TempDir(), ""
			freeAt = func(dir string) int64 { asked = dir; return c.free }
			start := time.Now()
			_, err := SaveTo(t.Context(), repo, "abcdef12", []string{"/C/films"}, dest, FileOptions{}, nil)
			want := error(Refused("films was not in the backup")) // which is all it can say of the stand-in
			if c.says != "" {
				want = GaveUp(filepath.VolumeName(dest) + c.says)
			}
			if !errors.Is(err, want) {
				t.Errorf("ended with %v", err)
			}
			if took := time.Since(start); took > 30*time.Second {
				t.Errorf("it went on for %s", took)
			}
			if in, _ := os.ReadDir(dest); len(in) > 0 || !strings.HasPrefix(asked, dest+`\`) {
				t.Errorf("%v was left there, and room was looked for in %s", in, asked)
			}
		})
	}

	// What has come before a restore was cut off needs no more room.
	dest := t.TempDir()
	freeAt = func(string) int64 { return 300 << 10 }
	for kib, says2 := range map[int]string{400: " has 300 KiB free, and this needs 400 KiB, so it was given up. Make room there, or restore less at once.", 600: ""} {
		repo := says(t, begun, done, "exit 0")
		write(t, filepath.Join(dest, "Unfinished restore of backup abcdef12", "C", "films", "a.bin"), strings.Repeat("a", kib<<10))
		_, err := ToFolder(t.Context(), repo, "abcdef12", dest, Options{}, nil)
		if want := GaveUp(filepath.VolumeName(dest) + says2); (err == nil) != (says2 == "") || err != nil && !errors.Is(err, want) {
			t.Errorf("with %d KiB there already: %v", kib, err)
		}
		_ = os.RemoveAll(filepath.Join(dest, "C"))
	}
	freeAt = was
	if free := freeAt(filepath.Join(dest, "not", "there", "yet")); free <= 0 {
		t.Errorf("a folder that is still to be made has room for %d", free)
	}
}

// Windows calls a drive full also when a file is too large for how it was formatted, and there
// the others still fit.
func TestAFileThatIsTooLargeForADrive(t *testing.T) {
	was, as := freeAt, fileSystemOf
	t.Cleanup(func() { freeAt, fileSystemOf = was, as })
	for _, c := range []struct {
		fs   string
		free int64
		lost bool
	}{{"FAT32", 20 << 30, true}, {"FAT32", 1 << 30, false}, {"NTFS", 20 << 30, false}, {"exFAT", 20 << 30, false}, {"FAT32", 0, false}} {
		freeAt, fileSystemOf = func(string) int64 { return c.free }, func(string) string { return c.fs }
		repo := says(t, "+C/films/b.bin",
			wrong("a.bin", `write C:\r\C\films\a.bin: There is not enough space on the disk.`),
			`{"message_type":"summary","total_files":2,"files_restored":2,"total_bytes":100,"bytes_restored":100}`, "exit 1")
		res, err := ToFolder(t.Context(), repo, "abcdef12", t.TempDir(), Options{}, nil)
		_, gaveUp := errors.AsType[GaveUp](err)
		if gaveUp == c.lost || c.lost && (err != nil || Without(res.Lost) !=
			"a.bin could not be written here: a drive that is formatted as FAT32 takes no file of more than 4 GB") {
			t.Errorf("%s with %d free: %+v, %v", c.fs, c.free, res.Lost, err)
		}
	}
	if fs := as(t.TempDir()); fs == "" {
		t.Error("nobody knows what this drive was formatted as")
	}
}
