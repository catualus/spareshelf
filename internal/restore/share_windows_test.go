package restore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/restic"
)

// overShare is dir by the name of a share of this PC, on which no other has to be asked.
func overShare(t *testing.T, dir string) string {
	t.Helper()
	letter, rest, _ := strings.Cut(dir, ":")
	p := `\\localhost\` + letter + `$` + rest
	if _, err := os.Stat(p); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	return p
}

// What was backed up by the name of a share goes back there in each of the ways there are, and a
// backup of a drive and a share comes back whole.
func TestRestoringToAShare(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	letters, plans := filepath.Join(tmp, "letters"), filepath.Join(tmp, "plans")
	first, second := filepath.Join(letters, "2025", "a [1].txt"), filepath.Join(letters, "b.txt")
	plan := filepath.Join(plans, "plan.txt")
	write(t, first, "dear all")
	write(t, second, "dear Anna")
	write(t, plan, "the plan")
	shared := overShare(t, letters)
	sum, err := repo.Backup(t.Context(), []string{shared, plans}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	share := filepath.VolumeName(shared)
	is := func(t *testing.T, p, want string) {
		t.Helper()
		if got, err := os.ReadFile(p); err != nil || string(got) != want {
			t.Errorf("%s has %q in it (%v), want %q", p, got, err, want)
		}
	}

	t.Run("a whole backup into a folder", func(t *testing.T) {
		dest := removable(t)
		res, err := ToFolder(t.Context(), repo, sum.SnapshotID, dest, Options{Verify: true, Paths: []string{shared, plans}}, nil)
		if err != nil || len(res.Lost) > 0 || res.Doubt != "" || res.Files != 3 {
			t.Fatalf("it came to %+v, %v", res, err)
		}
		at := filepath.Join(dest, strings.TrimLeft(shared, `\`))
		is(t, filepath.Join(at, "2025", "a [1].txt"), "dear all")
		is(t, filepath.Join(at, "b.txt"), "dear Anna")
		is(t, filepath.Join(dest, strings.Replace(plan, ":", "", 1)), "the plan")
		noneUnfinished(t, dest)
	})

	t.Run("a copy of a folder, a file and a share", func(t *testing.T) {
		dest := removable(t)
		items := []string{restic.SnapshotPath(shared) + "/2025", restic.SnapshotPath(shared) + "/b.txt", restic.SnapshotPath(plan)}
		res, err := SaveTo(t.Context(), repo, sum.SnapshotID, items, dest, FileOptions{Verify: true}, nil)
		if err != nil || len(res.Lost) > 0 || len(res.Warnings) > 0 || res.Files != 3 {
			t.Fatalf("it came to %+v, %v", res, err)
		}
		is(t, filepath.Join(dest, "2025", "a [1].txt"), "dear all")
		is(t, filepath.Join(dest, "b.txt"), "dear Anna")
		is(t, filepath.Join(dest, "plan.txt"), "the plan")

		// A share is a folder like any other, and is called what comes after its server.
		res, err = SaveTo(t.Context(), repo, sum.SnapshotID, []string{restic.SnapshotPath(share)}, dest, FileOptions{}, nil)
		if err != nil || len(res.Lost) > 0 {
			t.Fatalf("of the share it came to %+v, %v", res, err)
		}
		is(t, filepath.Join(dest, share[strings.LastIndex(share, `\`)+1:], strings.TrimPrefix(first, filepath.VolumeName(first))), "dear all")
	})

	t.Run("back where it was", func(t *testing.T) {
		if err := os.Remove(first); err != nil {
			t.Fatal(err)
		}
		write(t, second, "changed since")
		write(t, plan, "changed since")
		all := []string{restic.SnapshotPath(shared), restic.SnapshotPath(plans)}
		res, err := PutBack(t.Context(), repo, sum.SnapshotID, all, FileOptions{Verify: true, Conflict: Replace}, nil)
		if err != nil || len(res.Lost) > 0 || len(res.Warnings) > 0 || res.Created != 1 || res.Replaced != 2 {
			t.Fatalf("it came to %+v, %v", res, err)
		}
		is(t, first, "dear all")
		is(t, second, "dear Anna")
		is(t, plan, "the plan")
		noneLeft(t, share+`\`)
	})

	t.Run("in place of what is there, all or nothing", func(t *testing.T) {
		write(t, second, "changed since")
		later := filepath.Join(letters, "later.txt")
		write(t, later, "written since")
		res, err := ToOriginal(t.Context(), repo, sum.SnapshotID, []string{shared}, Options{Verify: true}, nil)
		if err != nil {
			t.Fatalf("it came to %+v, %v", res, err)
		}
		is(t, first, "dear all")
		is(t, second, "dear Anna")
		is(t, later, "written since")
		noneLeft(t, share+`\`)
		if _, err := ToOriginal(t.Context(), repo, sum.SnapshotID, []string{share + `\`}, Options{}, nil); err == nil || !strings.Contains(err.Error(), "whole drive or share") {
			t.Errorf("a whole share was to be put in place, and it says %v", err)
		}
	})
}

// What is on two drives, or on a drive and a share, restic is told to restore one after the other.
// How far along it is goes by all of it, as far as that is known.
func TestRestoringFromTwoPlaces(t *testing.T) {
	status := func(done, there, all int) string {
		return fmt.Sprintf(`{"message_type":"status","percent_done":0.5,"total_files":2,"files_restored":1,"files_skipped":1,"total_bytes":%d,"bytes_restored":%d,"bytes_skipped":%d}`, all, done, there)
	}
	summary := func(there, all int) string {
		return fmt.Sprintf(`{"message_type":"summary","total_files":2,"files_restored":2,"files_skipped":1,"total_bytes":%[1]d,"bytes_restored":%[1]d,"bytes_skipped":%[2]d}`, all, there)
	}
	items := []string{"/C/films/a.bin", `/\\nas\films/old/b.bin`}
	restored := func(lines ...string) (at []string, sum *restic.RestoreSummary, dest string, err error) {
		repo := says(t, lines...)
		dest = t.TempDir()
		sum, err = repo.Restore(t.Context(), "abcdef12", dest, restic.RestoreOptions{Include: items}, func(ev restic.Event) {
			switch e := ev.(type) {
			case restic.Status:
				at = append(at, fmt.Sprintf("%d/%d files, %d/%d bytes, %.2f", e.FilesDone, e.Files, e.BytesDone, e.Bytes, e.Percent))
			case restic.ErrorEvent:
				at = append(at, e.Item)
			}
		})
		return at, sum, dest, err
	}

	// One that did not come from the first is no reason to do without the second.
	at, sum, dest, err := restored("+C/films/c.bin", status(50, 20, 100), wrong("a.bin", denied), summary(20, 100), "exit 1",
		"first", `+\\nas\films/old/b.bin`, status(100, 0, 300), summary(0, 300))
	want := []string{"/C/films/a.bin", "2/3 files, 70/120 bytes, 0.50", "5/6 files, 220/420 bytes, 0.52"}
	if slices.Sort(at); !slices.Equal(at, want) { // an error comes another way, so before or after the rest
		t.Errorf("on the way it says\n%q, want\n%q", at, want)
	}
	if err == nil || sum == nil || sum.Files != 4 || sum.FilesRestored != 4 || sum.Bytes != 400 || sum.Same != 2 || sum.SameBytes != 20 {
		t.Errorf("in the end it is %+v, %v", sum, err)
	}
	for _, p := range []string{`C\films\c.bin`, `nas\films\old\b.bin`} {
		if _, err := os.Stat(filepath.Join(dest, p)); err != nil {
			t.Error(err)
		}
	}

	// If restic breaks in the second, nothing is to be made of the first either.
	_, sum, _, err = restored("+C/films/a.bin", summary(0, 100), "first",
		`!{"message_type":"exit_error","code":1,"message":"Fatal: the disk was on fire"}`, "exit 1")
	if sum != nil || err == nil || !strings.Contains(err.Error(), "the disk was on fire") {
		t.Errorf("it broke, and it is %+v, %v", sum, err)
	}
}
