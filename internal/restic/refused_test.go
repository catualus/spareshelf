package restic

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// refusesLocks has this program stand in for restic on storage that takes no lock, and is the
// reason. restic asks again and again then, for a quarter of an hour, and this for long enough
// to be stopped. After that the storage takes it.
const refusesLocks = "SPARESHELF_TEST_REFUSES_LOCKS"

func askForALock(why string) {
	if !slices.Contains(os.Args, "--no-lock") {
		for n := 1; n <= 6; n++ {
			fmt.Fprintf(os.Stderr, "Save(<lock/838077d27c>) returned error, retrying after 1.2s: %s\n", strings.ReplaceAll(why, "#", fmt.Sprint(n)))
			if n >= 4 {
				time.Sleep(time.Second)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if slices.Contains(os.Args, "restore") {
		fmt.Println(`{"message_type":"summary","total_files":1,"files_restored":1,"total_bytes":5,"bytes_restored":5}`)
	} else {
		fmt.Println(`{"message_type":"summary","files_new":1,"snapshot_id":"21e3a10b"}`)
	}
	os.Exit(0)
}

// A write-protected card, a full disk and a login that may only look all have what they have.
// restic asked them for a lock before it restored anything, for as long as anybody would wait.
func TestARestoreDoesWithoutALock(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for why, want := range map[string]struct{ unlocked, stored bool }{
		// The name of the file is another one each time.
		`open E:\Backups\locks\8380-tmp-#: The media is write protected.`:                                           {unlocked: true},
		`write E:\Backups\locks\8380-tmp-#: There is not enough space on the disk.`:                                 {unlocked: true},
		`OpenFile: read-only file system`:                                                                           {unlocked: true},
		`sftp: "Failure" (SSH_FX_FAILURE)`:                                                                          {unlocked: true, stored: true},
		`unexpected HTTP response (500): 500 Internal Server Error`:                                                 {unlocked: true, stored: true},
		`read tcp 10.0.0.2:50000->10.0.0.3:9000: connection reset by peer`:                                          {stored: true},
		`unexpected HTTP response (503): 503 Service Unavailable`:                                                   {stored: true},
		`Please reduce your request rate.`:                                                                          {stored: true},
		`rename E:\Backups\locks\8380-tmp-#: No more connections can be made to this remote computer at this time.`: {stored: true},
	} {
		t.Run(why, func(t *testing.T) {
			t.Setenv(refusesLocks, why)
			repo := &Repo{Binary: self, URL: t.TempDir(), Backend: "local", Password: StaticPassword("test")}
			unlocked := 0
			sum, err := repo.Restore(t.Context(), "21e3a10b", t.TempDir(), RestoreOptions{}, func(ev Event) {
				if e, ok := ev.(Unlocked); ok {
					unlocked++
					if e.Why == nil {
						t.Error("it does not say why")
					}
				}
			})
			if err != nil || sum == nil || sum.Files != 1 {
				t.Errorf("restored %+v, and %v", sum, err)
			}
			if (unlocked == 1) != want.unlocked || unlocked > 1 {
				t.Errorf("it did without a lock %d times", unlocked)
			}
			if repo.NoLock {
				t.Error("whoever asked for it now has a repository without locks")
			}

			// Nothing can be stored without one, and only for some reasons is it worth waiting.
			_, err = repo.Backup(t.Context(), []string{t.TempDir()}, BackupOptions{}, func(Event) {})
			if (err == nil) != want.stored {
				t.Errorf("the backup: %v", err)
			}
			if err != nil && Clean(err.Error()) == Explain(err.Error()) {
				t.Errorf("nobody would know what that means: %v", err)
			}
			// Nor deleted. A cleanup of a full drive waited for a quarter of an hour, twice.
			if err := repo.Prune(t.Context(), ""); (err == nil) != want.stored || TakesNoLock(err) == want.stored {
				t.Errorf("a cleanup: %v", err)
			}
		})
	}
}

// Here the lock is somebody's who is long gone, and cannot be deleted either.
func TestARestorePastALockThatStays(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	gone := exec.Command(os.Args[0], "-test.run=^$")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	left := heldLock{lock: lock{time.Now().Add(-time.Hour), here, `PC\ann`, gone.Process.Pid}, Held: stuck}
	repo, dir := lockedBy(t, left)
	var why error
	if _, err := repo.Restore(t.Context(), "21e3a10b", t.TempDir(), RestoreOptions{}, func(ev Event) {
		if e, ok := ev.(Unlocked); ok {
			why = e.Why
		}
	}); err != nil || why == nil {
		t.Errorf("ended with %v, and did without a lock because %v", err, why)
	}
	if err := repo.ForgetWithin(t.Context(), "PC", "30d", true); err == nil || IsLocked(err) || !strings.Contains(Explain(err.Error()), "not write there") {
		t.Errorf("a cleanup says %v", err)
	}

	// Where somebody is at work, everybody waits.
	putLock(t, dir, 1, heldLock{lock: lock{time.Now(), "another", "ann", 1}, Held: atWork})
	if _, err := repo.Restore(t.Context(), "21e3a10b", t.TempDir(), RestoreOptions{}, func(ev Event) {
		if _, ok := ev.(Unlocked); ok {
			t.Error("it went past somebody who is at work")
		}
	}); !IsLocked(err) {
		t.Errorf("got %v", err)
	}
}

// The same with restic itself, in a folder that Windows lets nobody write to.
func TestARestoreFromAFolderForReading(t *testing.T) {
	tmp := t.TempDir()
	repo := localRepo(t, filepath.Join(tmp, "repo"), "test")
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"a.txt": "one", "b.txt": "two"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	storagetest.OnlyForReading(t, repo.URL)

	from, dest := sum.SnapshotID+":"+SnapshotPath(src), filepath.Join(tmp, "back")
	unlocked := 0
	hear := func(ev Event) {
		if _, ok := ev.(Unlocked); ok {
			unlocked++
		}
	}
	if _, err := repo.Restore(t.Context(), from, dest, RestoreOptions{}, hear); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "b.txt")); string(got) != "two" || unlocked != 1 {
		t.Errorf("%q came back, and it did without a lock %d times", got, unlocked)
	}
	// Which of what came is not right is found out as well.
	if err := os.WriteFile(filepath.Join(dest, "b.txt"), []byte("not"), 0o600); err != nil {
		t.Fatal(err)
	}
	other, _, err := repo.Compare(t.Context(), from, dest, nil, hear)
	if err != nil || len(other) != 1 || other[0].Path != "/b.txt" || other[0].Twin || unlocked != 2 {
		t.Errorf("not the same is %+v, and %v", other, err)
	}

	_, err = repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err == nil || !strings.HasPrefix(Explain(err.Error()), "This PC may read what is in the storage, but not write there") {
		t.Errorf("a backup says %v", err)
	}
	if _, err := repo.Find(t.Context(), "", "b.txt"); err != nil {
		t.Errorf("looking for a file: %v", err)
	}
}
