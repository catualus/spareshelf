package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// aged is a file of so many bytes that was last written to that long ago.
func aged(t *testing.T, path string, size int, ago time.Duration) {
	t.Helper()
	put(t, path, strings.Repeat("x", size))
	at := time.Now().Add(-ago)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// filesIn is every file in a folder, by its path from there.
func filesIn(t *testing.T, dir string) (all []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			all = append(all, filepath.ToSlash(p[len(dir)+1:]))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

var (
	pack     = strings.Repeat("ab", 32)
	onAServe = "data/ab/" + pack + "-restic-temp-" + strings.Repeat("0f", 16) // as restic names it on a server
	onADrive = "data/ab/" + pack + "-tmp-1234567890"                          // and on a drive
)

// What a backup that was cut off left half sent goes. Nothing else does, whatever it
// is called and however old it is, and neither does what may still be on its way.
func TestWhatIsLeftHalfSent(t *testing.T) {
	newProfile(t)
	const day = 24 * time.Hour
	goes := []string{onAServe, onADrive, "index/" + pack + "-tmp-1", "snapshots/" + pack + "-restic-temp-" + strings.Repeat("ab", 16)}
	stays := []string{
		"config", TermsFile, "keys/" + pack, "data/ab/" + pack, "index/" + pack, "snapshots/" + pack,
		pack + "-tmp-1", "keys/" + pack + "-tmp-1", "data/" + pack + "-tmp-1", "data/ab/cd/" + pack + "-tmp-1",
		"mine/data/ab/" + pack + "-tmp-1", "data/ab/" + pack + "-tmp-", "data/ab/" + pack + "-tmp-1.txt",
		"data/ab/letter-tmp-1", "data/ab/" + pack + "-restic-temp-1", "data/ab/" + strings.ToUpper(pack) + "-tmp-1",
		"data/ab/" + pack[2:] + "-tmp-1", "data/ab/" + pack + "-tmp-7/letter",
	}
	young := []string{"data/ab/" + pack + "-tmp-2", "data/ab/" + pack + "-restic-temp-" + strings.Repeat("1f", 16)}
	fill := func(dir string) {
		for _, name := range slices.Concat(goes, stays) {
			aged(t, filepath.Join(dir, filepath.FromSlash(name)), 1000, day+time.Hour)
		}
		for _, name := range young {
			aged(t, filepath.Join(dir, filepath.FromSlash(name)), 1000, day-time.Hour)
		}
	}
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: filepath.Join(root, "ann"), Start: "/"},
		"bob": {Password: "x", Root: filepath.Join(root, "bob"), Start: "/", ReadOnly: true},
	})
	server := func(user string) remote.Folder {
		t.Helper()
		d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: user, Secret: "x"}
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		f, err := filesOf(t.Context(), d.open("", r, NobodysPassword))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	for _, c := range []struct {
		name, dir string
		at        remote.Folder
		left      []string // of what should go
	}{
		{"on a drive", filepath.Join(root, "drive"), remote.Here(filepath.Join(root, "drive")), nil},
		{"on a server", filepath.Join(root, "ann", "spareshelf"), server("ann"), nil},
		{"where nothing can be deleted", filepath.Join(root, "bob", "spareshelf"), server("bob"), goes},
	} {
		t.Run(c.name, func(t *testing.T) {
			fill(c.dir)
			want := slices.Concat(stays, young, c.left)
			for range 2 {
				held, err := sweep(t.Context(), c.at)
				if err != nil || held != int64(1000*len(want)) {
					t.Errorf("%d files come to %d, %v", len(want), held, err)
				}
			}
			got := filesIn(t, c.dir)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("left are\n%s\nand should be\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}

	// Somebody who has the storage could put any number there.
	many := filepath.Join(root, "many")
	for i := range mostSwept + 5 {
		aged(t, filepath.Join(many, "data", "ab", fmt.Sprintf("%s-tmp-%d", pack, i)), 1, 2*day)
	}
	for _, want := range []int64{5, 0} {
		if held, err := sweep(t.Context(), remote.Here(many)); held != want || err != nil {
			t.Errorf("%d are left of too many, %v; it should be %d", held, err, want)
		}
	}
	if held, err := sweep(t.Context(), remote.Here(filepath.Join(root, "not there"))); held != 0 || err != nil {
		t.Errorf("a folder that is not there: %d, %v", held, err)
	}
}

// A cleanup clears it away on whatever storage it can stay behind on, and so does the
// next backup into somebody else's.
func TestWhoClearsUpWhatIsHalfSent(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/"}})
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	terms, err := NewTerms("Ann", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	onServer := func(folder string) Draft {
		return Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Folder: folder, Secret: "x"}
	}
	cleanUp := func(t *testing.T, repo *restic.Repo) {
		repo.Connections = 2 // the fewest that restic's prune takes
		res := maintenance.Prune(t.Context(), repo, maintenance.Window{Direct: true}, maintenance.Plan{}, "5G", nil)
		if err := res.Err(); err != nil {
			t.Error(err)
		}
	}
	backUp := func(t *testing.T, repo *restic.Repo) {
		src := put(t, filepath.Join(t.TempDir(), "kept", "a"), strings.Repeat("something", 1<<17))
		if _, err := repo.Backup(t.Context(), []string{src}, restic.BackupOptions{}, func(restic.Event) {}); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []struct {
		name  string
		d     Draft
		dir   string
		given *Terms
		does  func(*testing.T, *restic.Repo)
	}{
		{"a cleanup of a drive", Draft{Kind: KindFolder, Path: filepath.Join(root, "drive")}, "drive", nil, cleanUp},
		{"a cleanup of a server", onServer("mine"), "mine", nil, cleanUp},
		{"a backup into somebody else's", onServer("lent"), "lent", &terms, backUp},
	} {
		t.Run(c.name, func(t *testing.T) {
			password := NewPassword()
			r, err := c.d.Make(t.Context(), bin, password, c.given)
			if err != nil {
				t.Fatal(err)
			}
			r.Name, r.Secret = c.dir, "repo-"+c.dir
			if err := store.Set(r.Secret, password); err != nil {
				t.Fatal(err)
			}
			if r.Account != "" {
				if err := store.Set(r.AccountSecret(), "x"); err != nil {
					t.Fatal(err)
				}
			}
			at := func(name string) string { return filepath.Join(root, c.dir, filepath.FromSlash(name)) }
			before := filesIn(t, filepath.Join(root, c.dir))
			aged(t, at(onAServe), 1<<20, 25*time.Hour)
			aged(t, at(onADrive), 1<<20, time.Hour)
			repo := mustOpen(t, bin, r)
			c.does(t, repo)
			after := filesIn(t, filepath.Join(root, c.dir))
			if slices.Contains(after, onAServe) || !slices.Contains(after, onADrive) {
				t.Errorf("left are %q", after)
			}
			for _, name := range before {
				if !slices.Contains(after, name) {
					t.Errorf("%s is gone", name)
				}
			}
			if err := repo.AllThere(t.Context(), nil, func(restic.Event) {}); err != nil {
				t.Errorf("it is not whole any more: %v", err)
			}
		})
	}
}
