package main

import "testing"

// Windows says that the session ends, and with the same message that it doesn't after all.
// Wails quits at either, so the second is kept from it. Everything else goes on to it.
func TestAShutdownThatIsCalledOff(t *testing.T) {
	const closeApp = 0x1 // in lParam: an installer wants the program's files
	for _, c := range []struct {
		name           string
		msg            uint32
		wParam, lParam uintptr
		handled        bool
	}{
		{"Windows shuts down", 0x0016, 1, 0, false},
		{"the shutdown was called off", 0x0016, 0, 0, true},
		{"an installer closes it", 0x0016, 1, closeApp, false},
		{"Windows asks whether it may", 0x0011, 0, 0, false},
		{"the window is closed", 0x0010, 0, 0, false},
		{"something about a device", 0x0219, 0x0007, 0, false},
	} {
		if answer, handled := fromWindows(0, c.msg, c.wParam, c.lParam); handled != c.handled || answer != 0 {
			t.Errorf("%s: answered %d, handled: %v", c.name, answer, handled)
		}
	}
}
