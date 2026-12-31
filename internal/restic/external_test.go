package restic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The exact command a prune of a server's storage runs, after the global flags:
// one host's snapshots, thirty days of them, then reclaim the space.
func TestForgetWithinCommandLine(t *testing.T) {
	got := forgetWithinArgs("server", "30d", true)
	want := []string{"forget", "--host", "server", "--keep-within", "30d", "--prune"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// No --group-by: restic's default of host and paths is the intended grouping.
	for _, a := range got {
		if strings.HasPrefix(a, "--group-by") || strings.HasPrefix(a, "--keep-daily") {
			t.Errorf("unexpected %s", a)
		}
	}
	if err := (&Repo{}).ForgetWithin(context.Background(), "", "30d", true); err == nil {
		t.Error("a forget with no host filter was allowed")
	}
}

func TestRetryLockIsAGlobalFlag(t *testing.T) {
	r := &Repo{Binary: "restic", URL: "sftp:box:server-db", Backend: "sftp", Connections: 2,
		RetryLock: 5 * time.Minute, Password: StaticPassword("x")}
	c, err := r.cmd(context.Background(), forgetWithinArgs("server", "30d", true)...)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(c.Args[1:], " ")
	want := "-r sftp:box:server-db -o sftp.connections=2 --retry-lock 5m0s " +
		"forget --host server --keep-within 30d --prune"
	if args != want {
		t.Errorf("got  %s\nwant %s", args, want)
	}

	// And none at all for a repository that leaves it unset.
	r.RetryLock = 0
	c, _ = r.cmd(context.Background(), "snapshots")
	if strings.Contains(strings.Join(c.Args, " "), "retry-lock") {
		t.Error("--retry-lock was passed with RetryLock unset")
	}
}

// The refusal has to come before restic is started: a binary that does not
// exist proves it, since running it would fail differently.
func TestNoBackupRefusesBeforeRunning(t *testing.T) {
	r := &Repo{Binary: filepath.Join(t.TempDir(), "no-such-restic.exe"), URL: "x",
		NoBackup: true, Password: StaticPassword("x")}
	_, err := r.Backup(context.Background(), []string{`C:\anything`}, BackupOptions{}, func(Event) {})
	if !errors.Is(err, ErrNoBackup) {
		t.Errorf("got %v, want ErrNoBackup", err)
	}
}

func TestIsLockedRecognisesTheMessages(t *testing.T) {
	for _, msg := range []string{
		"restic: unable to create lock in backend: repository is already locked by PID 812 on server by root: exit status 1",
		"repository is already locked exclusively by PID 1234",
		"Fatal: invalid lock file: LoadRaw(<lock/ababababab>): invalid data returned",
	} {
		if !IsLocked(errors.New(msg)) {
			t.Errorf("not recognised as a lock conflict: %q", msg)
		}
	}
	for _, err := range []error{nil, errors.New("wrong password or no key found"),
		context.Canceled, errors.New("connection reset by peer"), errors.New(cutLock),
		errors.New("unable to create lock in backend: write /repo/locks/ab: no space left on device")} {
		if IsLocked(err) {
			t.Errorf("wrongly recognised as a lock conflict: %v", err)
		}
	}
}

// restic 0.17 and later exit 11 when they cannot lock, whatever the message.
func TestIsLockedRecognisesTheExitStatus(t *testing.T) {
	if os.Getenv("SPARESHELF_TEST_EXIT") != "" {
		os.Exit(11)
	}
	c := exec.Command(os.Args[0], "-test.run=^TestIsLockedRecognisesTheExitStatus$")
	c.Env = append(os.Environ(), "SPARESHELF_TEST_EXIT=1")
	err := c.Run()
	if err == nil {
		t.Fatal("the helper exited cleanly")
	}
	if !IsLocked(fmt.Errorf("restic: %w", err)) {
		t.Errorf("exit status 11 was not recognised: %v", err)
	}
}

// A real collision: one restic process holds a lock, as a server's nightly
// backup would, and a prune from here runs into it.
func TestPruneCollidesWithAHeldLock(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		if p, err := exec.LookPath("restic"); err == nil {
			bin = p
		} else {
			t.Skip("restic not installed")
		}
	}
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "repo")
	repo := &Repo{Binary: bin, URL: repoDir, Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	// `backup --stdin` holds its lock until stdin closes, which is a lock held
	// for exactly as long as this test wants.
	holder := exec.Command(bin, "-r", repoDir, "--cache-dir", repo.CacheDir,
		"backup", "--stdin", "--stdin-filename", "dump.sql", "--host", "server")
	holder.Env = append(os.Environ(), "RESTIC_PASSWORD=test")
	stdin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		_ = holder.Process.Kill()
		_ = holder.Wait()
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		if locks, _ := os.ReadDir(filepath.Join(repoDir, "locks")); len(locks) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the holding backup never took its lock")
		}
		time.Sleep(50 * time.Millisecond)
	}

	err = repo.ForgetWithin(context.Background(), "server", "30d", true)
	if err == nil {
		t.Fatal("a prune succeeded against a repository another process holds")
	}
	if !IsLocked(err) {
		t.Errorf("the collision was not recognised as one: %v", err)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		t.Logf("restic exited %d: %v", ee.ExitCode(), err)
	}

	// Once whoever held it is gone, what they have left there is in nobody's way.
	_ = holder.Process.Kill()
	_ = holder.Wait()
	if locks, _ := os.ReadDir(filepath.Join(repoDir, "locks")); len(locks) == 0 {
		t.Error("the backup that was killed left no lock behind")
	}
	if err := repo.ForgetWithin(context.Background(), "server", "30d", true); err != nil {
		t.Errorf("a prune past the lock of a backup that was killed: %v", err)
	}
}

// moreThanFit names more snapshots than one command line holds. None is in any
// repository, so restic has to have been asked for the answer to be about that.
func moreThanFit() []string {
	ids := make([]string, 600)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i+1)
	}
	return ids
}

// A first cleanup after months of hourly backups names more snapshots than a
// Windows command line holds, so they go in batches: every one named is gone,
// none that was not, and the space is reclaimed once, at the end.
func TestSnapshotsAreRemovedInBatches(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(tmp, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 6 {
		// Something of its own in each, so that removing one leaves waste.
		if err := os.WriteFile(filepath.Join(data, "f"), []byte(strings.Repeat(string(rune('a'+i)), 1<<20)), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := repo.Backup(ctx, []string{data}, BackupOptions{}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sum.SnapshotID)
	}

	if err := repo.ForgetIDs(ctx, moreThanFit(), false, ""); err == nil || strings.Contains(err.Error(), "too long") {
		t.Errorf("600 at once: %v; want restic's own answer", err)
	}

	defer func(n int) { maxPerCommand = n }(maxPerCommand)
	maxPerCommand = 2
	if err := repo.ForgetIDs(ctx, ids[:5], true, ""); err != nil {
		t.Fatal(err)
	}
	left, err := repo.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].ID != ids[5] {
		t.Fatalf("%d snapshots left, want only the last one", len(left))
	}
	st, err := repo.StatsFor(ctx, "restore-size", ids[5])
	if err != nil || st.TotalSize != 1<<20 {
		t.Errorf("the one left holds %+v, %v", st, err)
	}
	// Each backup wrote one pack of files and one of folders, and only the last
	// one's are of any use now.
	packs, err := filepath.Glob(filepath.Join(repo.URL, "data", "*", "*"))
	if err != nil || len(packs) != 2 {
		t.Errorf("%d packs are still stored, want the 2 the last backup uses (%v)", len(packs), err)
	}
}

// Taking a key out of its online copies names every one of them too. Above
// some 480 it failed before restic had started, with Windows saying the file
// name was too long, and the key stayed online.
func TestAKeyIsTakenOutOfEveryCopyInBatches(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(tmp, "keys")
	put := func(name, data string) string {
		p := filepath.Join(keys, name)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	out := put("recovery.key", "to go")
	put("ops.key", "to stay")
	var ids []string
	for i := range 5 {
		put("n.txt", strconv.Itoa(i))
		sum, err := repo.Backup(ctx, []string{keys}, BackupOptions{}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sum.SnapshotID)
	}

	if err := repo.RewriteOutOf(ctx, moreThanFit(), []string{SnapshotPath(out)}); err == nil || strings.Contains(err.Error(), "too long") {
		t.Errorf("600 copies: %v; want restic's own answer", err)
	}

	defer func(n int) { maxPerCommand = n }(maxPerCommand)
	maxPerCommand = 2
	if err := repo.RewriteOutOf(ctx, ids, []string{SnapshotPath(out)}); err != nil {
		t.Fatal(err)
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != len(ids) {
		t.Errorf("%d copies are left of %d", len(snaps), len(ids))
	}
	for _, s := range snaps {
		var names []string
		if err := repo.WalkSnapshot(ctx, s.ID, func(e Entry) {
			if e.Type == "file" {
				names = append(names, filepath.Base(LocalPath(e.Path)))
			}
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"n.txt", "ops.key"}) || slices.Contains(ids, s.ID) {
			t.Errorf("%s holds %v; want everything but recovery.key, in a copy of its own", s.ShortID, names)
		}
	}
}

// Long paths leave room for fewer IDs beside them, and always for one.
func TestIDsFitBesideTheRestOfTheCommand(t *testing.T) {
	if n := perCommand([]string{"rewrite", "--forget", "--iexclude", "/C/Users/x/.ssh/id_ed25519"}); n != maxPerCommand {
		t.Errorf("beside one ordinary path: %d; want %d", n, maxPerCommand)
	}
	var args []string
	for range 100 {
		args = append(args, "--iexclude", "/C/"+strings.Repeat("d", 200))
	}
	n := perCommand(args)
	if size := len(strings.Join(args, " ")) + n*65; n < 1 || n >= maxPerCommand || size > 32_000 {
		t.Errorf("beside 100 long ones: %d, %d characters in all", n, size)
	}
	if n := perCommand([]string{strings.Repeat("d", 40_000)}); n != 1 {
		t.Errorf("with no room at all: %d; want 1, and Windows's own answer", n)
	}
}
