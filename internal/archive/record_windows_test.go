package archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
	"golang.org/x/sys/windows"
)

// heldOpen has a program open a file, which lets others do with it what share says. let
// closes it again.
func heldOpen(t *testing.T, path string, share uint32) (let func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	var h windows.Handle
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h, err = windows.CreateFile(name, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
		// A scanner looks at files that were just written.
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	let = func() {
		if h != 0 {
			windows.CloseHandle(h)
			h = 0
		}
	}
	t.Cleanup(let)
	return let
}

// The caller is told where the files are going before any is deleted. Recording it only
// after a clean finish left a half-emptied folder with nothing saying which snapshot held
// the rest.
//
// One that some program has open then stays, and it alone. It used to be the end of the
// deleting: after hours of storing, most of the folder was still here because of one file.
func TestRunRecordsTheSnapshotBeforeDeleting(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "Docs")
	old := time.Now().Add(-time.Hour)
	all := []string{"a.txt", "b.txt", "z.txt"}
	for _, n := range all {
		write(t, filepath.Join(root, n), n, old)
	}
	inUse := filepath.Join(root, "a.txt")

	var recorded string
	var let func()
	res, err := Run(ctx, into(repo), []string{root}, Options{
		BeforeDelete: func(in []Stored) error {
			for _, n := range all {
				if _, err := os.Stat(filepath.Join(root, n)); err != nil {
					t.Errorf("%s was gone before the snapshot was recorded", n)
				}
			}
			recorded = in[0].SnapshotID
			// Opened without sharing delete, as an editor holding the file does.
			let = heldOpen(t, inUse, windows.FILE_SHARE_READ)
			return nil
		},
	}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if recorded == "" || len(res.In) != 1 || res.In[0].SnapshotID != recorded {
		t.Fatalf("snapshot recorded %q, result %+v", recorded, res)
	}
	if res.Deleted != 2 || res.KeptFiles != 1 || !slices.Equal(res.Kept, []Kept{{inUse, open}}) {
		t.Errorf("result %+v; want all but a.txt gone", res)
	}

	// Refusing to record stops the run with nothing deleted.
	let()
	write(t, filepath.Join(root, "c.txt"), "c", old)
	res, err = Run(ctx, into(repo), []string{root}, Options{
		BeforeDelete: func([]Stored) error { return errors.New("config is read-only") },
	}, func(restic.Event) {})
	if err == nil || res == nil || res.Deleted != 0 || res.FreedBytes != 0 {
		t.Fatalf("err = %v, result %+v; want a refusal with nothing deleted", err, res)
	}
	for _, n := range []string{"a.txt", "c.txt"} {
		if _, err := os.Stat(filepath.Join(root, n)); err != nil {
			t.Errorf("%s was deleted although recording the snapshot failed", n)
		}
	}
}
