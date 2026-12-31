//go:build windows

// Package procgroup ties child processes to the life of this one.
//
// Failure injection found why it is needed. Killing the application left restic
// still running, with its own ssh child, still uploading and still holding the
// repository lock — invisible to the thing that started it and unstoppable from
// the interface. On Windows a child does not die with its parent, and a hard
// TerminateProcess gives Go no chance to run any cleanup, so exec.CommandContext
// does not help either: there is no context to cancel once the process is gone.
//
// The answer Windows provides is a job object. Putting *this* process in one
// with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE means every descendant inherits it,
// and when the last handle to the job closes — which is when this process dies,
// however it dies — Windows terminates everything still inside.
//
// The job also tells what is running in it, and an ssh there that has stopped for
// good is got going again (stopped_windows.go).
package procgroup

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// job is kept for the lifetime of the process on purpose. The kill happens when
// the last handle closes, so letting this go out of scope would defeat it.
var job windows.Handle

// Init puts this process, and therefore everything it starts, into a job that
// Windows tears down when this process ends, and looks after every ssh in it from
// then on.
//
// Failure is not fatal. The worst case without it is the behaviour that already
// exists — an orphaned restic — so refusing to start over it would trade a
// tidy-up problem for an outage.
func Init() error {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create job object: %w", err)
	}

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(h)
		return fmt.Errorf("configure job object: %w", err)
	}

	// Nested jobs need Windows 8 or later, which is not a constraint here: this
	// application reads the Windows registry and drives WebView2.
	if err := windows.AssignProcessToJobObject(h, windows.CurrentProcess()); err != nil {
		windows.CloseHandle(h)
		return fmt.Errorf("assign this process to the job object: %w", err)
	}

	job = h
	go watch()
	return nil
}
