package restic

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// breakOffAfter has this program stand in for the ssh that restic reaches an rclone
// through, and the connection end once so many bytes have come back over it.
const breakOffAfter = "SPARESHELF_TEST_BREAK_OFF_AFTER"

// brokenSSH is that. rclone is here and not at the other end of anything.
func brokenSSH(after int64) {
	c := exec.Command("rclone", os.Args[1:]...)
	c.Stdin = os.Stdin
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := io.CopyN(os.Stdout, out, after); err != nil {
		_ = c.Wait()
		os.Exit(0) // restic was done before
	}
	_ = c.Process.Kill()
	fmt.Fprintln(os.Stderr, "Connection to 127.0.0.1 closed by remote host.")
	os.Exit(255)
}

// A connection that breaks off under a check says nothing about what is stored, and
// what the check leaves behind keeps no backup out.
func TestAConnectionToRcloneThatBreaksOff(t *testing.T) {
	// It then says on every connection that it has none, as the one on a Storage Box did.
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "none.conf"))
	repo, tmp := rcloneRepo(t, "")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	broken := *repo
	broken.Options = append([]string{"rclone.program=" + Quoted(self)}, repo.Options[1:]...)

	ctx := t.Context()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	backUp := func(name string, size int) {
		t.Helper()
		data := make([]byte, size)
		_, _ = rand.Read(data)
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {}); err != nil {
			t.Fatalf("the backup of %q: %v", name, err)
		}
	}
	backUp("first", 24<<20)
	// Before it has the keys, while it reads the index, and in the middle of the data.
	for _, after := range []string{"300", "3000", "200000"} {
		t.Setenv(breakOffAfter, after)
		err := broken.Check(ctx, "1/1", func(Event) {})
		if err == nil || Damaged(err.Error()) || !Dropped(err.Error()) || !strings.Contains(Explain(err.Error()), "broke off") {
			t.Errorf("a check cut off after %s bytes: %v", after, err)
		}
		backUp("after "+after, 1000)
	}
	found := func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok {
			t.Errorf("a check of sound storage found: %s", e.Message)
		}
	}
	if err := repo.Check(ctx, "1/1", found); err != nil {
		t.Errorf("a whole check afterwards: %v", err)
	}

	// What it finds before the connection breaks is so nevertheless.
	packs, _ := filepath.Glob(filepath.Join(tmp, "repo", "data", "*", "*"))
	for _, at := range packs {
		if info, err := os.Stat(at); err != nil || info.Size() < 1<<20 {
			continue // the lists of the files, say
		}
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		err := broken.Check(ctx, "1/1", func(Event) {})
		if err == nil || !Dropped(err.Error()) || !Damaged(err.Error()) || !strings.Contains(Explain(err.Error()), "is damaged") {
			t.Errorf("a file is missing, and the connection broke off after that: %v", err)
		}
		return
	}
	t.Error("nothing was stored")
}

// pullsOut has this program stand in for restic, and somebody pull out the drive it names
// in the middle of a check.
const pullsOut = "SPARESHELF_TEST_PULLS_OUT"

// pulledOut is that.
func pulledOut(drive string) {
	if slices.Contains(os.Args, "check") {
		if err := os.Rename(drive, drive+" in a pocket"); err != nil {
			panic(err)
		}
		fmt.Fprintln(os.Stderr, `{"message_type":"error","message":"pack df5eca05c6dd: does not exist\n"}
{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}`)
		os.Exit(1)
	}
	c := exec.Command(resticAt(), os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	_ = c.Run()
	os.Exit(c.ProcessState.ExitCode())
}

// Everything is missing from a drive that is pulled out in the middle of a check, as if
// it had been lost.
func TestADriveThatIsPulledOut(t *testing.T) {
	dir := t.TempDir()
	drive := filepath.Join(dir, "drive")
	repo := &Repo{Binary: resticHere(t), URL: drive, Backend: "local", CacheDir: filepath.Join(dir, "cache"), Password: StaticPassword("test")}
	ctx := t.Context()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a file")
	if err := os.WriteFile(file, []byte("something to keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Backup(ctx, []string{file}, BackupOptions{}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	packs, _ := filepath.Glob(filepath.Join(drive, "data", "*", "*"))
	if len(packs) == 0 {
		t.Fatal("nothing was stored")
	}
	if err := os.Remove(packs[0]); err != nil {
		t.Fatal(err)
	}
	err := repo.Check(ctx, "", func(Event) {})
	if err == nil || !Damaged(err.Error()) {
		t.Fatalf("a file is gone from a drive that is there: %v", err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pulled := *repo
	pulled.Binary = self
	t.Setenv(pullsOut, drive)
	for what, check := range map[string]func() error{
		"a check":                            func() error { return pulled.Check(ctx, "", func(Event) {}) },
		"making sure that all of it's there": func() error { return pulled.AllThere(ctx, nil, func(Event) {}) },
	} {
		if err := check(); err == nil || Damaged(err.Error()) || !strings.Contains(Explain(err.Error()), "plug it in again") {
			t.Errorf("%s, and the drive is pulled out: %v", what, err)
		}
		// What it had read by then is as wrong as it was.
		read := errors.New("pack df5eca05c6dd contains 1 errors: [unexpected pack id 1abae322]; Fatal: repository contains errors")
		if err := repo.stillThere(ctx, read); !Damaged(err.Error()) {
			t.Errorf("a file on it was not what had been stored: %v", err)
		}
		if err := os.Rename(drive+" in a pocket", drive); err != nil {
			t.Fatal(err)
		}
	}
}
