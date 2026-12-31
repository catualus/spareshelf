package main

import "github.com/wailsapp/wails/v3/pkg/application"

// How large the window is where there is room for it, and how small it can be made.
var (
	usualSize = application.Size{Width: 1320, Height: 860}
	leastSize = application.Size{Width: 940, Height: 600}
)

// fitted is a size cut down to what a screen has beside the taskbar. A room of zero is one that
// isn't known.
//
// Windows measures both in units that grow with the scaling, so a 1920 by 1080 laptop at 125% has
// only 1536 by 816 of them. The title bar of a window larger than that is above the edge of the
// screen, and with it the buttons to close it and to make it smaller.
func fitted(size, room application.Size) application.Size {
	if room.Width > 0 {
		size.Width = min(size.Width, room.Width)
	}
	if room.Height > 0 {
		size.Height = min(size.Height, room.Height)
	}
	return size
}

// fit makes a window smaller that has become too large for the screen it is on: another screen, or
// another scaling, since it was last seen.
func fit(win application.Window) {
	screen, err := win.GetScreen()
	if err != nil || screen == nil || win.IsMaximised() || win.IsMinimised() {
		return
	}
	room := application.Size{Width: screen.WorkArea.Width, Height: screen.WorkArea.Height}
	least := fitted(leastSize, room)
	win.SetMinSize(least.Width, least.Height)
	var is application.Size
	is.Width, is.Height = win.Size()
	if to := fitted(is, room); to != is {
		win.SetSize(to.Width, to.Height)
		win.Center()
	}
}
