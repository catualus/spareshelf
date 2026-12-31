package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
)

// Most tests need storage, and have nothing to say about how it comes to be. Making it starts
// restic five times, which was over a quarter of all that they started it for. So build/tests has
// some made once, by the same Draft.Make, and given copies those. Whatever is about adding
// storage calls AddStorage itself, and so does everything where nobody made any.

const (
	makeReady  = "TEST_MAKE_READY"  // has this program make them in that folder, and nothing else
	readyAt    = "TEST_READY"       // where they are
	readyCount = 8                  // for one process; after that they are made as ever
	readyName  = "storage %d"       // the folder of one
	readyID    = "id of storage %d" // and the file with its ID, which no two of them share
)

// ready is which of them comes next. None is given out twice by a process, since storage is known
// by its ID.
var ready struct {
	sync.Mutex
	dir, bin string
	next     int
}

// resticHere is where restic is in the profile that all tests begin with.
func resticHere() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
}

// sameProgram is for restic, which is there under several names.
func sameProgram(a, b string) bool {
	one, err := os.Stat(a)
	other, err2 := os.Stat(b)
	return err == nil && err2 == nil && os.SameFile(one, other)
}

func makeThemReady(dir string) error {
	made := make([]error, readyCount)
	var wg sync.WaitGroup
	for i := range readyCount {
		wg.Go(func() {
			d := storage.Draft{Kind: storage.KindFolder, Path: filepath.Join(dir, fmt.Sprintf(readyName, i))}
			r, err := d.Make(context.Background(), resticHere(), storagePassword, nil)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, fmt.Sprintf(readyID, i)), []byte(r.ID), 0o600)
			}
			made[i] = err
		})
	}
	wg.Wait()
	return errors.Join(made...)
}

// takeReady is makeNew with one of them, or else as it is anywhere.
func takeReady(ctx context.Context, d storage.Draft, bin, password string) (config.Repo, error) {
	ready.Lock()
	defer ready.Unlock()
	really := func() (config.Repo, error) { return d.Make(ctx, bin, password, nil) }
	// With another restic, a test wants to know what that is asked for.
	if ready.dir == "" || ready.next == readyCount || !sameProgram(bin, ready.bin) || password != storagePassword {
		return really()
	}
	r, err := d.Repo()
	if err != nil {
		return config.Repo{}, err
	}
	if there, err := os.ReadDir(r.URL); err == nil && len(there) > 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		return really()
	}
	id, err := os.ReadFile(filepath.Join(ready.dir, fmt.Sprintf(readyID, ready.next)))
	if err == nil {
		err = os.CopyFS(r.URL, os.DirFS(filepath.Join(ready.dir, fmt.Sprintf(readyName, ready.next))))
	}
	if err != nil {
		return config.Repo{}, err
	}
	ready.next++
	r.ID = string(id)
	return r, nil
}

// What a test is given is the same as if it had been made for it.
func TestReadyStorageIsLikeAnyOther(t *testing.T) {
	a, _ := freshPC(t)
	ready.Lock()
	dir, before := ready.dir, ready.next
	ready.Unlock()
	if dir == "" {
		t.Skip("nobody made any; build/tests does")
	}
	taken := given(t, a, "Taken", filepath.Join(t.TempDir(), "taken"))
	second := given(t, a, "Second", filepath.Join(t.TempDir(), "second"))
	if ready.next != before+2 && ready.next != readyCount {
		t.Errorf("%d were taken, and not two", ready.next-before)
	}
	own := filepath.Join(t.TempDir(), "made")
	if got := a.AddStorage(storage.Draft{Kind: storage.KindFolder, Path: own}, "Made", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	made, _ := settings(t, a).Repo("Made")
	if taken.ID == "" || taken.ID == second.ID || taken.ID == made.ID {
		t.Errorf("the IDs are %q, %q and %q", taken.ID, second.ID, made.ID)
	}
	for _, r := range []config.Repo{taken, second, made} {
		repo := opened(t, a, r.Name)
		if id, err := repo.ID(t.Context()); err != nil || id != r.ID {
			t.Errorf("%s says that it is %q, and the settings %q: %v", r.Name, id, r.ID, err)
		}
		if err := repo.TryWriting(t.Context()); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
		if found, err := repo.Look(t.Context()); err != nil || found != restic.FoundOpen {
			t.Errorf("%s: %v, %v", r.Name, found, err)
		}
	}
	made.ID, made.Name, made.URL, made.Secret = taken.ID, taken.Name, taken.URL, taken.Secret
	if fmt.Sprintf("%+v", made) != fmt.Sprintf("%+v", taken) {
		t.Errorf("the settings have\n%+v\nof the one that was taken, and of the other\n%+v", taken, made)
	}
	count := func(dir string) string {
		var n []string
		for _, sub := range []string{"keys", "snapshots", "index", "data", "locks"} {
			in, _ := os.ReadDir(filepath.Join(dir, sub))
			n = append(n, fmt.Sprint(sub, " ", len(in)))
		}
		return fmt.Sprint(n)
	}
	if a, b := count(taken.URL), count(made.URL); a != b {
		t.Errorf("there is %s in the one that was taken, and %s in the other", a, b)
	}
}
