//go:build windows

package procgroup

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// stops has this program stand in for the ssh that comes with Windows, in the state that one
// is in when it has stopped for good. As "busy" it goes on doing something else.
const stops = "SPARESHELF_TEST_STOPS"

// starts names a program, and has this one stand in for restic, which starts it and waits.
const starts = "SPARESHELF_TEST_STARTS"

func TestMain(m *testing.M) {
	if program := os.Getenv(starts); program != "" {
		c := exec.Command(program)
		c.Env = append(os.Environ(), starts+"=")
		_, _ = c.StdinPipe() // which it does not close
		c.Stderr = os.Stderr
		_ = c.Run()
		os.Exit(c.ProcessState.ExitCode())
	}
	if how := os.Getenv(stops); how != "" {
		stopLikeSSH(how == "busy")
	}
	LookEvery = 100 * time.Millisecond
	if err := Init(); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

const lastWords = "Connection to 127.0.0.1 closed by remote host."

// stopLikeSSH has one thread read what comes in, and another wait for that one to end.
func stopLikeSSH(busy bool) {
	if busy {
		go func() {
			for range time.Tick(10 * time.Millisecond) {
			}
		}()
	}
	read := windows.NewLazySystemDLL("msvcrt.dll").NewProc("getchar").Addr()
	thread, _, err := kernel32.NewProc("CreateThread").Call(0, 0, read, 0, 0, 0)
	if thread == 0 {
		log.Fatal(err)
	}
	_, _ = windows.WaitForSingleObject(windows.Handle(thread), windows.INFINITE)
	fmt.Fprint(os.Stderr, lastWords)
	os.Exit(255)
}

// An ssh that has stopped for good ends, and as it would have by itself. Nothing else is
// touched, whatever it waits for.
func TestAnSSHThatHasStopped(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	called := func(name string) string {
		at := filepath.Join(dir, name)
		// Another name for it is made at once, but not on another drive.
		if os.Link(self, at) != nil {
			if err := os.WriteFile(at, program, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return at
	}
	ssh, other := called("ssh.exe"), called("other.exe")
	mute, err := net.Listen("tcp", "127.0.0.1:0") // takes a connection, and says nothing
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mute.Close() }) // after those below, which run at the same time
	_, port, _ := net.SplitHostPort(mute.Addr().String())
	theirs := filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "ssh.exe")

	for what, c := range map[string]struct {
		start *exec.Cmd
		env   string
		ends  bool
	}{
		"one that was started here":    {exec.Command(ssh), stops + "=1", true},
		"one that restic has started":  {exec.Command(self, "-test.run=^$"), starts + "=" + ssh, true},
		"one that is still busy":       {exec.Command(ssh), stops + "=busy", false},
		"another program":              {exec.Command(other), stops + "=1", false},
		"one that waits for a server":  {exec.Command(theirs, "-F", "none", "-p", port, "127.0.0.1"), "", false},
		"one that restic is busy with": {exec.Command(self, "-test.run=^$"), starts + "=" + other, false},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			if _, err := os.Stat(c.start.Path); err != nil {
				t.Skip(err)
			}
			var said bytes.Buffer
			c.start.Env = append(os.Environ(), stops+"=1", c.env)
			c.start.Stderr = &said
			in, err := c.start.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := c.start.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() { _ = c.start.Wait(); close(ended) }()
			defer func() { _ = c.start.Process.Kill(); <-ended }()
			patience := 30 * time.Second
			if !c.ends {
				patience = 30 * LookEvery
			}
			select {
			case <-ended:
				if code := c.start.ProcessState.ExitCode(); !c.ends || code != 255 || said.String() != lastWords {
					t.Errorf("it ended with %d and %q", code, said.String())
				}
			case <-time.After(patience):
				if c.ends {
					t.Error("it does not end")
				}
			}
			_ = in.Close()
		})
	}
}
