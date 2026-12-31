// Package autostart starts the application when the user signs in.
//
// A scheduler that only runs while you happen to have the window open is not a
// scheduler. This is what makes "nightly at 04:00" mean anything on a desktop
// that gets rebooted.
//
// It is done with a Task Scheduler logon task — see task_windows.go for why the
// Run key was abandoned — and judged by one standard throughout: did the
// program actually start? Every earlier version of this package answered an
// easier question, and each time Settings reported autostart as working while
// nothing started. VerifySignIn is the answer that cannot be fooled.
package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// Flag is passed by the sign-in task, so the application can tell a sign-in
// launch from the user opening it, and start to the tray rather than putting a
// window in front of someone who just logged in.
const Flag = "--startup"

// State is whether sign-in will start the program.
type State int

const (
	// Off: autostart is not set up.
	Off State = iota
	// On: the task exists, is enabled, and points at a program that is there.
	On
	// Broken: autostart is set up and will not start the program. Reason says
	// why — "off" would invite switching on something already on and broken.
	Broken
)

// Status is the whole answer, for the interface.
type Status struct {
	State  State
	Target string // the executable the task runs
	Reason string // set when State is Broken

	old bool // the task has a name from before (see oldNames)
}

// Inspect reports whether sign-in will start the program.
func Inspect() Status {
	t, err := queryTask()
	if err != nil {
		// Task Scheduler could not be asked. Claiming "broken" on that basis would
		// put a false alarm on the dashboard, so say nothing either way.
		return Status{State: Off}
	}
	if !t.Exists {
		if legacyRunEntry() {
			return Status{State: Broken,
				Reason: "autostart still uses the old startup entry, which Windows never launched"}
		}
		return Status{State: Off}
	}

	st := Status{State: Broken, Target: t.Execute, old: t.Old}
	switch {
	case !t.Enabled:
		st.Reason = "the sign-in task is disabled in Task Scheduler"
	case t.Logon == 0:
		st.Reason = "the sign-in task has no sign-in trigger"
	case !filepath.IsAbs(t.Execute) || filepath.Clean(t.Execute) != t.Execute:
		st.Reason = "the sign-in task's program path is malformed"
	case !strings.Contains(t.Arguments, Flag):
		st.Reason = "the sign-in task does not pass " + Flag
	default:
		if _, err := os.Stat(t.Execute); err != nil {
			st.Reason = "the sign-in task points at a program that is not there"
		} else {
			st.State = On
		}
	}
	return st
}

// Enabled reports whether sign-in will start the program.
func Enabled() (bool, error) { return Inspect().State == On, nil }

// Stale reports autostart that is set up and will not work, with the program it
// names and why.
func Stale() (bool, string, string) {
	st := Inspect()
	return st.State == Broken, st.Target, st.Reason
}

// Enable sets the program to start at sign-in.
//
// It prefers the installed copy over whichever binary is running. Switching it
// on from a build in the source tree used to register that build — a directory
// that is gitignored and rewritten by every build.
func Enable() error {
	exe, err := preferredExecutable()
	if err != nil {
		return err
	}
	if strings.ContainsRune(exe, '"') {
		return fmt.Errorf("cannot start %q at sign-in", exe)
	}
	if err := registerTask(exe); err != nil {
		return err
	}
	// The old mechanism goes once the new one is in place, never before: a
	// failure above leaves whatever was there untouched.
	return removeLegacyRunEntry()
}

// Disable stops the program starting at sign-in.
func Disable() error {
	if err := deleteTask(); err != nil {
		return err
	}
	return removeLegacyRunEntry()
}

// Set applies the desired state.
func Set(on bool) error {
	if on {
		return Enable()
	}
	return Disable()
}

// Repair fixes autostart that is set up and will not work.
//
// It only ever repairs. Nothing is created where the user has not asked for it,
// and a task disabled in Task Scheduler is left alone — that is a choice, not
// damage. The migrations it performs are moving an old Run-key entry to the
// task, which is the same request expressed in a form Windows acts on, and
// giving a task by a name from before the one it has now. That one goes on
// starting the program it did, unless that is a FileSync that was left there: it
// knows nothing of the settings since they are Spareshelf's.
//
// Returns what it did, for the log, or "" when nothing needed doing.
func Repair() (string, error) {
	st := Inspect()
	if st.State == On && st.old {
		exe := st.Target
		if strings.EqualFold(filepath.Base(exe), legacyProgram) {
			var err error
			if exe, err = preferredExecutable(); err != nil {
				return "", err
			}
		}
		if err := registerTask(exe); err != nil {
			return "", fmt.Errorf("autostart works, by a name from before, and could not be given the new one: %w", err)
		}
		return "the sign-in task has its new name, and runs " + exe, nil
	}
	if st.State != Broken || strings.Contains(st.Reason, "disabled") {
		return "", nil
	}
	if err := Enable(); err != nil {
		return "", fmt.Errorf("autostart is broken (%s) and could not be fixed: %w", st.Reason, err)
	}
	exe, _ := preferredExecutable()
	return fmt.Sprintf("repaired autostart (%s) — sign-in now runs %s", st.Reason, exe), nil
}

// LaunchedAtStartup reports whether this process was started at sign-in.
func LaunchedAtStartup() bool { return HasFlag(os.Args[1:]) }

// HasFlag reports whether an argument list carries the startup flag. Exposed so
// a second launch's arguments can be checked by the instance already running.
func HasFlag(args []string) bool {
	for _, a := range args {
		if a == Flag {
			return true
		}
	}
	return false
}

// preferredExecutable is the installed copy when there is one, and the running
// binary otherwise.
func preferredExecutable() (string, error) {
	if p := installedExecutable(); p != "" {
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	return filepath.Abs(exe)
}

// installedExecutable is where the installer puts the program, if it is there.
func installedExecutable() string {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return ""
	}
	p := filepath.Join(local, "Programs", "Spareshelf", "Spareshelf.exe")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// The Run-key entry earlier versions wrote. Kept only to be recognised and
// removed: left in place it is a second, non-working autostart, and Task
// Manager's Startup tab would list it as the thing to look at.
const (
	legacyRunKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	legacyApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	legacyValueName   = "FileSync"
	legacyProgram     = "FileSync.exe"

	ownProgram = "Spareshelf.exe"
)

// legacyRunEntry reports whether it is there, and not one by the same name that starts something
// else.
func legacyRunEntry() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, legacyRunKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(legacyValueName)
	return err == nil && startsUsByRunKey(v)
}

func startsUsByRunKey(command string) bool {
	return strings.Contains(strings.ToLower(command), strings.ToLower(legacyProgram)) && strings.Contains(command, Flag)
}

func removeLegacyRunEntry() error {
	if !legacyRunEntry() {
		return nil
	}
	for _, key := range []string{legacyRunKey, legacyApprovedKey} {
		k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.SET_VALUE)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				continue
			}
			return err
		}
		err = k.DeleteValue(legacyValueName)
		k.Close()
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
	}
	return nil
}
