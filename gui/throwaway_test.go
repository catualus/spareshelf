package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
)

// installedRestic is the real restic, or the test is skipped.
func installedRestic(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	bin, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("restic not installed")
	}
	return bin
}

// newProfile is a user folder of its own for a test, with nothing in it:
// configuration, passwords and history all go there. Nothing on this PC is read
// or changed.
func newProfile(t *testing.T) (home string) {
	t.Helper()
	return become(t, t.TempDir())
}

// become makes home the user folder that everything goes by.
func become(t *testing.T, home string) string {
	t.Helper()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	// What a restore was cut off with is at the top of the drive, and not in home.
	t.Cleanup(func() {
		for _, h := range halfRestores() {
			if err := h.drop(); err != nil {
				t.Error(err)
			}
		}
	})
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	if store, err := secrets.DefaultStore(); err != nil || !strings.HasPrefix(store.Dir, home) {
		t.Fatalf("the password store is not the throwaway one: %v %v", store, err)
	}
	for _, s := range config.Default("").Sources {
		if !strings.HasPrefix(s.Paths[0], home) {
			t.Fatalf("a new install would back up %s, which is really there; refusing to go on", s.Paths[0])
		}
	}
	return home
}

// withStorage is the default configuration on a PC that has been given
// somewhere to put its backups, as a new install has not. The storage is only
// named: nothing can reach it.
func withStorage(bin string) *config.Config {
	cfg := config.Default(bin)
	cfg.Repos = append(cfg.Repos,
		config.Repo{Name: "personal", URL: "rclone:", Backend: "rclone", Secret: "docs-archive"},
		config.Repo{Name: "bulk", URL: "rclone:", Backend: "rclone", Secret: "bulk-archive"})
	return cfg
}

// newPC is Spareshelf set up for someone who has just installed it: a profile of
// its own, and one repository, in a folder. Folders to back up go under home.
func newPC(t *testing.T, repoDir string) (a *App, repo *restic.Repo, home string) {
	t.Helper()
	bin := installedRestic(t)
	home = newProfile(t)
	cfg := config.Default(bin)
	cfg.Sources = nil
	cfg.Repos = []config.Repo{{Name: "personal", URL: repoDir, Backend: "local", Secret: "test-repo"}}
	for i := range cfg.Categories {
		cfg.Categories[i].Repo = "personal"
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("test-repo", "test"); err != nil {
		t.Fatal(err)
	}
	if repo, err = openRepo(cfg, "personal"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "config")); err != nil {
		if err := repo.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	newRunner(t)
	return &App{}, repo, home
}

// ownFiles gives a test a list of what is stored that is its own, with nothing
// in it: as it is on a PC that was set up a moment ago.
func ownFiles(t *testing.T, a *App) *filesMgr {
	t.Helper()
	saved, m := files, newFiles(a)
	files = m
	t.Cleanup(func() {
		files = saved
		// A list still being read once the test's own profile has gone would go
		// on with the real one of whoever runs the tests.
		for reading := true; reading; time.Sleep(5 * time.Millisecond) {
			m.mu.Lock()
			if reading = m.listing; !reading {
				m.app = nil
				if m.relistT != nil {
					m.relistT.Stop()
				}
			}
			m.mu.Unlock()
		}
		m.reading.Wait() // it is still saving the list once it has it
	})
	return m
}

// nobodyLooks is for a test that writes down backups that were never made. What is stored is
// looked at in the background once storage is added, and on a slow PC that came in the middle,
// with the news that they are all gone.
func nobodyLooks() {
	files.mu.Lock()
	defer files.mu.Unlock()
	files.app = nil
}

// backUpAt stores one backup of dir,dated and named as if that PC had made it
// then.
func backUpAt(t *testing.T, repo *restic.Repo, pc, at, dir string, tags ...string) {
	t.Helper()
	args := []string{"backup", "-q", "--no-cache", "--host", pc, "--time", at}
	for _, tag := range tags {
		args = append(args, "--tag", tag)
	}
	cmd := exec.Command(repo.Binary, append(args, dir)...)
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD=test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("a backup of %s at %s: %v: %s", dir, at, err, out)
	}
}

// lastRun is the newest entry in the run log.
func lastRun(t *testing.T) history.Run {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := log.Recent(1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("%d run(s): %v", len(runs), err)
	}
	return runs[0]
}

// cleanUp prunes the storage as the scheduler would, and is how many backups
// that took.
func cleanUp(t *testing.T, a *App) (removed int) {
	t.Helper()
	if msg := a.StartPrune("personal"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	run := lastRun(t)
	if run.Action != history.ActionPrune {
		t.Fatalf("the last thing done was a %s", run.Action)
	}
	return run.Removed
}

// onAnotherDrive has a test's storage count as being on another drive than its
// folders, without which none of them would be archived.
func onAnotherDrive(t *testing.T) {
	t.Helper()
	keptBeside = func(*config.Config, config.Source) bool { return false }
	t.Cleanup(func() { keptBeside = sameDrive })
}

// holding is how many of a folder's backups have a file of that name in them.
func holding(t *testing.T, repo *restic.Repo, sourceID, name string) int {
	t.Helper()
	hits, err := repo.Find(context.Background(), "source="+sourceID, name)
	if err != nil {
		t.Fatal(err)
	}
	return len(hits)
}

// lockAlone opens a file so that no other program can read it, as a running
// virtual PC does with its disk.
func lockAlone(t *testing.T, path string) (unlock func()) {
	t.Helper()
	return heldOpen(t, path, 0)
}

// heldOpen opens a file and lets others do with it what share says.
func heldOpen(t *testing.T, path string, share uint32) (unlock func()) {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, share, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(func() { syscall.CloseHandle(h) })
	t.Cleanup(unlock) // or the folder it is in could not be removed
	return unlock
}

// putFile writes a file of size bytes and returns its path.
func putFile(t *testing.T, dir, rel string, size int) string {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// storedFiles is what the newest snapshot of a source holds, as paths below
// dir.
func storedFiles(t *testing.T, repo *restic.Repo, sourceID, dir string) []string {
	t.Helper()
	ctx := context.Background()
	snaps, err := repo.Snapshots(ctx, "source="+sourceID)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("%s has %d snapshot(s): %v", sourceID, len(snaps), err)
	}
	newest := snaps[0]
	for _, s := range snaps {
		if s.Time.After(newest.Time) {
			newest = s
		}
	}
	var got []string
	if err := repo.WalkSnapshot(ctx, newest.ID, func(e restic.Entry) {
		if e.Type == "file" {
			got = append(got, strings.TrimPrefix(e.Path, restic.SnapshotPath(dir)+"/"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	return got
}
