package main

import (
	"time"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// howFar works out how far along a backup is, and the look at how much it would add that
// comes first where it may not fit.
type howFar struct{ looking, storing measure }

// expecting is a backup of a folder that has about so many bytes, or 0 where that is not known.
func expecting(bytes int64) howFar {
	return howFar{looking: measure{of: bytes}, storing: measure{of: bytes}}
}

func (h *howFar) sizing(s *JobState, e restic.Sizing) {
	h.looking.show(s, e.Status)
	s.Phase = "checking that it fits"
	if h.looking.counted {
		h.storing.of = e.Bytes // everything has been counted then
	}
}

// measure is one time through a folder.
//
// restic says from the start how far along it is, and means how much is done of what it has
// come across so far. With a folder that takes a minute to go through, that is 40% after a
// while, and then it falls. Until it has counted everything, what the folder had in its last
// backup is much nearer to the truth, and without one there is no telling.
type measure struct {
	of      int64 // the bytes there are, as far as that is known
	counted bool  // by restic
	far     float64
}

func (m *measure) show(s *JobState, e restic.Status) {
	// How long it will take it says once it has counted everything, and never before.
	if m.counted = m.counted || e.Remaining > 0; m.counted {
		m.of = e.Bytes
		m.far = max(m.far, e.Percent)
	} else if m.of > 0 && e.Bytes <= m.of+m.of/10 {
		m.far = max(m.far, float64(e.BytesDone)/float64(max(m.of, e.Bytes)))
	} else {
		m.far = 0 // there is a lot more than there was
	}
	s.Percent, s.Counting = m.far, !m.counted
	s.BytesDone, s.Bytes = e.BytesDone, e.Bytes
	s.FilesDone, s.Files = e.FilesDone, e.Files
	s.Elapsed = e.Elapsed.Round(time.Second).String()
	if e.Remaining > 0 {
		s.ETA = etaText(e.Remaining)
	}
}

// lastSize is how many bytes a folder had in its last backup, in whichever storage that is, and
// 0 where that is not known.
func lastSize(id string) int64 {
	runs, err := history.Default()
	if err != nil {
		return 0
	}
	good, err := runs.LastGoodBySource(history.ActionBackup)
	if err != nil {
		return 0
	}
	return good[id].BytesTotal
}
