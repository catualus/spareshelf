//go:build !windows

package procgroup

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// StateOf looks for the process pid. Unlike Running it is for one that anybody may have
// started, and tells one that is somebody else's from one that has ended.
func StateOf(pid int) State {
	p, err := os.FindProcess(pid)
	if err != nil {
		return Gone
	}
	switch err := p.Signal(syscall.Signal(0)); {
	case err == nil:
		return There
	case errors.Is(err, os.ErrPermission):
		return Hidden
	}
	return Gone
}

// Running reports whether the process pid is still there.
func Running(pid int, _ time.Time) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
