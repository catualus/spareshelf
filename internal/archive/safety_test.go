package archive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/restic"
)

// Some programs write into a file and put its date back: a VeraCrypt container
// is the same size and date for years. A backup takes such a file for the one
// it already has, so its archive held last month's contents, and deleting the
// file lost this month's.
func TestAnArchiveHoldsWhatIsOnDiskNow(t *testing.T) {
	ctx := context.Background()
	old := time.Now().AddDate(0, 0, -30).Truncate(time.Second)
	const then, now = "secrets of last month", "secrets of this month"
	for name, run := range map[string]func(repo *restic.Repo, root string) (*Result, error){
		"a folder": func(repo *restic.Repo, root string) (*Result, error) {
			return Run(ctx, into(repo), []string{root}, Options{Tags: []string{restic.ArchiveTag}}, func(restic.Event) {})
		},
		"its old files": func(repo *restic.Repo, root string) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"hc"}, 14*24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(ctx, into(repo), sel, Options{Tags: []string{restic.ArchiveTag}}, func(restic.Event) {})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := testRepo(t)
			root := filepath.Join(t.TempDir(), "Private")
			box := filepath.Join(root, "container.hc")
			write(t, box, then, old)
			// The same backup its archive would be compared with.
			if name == "a folder" {
				_, err := repo.Backup(ctx, []string{root}, restic.BackupOptions{}, func(restic.Event) {})
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := run(repo, root); err != nil {
				t.Fatal(err)
			}
			write(t, box, now, old)

			res, err := run(repo, root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(box); !os.IsNotExist(err) {
				t.Fatalf("the file was to go: %v", err)
			}
			got, _, err := repo.ReadFile(ctx, res.In[0].SnapshotID, box, 1<<20)
			if err != nil || string(got) != now {
				t.Errorf("the archive holds %q (%v), and the file is gone; want %q", got, err, now)
			}
		})
	}
}

// refused are both ways to archive a folder, where neither is to come as far as deleting
// anything.
func refused(t *testing.T) map[string]func(repo *restic.Repo, root string) (*Result, error) {
	ways := map[string]func(repo *restic.Repo, root string) (*Result, error){}
	for name, run := range refusedBy(t) {
		ways[name] = func(repo *restic.Repo, root string) (*Result, error) { return run(into(repo), root, nil) }
	}
	return ways
}

// refusedBy is refused with any number of storages, and at is told how far it comes.
func refusedBy(t *testing.T) map[string]func(to []Storage, root string, at func(int)) (*Result, error) {
	ctx := context.Background()
	tags := []string{restic.ArchiveTag, "source=src-films"}
	return map[string]func(to []Storage, root string, at func(int)) (*Result, error){
		"a folder": func(to []Storage, root string, at func(int)) (*Result, error) {
			return Run(ctx, to, []string{root}, Options{Tags: tags, At: at, BeforeDelete: func([]Stored) error {
				t.Error("the folder was about to be marked as archived")
				return errors.New("no")
			}}, func(restic.Event) {})
		},
		"its old files": func(to []Storage, root string, at func(int)) (*Result, error) {
			sel, err := SelectAged([]string{root}, nil, []string{"mkv"}, 24*time.Hour, time.Now())
			if err != nil {
				return nil, err
			}
			return RunFiles(ctx, to, sel, Options{Tags: tags, At: at}, func(restic.Event) {})
		},
	}
}

// Storage can lose what is in it and keep the lists of it: a disk that is breaking,
// or an owner who made room. restic goes by the lists and sends nothing again, so
// the archive of a folder that had been backed up before deleted the last copy.
func TestWhatTheStorageLostStaysHere(t *testing.T) {
	ctx := context.Background()
	for name, run := range refused(t) {
		for what, lose := range map[string]func(pack string) error{
			"gone":      os.Remove,
			"cut short": func(pack string) error { return os.Truncate(pack, 1<<20) },
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				repo := testRepo(t)
				film := filepath.Join(t.TempDir(), "Films", "one.mkv")
				data := make([]byte, 3<<20)
				rand.Read(data)
				write(t, film, string(data), time.Now().AddDate(0, 0, -2))
				if _, err := repo.Backup(ctx, []string{filepath.Dir(film)}, restic.BackupOptions{}, func(restic.Event) {}); err != nil {
					t.Fatal(err)
				}
				// The list of the files is a far smaller one, and stays.
				packs := large(t, repo)
				if len(packs) == 0 {
					t.Fatal("nothing was stored")
				}
				for _, p := range packs {
					if err := errors.Join(os.Chmod(p, 0o600), lose(p)); err != nil {
						t.Fatal(err)
					}
				}

				_, err := run(repo, filepath.Dir(film))
				var lost *LostError
				if !errors.As(err, &lost) || !strings.Contains(lost.Found.Error(), filepath.Base(packs[0])[:8]) {
					t.Errorf("archiving said: %v", err)
				}
				if _, err := os.Stat(film); err != nil {
					t.Errorf("the storage does not have the film, and it is gone here too: %v", err)
				}
			})
		}
	}
}

// Storage that goes away between the storing and the looking whether it is all there
// leaves the folder here, and whoever wanted it moved is told that first. It is asked
// twice: for what is in the backup, and whether it still has all of that.
func TestStorageThatGoesAwayLeavesTheFolderHere(t *testing.T) {
	for at := 1; at <= 2; at++ {
		repo := testRepo(t)
		film := filepath.Join(t.TempDir(), "Films", "one.mkv")
		write(t, film, "a film", time.Now().AddDate(0, 0, -2))
		asked := 0
		_, err := Run(t.Context(), into(repo), []string{filepath.Dir(film)}, Options{Tags: []string{restic.ArchiveTag}}, func(ev restic.Event) {
			if _, ok := ev.(restic.Confirming); ok {
				if asked++; asked == at {
					if err := os.Rename(repo.URL, repo.URL+" in a pocket"); err != nil {
						t.Error(err)
					}
				}
			}
		})
		var said *restic.SaidError
		if asked != at || !errors.As(err, &said) || !strings.Contains(said.Says, "nothing was deleted") {
			t.Errorf("gone when it was asked for the %d. of %d times, archiving said: %v", at, asked, err)
		}
		if _, err := os.Stat(film); err != nil {
			t.Errorf("nobody knows whether the storage has the film, and it is gone here: %v", err)
		}
	}
}

// Storage that somebody lent this PC ends, and mostly that is known before anything in it
// is deleted. A folder that is only there by then would be lost.
func TestStorageThatEndsLeavesTheFolderHere(t *testing.T) {
	for name, run := range refused(t) {
		for what, over := range map[string]bool{"stopped": false, "taken back": true, "no answer": false} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				repo := testRepo(t)
				film := filepath.Join(t.TempDir(), "Films", "one.mkv")
				write(t, film, "a film", time.Now().AddDate(0, 0, -2))
				says := errors.New(what)
				repo.Lent = func(context.Context) (restic.Word, error) {
					if what == "no answer" {
						return restic.Word{}, says
					}
					return restic.Word{Closed: says, Over: over}, nil
				}
				_, err := run(repo, filepath.Dir(film))
				var said *restic.SaidError
				if !errors.Is(err, says) || !over && (!errors.As(err, &said) || said.Says != "nothing was deleted here") {
					t.Errorf("archiving said: %v", err)
				}
				if _, err := os.Stat(film); err != nil {
					t.Errorf("the film is gone here: %v", err)
				}

				repo.Lent = func(context.Context) (restic.Word, error) { return restic.Word{}, nil }
				if _, err := Run(t.Context(), into(repo), []string{filepath.Dir(film)}, Options{}, func(restic.Event) {}); err != nil {
					t.Errorf("with nothing said against it: %v", err)
				}
				if _, err := os.Stat(film); !os.IsNotExist(err) {
					t.Errorf("the film was to go: %v", err)
				}
			})
		}
	}
}

// The backups can be out of reach by the very last moment, with everything there and all of it
// checked: whoever lent the storage took it back just then, or took the key away.
func TestStorageThatEndsAtTheLastMomentLeavesTheFolderHere(t *testing.T) {
	taken := errors.New("they have taken it back")
	for name, run := range refused(t) {
		for what, end := range map[string]struct {
			do   func(repo *restic.Repo) error
			says error
			over bool
			want string
		}{
			"taken back": {func(*restic.Repo) error { return nil }, taken, true, taken.Error()},
			// Nothing says so, and that is what a storage without any terms says as well.
			"the key is gone": {func(r *restic.Repo) error { return os.RemoveAll(filepath.Join(r.URL, "keys")) },
				nil, false, "what was just stored does not open any more"},
			"it is empty": {func(r *restic.Repo) error { return os.Rename(r.URL, r.URL+" of somebody else") },
				nil, false, "what was just stored does not open any more"},
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				repo := testRepo(t)
				film := filepath.Join(t.TempDir(), "Films", "one.mkv")
				write(t, film, "a film", time.Now().AddDate(0, 0, -2))
				asked := 0
				repo.Lent = func(context.Context) (restic.Word, error) {
					if asked++; asked == 1 {
						return restic.Word{}, nil // at the end of the backup
					}
					return restic.Word{Closed: end.says, Over: end.over}, end.do(repo)
				}
				_, err := run(repo, filepath.Dir(film))
				var said *restic.SaidError
				if !errors.As(err, &said) || said.Says != "nothing was deleted here" || said.Err.Error() != end.want {
					t.Errorf("archiving said: %v", err)
				}
				if asked != 2 {
					t.Errorf("they were asked %d times", asked)
				}
				if _, err := os.Stat(film); err != nil {
					t.Errorf("the film is gone here: %v", err)
				}
			})
		}
	}
}

// large is the files in a storage that have more in them than lists.
func large(t *testing.T, repo *restic.Repo) (packs []string) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(repo.URL, "data"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil && info.Size() > 1<<20 {
			packs = append(packs, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return packs
}

// What a backup that was cut off left in the storage is in no list. That is no
// damage, and no reason to keep a folder here.
func TestLeftoversDoNotKeepAFolderHere(t *testing.T) {
	repo := testRepo(t)
	film := filepath.Join(t.TempDir(), "Films", "one.mkv")
	write(t, film, "a film", time.Now().Add(-time.Hour))
	name := strings.Repeat("ab", 32)
	write(t, filepath.Join(repo.URL, "data", name[:2], name), "half of something", time.Now())
	if _, err := Run(t.Context(), into(repo), []string{filepath.Dir(film)}, Options{}, func(restic.Event) {}); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(film); !os.IsNotExist(err) {
		t.Errorf("the film was to go: %v", err)
	}
}

// What a restore was cut off with is in no backup, and may be gone on from. It is no reason to
// keep the folder that it is in here, and does not go with that.
func TestWhatARestoreLeftStays(t *testing.T) {
	root, old := filepath.Join(t.TempDir(), "Films"), time.Now().Add(-time.Hour)
	film, half := filepath.Join(root, "one.mkv"), filepath.Join(root, ".filesync-restore-desk-1-1", "C", "two.mkv")
	write(t, film, "a film", old)
	write(t, half, "half a film", old)
	res, err := Run(t.Context(), into(testRepo(t)), []string{root}, Options{Excludes: []string{"*.mkv.part"}}, func(restic.Event) {})
	if err != nil || res.KeptFiles != 0 {
		t.Errorf("result %+v, %v", res, err)
	}
	if _, err := os.Stat(film); !os.IsNotExist(err) {
		t.Errorf("the film was to go: %v", err)
	}
	if _, err := os.Stat(half); err != nil {
		t.Errorf("what the restore had fetched went with it: %v", err)
	}
}

// Taking a key off this PC is the key vault's to do, after reading the other
// copy. One that lay in a folder the list skips went with the build output:
// a signing key in "build", kept on a USB stick that had since been lost.
func TestAKeyInASkippedFolderStays(t *testing.T) {
	repo := testRepo(t)
	root := filepath.Join(t.TempDir(), "Work")
	old := time.Now().Add(-time.Hour)
	at := func(rel string) string { return filepath.Join(root, "app", "build", rel) }
	usbOnly, online, folder := at("release.keystore"), at("upload.jks"), at("ssh")
	write(t, filepath.Join(root, "app", "main.go"), "package main", old)
	write(t, at("main.exe"), "made again in a minute", old)
	stay := []string{
		usbOnly, online, filepath.Join(folder, "id_ed25519"),
		usbOnly + ".before-restore", online + ".unprotected-20261201",
	}
	for _, p := range stay {
		write(t, p, "a key", old)
	}
	repo.Never = []string{strings.ToUpper(usbOnly)} // Windows: case is not identity
	repo.Aside = []string{usbOnly, online, folder}

	// It is enough that one of the storages is told of them.
	res, err := Run(context.Background(), into(repo, testRepo(t)), []string{root}, Options{
		Excludes: []string{"**/build/**"}, Free: []string{"**/build/**"},
	}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range stay {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went with the skipped files", filepath.Base(p))
		}
	}
	if _, err := os.Stat(at("main.exe")); !os.IsNotExist(err) {
		t.Error("the build output beside them was to go")
	}
	if res.SkippedFiles != 1 || res.LeftFiles != 0 || res.KeptFiles != 0 || res.Keys != int64(len(stay)) {
		t.Errorf("result %+v; want 1 skipped one gone, and %d keys here", res, len(stay))
	}
}

// Whether a file counts as skipped decides whether it may be deleted while it
// is in no backup, so it must never say so of one restic would have stored.
// Measured against restic itself, one pattern at a time.
func TestNothingResticStoresCountsAsSkipped(t *testing.T) {
	ctx := context.Background()
	repo := testRepo(t)
	base := t.TempDir()
	rels := []string{
		`a.txt`, `a.tmp`, `B.TMP`, `.tmp`, `c.tmp.txt`, `d.tar.gz`, `g.obj`, `desktop.ini`, `s1\Desktop.ini`,
		`one\build\x.txt`, `two\Build\x.txt`, `four\ build\x.txt`, `five\build`, `six\builds\x.txt`,
		`eight\build\sub\deep.txt`, `nine\sub\build.txt`,
		`v1\vendor\bundle\x.rb`, `v2\Vendor\bundle\x.rb`, `v3\vendor\x\bundle\x.rb`, `v4\vendor\bundle`, `v5\bundle\vendor\x.rb`,
		`m\.m2\repository\j.jar`, `m2\.m2\settings.xml`, `n\foo.tmp\inside.txt`, `k\Keys [x]\k.txt`, `k\Keys x\k.txt`,
	}
	// The second lies in a folder whose name is skipped, which does not count.
	roots := []string{filepath.Join(base, "Home"), filepath.Join(base, "build", "Photos")}
	for _, root := range roots {
		for _, r := range rels {
			write(t, filepath.Join(root, r), r, time.Now())
		}
	}
	// One restic by itself makes the cache. Of all those below, which begin at once, one can
	// come upon it half made.
	if _, err := repo.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}

	var ours []string
	for _, s := range config.Skips() {
		ours = append(ours, s.Patterns...)
	}
	lists := [][]string{
		ours,
		{"*.tmp", "!a.tmp"}, {"**/build/**", "!**/deep.txt"}, {"!a.tmp", "*.tmp"},
		{" *.tmp"}, {"*.tmp "}, {"**/build/** "}, {"**/ build/**"}, {"**/build /**"},
		{"*"}, {"**"}, {"**/**"}, {"*."}, {"*.*"}, {"**/*.tmp"}, {"*.TMP"}, {"*.tar.gz"}, {"*.gz"},
		{"build"}, {"**/build"}, {"/build/**"}, {"**//build/**"}, {"**/./build/**"}, {"**/../build/**"}, {`**\build\**`},
		{"**/vendor/bundle/**"}, {"**/vendor//bundle/**"}, {"**/foo.tmp/**"}, {"**/Keys [x]/**"}, {"**/.tmp"},
	}
	for i, list := range lists {
		name := fmt.Sprintf("%q", list)
		if i == 0 {
			name = "everything on offer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sum, err := repo.Backup(ctx, roots, restic.BackupOptions{Excludes: list}, func(restic.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			var stored []string
			if err := repo.WalkSnapshot(ctx, sum.SnapshotID, func(e restic.Entry) {
				stored = append(stored, strings.ToLower(restic.LocalPath(e.Path)))
			}); err != nil {
				t.Fatal(err)
			}
			m := excludes.NewExact(list)
			for _, root := range roots {
				for _, r := range rels {
					p := filepath.Join(root, r)
					if by := m.Which(r); by != "" && slices.Contains(stored, strings.ToLower(p)) {
						t.Errorf("%s is in the backup, and counts as skipped by %q", p, by)
					}
				}
			}
		})
	}
}
