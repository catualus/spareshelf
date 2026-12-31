package main

import (
	"testing"
	"time"
)

func TestETATextReadsAtAGlance(t *testing.T) {
	for _, c := range []struct {
		in   time.Duration
		want string
	}{
		{0, ""},
		{-time.Second, ""},
		{42 * time.Second, "under a minute"},
		{12*time.Minute + 20*time.Second, "12 min"},
		{59*time.Minute + 40*time.Second, "1 h"},
		{2*time.Hour + 5*time.Minute, "2 h 5 min"},
		{3 * time.Hour, "3 h"},
		{4*time.Hour + 59*time.Minute + 50*time.Second, "5 h"},
		{76*time.Hour + 12*time.Minute + 7*time.Second, "3 d 4 h"},
		{47*time.Hour + 50*time.Minute, "2 d"},
	} {
		if got := etaText(c.in); got != c.want {
			t.Errorf("etaText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
