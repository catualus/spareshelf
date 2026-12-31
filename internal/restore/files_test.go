package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestTopmostDropsWhatAFolderAlreadyBrings(t *testing.T) {
	got := topmost([]string{"/C/a/x", "/C/a b", "/C/a", "/C/a", `C:\a\y\z`, "/C/b/c"})
	want := []string{"/C/a", "/C/a b", "/C/b/c"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("topmost = %v, want %v", got, want)
	}
}

func TestFreeNameNeverTakesAnExistingName(t *testing.T) {
	dir := t.TempDir()
	const suffix = "from backup 2026-09-20"
	for _, c := range []struct{ name, suffix, want string }{
		{"report.docx", "", "report.docx"},
		{"report.docx", "", "report (2).docx"},
		{"report.docx", "", "report (3).docx"},
		{"report.docx", suffix, "report (from backup 2026-09-20).docx"},
		{"report.docx", suffix, "report (from backup 2026-09-20) (2).docx"},
		{".gitignore", "", ".gitignore"},
		{".gitignore", "", ".gitignore (2)"},
	} {
		got, err := freeName(filepath.Join(dir, c.name), c.suffix)
		if err != nil || got != filepath.Join(dir, c.want) {
			t.Fatalf("%s, %q: got %s, %v; want %s", c.name, c.suffix, got, err, c.want)
		}
		write(t, got, "x")
	}
}

// Where Windows cannot say whether there is anything, there is nothing to wait
// for. It never answers more than that for a name no file can have, as for any
// name on a drive that is gone.
func TestFreeNameGivesUpWhereNothingCanBeLookedUp(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("any name will do elsewhere")
	}
	for _, suffix := range []string{"", "from backup"} {
		if got, err := freeName(filepath.Join(t.TempDir(), "what?.txt"), suffix); err == nil {
			t.Errorf("got %s", got)
		}
	}
}

// staged lays a file out in staging exactly where restic would put the file
// that was backed up from live.
func staged(t *testing.T, staging, live, content string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(staging, filepath.FromSlash(restic.SnapshotPath(live)))
	write(t, p, content)
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestPutBackMergesAndNeverDeletes(t *testing.T) {
	then := time.Date(2026, 9, 20, 14, 30, 0, 0, time.Local)
	for _, mode := range []Conflict{Replace, KeepBoth, Skip} {
		t.Run(string(mode), func(t *testing.T) {
			tmp := t.TempDir()
			staging := filepath.Join(tmp, "staging")
			proj := filepath.Join(tmp, "live", "proj")

			// On disk now: one file changed since the backup, one identical,
			// one the backup never had, and one missing that it did.
			write(t, filepath.Join(proj, "changed.txt"), "edited since")
			write(t, filepath.Join(proj, "same.txt"), "same")
			_ = os.Chtimes(filepath.Join(proj, "same.txt"), then, then)
			write(t, filepath.Join(proj, "new since backup.txt"), "keep me")

			staged(t, staging, filepath.Join(proj, "changed.txt"), "as backed up", then)
			staged(t, staging, filepath.Join(proj, "same.txt"), "same", then)
			staged(t, staging, filepath.Join(proj, "sub", "deleted.txt"), "restore me", then)

			res := &FilesResult{}
			merge(staging, restic.SnapshotPath(proj), FileOptions{Conflict: mode, Suffix: "from backup 2026-09-20"}, res)

			if got := read(t, filepath.Join(proj, "sub", "deleted.txt")); got != "restore me" {
				t.Errorf("missing file not restored: %q", got)
			}
			if got := read(t, filepath.Join(proj, "new since backup.txt")); got != "keep me" {
				t.Error("a file the backup never had was touched")
			}
			if res.Created != 1 || res.Same != 1 {
				t.Errorf("created %d same %d, want 1 and 1", res.Created, res.Same)
			}

			changed := read(t, filepath.Join(proj, "changed.txt"))
			kept := filepath.Join(proj, "changed (from backup 2026-09-20).txt")
			switch mode {
			case Replace:
				if changed != "as backed up" || res.Replaced != 1 {
					t.Errorf("replace left %q (replaced %d)", changed, res.Replaced)
				}
			case KeepBoth:
				if changed != "edited since" || read(t, kept) != "as backed up" || res.Renamed != 1 {
					t.Errorf("keep-both: current %q, kept %v (renamed %d)", changed, fileExists(kept), res.Renamed)
				}
			case Skip:
				if changed != "edited since" || fileExists(kept) || res.Skipped != 1 {
					t.Errorf("skip changed the file or kept a copy (skipped %d)", res.Skipped)
				}
			}
			if len(res.Warnings) != 0 {
				t.Errorf("warnings: %v", res.Warnings)
			}
		})
	}
}

// Newer is what bringing back an archived folder uses: an older copy on disk
// gives way to the backup's, and one changed since the backup is the only
// copy of that work, so it stays.
func TestPutBackNewerKeepsWorkDoneSinceTheBackup(t *testing.T) {
	then := time.Date(2026, 9, 20, 14, 30, 0, 0, time.Local)
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "staging")
	proj := filepath.Join(tmp, "live", "proj")

	write(t, filepath.Join(proj, "edited.txt"), "edited since")
	_ = os.Chtimes(filepath.Join(proj, "edited.txt"), then.Add(time.Hour), then.Add(time.Hour))
	write(t, filepath.Join(proj, "stale.txt"), "older than the backup")
	_ = os.Chtimes(filepath.Join(proj, "stale.txt"), then.Add(-time.Hour), then.Add(-time.Hour))

	staged(t, staging, filepath.Join(proj, "edited.txt"), "as backed up", then)
	staged(t, staging, filepath.Join(proj, "stale.txt"), "as backed up", then)
	staged(t, staging, filepath.Join(proj, "gone.txt"), "restore me", then)

	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(proj), FileOptions{Conflict: Newer}, res)

	if got := read(t, filepath.Join(proj, "edited.txt")); got != "edited since" {
		t.Errorf("a file changed since the backup was replaced: %q", got)
	}
	if got := read(t, filepath.Join(proj, "stale.txt")); got != "as backed up" {
		t.Errorf("an older file was not replaced: %q", got)
	}
	if got := read(t, filepath.Join(proj, "gone.txt")); got != "restore me" {
		t.Errorf("a missing file was not restored: %q", got)
	}
	if res.Kept != 1 || res.Replaced != 1 || res.Created != 1 {
		t.Errorf("kept %d replaced %d created %d, want 1 each", res.Kept, res.Replaced, res.Created)
	}
}

// "Replace yours" is said of the files as they were when the page compared them. A folder's
// page can be open for hours, and a restore can wait behind another job: what somebody has
// worked on since then stays, and the backed-up one goes beside it.
func TestPutBackLeavesWhatChangedSinceTheComparison(t *testing.T) {
	tmp := t.TempDir()
	staging, proj := filepath.Join(tmp, "staging"), filepath.Join(tmp, "proj")
	compared := time.Now().Add(-time.Hour)
	// All of these are made just now, and only one of them is to count as that.
	was := arrived
	t.Cleanup(func() { arrived = was })
	arrived = func(p string) time.Time {
		if filepath.Base(p) == "copied.txt" {
			return was(p)
		}
		return time.Time{}
	}
	for name, at := range map[string]time.Time{
		"before.txt": compared.Add(-time.Hour), "since.txt": compared.Add(time.Minute),
		// A copy has the date of what it was copied from.
		"copied.txt": compared.Add(-30 * 24 * time.Hour),
		// A camera with its clock set wrong. Nobody has saved that one in the meantime.
		"ahead.txt": time.Now().Add(48 * time.Hour),
	} {
		live := filepath.Join(proj, name)
		staged(t, staging, live, "backed up", compared.Add(-24*time.Hour))
		write(t, live, "on the PC")
		if err := os.Chtimes(live, at, at); err != nil {
			t.Fatal(err)
		}
	}
	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(proj), FileOptions{Conflict: Replace, Suffix: "from backup", Asked: compared}, res)

	if res.Replaced != 2 || res.Renamed != 2 || res.Since != 2 || len(res.Warnings) != 0 {
		t.Errorf("%+v", res)
	}
	for name, want := range map[string]string{
		"before.txt": "backed up", "ahead.txt": "backed up",
		"since.txt": "on the PC", "since (from backup).txt": "backed up",
		"copied.txt": "on the PC", "copied (from backup).txt": "backed up",
	} {
		if got := read(t, filepath.Join(proj, name)); got != want {
			t.Errorf("%s has %q, want %q", name, got, want)
		}
	}
}

func TestPutBackReplacesAReadOnlyFileWhenAskedTo(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "staging")
	f := filepath.Join(tmp, "live", "ro.txt")
	write(t, f, "now")
	_ = os.Chmod(f, 0o444)
	staged(t, staging, f, "then", time.Now().Add(-time.Hour))

	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(f), FileOptions{Conflict: Replace}, res)
	if read(t, f) != "then" || res.Replaced != 1 {
		t.Errorf("read-only file not replaced: %v", res.Warnings)
	}
}

func TestPutBackLeavesAFolderWhereTheBackupHasAFile(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "staging")
	proj := filepath.Join(tmp, "live", "proj")
	write(t, filepath.Join(proj, "thing", "inside.txt"), "x")
	staged(t, staging, filepath.Join(proj, "thing"), "a file", time.Now())

	res := &FilesResult{}
	merge(staging, restic.SnapshotPath(proj), FileOptions{Conflict: Replace}, res)
	if read(t, filepath.Join(proj, "thing", "inside.txt")) != "x" || res.Skipped != 1 || len(res.Warnings) != 1 {
		t.Errorf("a folder was replaced by a file, or silently skipped: %+v", res)
	}
}

func TestPlaceFlatPutsItemsDirectlyInTheFolder(t *testing.T) {
	tmp := t.TempDir()
	staging := filepath.Join(tmp, "dest", ".filesync-restore-x")
	dest := filepath.Join(tmp, "dest")
	src := `C:\Users\x\Documents`
	staged(t, staging, src+`\report.docx`, "doc", time.Now())
	staged(t, staging, src+`\Photos\a.jpg`, "jpg", time.Now())
	write(t, filepath.Join(dest, "report.docx"), "already here")

	res := &FilesResult{}
	placeFlat(staging, []string{
		restic.SnapshotPath(src + `\report.docx`),
		restic.SnapshotPath(src + `\Photos`),
		restic.SnapshotPath(src + `\gone.txt`),
	}, dest, FileOptions{}, res)

	if read(t, filepath.Join(dest, "report.docx")) != "already here" {
		t.Error("an existing file in the destination was overwritten")
	}
	if read(t, filepath.Join(dest, "report (2).docx")) != "doc" {
		t.Error("the restored copy did not get a free name")
	}
	if read(t, filepath.Join(dest, "Photos", "a.jpg")) != "jpg" {
		t.Error("the folder did not land directly in the destination")
	}
	if len(res.Placed) != 2 || len(res.Warnings) != 1 || !slices.Equal(res.Absent, []string{restic.SnapshotPath(src + `\gone.txt`)}) {
		t.Errorf("placed %v, warnings %v, not in the backup %v", res.Placed, res.Warnings, res.Absent)
	}
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// The whole path against a real restic and a throwaway local repository: names
// with glob syntax in them, a flat save, and a merge back in place.
func TestSaveToAndPutBackAgainstRestic(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	tmp := t.TempDir()
	repo := &restic.Repo{
		Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test"),
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	write(t, filepath.Join(src, "a [x].txt"), "bracket")
	write(t, filepath.Join(src, "a x.txt"), "plain")
	write(t, filepath.Join(src, "keep.txt"), "original")
	write(t, filepath.Join(src, "sub", "deep.txt"), "deep")
	sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	snap := sum.SnapshotID

	// Save two items into a folder.
	dest := filepath.Join(tmp, "saved")
	res, err := SaveTo(ctx, repo, snap, []string{
		restic.SnapshotPath(filepath.Join(src, "a [x].txt")),
		restic.SnapshotPath(filepath.Join(src, "sub")),
	}, dest, FileOptions{}, nil)
	if err != nil {
		t.Fatalf("SaveTo: %v (%+v)", err, res)
	}
	if got := read(t, filepath.Join(dest, "a [x].txt")); got != "bracket" {
		t.Errorf("saved the wrong file for a name with brackets: %q", got)
	}
	if fileExists(filepath.Join(dest, "a x.txt")) {
		t.Error("a file that was not chosen was restored")
	}
	if read(t, filepath.Join(dest, "sub", "deep.txt")) != "deep" {
		t.Error("the folder was not saved with its contents")
	}
	ents, _ := os.ReadDir(dest)
	if res.Files != 2 {
		t.Errorf("reported %d files restored; the two items hold one each", res.Files)
	}
	if len(ents) != 2 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("destination holds %v; want only the two items, no C\\ tree and no staging", names)
	}

	// Change things on disk, then put the whole folder back.
	write(t, filepath.Join(src, "keep.txt"), "edited")
	_ = os.Remove(filepath.Join(src, "sub", "deep.txt"))
	write(t, filepath.Join(src, "new.txt"), "made after the backup")

	res, err = PutBack(ctx, repo, snap, []string{restic.SnapshotPath(src)},
		FileOptions{Conflict: KeepBoth, Suffix: "from backup"}, nil)
	if err != nil {
		t.Fatalf("PutBack: %v (%+v)", err, res)
	}
	if read(t, filepath.Join(src, "sub", "deep.txt")) != "deep" {
		t.Error("a deleted file was not brought back")
	}
	if read(t, filepath.Join(src, "keep.txt")) != "edited" || read(t, filepath.Join(src, "keep (from backup).txt")) != "original" {
		t.Error("keep-both did not keep both")
	}
	if read(t, filepath.Join(src, "new.txt")) != "made after the backup" {
		t.Error("a file made after the backup was touched")
	}
	if res.Files != 4 {
		t.Errorf("reported %d files; the backup holds 4", res.Files)
	}
	if res.Created != 1 || res.Renamed != 1 || res.Same != 2 {
		t.Errorf("created %d renamed %d same %d; want 1, 1, 2 (%v)", res.Created, res.Renamed, res.Same, res.Warnings)
	}

	// What one storage has lost is asked of another by name, whose backup may be without it.
	gone := restic.SnapshotPath(filepath.Join(src, "gone.txt"))
	res, err = PutBack(ctx, repo, snap, []string{restic.SnapshotPath(filepath.Join(src, "keep.txt")), gone}, FileOptions{Conflict: Replace}, nil)
	if err != nil || res.Replaced != 1 || !slices.Equal(res.Absent, []string{gone}) {
		t.Errorf("with one that is not in the backup: %v, %+v", err, res)
	}
	res, err = PutBack(ctx, repo, snap, []string{gone}, FileOptions{}, nil)
	if _, refused := errors.AsType[Refused](err); !refused || !slices.Equal(res.Absent, []string{gone}) {
		t.Errorf("nothing but one that is not in the backup: %v, %+v", err, res)
	}

	noneLeft(t, filepath.VolumeName(src)+`\`)
}
