package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/procgroup"
)

// A note is a run that is under way, written down for as long as it is.
//
// The log has only what has ended, and a PC that is turned off, or loses its
// power, ends a run without a word. What a backup had sent by then is in no
// snapshot, and a cleanup that knew nothing of it would throw all of it away: a
// first backup that takes a week of evenings would never be done. Nor would a check
// that takes as long, if it began anew each time. The note is still there afterwards,
// with nobody at it any more, and PickUp makes the run of it that was cut off.
type note struct {
	PID int `json:"pid"`
	Run Run `json:"run"`
}

// noting is held while notes are read or taken away: Windows deletes no file that
// is open.
var noting sync.Mutex

// Begin notes that r is under way. What it returns takes the note away again, for
// when the log has how it went, and is never nil.
func (l *Log) Begin(r Run) (end func(), err error) {
	end = func() {}
	if l.Running == "" {
		return end, nil
	}
	body, err := json.Marshal(note{PID: os.Getpid(), Run: r})
	if err != nil {
		return end, err
	}
	if err := os.MkdirAll(l.Running, 0o700); err != nil {
		return end, fmt.Errorf("note what is running: %w", err)
	}
	f, err := os.CreateTemp(l.Running, "*.json")
	if err != nil {
		return end, fmt.Errorf("note what is running: %w", err)
	}
	_, err = f.Write(body)
	// Unsynced it is only in memory, which is no use when the power goes.
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return end, fmt.Errorf("note what is running: %w", err)
	}
	return func() {
		noting.Lock()
		defer noting.Unlock()
		_ = os.Remove(f.Name())
	}, nil
}

// PickUp writes down the runs that were cut off without a word: those whose note
// is still there, and whose process is not.
func (l *Log) PickUp() error {
	if l.Running == "" {
		return nil
	}
	noting.Lock()
	defer noting.Unlock()
	entries, err := os.ReadDir(l.Running)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read what was running: %w", err)
	}
	var failed []error
	for _, e := range entries {
		path := filepath.Join(l.Running, e.Name())
		n, whole := readNote(path)
		if whole {
			if procgroup.Running(n.PID, n.Run.Started) {
				continue
			}
			if err := l.cutOff(n.Run); err != nil {
				failed = append(failed, err)
				continue
			}
		} else if info, err := e.Info(); err != nil || time.Since(info.ModTime()) < time.Minute {
			continue // it is only just being written
		}
		_ = os.Remove(path)
	}
	return errors.Join(failed...)
}

// Elsewhere is the runs that another program of this PC is at now: the command line beside the
// app. The app knows what it is doing itself, and of the other it had only what has ended.
func (l *Log) Elsewhere() []Run {
	if l.Running == "" {
		return nil
	}
	noting.Lock()
	defer noting.Unlock()
	entries, err := os.ReadDir(l.Running)
	if err != nil {
		return nil // mostly there has been none
	}
	var out []Run
	for _, e := range entries {
		if n, whole := readNote(filepath.Join(l.Running, e.Name())); whole && n.PID != os.Getpid() && procgroup.Running(n.PID, n.Run.Started) {
			out = append(out, n.Run)
		}
	}
	return out
}

// cutOff records r as cut off, unless the log has it. Then it did end, and only
// taking its note away was not to be any more.
func (l *Log) cutOff(r Run) error {
	runs, err := l.all()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(runs, func(o Run) bool {
		return o.Started.Equal(r.Started) && o.Action == r.Action && place(o) == place(r)
	}) {
		return nil
	}
	r.Outcome, r.Interrupted = OutcomeCancelled, true
	r.Unfinished = r.Action != ActionCheck && r.Action != ActionDelete && r.Action != ActionRestore // which send nothing
	r.ErrorMessage = "stopped because the PC was turned off, or Spareshelf was ended by force"
	return l.Append(r)
}

func readNote(path string) (note, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return note{}, false
	}
	var n note
	if err := json.Unmarshal(data, &n); err != nil || n.PID == 0 {
		return note{}, false
	}
	return n, true
}
