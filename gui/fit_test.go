package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// On an ordinary laptop the window was larger than the screen, with its title bar above the edge.
func TestTheWindowFitsTheScreen(t *testing.T) {
	for name, c := range map[string]struct{ room, usual, least application.Size }{
		"a large screen":           {application.Size{Width: 2560, Height: 1392}, usualSize, leastSize},
		"1920 by 1080 at 125%":     {application.Size{Width: 1536, Height: 816}, application.Size{Width: 1320, Height: 816}, leastSize},
		"1366 by 768":              {application.Size{Width: 1366, Height: 728}, application.Size{Width: 1320, Height: 728}, leastSize},
		"1920 by 1080 at 200%":     {application.Size{Width: 960, Height: 492}, application.Size{Width: 960, Height: 492}, application.Size{Width: 940, Height: 492}},
		"one that nobody knows":    {application.Size{}, usualSize, leastSize},
		"a narrow one, on its end": {application.Size{Width: 720, Height: 1232}, application.Size{Width: 720, Height: 860}, application.Size{Width: 720, Height: 600}},
	} {
		if usual, least := fitted(usualSize, c.room), fitted(leastSize, c.room); usual != c.usual || least != c.least {
			t.Errorf("%s: %v and at least %v, want %v and %v", name, usual, least, c.usual, c.least)
		}
	}
}

// Where these are tested there is a screen, and Windows says how large it is.
func TestTheMainScreenIsKnown(t *testing.T) {
	if room := firstRoom(); room.Width < 300 || room.Height < 200 || room.Width > 20000 || room.Height > 20000 {
		t.Errorf("it has room for %v", room)
	}
}
