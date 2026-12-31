package main

import (
	"math"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// restic counts while it stores, and until it is through, its percentage is of what it has
// counted so far. That fell from 80% to 25% with every folder that takes a while to go through.
func TestAPercentageDoesNotFallWhileItStillCounts(t *testing.T) {
	const left = 90 * time.Second // said once it has counted everything
	at := func(done, counted int64, left time.Duration) restic.Status {
		return restic.Status{BytesDone: done, Bytes: counted, Percent: float64(done) / float64(max(counted, 1)), Remaining: left}
	}
	for _, c := range []struct {
		name  string
		last  int64
		heard []restic.Status
		want  []float64 // -1 is that there is no telling
	}{
		{"backed up for the first time", 0,
			[]restic.Status{{}, at(8, 10, 0), at(10, 200, 0), at(20, 200, left), at(150, 200, left)},
			[]float64{-1, -1, -1, 0.1, 0.75}},
		{"with a backup from before", 200,
			[]restic.Status{{}, at(8, 10, 0), at(10, 200, 0), at(20, 200, left), at(150, 200, left)},
			[]float64{0, 0.04, 0.05, 0.1, 0.75}},
		{"a little more than last time", 100,
			[]restic.Status{at(50, 60, 0), at(51, 105, 0), at(52, 110, left), at(66, 110, left)},
			[]float64{0.5, 0.5, 0.5, 0.6}},
		{"far more than last time", 100,
			[]restic.Status{at(50, 60, 0), at(90, 111, 0), at(100, 400, 0), at(100, 400, left)},
			[]float64{0.5, -1, -1, 0.25}},
		{"far less than last time", 1000,
			[]restic.Status{at(8, 10, 0), at(10, 10, left)},
			[]float64{0.008, 1}},
	} {
		far, s := expecting(c.last), JobState{}
		for i, e := range c.heard {
			far.storing.show(&s, e)
			want, counting := c.want[i], e.Remaining == 0
			if want < 0 {
				want = 0
			}
			if math.Abs(s.Percent-want) > 1e-9 || s.Counting != counting || s.BytesDone != e.BytesDone || s.Bytes != e.Bytes {
				t.Errorf("%s, at %d of %d: %.3f, counting %v; want %.3f, %v", c.name, e.BytesDone, e.Bytes, s.Percent, s.Counting, want, counting)
			}
		}
	}
}

// Where it may not fit, a look at how much it is comes first. That has counted everything, so
// the backup after it knows from the start.
func TestWhatFitsIsCountedOnlyOnce(t *testing.T) {
	far, s := expecting(0), JobState{}
	look := func(done, counted int64, left time.Duration) {
		far.sizing(&s, restic.Sizing{Status: restic.Status{BytesDone: done, Bytes: counted, Percent: float64(done) / float64(counted), Remaining: left}})
	}
	look(5, 10, 0)
	if s.Percent != 0 || !s.Counting || s.Phase != "checking that it fits" {
		t.Errorf("while it counts it says %+v", s)
	}
	look(200, 400, time.Second)
	if s.Percent != 0.5 || s.Counting {
		t.Errorf("once it has counted it says %+v", s)
	}
	far.storing.show(&s, restic.Status{BytesDone: 40, Bytes: 50, Percent: 0.8})
	if s.Percent != 0.1 || !s.Counting {
		t.Errorf("the backup after that begins with %.2f, counting %v; want 0.10 and true", s.Percent, s.Counting)
	}
}
