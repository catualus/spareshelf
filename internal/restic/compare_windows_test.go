package restic

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// What is on disk is compared with the backup by what is in it, and nothing is changed there,
// nor fetched to do so.
func TestComparingWhatIsThereWithTheBackup(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	src, dest := filepath.Join(tmp, "films"), t.TempDir()
	noise := rand.New(rand.NewPCG(5, 6))
	when := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sizes := map[string]int{"same.bin": 3 << 20, "changed.bin": 200 << 10, "longer.bin": 100 << 10, "gone.bin": 100 << 10,
		"nothing in it.txt": 0, "nothing in it, and gone.txt": 0, "in use.bin": 100 << 10, "sub/a folder now.bin": 100 << 10,
		"sub/gone/with it.bin": 100 << 10, "sub/there/still.bin": 100 << 10}
	total := int64(0)
	for name, size := range sizes {
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(noise.Uint32())
		}
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, b, 0o600), os.Chtimes(p, when, when)); err != nil {
			t.Fatal(err)
		}
		total += int64(size)
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	from := sum.SnapshotID + ":" + SnapshotPath(src)
	if _, err := repo.Restore(t.Context(), from, dest, RestoreOptions{}, func(Event) {}); err != nil {
		t.Fatal(err)
	}

	in := func(name string) string { return filepath.Join(dest, filepath.FromSlash(name)) }
	changed, err := os.ReadFile(in("changed.bin"))
	if err != nil {
		t.Fatal(err)
	}
	copy(changed[len(changed)/2:], "of the same size and date")
	longer, err := os.ReadFile(in("longer.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		os.WriteFile(in("changed.bin"), changed, 0o600), os.Chtimes(in("changed.bin"), when, when),
		os.WriteFile(in("longer.bin"), append(longer, "and more"...), 0o600),
		os.Remove(in("gone.bin")), os.Remove(in("nothing in it, and gone.txt")), os.RemoveAll(in("sub/gone")),
		os.Remove(in("sub/a folder now.bin")), os.Mkdir(in("sub/a folder now.bin"), 0o755),
	); err != nil {
		t.Fatal(err)
	}
	// What the files are made of is in the storage no more, and it is not asked for.
	_ = filepath.WalkDir(filepath.Join(repo.URL, "data"), func(p string, d fs.DirEntry, err error) error {
		if info, ierr := d.Info(); err == nil && ierr == nil && !d.IsDir() && info.Size() > 64<<10 {
			if err := errors.Join(os.Chmod(p, 0o600), os.Remove(p)); err != nil {
				t.Error(err)
			}
		}
		return nil
	})

	there := func() string {
		var all bytes.Buffer
		_ = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
			info, ierr := os.Lstat(p) // what the listing has of a file is brought up to date later
			if err != nil || ierr != nil {
				t.Error(err, ierr)
				return nil
			}
			fmt.Fprintln(&all, p, info.ModTime())
			if !d.IsDir() {
				content, err := os.ReadFile(p)
				if err != nil {
					t.Error(err)
				}
				all.Write(content)
			}
			return nil
		})
		return all.String()
	}
	before := there()
	name, err := windows.UTF16PtrFromString(in("in use.bin"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := func() { _ = windows.CloseHandle(h) }

	compare := func(include ...string) (all []Unlike, last Status) {
		t.Helper()
		all, done, err := repo.Compare(t.Context(), from, dest, include, func(ev Event) {
			switch e := ev.(type) {
			case ErrorEvent:
				t.Errorf("it could not compare %s: %s", e.Item, e.Message)
			case Status:
				last = e
			}
		})
		if err != nil || done == nil {
			t.Fatalf("it ended with %+v and %v", done, err)
		}
		slices.SortFunc(all, func(a, b Unlike) int { return strings.Compare(a.Path, b.Path) })
		return all, last
	}
	const each = 100 << 10
	want := []Unlike{
		{Path: "/changed.bin", Size: 200 << 10},
		{Path: "/gone.bin", Size: each, Gone: true},
		{Path: "/in use.bin", Size: each, Shut: true},
		{Path: "/longer.bin", Size: each},
		{Path: "/nothing in it, and gone.txt", Gone: true},
		{Path: "/sub/a folder now.bin", Size: each, Shut: true},
		{Path: "/sub/gone", Gone: true},
		{Path: "/sub/gone/with it.bin", Size: each, Gone: true},
	}
	t.Setenv("RESTIC_PROGRESS_FPS", "60")
	got, last := compare()
	if !slices.Equal(got, want) {
		t.Errorf("not as they were backed up are\n %+v\n and not\n %+v", got, want)
	}
	if last.BytesDone > total || last.Bytes > total || last.FilesDone > last.Files {
		t.Errorf("of %d bytes, it was at %+v last", total, last)
	}
	t.Logf("last heard: %+v", last)
	if got, _ := compare("/same.bin", "/gone.bin", "/sub/there"); !slices.Equal(got, want[1:2]) {
		t.Errorf("of three, not as they were backed up are %+v", got)
	}
	release()
	if there() != before {
		t.Error("something is not as it was in the folder")
	}

	// Without the storage nothing is known.
	if err := os.Rename(repo.URL, repo.URL+" is away"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := repo.Compare(t.Context(), from, dest, nil, func(Event) {}); err == nil {
		t.Errorf("with the storage gone, not as they were backed up are %+v", got)
	}
}

// Two files whose names differ only in their capitals are fine on Linux, and in a folder that
// was told to keep them apart. Where they are put back, one of them takes the other's place.
func TestComparingTwoFilesThatWindowsHasOneNameFor(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	src, dest := filepath.Join(tmp, "songs"), t.TempDir()
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	tellsCapitalsApart(t, src)
	for name, words := range map[string]string{"Song.txt": "la la", "song.txt": "la la la", "tune.txt": "hm"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(words), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err != nil || sum.FilesNew != 3 {
		t.Fatalf("backed up %+v, and %v", sum, err)
	}
	from := sum.SnapshotID + ":" + SnapshotPath(src)
	if _, err := repo.Restore(t.Context(), from, dest, RestoreOptions{}, func(Event) {}); err != nil {
		t.Fatal(err)
	}

	unlike := func(when string, want ...Unlike) {
		t.Helper()
		got, _, err := repo.Compare(t.Context(), from, dest, nil, func(Event) {})
		slices.SortFunc(got, func(a, b Unlike) int { return strings.Compare(a.Path, b.Path) })
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s, not as they were backed up are %+v, and %v", when, got, err)
		}
	}
	at := filepath.Join(dest, "song.txt")
	there, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	other := Unlike{Path: "/Song.txt", Size: 5, Twin: true}
	if string(there) == "la la" {
		other = Unlike{Path: "/song.txt", Size: 8, Twin: true}
	}
	unlike("with one of the two there", other)
	// With neither of them there, one can come back, and the other cannot.
	if err := os.WriteFile(at, []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlike("with something else there", Unlike{Path: "/Song.txt", Size: 5}, Unlike{Path: "/song.txt", Size: 8, Twin: true})
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	unlike("with nothing there", Unlike{Path: "/Song.txt", Size: 5, Gone: true}, Unlike{Path: "/song.txt", Size: 8, Gone: true, Twin: true})
}

// tellsCapitalsApart has "a" and "A" be two names in a folder, as they are on Linux.
func tellsCapitalsApart(t *testing.T, dir string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	apart := []byte{1, 0, 0, 0} // FILE_CS_FLAG_CASE_SENSITIVE_DIR
	if err := windows.SetFileInformationByHandle(h, windows.FileCaseSensitiveInfo, &apart[0], uint32(len(apart))); err != nil {
		t.Skipf("a folder cannot be told to on this Windows: %v", err)
	}
}
