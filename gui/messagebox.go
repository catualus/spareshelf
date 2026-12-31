package main

import (
	"log"

	"golang.org/x/sys/windows"
)

// idYes is what messageBox gives when somebody presses Yes.
const idYes = 6

// messageBox is a message of Windows' own, in front of everything else. It is for what has to be
// said or asked while Spareshelf's window may be hidden, not there yet, or impossible to show. It
// waits for the answer without holding up the window. A variable so that tests can read it
// instead of showing it.
var messageBox = func(title string, kind uint32, body string) (pressed int32) {
	text, err := windows.UTF16PtrFromString(body)
	if err != nil {
		go log.Printf("window: %q can't be shown: %v", body, err)
		return 0
	}
	pressed, err = windows.MessageBox(0, text, windows.StringToUTF16Ptr(title), kind|windows.MB_SETFOREGROUND|windows.MB_TOPMOST)
	if err != nil {
		go log.Printf("window: %q was not shown: %v", body, err) // the log may be waiting for this; see lastWords
	}
	return pressed
}
