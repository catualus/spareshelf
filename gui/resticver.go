package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// resticNotes remembers, per restic binary, what to say about its version.
// Asking runs restic, and the answer does not change while Spareshelf runs
// unless the binary does, so each one is asked once.
var resticNotes = struct {
	sync.Mutex
	by map[string]string
}{by: map[string]string{}}

// resticVersionNote is a warning about bin's version, or "" when it is one
// Spareshelf was tested with. A binary that cannot be run says nothing here:
// every backup will say so far more loudly.
func resticVersionNote(bin string) string {
	resticNotes.Lock()
	note, ok := resticNotes.by[bin]
	resticNotes.Unlock()
	if ok {
		return note
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	v, err := restic.BinaryVersion(ctx, bin)
	if err != nil {
		log.Printf("restic: could not read its version: %v", err)
		return ""
	}
	note = restic.VersionNote(v)
	if note != "" {
		log.Printf("restic: %s", note)
	} else {
		log.Printf("restic: version %s", v)
	}
	resticNotes.Lock()
	resticNotes.by[bin] = note
	resticNotes.Unlock()
	return note
}
