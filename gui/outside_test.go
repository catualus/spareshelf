package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// theDoor has this program stand in for a Spareshelf that runs, under the name before the bar. What
// is behind it is what that one does when it is asked to quit.
const theDoor = "TEST_ANSWERS_THE_DOOR"

const (
	quits  = "quits"
	stays  = "says no where it asks" // and quits where it doesn't
	hangs  = "hangs"
	isHome = "home"
)

// answerTheDoor says that it is home, and then what it was asked.
func answerTheDoor(how string) {
	name, does, _ := strings.Cut(how, "|")
	err := doorbell(name).answer(func(ask bool) bool {
		fmt.Println(ask)
		if does == stays && ask {
			return false
		}
		if does != hangs {
			go func() {
				time.Sleep(300 * time.Millisecond) // what is running comes to an end
				os.Exit(0)
			}()
		}
		return true
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(isHome)
	time.Sleep(time.Minute)
}

// someoneHome starts one, and gives what it says from then on.
func someoneHome(t *testing.T, d doorbell, does string) (says *bufio.Scanner, running func() bool) {
	t.Helper()
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), theDoor+"="+string(d)+"|"+does)
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	t.Cleanup(func() { _ = c.Process.Kill(); _, _ = io.Copy(io.Discard, out); <-ended })
	says = bufio.NewScanner(out)
	if !says.Scan() || says.Text() != isHome {
		t.Fatalf("it said %q: %v", says.Text(), says.Err())
	}
	go func() { _, _ = c.Process.Wait(); close(ended) }()
	return says, func() bool {
		select {
		case <-ended:
			return false
		case <-time.After(100 * time.Millisecond):
			return true
		}
	}
}

// ownDoor is a name that no other Spareshelf on this PC has, least of all the one that backs it up.
func ownDoor(t *testing.T) doorbell {
	return doorbell(fmt.Sprintf("spareshelf-test-%s-%d-%d", t.Name(), os.Getpid(), time.Now().UnixNano()))
}

func TestASetupAsksSpareshelfToQuit(t *testing.T) {
	d := ownDoor(t)
	if came := d.ring(true, time.Minute); came != isGone {
		t.Errorf("with none running: %v", came)
	}
	for _, ask := range []bool{true, false} {
		says, running := someoneHome(t, d, quits)
		start := time.Now()
		if came := d.ring(ask, time.Minute); came != isGone {
			t.Fatalf("asking first %v: %v", ask, came)
		}
		if running() {
			t.Errorf("asking first %v: it was said to be gone after %s, and still runs", ask, time.Since(start))
		}
		if !says.Scan() || says.Text() != fmt.Sprint(ask) {
			t.Errorf("it was to ask first: %v, and was told %s", ask, says.Text())
		}
	}
}

// Whoever is asked may say no, as often as they like, and then nothing happens to Spareshelf.
func TestSpareshelfStaysWhenSomebodySaysNo(t *testing.T) {
	d := ownDoor(t)
	_, running := someoneHome(t, d, stays)
	for range 2 {
		if came := d.ring(true, time.Minute); came != staysOpen || !running() {
			t.Fatalf("%v, and it still runs: %v", came, running())
		}
	}
	// An answer nobody waited for any more is not taken for the next one.
	d.stay()
	if came := d.ring(false, time.Minute); came != isGone || running() {
		t.Errorf("a setup with nobody at it: %v, and it still runs: %v", came, running())
	}
}

// One that hangs doesn't hold a setup up for ever.
func TestASetupDoesNotWaitForEver(t *testing.T) {
	d := ownDoor(t)
	_, running := someoneHome(t, d, hangs)
	if came := d.ring(true, 700*time.Millisecond); came != saysNoWord || !running() {
		t.Errorf("%v, and it still runs: %v", came, running())
	}
}

// Where two run in one session, the first one answers for as long as it is there.
func TestOnlyOneSpareshelfAnswers(t *testing.T) {
	d := ownDoor(t)
	_, running := someoneHome(t, d, quits)
	if err := d.answer(func(bool) bool { t.Error("the second one was asked"); return true }); err == nil {
		t.Error("a second one answers as well")
	}
	if came := d.ring(true, time.Minute); running() {
		t.Errorf("the first one still runs: %v", came)
	}
}
