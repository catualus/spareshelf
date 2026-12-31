package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
	"golang.org/x/sys/windows"
)

// there is which of these files are here.
func there(root string, names ...string) (here []string) {
	for _, n := range names {
		if isHere(filepath.Join(root, n)) {
			here = append(here, n)
		}
	}
	return here
}

// A yes to deleting what a folder skips is about what it skipped when that was asked. An archive
// can wait for hours, and what was ticked meanwhile, or had not been measured by then, is in no
// backup, and nobody said that it may go.
func TestOnlyWhatWasAskedAboutGoes(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	files := []string{"letter.txt", "desktop.ini", `datasets\a.bin`, `sub\desktop.ini`, "done.log"}
	for name, c := range map[string]struct {
		skips, free []string
		left        []string
	}{
		"ticked since":   {[]string{"**/desktop.ini", "**/datasets/**"}, []string{"**/desktop.ini"}, []string{`datasets\a.bin`}},
		"nobody asked":   {[]string{"**/desktop.ini", "**/datasets/**", "*.log"}, nil, []string{"desktop.ini", `datasets\a.bin`, `sub\desktop.ini`, "done.log"}},
		"all of it":      {[]string{"**/desktop.ini", "**/datasets/**"}, []string{"**/desktop.ini", "**/datasets/**"}, nil},
		"unticked since": {[]string{"**/desktop.ini"}, []string{"**/desktop.ini", "**/datasets/**"}, nil}, // and stored therefore
		// Not skipped as a log any more, it is skipped for being where it is, and nobody was asked about that.
		"skipped for something else": {[]string{"**/datasets/**"}, []string{"*.bin"}, []string{`datasets\a.bin`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "Work")
			for _, n := range files {
				write(t, filepath.Join(root, n), "what is in "+n, old)
			}
			res, err := Run(t.Context(), into(testRepo(t)), []string{root}, Options{Excludes: c.skips, Free: c.free}, func(restic.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			if left := there(root, files...); !slices.Equal(left, c.left) {
				t.Errorf("still here: %q, want %q", left, c.left)
			}
			gone := int64(len(files)-len(c.left)) - res.Deleted
			if res.LeftFiles != int64(len(c.left)) || res.SkippedFiles != gone || res.KeptFiles != 0 || res.In[0].Files != res.Deleted {
				t.Errorf("result %+v", res)
			}
		})
	}
}

// One file can have several names, as a copy of a git repository has, or a folder in which
// something has replaced duplicates by links. Deleting one name is a change to the file, so
// that the other one stayed, as changed, and what the file takes up was freed on paper.
func TestAFileWithSeveralNamesGoes(t *testing.T) {
	old := time.Now().AddDate(0, 0, -30).Truncate(time.Second)
	const film = "one film"
	for name, run := range map[string]func(to []Storage, root string) (*Result, error){
		"a folder": func(to []Storage, root string) (*Result, error) {
			return Run(t.Context(), to, []string{root}, Options{Excludes: []string{"*.tmp"}, Free: []string{"*.tmp"}}, func(restic.Event) {})
		},
		"its old files": func(to []Storage, root string) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"mkv", "tmp"}, 24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(t.Context(), to, sel, Options{}, func(restic.Event) {})
		},
	} {
		for what, c := range map[string]struct {
			names []string
			freed int
		}{
			"two":                           {[]string{`b\two.mkv`}, 2 * len(film)},
			"three":                         {[]string{`b\two.mkv`, `b\three.mkv`}, 2 * len(film)},
			"one that is skipped":           {[]string{`b\two.mkv`, "z.tmp"}, 2 * len(film)},
			"one that is not in the folder": {[]string{`b\two.mkv`, `..\elsewhere.mkv`}, len(film)},
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "Films")
				write(t, filepath.Join(root, "a.mkv"), film, old)
				write(t, filepath.Join(root, "b", "alone.mkv"), film, old)
				inside := int64(2)
				for _, n := range c.names {
					if err := os.Link(filepath.Join(root, "a.mkv"), filepath.Join(root, n)); err != nil {
						t.Fatal(err)
					}
					if !strings.HasPrefix(n, "..") {
						inside++
					}
				}
				res, err := run(into(testRepo(t), testRepo(t)), root)
				if err != nil {
					t.Fatal(err)
				}
				if left := there(root, append(c.names, "a.mkv", `b\alone.mkv`)...); len(left) != len(c.names)+2-int(inside) {
					t.Errorf("still here: %q", left)
				}
				if res.Deleted+res.SkippedFiles != inside || res.KeptFiles != 0 || len(res.Warnings) != 0 || res.FreedBytes != int64(c.freed) {
					t.Errorf("result %+v, want %d gone and %d bytes freed", res, inside, c.freed)
				}
			})
		}
	}
}

// And one that somebody writes to by one of its names is changed by all of them.
func TestAFileWithSeveralNamesIsUsedMeanwhile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Films")
	a, b := filepath.Join(root, "a.mkv"), filepath.Join(root, "b.mkv")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	write(t, a, "one film", old)
	write(t, filepath.Join(root, "other.mkv"), "another", old)
	if err := os.Link(a, b); err != nil {
		t.Fatal(err)
	}
	res, err := Run(t.Context(), into(testRepo(t)), []string{root}, Options{BeforeDelete: func([]Stored) error {
		write(t, b, "two film", old) // as long and as old as it was
		return nil
	}}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || !slices.Equal(res.Kept, []Kept{{a, changed}, {b, changed}}) {
		t.Errorf("result %+v", res)
	}
}

// A folder counted as archived, and was never backed up again, although nothing of it had been
// deleted: not one of its files was stored as it was by then.
func TestAnArchiveThatDeletesNothingIsNone(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for name, c := range map[string]struct {
		spoil  func(t *testing.T, file string, at int)
		linked bool // there is a folder that a link in it leads to
		why    string
		marked bool // it had been written down as archived by then
	}{
		"it could not be read": {func(t *testing.T, file string, at int) {
			if at == 0 {
				heldOpen(t, file, 0)
			}
		}, true, notStored, false},
		"it is rewritten while it is confirmed": {func(t *testing.T, file string, at int) {
			if at == ThisPC {
				write(t, file, "something else", time.Now())
			}
		}, false, changed, true},
		"it is open": {func(t *testing.T, file string, at int) {
			if at == ThisPC {
				heldOpen(t, file, windows.FILE_SHARE_READ)
			}
		}, false, open, true},
		"it has nothing but links": {func(t *testing.T, file string, at int) {
			if at == 0 {
				if err := os.Remove(file); err != nil {
					t.Error(err)
				}
			}
		}, true, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, linked := filepath.Join(t.TempDir(), "Work"), filepath.Join(t.TempDir(), "linked")
			file := filepath.Join(root, "file.txt")
			write(t, file, "what is in it", old)
			paths, outside := []string{root}, 0
			if c.linked {
				write(t, filepath.Join(linked, "there.txt"), "stored too", old)
				paths, outside = append(paths, linked), 1
			}
			marked := false
			res, err := Run(t.Context(), into(testRepo(t)), paths, Options{
				DeleteWithin: []string{root}, At: func(at int) { c.spoil(t, file, at) },
				BeforeDelete: func([]Stored) error { marked = true; return nil },
			}, func(restic.Event) {})
			none, ok := errors.AsType[*NoneError](err)
			if !ok {
				t.Fatalf("it ended with %v and %+v", err, res)
			}
			var kept []Kept
			if c.why != "" {
				kept = []Kept{{file, c.why}}
			}
			if marked != c.marked || none.Outside != outside || !slices.Equal(none.Kept, kept) || none.Files != int64(len(kept)) {
				t.Errorf("marked: %v, and it says %+v", marked, none)
			}
			if res.Deleted != 0 || res.FreedBytes != 0 || !strings.HasPrefix(err.Error(), "Nothing was deleted here") {
				t.Errorf("result %+v, %v", res, err)
			}
		})
	}
}

// room has a storage do something between the walk through a folder and the backup of it.
func room(repo *restic.Repo, do func()) {
	repo.Room = func(context.Context) (limit, held int64, err error) {
		do()
		return 1 << 40, 0, nil
	}
}

// onceStored does something as soon as the first storage has everything. A check ends with a
// summary as well, which is of no backup.
func onceStored(do func()) func(restic.Event) {
	return func(ev restic.Event) {
		if sum, ok := ev.(restic.BackupSummary); ok && sum.SnapshotID != "" && do != nil {
			do()
			do = nil
		}
	}
}

// A file saved into the folder right after it was walked is in the backup and was not on the
// list. That gave up all of the archive, after hours of sending it, and said that the file was
// not where it was.
func TestAFileThatComesMeanwhile(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	repo := testRepo(t)
	root := filepath.Join(t.TempDir(), "Work")
	at := func(name string) string { return filepath.Join(root, name) }
	write(t, at("a.txt"), "a", old)
	write(t, at(`sub\b.txt`), "b", old)
	room(repo, func() { // more than there were
		write(t, at(`sub\late.txt`), "it was not there", old)
		write(t, at(`sub\later.txt`), "nor was this", old)
		write(t, at("~$a.txt"), "gone in a moment", old)
	})
	res, err := Run(t.Context(), into(repo), []string{root}, Options{}, onceStored(func() {
		if err := os.Remove(at("~$a.txt")); err != nil {
			t.Error(err)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if res.In[0].Files != 5 || res.Deleted != 2 || isHere(at("a.txt")) ||
		!slices.Equal(res.Kept, []Kept{{at(`sub\late.txt`), came}, {at(`sub\later.txt`), came}}) {
		t.Errorf("result %+v", res)
	}
}

// But when most of what was stored is nowhere here, something is wrong with one of the two.
func TestABackupOfSomethingElse(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	repo := testRepo(t)
	root := filepath.Join(t.TempDir(), "Work")
	write(t, filepath.Join(root, "a.txt"), "a", old)
	others := []string{filepath.Join(root, "b.txt"), filepath.Join(root, "c.txt")}
	room(repo, func() {
		for _, p := range others {
			write(t, p, "it was not there", old)
		}
	})
	res, err := Run(t.Context(), into(repo), []string{root}, Options{}, onceStored(func() {
		for _, p := range others {
			if err := os.Remove(p); err != nil {
				t.Error(err)
			}
		}
	}))
	if said, ok := errors.AsType[*restic.SaidError](err); !ok || !strings.Contains(said.Error(), "It has "+others[0]+" in it, for one") {
		t.Errorf("it ended with %v", err)
	}
	if res.Deleted != 0 || !isHere(filepath.Join(root, "a.txt")) {
		t.Errorf("result %+v", res)
	}
}

// A file that OneDrive has only online is fetched to be read. Windows takes that for a change to
// it, and every one of them was left behind as changed.
func TestAFileThatIsOnlyOnline(t *testing.T) {
	old := time.Now().AddDate(0, 0, -30).Truncate(time.Second)
	attributes := func(path string, to uint32) error {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		return windows.SetFileAttributes(name, to)
	}
	const all = "a folder" // where one that has changed stays by itself; of old files, all of them stay then
	for name, run := range map[string]func(to []Storage, root string, emit func(restic.Event)) (*Result, error){
		all: func(to []Storage, root string, emit func(restic.Event)) (*Result, error) {
			return Run(t.Context(), to, []string{root}, Options{}, emit)
		},
		"its old files": func(to []Storage, root string, emit func(restic.Event)) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"jpg"}, 24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(t.Context(), to, sel, Options{}, emit)
		},
	} {
		for what, touch := range map[string]bool{"fetched": false, "fetched and changed": true} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "Pictures")
				online, other := filepath.Join(root, "online.jpg"), filepath.Join(root, "other.jpg")
				write(t, online, "a picture", old)
				write(t, other, "another", old)
				if err := attributes(online, windows.FILE_ATTRIBUTE_ARCHIVE|windows.FILE_ATTRIBUTE_OFFLINE); err != nil {
					t.Fatal(err)
				}
				res, err := run(into(testRepo(t), testRepo(t)), root, onceStored(func() {
					if err := attributes(online, windows.FILE_ATTRIBUTE_ARCHIVE); err != nil {
						t.Error(err)
					}
					if touch {
						write(t, online, "a better picture", old)
					}
				}))
				switch {
				case touch && name != all:
					if err == nil || res.Deleted != 0 || err.Error() != "nothing was deleted here: "+online+" changed while it was stored" {
						t.Errorf("result %+v, %v", res, err)
					}
				case touch:
					if err != nil || res.Deleted != 1 || !slices.Equal(res.Kept, []Kept{{online, changed}}) {
						t.Errorf("result %+v, %v", res, err)
					}
				case err != nil || res.Deleted != 2 || isHere(online):
					t.Errorf("result %+v, %v", res, err)
				}
			})
		}
	}
}

// A drive that was pulled out while the storages were asked once more counted as emptied:
// "archived — 300 GB freed", and what is on it was never backed up again.
func TestADriveThatGoesAtTheEnd(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for name, marked := range map[string]bool{"while they are asked": false, "right after": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "Films")
			write(t, filepath.Join(root, "one.mkv"), "a film", old)
			unplug := func() {
				if err := os.Rename(root, root+", unplugged"); err != nil {
					t.Error(err)
				}
			}
			was := false
			res, err := Run(t.Context(), into(testRepo(t)), []string{root}, Options{
				At: func(at int) {
					if at == ThisPC && !marked {
						unplug()
					}
				},
				BeforeDelete: func([]Stored) error {
					if was = true; marked {
						unplug()
					}
					return nil
				},
			}, func(restic.Event) {})
			if gone, ok := errors.AsType[*GoneError](err); !ok || gone.Path != root || gone.Began || was != marked {
				t.Errorf("it ended with %v, and was marked: %v", err, was)
			}
			if res.Deleted != 0 || res.FreedBytes != 0 {
				t.Errorf("result %+v", res)
			}
		})
	}
}

// The deleting can be stopped, and it says so when the drive goes under it.
func TestDeletingEndsOnTheWay(t *testing.T) {
	stop := errors.New("somebody stopped it")
	for name, end := range map[string]func(cancel context.CancelCauseFunc, root string) error{
		"stopped": func(cancel context.CancelCauseFunc, _ string) error { cancel(stop); return nil },
		"the drive goes": func(_ context.CancelCauseFunc, root string) error {
			return os.Rename(root, root+", unplugged")
		},
		"somebody deletes it": func(_ context.CancelCauseFunc, root string) error {
			return os.Remove(filepath.Join(root, "1.txt"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "Work")
			var files []localFile
			for i := range 3 {
				p := filepath.Join(root, fmt.Sprintf("%d.txt", i))
				write(t, p, "x", time.Now())
				info, err := os.Lstat(p)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, localFile{path: p, size: 1, mtime: info.ModTime(), look: lookAt(p), root: root})
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			res := &Result{}
			d := newDeleting(res, files)
			if err := d.stored(ctx, files[0]); err != nil || res.Deleted != 1 || res.FreedBytes != 1 {
				t.Fatalf("the first: %v, %+v", err, res)
			}
			if err := end(cancel, root); err != nil {
				t.Fatal(err)
			}
			err := d.stored(ctx, files[1])
			skipped := d.skipped(ctx, files[1])
			switch name {
			case "stopped":
				if err != stop || skipped != stop || len(there(root, "0.txt", "1.txt")) != 1 {
					t.Errorf("it said %v and %v", err, skipped)
				}
			case "the drive goes":
				gone, ok := errors.AsType[*GoneError](err)
				if !ok || !gone.Began || !errors.As(skipped, new(*GoneError)) {
					t.Errorf("it said %v and %v", err, skipped)
				}
			default:
				if err := errors.Join(err, skipped, d.stored(ctx, files[2])); err != nil || res.Deleted != 2 {
					t.Errorf("it said %v, and %+v", err, res)
				}
			}
			if name != "somebody deletes it" && (res.Deleted != 1 || res.FreedBytes != 1 || res.SkippedFiles != 0) {
				t.Errorf("result %+v", res)
			}
		})
	}
}
