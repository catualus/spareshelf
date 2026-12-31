//go:build windows

package maintenance

import (
	"os/exec"
	"syscall"
)

// hideConsole stops each ssh and scp invocation flashing a console window.
// This is a GUI process; a maintenance run makes several calls, and without
// this every one of them blinks a black rectangle over whatever is on screen.
func hideConsole(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
