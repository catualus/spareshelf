package report

import (
	"os/exec"
	"syscall"
)

// See internal/restic/nowindow_windows.go — the ssh call that reads the storage
// box's df is the third console window the dashboard used to flash up.
const createNoWindow = 0x08000000

func hideConsole(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
