package main

import (
	"github.com/wailsapp/wails/v3/pkg/w32"

	"fmt"

	"golang.org/x/sys/windows/registry"
)

func systemAppearance() Appearance {
	ap := Appearance{}
	if k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE); err == nil {
		light, _, err := k.GetIntegerValue("AppsUseLightTheme")
		ap.Dark = err == nil && light == 0
		k.Close()
	}
	// AccentPalette is the eight shades Windows derives from the accent,
	// lightest first, four bytes each (R, G, B, unused). Reading it rather
	// than deriving shades here keeps the window's blue the same blue as
	// the Start menu's.
	if k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Explorer\Accent`, registry.QUERY_VALUE); err == nil {
		if p, _, err := k.GetBinaryValue("AccentPalette"); err == nil && len(p) >= 32 {
			shade := func(i int) string { return fmt.Sprintf("#%02x%02x%02x", p[i*4], p[i*4+1], p[i*4+2]) }
			ap.AccentDark, ap.AccentLight = shade(1), shade(4)
		}
		k.Close()
	}
	return ap
}

// micaSupported is whether Windows can draw Mica behind the window: the
// system backdrop attribute arrived in Windows 11 22H2 (build 22621). Older
// builds get the solid window they always had, not Wails' blur-behind
// stand-in, which looks nothing like Mica.
func micaSupported() bool { return w32.SupportsBackdropTypes() }
