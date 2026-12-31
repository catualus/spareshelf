//go:build !windows

package restic

import "os/exec"

// Only Windows pops a console for a child process.
func hideConsole(*exec.Cmd) {}
