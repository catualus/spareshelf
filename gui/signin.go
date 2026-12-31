package main

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/autostart"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/home"
)

// takeOver gives the folders of a FileSync the new name, see home.TakeOver, and is what to say
// about that in the log, which can't be written before. As long as a FileSync runs it keeps
// them: it reads its settings whenever it needs them.
func takeOver(args []string) string {
	if slices.Contains(args, "--quit") || slices.Contains(args, "--quit-now") || frontDoor.anyoneHome() {
		return ""
	}
	did, err := home.TakeOver()
	var say []string
	if len(did) > 0 {
		say = append(say, "taken over from FileSync: "+strings.Join(did, ", "))
	}
	if err != nil {
		say = append(say, fmt.Sprintf("a folder of FileSync's could not be taken over yet: %v", err))
	}
	return strings.Join(say, "; ")
}

// followHome has a folder to back up that was in one of those two be looked for where it is now.
func followHome() {
	if did, err := config.FollowHome(); err != nil {
		log.Printf("settings: folders of FileSync's own could not be given their new name: %v", err)
	} else if len(did) > 0 {
		log.Printf("settings: what was in a folder of FileSync's own is now %s", strings.Join(did, ", "))
	}
}

// repairAutostart fixes autostart that is set up and broken, and moves an old
// Run-key entry, or a task by a name from before, onto the account's own. It
// never sets autostart up where the user has not.
func repairAutostart() {
	if msg, err := autostart.Repair(); err != nil {
		log.Printf("autostart: %v", err)
	} else if msg != "" {
		log.Printf("autostart: %s", msg)
	}
}

// signInGrace is how long after sign-in a missing startup launch is not yet a
// failure. The task waits ten seconds after sign-in before starting Spareshelf,
// and someone who opens it by hand in the meantime should not be told that
// autostart failed while it is still about to happen.
const signInGrace = 3 * time.Minute

// signInFailure describes a sign-in this session at which Spareshelf should have
// started and did not, or returns "" when there is nothing to report.
//
// Recomputed on every status refresh rather than once at startup. If Spareshelf
// was opened by hand just before the task fired, the task's launch is recorded
// a few seconds later by the second process on its way out — and a verdict
// taken at startup would have been reported wrongly for the rest of the day.
func signInFailure() string {
	v := autostart.VerifySignIn()
	if !v.Failed() || time.Since(v.LogonAt) < signInGrace {
		return ""
	}
	// Set up during this session: there has been no sign-in yet at which it
	// could have worked, so there is nothing to judge.
	if at, ok := autostart.RegisteredAt(); ok && at.After(v.LogonAt) {
		return ""
	}
	return fmt.Sprintf("%s — %s", v.LogonAt.Local().Format("Mon 2 Jan, 15:04"), v.Reason)
}
