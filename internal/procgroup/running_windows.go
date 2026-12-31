//go:build windows

package procgroup

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// StateOf looks for the process pid. Unlike Running it is for one that anybody may have
// started, and tells one that is somebody else's from one that has ended.
func StateOf(pid int) State {
	p, err := os.FindProcess(pid)
	switch {
	case err == nil:
		_ = p.Release()
		return There
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return Gone
	}
	return Hidden
}

// Running reports whether the Spareshelf process that wrote pid down at since is
// still there. A process ID is reused once its process is gone, so one that
// started after that is someone else.
func Running(pid int, since time.Time) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// Gone, most likely. Access denied would mean a process of another
		// user's, which cannot be a Spareshelf of this one.
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil || code != 259 { // STILL_ACTIVE
		return false
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return true // running, and nothing says it is not the one
	}
	// A second of slack: it was written down after the process started, but the
	// two clocks are read differently.
	return !time.Unix(0, created.Nanoseconds()).After(since.Add(time.Second))
}
