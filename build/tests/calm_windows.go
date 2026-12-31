package main

import "golang.org/x/sys/windows"

// calmDown has this, and all that it starts, go after what somebody does on the PC meanwhile.
func calmDown() {
	_ = windows.SetPriorityClass(windows.CurrentProcess(), windows.BELOW_NORMAL_PRIORITY_CLASS)
}
