package archive

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
	"golang.org/x/sys/windows"
)

// A file that could not be read is in no snapshot, and stays whatever was
// answered about the skipped files unless the list really does skip it. Each of
// these lists looks as though it does, and restic, which counts case, spaces and
// exceptions, stores the file on any other day. Taking it for a skipped one
// deleted the only copy.
func TestAFileResticCouldNotReadIsNotTakenForASkippedOne(t *testing.T) {
	for _, c := range []struct {
		name  string
		mine  string // the file nobody chose to skip
		skips []string
		made  string // one that is skipped, or "" if that cannot be told
	}{
		{"another case", `House\Build\plans.pdf`, []string{"**/build/**"}, `app\build\main.js`},
		{"an exception", `keep.tmp`, []string{"*.tmp", "!keep.tmp", "*.bak"}, `old.bak`},
		{"an exception anywhere", `deep\keep.tmp`, []string{"*.tmp", "!**/keep.tmp"}, ""},
		{"a space before it", `keep.tmp`, []string{" *.tmp"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repo := testRepo(t)
			root := filepath.Join(t.TempDir(), "Home")
			old := time.Now().Add(-time.Hour)
			letter, mine := filepath.Join(root, "letter.txt"), filepath.Join(root, c.mine)
			write(t, letter, "stored", old)
			write(t, mine, "mine", old)
			gone := []string{letter}
			if c.made != "" {
				gone = append(gone, filepath.Join(root, c.made))
				write(t, gone[1], "skipped", old)
			}

			// Open in a program that lets nobody else read it, until the backup
			// is done.
			name, err := windows.UTF16PtrFromString(mine)
			if err != nil {
				t.Fatal(err)
			}
			lock, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if lock != 0 {
					windows.CloseHandle(lock)
				}
			}()

			res, err := Run(context.Background(), into(repo), []string{root}, Options{
				Excludes: c.skips,
				Free:     c.skips,
				BeforeDelete: func([]Stored) error {
					windows.CloseHandle(lock)
					lock = 0
					return nil
				},
			}, func(restic.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(mine); err != nil {
				t.Errorf("a file that is in no backup, and that nobody skipped, was deleted: %v", err)
			}
			for _, p := range gone {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("%s was to go, and is still there", filepath.Base(p))
				}
			}
			if want := int64(len(gone) - 1); res.SkippedFiles != want || !slices.Equal(res.Kept, []Kept{{mine, notStored}}) {
				t.Errorf("%d skipped and %v kept; want %d and that one", res.SkippedFiles, res.Kept, want)
			}

			// Not open: restic stores it, so the list never did skip it.
			sum, err := repo.Backup(context.Background(), []string{root}, restic.BackupOptions{Excludes: c.skips}, func(restic.Event) {})
			if err != nil || sum.FilesProcessed != 1 {
				t.Errorf("a backup with nothing open stored %+v, %v; want the one file", sum, err)
			}
		})
	}
}
