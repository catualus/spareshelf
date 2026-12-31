package archive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/catualus/spareshelf/internal/restic"
	"golang.org/x/sys/windows"
)

// A folder that goes to two storages is in both before anything of it is deleted, and both
// are asked once more, right before that, whether they have it all. The first can have had
// it for hours by then.
func TestAFolderIsArchivedToAllOfItsStorages(t *testing.T) {
	old := time.Now().AddDate(0, 0, -30).Truncate(time.Second)
	for name, run := range map[string]func(to []Storage, root string, opt Options) (*Result, error){
		"a folder": func(to []Storage, root string, opt Options) (*Result, error) {
			return Run(t.Context(), to, []string{root}, opt, func(restic.Event) {})
		},
		"its old files": func(to []Storage, root string, opt Options) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"mkv"}, 24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(t.Context(), to, sel, opt, func(restic.Event) {})
		},
	} {
		t.Run(name, func(t *testing.T) {
			one, two := testRepo(t), testRepo(t)
			root := filepath.Join(t.TempDir(), "Films")
			films := []string{filepath.Join(root, "one.mkv"), filepath.Join(root, "more", "two.mkv")}
			for _, film := range films {
				write(t, film, "a film: "+film, old)
			}
			here := func() bool {
				return !slices.ContainsFunc(films, func(film string) bool { _, err := os.Stat(film); return err != nil })
			}
			var went []int
			marked := 0
			res, err := run(into(one, two), root, Options{
				Tags: []string{restic.ArchiveTag},
				At: func(i int) {
					if !here() {
						t.Errorf("a film is gone before step %d, after %v", i, went)
					}
					went = append(went, i)
				},
				BeforeDelete: func(in []Stored) error {
					marked++
					if len(in) != 2 || !here() {
						t.Errorf("it is about to be deleted with %+v stored", in)
					}
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(went, []int{0, 1, 0, 1, ThisPC}) || marked != 1 && name == "a folder" {
				t.Errorf("it went by %v, and was marked %d times", went, marked)
			}
			if len(res.In) != 2 || res.In[0].Storage != "one" || res.In[1].Storage != "two" || res.Deleted != 2 {
				t.Fatalf("result %+v", res)
			}
			for i, repo := range []*restic.Repo{one, two} {
				if in := res.In[i]; in.Files != 2 || in.Bytes != res.FreedBytes {
					t.Errorf("%s has %+v, and %d bytes were freed", in.Storage, in, res.FreedBytes)
				}
				for _, film := range films {
					got, _, err := repo.ReadFile(t.Context(), res.In[i].SnapshotID, film, 1<<20)
					if err != nil || string(got) != "a film: "+film {
						t.Errorf("storage %d has %q of %s, %v", i, got, film, err)
					}
				}
			}
			for _, film := range films {
				if _, err := os.Stat(film); !os.IsNotExist(err) {
					t.Errorf("%s was to go: %v", film, err)
				}
			}
		})
	}
}

// The folder is looked through before each storage gets it, for minutes if it is a large one.
// It is said when that begins and ends, and a cancel meanwhile ends it all right there.
func TestAnArchiveIsStoppedWhileItLooks(t *testing.T) {
	one, two := testRepo(t), testRepo(t)
	root := filepath.Join(t.TempDir(), "Films")
	film := filepath.Join(root, "one.mkv")
	write(t, film, "a film", time.Now())
	ctx, stop := context.WithCancelCause(t.Context())
	stopped := errors.New("stopped")
	var went []string
	_, err := Run(ctx, into(one, two), []string{root}, Options{
		At: func(i int) { went = append(went, fmt.Sprint("at ", i)) },
		Looking: func(on bool) {
			if went = append(went, fmt.Sprint(on)); on && slices.Contains(went, "at 1") {
				stop(stopped)
			}
		},
	}, func(restic.Event) {})
	if !errors.Is(err, stopped) || !slices.Equal(went, []string{"at 0", "true", "false", "at 1", "true"}) {
		t.Errorf("it went by %q and ended with %v", went, err)
	}
	if _, err := os.Stat(film); err != nil {
		t.Errorf("the film is gone: %v", err)
	}
	for i, repo := range []*restic.Repo{one, two} {
		if snaps, err := repo.Snapshots(t.Context()); err != nil || len(snaps) != 1-i {
			t.Errorf("storage %d has %d backup(s): %v", i+1, len(snaps), err)
		}
	}
}

// Storing a folder in the second storage begins when the first is done, which can take
// hours, and people go on working in it. What the two do not both have as it is here stays.
func TestWhatOnlyOneStorageHasStaysHere(t *testing.T) {
	one, two := testRepo(t), testRepo(t)
	root := filepath.Join(t.TempDir(), "Work")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	at := func(name string) string { return filepath.Join(root, name) }
	for _, name := range []string{"done.txt", "longer.txt", "dated.txt", "moved.txt", "open.txt", "back.tmp", "old.tmp"} {
		write(t, at(name), "as it was", old)
	}
	var lock windows.Handle
	unlock := func() {
		if lock != 0 {
			windows.CloseHandle(lock)
			lock = 0
		}
	}
	defer unlock()
	// Open in a program that lets nobody else read it, while the first is stored.
	name, err := windows.UTF16PtrFromString(at("open.txt"))
	if err == nil {
		lock, err = windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	}
	if err != nil {
		t.Fatal(err)
	}

	step := 0
	res, err := Run(t.Context(), into(one, two), []string{root}, Options{
		Excludes: []string{"*.tmp"}, Free: []string{"*.tmp"},
		At: func(int) {
			if step++; step != 2 {
				return
			}
			unlock()
			write(t, at("longer.txt"), "as it was, and then some", old)
			write(t, at("dated.txt"), "as it was", old.Add(time.Minute))
			write(t, at("new.txt"), "it was not there", old)
			if err := os.Rename(at("moved.txt"), filepath.Join(filepath.Dir(root), "moved.txt")); err != nil {
				t.Error(err)
			}
		},
	}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	for name, stays := range map[string]bool{
		"done.txt": false, "old.tmp": false, "back.tmp": false,
		"longer.txt": true, "dated.txt": true, "new.txt": true, "open.txt": true,
	} {
		if _, err := os.Stat(at(name)); (err == nil) != stays {
			t.Errorf("%s: %v; is it to stay: %v", name, err, stays)
		}
	}
	if res.Deleted != 1 || res.KeptFiles != 4 || res.SkippedFiles != 2 || res.LeftFiles != 0 || res.In[0].Files != 4 || res.In[1].Files != 5 {
		t.Errorf("result %+v", res)
	}
	if !slices.Equal(res.Kept, []Kept{
		{at("dated.txt"), changed}, {at("longer.txt"), changed}, {at("new.txt"), came}, {at("open.txt"), notStored},
	}) || len(res.Warnings) != 4 || res.Warnings[2] != at("new.txt")+" is still here: came meanwhile" {
		t.Errorf("kept %+v, warnings %q", res.Kept, res.Warnings)
	}
}

// Some programs write into a file and leave its size and date as they were. One that was used
// while it was being archived was in the storages as it had been before, if it was the same in
// both at all, and it was deleted here. Windows counts what is done to a file, and it still
// does when it has been told to leave all the times of that file alone.
func TestAFileThatIsUsedMeanwhileStaysHere(t *testing.T) {
	old := time.Now().AddDate(0, 0, -30).Truncate(time.Second)
	use := func(t *testing.T, box, now string) {
		name, err := windows.UTF16PtrFromString(box)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		times := struct {
			created, read, written, changed int64
			attributes                      uint32
		}{0, -1, -1, -1, 0}
		var n uint32
		if err := errors.Join(windows.SetFileInformationByHandle(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&times)), uint32(unsafe.Sizeof(times))),
			windows.WriteFile(h, []byte(now), &n, nil)); err != nil {
			t.Fatal(err)
		}
	}
	for name, run := range map[string]func(to []Storage, root string, at func(int)) (*Result, error){
		"a folder": func(to []Storage, root string, at func(int)) (*Result, error) {
			return Run(t.Context(), to, []string{root}, Options{At: at}, func(restic.Event) {})
		},
		"its old files": func(to []Storage, root string, at func(int)) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"hc"}, 24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(t.Context(), to, sel, Options{At: at}, func(restic.Event) {})
		},
	} {
		for step, when := range map[int]string{
			2: "before the second storage is sent it", 3: "once both have it", 4: "while the second is asked", 5: "right before it goes",
		} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "Private")
				box, other := filepath.Join(root, "container.hc"), filepath.Join(root, "other.hc")
				write(t, box, "secrets of monday", old)
				write(t, other, "nobody opens this", old)
				steps := 0
				res, err := run(into(testRepo(t), testRepo(t)), root, func(int) {
					if steps++; steps == step {
						use(t, box, "secrets of friday")
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(box); err != nil || !info.ModTime().Equal(old) {
					t.Fatalf("the one that was used is to be here still, and as old as it was: %v", err)
				}
				if got, err := os.ReadFile(box); string(got) != "secrets of friday" {
					t.Errorf("it holds %q, %v", got, err)
				}
				if _, err := os.Stat(other); !os.IsNotExist(err) {
					t.Errorf("the other one was to go: %v", err)
				}
				if res.Deleted != 1 || res.KeptFiles != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "changed") {
					t.Errorf("result %+v", res)
				}
			})
		}
	}
}

// One of a source's folders can be on a drive that is pulled out while the archive is on its
// way, which takes hours. The storages that came after went without it, and were written down
// as having all of it: deleting it from the only one that did asked nobody.
func TestAFolderThatGoesMeanwhileStopsItsArchive(t *testing.T) {
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for name, c := range map[string]struct {
		step  int // when it goes, or 0 for once the second storage has been sent everything
		in    int // how many storages have something by then
		turns int // how often it was the turn of one: nothing is read back for hours after that
	}{
		"before the first storage is sent it":  {1, 0, 1},
		"before the second storage is sent it": {2, 1, 2},
		"once the second has it":               {0, 2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pc, drive := filepath.Join(t.TempDir(), "Work"), filepath.Join(t.TempDir(), "Work on the drive")
			here := filepath.Join(pc, "here.txt")
			write(t, here, "on the PC", old)
			write(t, filepath.Join(drive, "there.txt"), "on the drive", old)
			unplug := func() {
				if err := os.Rename(drive, drive+", unplugged"); err != nil {
					t.Error(err)
				}
			}
			steps, stored := 0, 0
			res, err := Run(t.Context(), into(testRepo(t), testRepo(t)), []string{pc, drive}, Options{
				At: func(int) {
					if steps++; steps == c.step {
						unplug()
					}
				},
				BeforeDelete: func(in []Stored) error {
					t.Errorf("it is about to be deleted with %+v stored", in)
					return nil
				},
			}, func(ev restic.Event) {
				if _, ok := ev.(restic.BackupSummary); ok {
					if stored++; stored == 2 && c.step == 0 {
						unplug()
					}
				}
			})
			if gone, ok := errors.AsType[*GoneError](err); !ok || gone.Path != drive || !errors.Is(err, os.ErrNotExist) {
				t.Errorf("archiving said: %v", err)
			}
			if len(res.In) != c.in || res.Deleted != 0 || steps != c.turns {
				t.Errorf("result %+v after %d turns, want it in %d after %d", res, steps, c.in, c.turns)
			}
			if _, err := os.Stat(here); err != nil {
				t.Errorf("the folder that is here still has lost a file: %v", err)
			}
		})
	}
}

// Whichever storage it is that goes wrong, and however late, the folder stays here, and it
// comes out which one it was and what the others have by then.
func TestAStorageThatFailsKeepsTheFolderHere(t *testing.T) {
	type breaks func(t *testing.T, repo *restic.Repo, film string)
	for what, c := range map[string]struct {
		do    breaks
		steps [2][]int // how far it comes with the first at fault, and with the second
		in    [2]int   // how many have the folder then
		says  func(error) bool
	}{
		"it is not there": {
			func(t *testing.T, repo *restic.Repo, _ string) { repo.URL += " elsewhere" },
			[2][]int{{0}, {0, 1}}, [2]int{0, 1},
			func(err error) bool { return strings.Contains(err.Error(), "archive: ") },
		},
		"it has lost something": {
			func(t *testing.T, repo *restic.Repo, film string) {
				if _, err := repo.Backup(t.Context(), []string{filepath.Dir(film)}, restic.BackupOptions{}, func(restic.Event) {}); err != nil {
					t.Fatal(err)
				}
				for _, p := range large(t, repo) {
					if err := errors.Join(os.Chmod(p, 0o600), os.Remove(p)); err != nil {
						t.Fatal(err)
					}
				}
			},
			[2][]int{{0, 1, 0}, {0, 1, 0, 1}}, [2]int{2, 2},
			func(err error) bool { return errors.As(err, new(*LostError)) },
		},
	} {
		for name, run := range refusedBy(t) {
			for i, which := range []string{"the first", "the second"} {
				t.Run(what+", "+which+", "+name, func(t *testing.T) {
					t.Parallel()
					repos := []*restic.Repo{testRepo(t), testRepo(t)}
					film := filepath.Join(t.TempDir(), "Films", "one.mkv")
					data := make([]byte, 3<<20)
					rand.Read(data)
					write(t, film, string(data), time.Now().AddDate(0, 0, -2))
					c.do(t, repos[i], film)
					var went []int
					res, err := run(into(repos...), filepath.Dir(film), func(at int) { went = append(went, at) })
					if err == nil || !c.says(err) {
						t.Errorf("archiving said: %v", err)
					}
					if !slices.Equal(went, c.steps[i]) || went[len(went)-1] != i {
						t.Errorf("it came as far as %v, want %v", went, c.steps[i])
					}
					if len(res.In) != c.in[i] || res.Deleted != 0 || res.FreedBytes != 0 {
						t.Errorf("result %+v, want %d stored and nothing deleted", res, c.in[i])
					}
					if _, err := os.Stat(film); err != nil {
						t.Errorf("one of the storages does not have the film, and it is gone here: %v", err)
					}
				})
			}
		}
	}
}
