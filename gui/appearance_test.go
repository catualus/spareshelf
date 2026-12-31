package main

import (
	"regexp"
	"testing"
)

func TestAppearanceReadsTheAccentAsTwoColours(t *testing.T) {
	ap := systemAppearance()
	t.Logf("dark=%v light-theme accent=%q dark-theme accent=%q", ap.Dark, ap.AccentLight, ap.AccentDark)
	hex := regexp.MustCompile(`^#[0-9a-f]{6}$`)
	for _, c := range []string{ap.AccentLight, ap.AccentDark} {
		if c != "" && !hex.MatchString(c) {
			t.Errorf("accent %q is not #rrggbb", c)
		}
	}
	if (ap.AccentLight == "") != (ap.AccentDark == "") {
		t.Errorf("one accent shade without the other: %+v", ap)
	}
}
