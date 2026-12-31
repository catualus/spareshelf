package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/windows"
)

// quitWait is how long Quit waits for cancelled jobs to stop before exiting
// regardless.
//
// The point of waiting at all is what a job does on its way out. A prune or a
// delete puts the repository back to append-only — a round trip to the
// storage box that rewrites the key's forced command — and an in-place restore
// undoes what it had already replaced. Exiting first kills restic and ssh
// through the job object and skips all of that: the repository stays
// deletable by the everyday key until the next launch notices, which after a
// deliberate quit can be days. Two minutes covers a slow link; a job that has
// not stopped by then is not going to, and Spareshelf still has to quit.
const quitWait = 2 * time.Minute

var quitting atomic.Bool

// quit is the tray's Quit, and what a setup asks for (outside.go), which then
// says why. With nothing in hand it exits at once. Otherwise it says what is
// running and asks, unless there is nobody to ask; on yes it cancels
// everything, waits for the jobs to finish stopping, and only then exits. It
// reports whether Spareshelf goes.
//
// Runs on the menu's own goroutine, so waiting here does not hold up the UI
// thread — which the jobs need, since every progress update they publish on
// the way out goes through it.
func quit(app *application.App, ask bool, why string) bool {
	if !quitting.CompareAndSwap(false, true) {
		return true // already stopping, or asking; a second click changes nothing
	}
	// Closed in the same step as the check, so the scheduler cannot start a
	// prune in the moment between finding nothing running and exiting.
	if runner.closeIfIdle() {
		letStorageBeMade()
		app.Quit()
		return true
	}
	running, waiting := runner.inHand()
	if ask && !confirmQuit(quitQuestion(why, running, waiting)) {
		quitting.Store(false)
		frontDoor.stay() // a setup may be waiting for the answer to a question that was open already
		return false
	}

	trayStatus.setQuitting()
	log.Printf("quit: stopping %s", strings.Join(append(running, fmt.Sprintf("%d waiting", waiting)), ", "))
	if !runner.shutdown(quitWait) {
		log.Printf("quit: jobs still running after %s; quitting anyway — a maintenance window left open is closed at the next launch", quitWait)
	}
	letStorageBeMade()
	app.Quit()
	return true
}

// letStorageBeMade waits for storage that is being added. Cut off in the middle it would be
// half made, and it is no job that could be asked about: it takes a minute at most.
func letStorageBeMade() {
	if !storageMade(quitWait) {
		log.Printf("quit: the storage that is being added is not done after %s; quitting anyway — adding it again goes on with it", quitWait)
	}
}

// quitQuestion is what is asked before what is running gets stopped.
func quitQuestion(why string, running []string, waiting int) string {
	var b strings.Builder
	switch len(running) {
	case 0:
	case 1:
		fmt.Fprintf(&b, "%s is running.", running[0])
	default:
		fmt.Fprintf(&b, "Running: %s.", strings.Join(running, "; "))
	}
	if waiting > 0 {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		more := ""
		if len(running) > 0 {
			more = "more "
		}
		fmt.Fprintf(&b, "%d %s%s waiting to run.", waiting, more, plural(waiting, "job is", "jobs are"))
	}
	it := "it"
	if len(running)+waiting > 1 {
		it = "them"
	}
	fmt.Fprintf(&b, "\n\nQuitting stops %[1]s. Spareshelf waits for %[1]s to stop cleanly first, and nothing "+
		"runs on schedule until Spareshelf is started again.\n\nStop %[1]s and quit?", it)
	return strings.TrimLeft(why+"\n\n"+b.String(), "\n")
}

// confirmQuit asks it. Windows' own message box, because the window may be
// hidden — Quit is on the tray, and the person using it is not necessarily
// looking at Spareshelf at all. Not Wails' way to one: that leaves it behind the
// setup that wants to know.
func confirmQuit(question string) bool {
	return messageBox("Quit Spareshelf?", windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2, question) == idYes
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// quitVerbs words a running job for the question asked before quitting.
var quitVerbs = map[string]string{
	"backup": "A backup of", "archive": "Archiving",
	"restore": "A restore of", "check": "A check of", "prune": "A cleanup of", "delete": "Deleting from",
	"repair": "A repair of",
}

// inHand names the jobs running now, and counts those waiting.
func (j *jobs) inHand() (running []string, waiting int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, l := range j.lanes {
		if !l.busy {
			continue
		}
		verb, ok := quitVerbs[l.state.Kind]
		if !ok {
			verb = l.state.Kind
		}
		running = append(running, verb+" "+l.state.Target)
	}
	return running, len(j.queue)
}

// closeIfIdle refuses all new work if nothing is running or waiting, and
// reports whether it did.
func (j *jobs) closeIfIdle() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.queue) > 0 {
		return false
	}
	for _, l := range j.lanes {
		if l.busy {
			return false
		}
	}
	j.closing = true
	return true
}

// shutdown stops everything for a quit: nothing new is accepted, the queue is
// dropped, and every running job is cancelled. It then waits, up to limit, for
// the lanes to empty, and reports whether they did.
//
// Cancelling rather than abandoning is the whole point. A cancelled job runs
// its own way out — a prune closes its maintenance window with a context of
// its own, precisely because cancellation is the usual way one ends early —
// and it records how it ended, where a killed one leaves no trace at all.
func (j *jobs) shutdown(limit time.Duration) bool {
	j.mu.Lock()
	j.closing = true
	j.queue = nil
	var cancels []context.CancelCauseFunc
	for _, l := range j.lanes {
		if l.busy && l.cancel != nil {
			cancels = append(cancels, l.cancel)
		}
	}
	s := j.viewLocked()
	j.mu.Unlock()
	emit(s)

	for _, cancel := range cancels {
		cancel(errCancelled)
	}
	deadline := time.Now().Add(limit)
	for j.busy() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
	return true
}
