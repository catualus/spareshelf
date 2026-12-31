package restic

import (
	"os/exec"
	"syscall"
)

// CREATE_NO_WINDOW. Without it, a GUI process launching a console binary gets a
// console window: the dashboard alone spawns restic twice and ssh once, so
// opening it flashed three command prompts across the screen.
//
// HideWindow alone is not enough — it suppresses the window for a process that
// creates one, while this stops the console being allocated at all.
const createNoWindow = 0x08000000

// console is "shared" in tests that build/tests runs, and nothing else sets it. They have a
// console, and another for each restic took a fifth of their time.
var console string

func hideConsole(c *exec.Cmd) {
	if console == "shared" {
		return
	}
	c.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
