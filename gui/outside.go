package main

import (
	"errors"
	"log"
	"time"

	"golang.org/x/sys/windows"
)

// Asked to quit from outside.
//
// The installer and the uninstaller need Spareshelf to be gone, and used to see to that by force.
// Whatever ran was broken off: a cleanup with the storage unlocked, a restore with half of the
// files replaced, a backup nobody had been asked about. Now they start Spareshelf.exe --quit, which
// asks the copy that runs to quit as somebody would who picks Quit in its menu. That one says what
// is running, asks, and stops it cleanly before it goes. --quit-now is for a setup without anybody
// at it: the same without the question.

// doorbell is how one Spareshelf.exe asks another: a few objects of Windows that both know by name.
// Such names are a sign-in session's own, like the one Spareshelf that can run in it.
//
// This one is still the name from when Spareshelf was called FileSync, and so is the one in main.go
// that lets only one run. A setup can ask a FileSync to quit by it, and the two never run side by
// side on the same settings.
type doorbell string

const frontDoor doorbell = "dev.catualus.filesync"

const (
	// atHome is there as long as a Spareshelf runs that answers. The setup looks for it too
	// (installer/spareshelf.iss), so it is one of the few names that must not change.
	atHome  = ".running"
	quitAsk = ".quit"
	quitNow = ".quit-now"
	// staying is the answer when somebody said no.
	staying = ".stays"
)

func (d doorbell) name(of string) *uint16 {
	return windows.StringToUTF16Ptr(string(d) + of) // it has no zero byte in it, which is all that is refused
}

// quitAnswer is what came of asking, and the exit code of --quit.
type quitAnswer int

const (
	isGone     quitAnswer = iota // nothing runs, or not any more
	staysOpen                    // somebody was asked and said no
	saysNoWord                   // it still runs, and hasn't said why
)

func (a quitAnswer) String() string {
	return [...]string{"nothing runs now", "it was asked, and stays", "no answer"}[a]
}

// patienceFor is how long it may take: what is running and storage that is being made have
// quitWait each to come to an end, and somebody who is asked has time to think about it.
func patienceFor(ask bool) time.Duration {
	if ask {
		return 10*time.Minute + 2*quitWait
	}
	return time.Minute/2 + 2*quitWait
}

// answer has this copy quit when it is asked to, from now until it ends. quit reports whether
// Spareshelf is on its way out. Where another copy answers already, this one leaves it to that.
func (d doorbell) answer(quit func(ask bool) bool) error {
	// The handles are kept until the process ends, which is when the names go. That is how a setup
	// knows, so another copy must not keep one of them.
	if h, err := windows.CreateMutex(nil, false, d.name(atHome)); err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return err
	}
	var bells [3]windows.Handle
	for i, of := range []string{quitAsk, quitNow, staying} {
		h, err := windows.CreateEvent(nil, 0, 0, d.name(of))
		if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return err
		}
		bells[i] = h
	}
	go func() {
		for {
			which, err := windows.WaitForMultipleObjects(bells[:2], false, windows.INFINITE)
			if err != nil {
				log.Printf("quit: Spareshelf can't be asked from outside any more: %v", err)
				return
			}
			log.Printf("quit: asked to by a setup")
			if !quit(which == windows.WAIT_OBJECT_0) {
				d.stay()
			}
		}
	}()
	return nil
}

// stay tells whoever asked that Spareshelf goes on running.
func (d doorbell) stay() {
	if h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, d.name(staying)); err == nil {
		_ = windows.SetEvent(h)
		windows.CloseHandle(h)
	}
}

// mayComeForward lets a window of any other program come to the front, once. Only the one that is
// in front can allow it, or what that has started, which here is a setup.
var mayComeForward = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")

// ring asks the Spareshelf that runs to quit, and waits until it has, or for its word that it
// doesn't, for as long as patience.
func (d doorbell) ring(ask bool, patience time.Duration) quitAnswer {
	which := quitNow
	if ask {
		which = quitAsk
		_, _, _ = mayComeForward.Call(^uintptr(0)) // ASFW_ANY; its question is no use behind the setup
	}
	const access = windows.EVENT_MODIFY_STATE | windows.SYNCHRONIZE
	bell, err := windows.OpenEvent(access, false, d.name(which))
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return isGone
	}
	if err != nil {
		return saysNoWord // one that runs as an administrator can't be asked by one that doesn't
	}
	stays, err := windows.OpenEvent(access, false, d.name(staying))
	if err != nil {
		windows.CloseHandle(bell)
		return saysNoWord
	}
	defer windows.CloseHandle(stays)
	_ = windows.ResetEvent(stays) // an answer to somebody who had stopped waiting
	err = windows.SetEvent(bell)
	windows.CloseHandle(bell)
	if err != nil {
		return saysNoWord
	}
	for end := time.Now().Add(patience); time.Now().Before(end); {
		if got, _ := windows.WaitForSingleObject(stays, 200); got == windows.WAIT_OBJECT_0 {
			return staysOpen
		}
		if !d.anyoneHome() {
			return isGone
		}
	}
	return saysNoWord
}

// anyoneHome reports whether a Spareshelf runs that can be asked.
func (d doorbell) anyoneHome() bool {
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, d.name(atHome))
	if err != nil {
		return !errors.Is(err, windows.ERROR_FILE_NOT_FOUND)
	}
	windows.CloseHandle(h)
	return true
}
