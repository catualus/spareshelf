package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// ssh asks the program that started restic for a server's password. In a test
// that is this one, which then has to answer rather than run the tests again.
func TestMain(m *testing.M) {
	if restic.AnswerSSH() {
		return
	}
	if says := os.Getenv(resticSays); says != "" {
		fmt.Fprintln(os.Stderr, says)
		os.Exit(1)
	}
	if notes := os.Getenv(resticAsked); notes != "" {
		os.Exit(asked(notes))
	}
	if how := os.Getenv(theDoor); how != "" {
		answerTheDoor(how)
		return
	}
	if live() {
		os.Exit(m.Run())
	}
	leave, err := profileForTests()
	if err != nil {
		log.Fatalf("no profile for the tests: %v", err)
	}
	if dir := os.Getenv(makeReady); dir != "" {
		err := makeThemReady(dir)
		leave()
		if err != nil {
			log.Fatalf("no storage for the tests: %v", err)
		}
		return
	}
	ready.dir, ready.bin = os.Getenv(readyAt), resticHere()
	storagetest.WindowsSSH()
	pc := fmt.Sprintf("tests %d %d", os.Getpid(), time.Now().UnixNano())
	restore.PCName = func() (string, error) { return pc, nil }
	storage.OwnDrive = func(string) bool { return false } // a folder here is somebody's NAS in many of these
	code := m.Run()
	leave()
	os.Exit(code)
}

// resticSays has this program stand in for restic, say that and fail.
const resticSays = "TEST_RESTIC_SAYS"

// resticAsked has it write down in that file what restic is asked for, a line each, and then
// have the real one do it, which is at resticReal.
const (
	resticAsked = "TEST_RESTIC_ASKED"
	resticReal  = "TEST_RESTIC_REAL"
	// The line drops at that run after the last one in the making of storage, which adds its
	// key, counted from one.
	resticDrops = "TEST_RESTIC_DROPS"
)

func asked(notes string) (code int) {
	if drops := os.Getenv(resticDrops); drops != "" {
		before, _ := os.ReadFile(notes)
		if _, since, made := strings.Cut(string(before), "key add "); made && fmt.Sprint(strings.Count(since, "\n")) == drops {
			fmt.Fprintln(os.Stderr, "Fatal: unable to open repository: ssh: the connection was lost")
			return 1
		}
	}
	f, err := os.OpenFile(notes, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
	}
	if err = errors.Join(err, f.Close()); err != nil {
		log.Fatal(err)
	}
	c := exec.Command(os.Getenv(resticReal), os.Args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil && c.ProcessState == nil {
		log.Fatal(err)
	}
	return c.ProcessState.ExitCode()
}

// live reports whether this is a run against the real storage, which takes the
// real settings and is asked for by name.
func live() bool {
	return slices.ContainsFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "SPARESHELF_") })
}

const profilePrefix = "spareshelf-tests-"

// profileForTests gives the whole run a profile that is nobody's.
//
// A test that needs one makes its own, and what was there before is put back
// when it is over. A job it did not wait for goes on after that, and writes down
// how it went wherever the settings are by then. That was the history of whoever
// ran the tests: it had a cleanup in it that failed on a test's storage, and
// their own Spareshelf was going to make up for that the night after.
func profileForTests() (leave func(), err error) {
	restics := filepath.Join("Microsoft", "WinGet", "Links", "restic.exe")
	installed, noRestic := filepath.EvalSymlinks(filepath.Join(os.Getenv("LOCALAPPDATA"), restics))

	home, err := os.MkdirTemp("", profilePrefix)
	if err != nil {
		return nil, err
	}
	local := filepath.Join(home, "AppData", "Local")
	for name, dir := range map[string]string{
		"USERPROFILE": home, "APPDATA": filepath.Join(home, "AppData", "Roaming"), "LOCALAPPDATA": local,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.Setenv(name, dir); err != nil {
			return nil, err
		}
	}
	// The tests look for restic where WinGet puts it, and skip what they cannot
	// try without it.
	if noRestic == nil {
		at := filepath.Join(local, restics)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			return nil, err
		}
		if os.Link(installed, at) != nil { // from another drive, say
			if err := copyFile(installed, at); err != nil {
				return nil, err
			}
		}
	}
	return func() {
		for range 20 { // the last restic may only just be ending
			if os.RemoveAll(home) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}, nil
}

// What a job writes once its test is over goes nowhere near the Spareshelf of
// whoever runs the tests.
func TestNothingHereReachesARealProfile(t *testing.T) {
	if live() {
		t.Skip("this run is about the real one")
	}
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	for what, at := range map[string]string{
		"the history": runs.Path, "APPDATA": os.Getenv("APPDATA"),
		"LOCALAPPDATA": os.Getenv("LOCALAPPDATA"), "USERPROFILE": os.Getenv("USERPROFILE"),
	} {
		if !strings.HasPrefix(at, filepath.Join(os.TempDir(), profilePrefix)) {
			t.Errorf("%s is %s", what, at)
		}
	}
	if real, err := exec.LookPath("restic"); err == nil {
		if _, err := os.Stat(filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")); err != nil {
			t.Errorf("restic is at %s, and every test that needs it is skipped", real)
		}
	}
}
