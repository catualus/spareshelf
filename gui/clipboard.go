package main

import "github.com/wailsapp/wails/v3/pkg/application"

// toClipboard puts text on the clipboard, and reports whether it is there. Replaceable in
// tests, which have no window and should leave alone what somebody copied.
var toClipboard = func(text string) bool { return application.Get().Clipboard.SetText(text) }

// CopyText puts text on the clipboard, or says why it is not there. Wails has a call of its own
// for the pages, which says nothing when another program has the clipboard open: a recovery
// sheet counted as copied that way, and was nowhere.
func (a *App) CopyText(text string) string {
	if !toClipboard(text) {
		return "Another program is using the clipboard right now. Try again in a moment."
	}
	return ""
}
