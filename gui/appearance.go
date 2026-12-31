package main

// Appearance is how Windows is set to look, so the window can match it: the
// app theme and the accent colour from Settings > Personalisation > Colours.
type Appearance struct {
	Dark bool `json:"dark"`
	// The accent as Fluent uses it: AccentDark1 behind white text in the
	// light theme, AccentLight2 behind black text in the dark one. Empty
	// means unknown, and the page keeps Windows' default blue.
	AccentLight string `json:"accentLight"`
	AccentDark  string `json:"accentDark"`
	// Mica is whether the window is see-through to Windows' Mica, so the page
	// leaves its title bar and navigation pane unpainted to let it show.
	Mica bool `json:"mica"`
}

// Appearance is read each time it is asked for rather than cached: both
// settings change while the app runs, and the window asks again when it
// regains focus.
func (a *App) Appearance() Appearance {
	ap := systemAppearance()
	ap.Mica = micaSupported()
	return ap
}

// windowBackground is what the window shows before the page paints, in the
// theme the page is about to draw, so neither theme flashes the other.
func windowBackground() (r, g, b uint8) {
	if systemAppearance().Dark {
		return 0x20, 0x20, 0x20
	}
	return 0xf3, 0xf3, 0xf3
}
