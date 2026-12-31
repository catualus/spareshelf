// Package restic drives the restic CLI as a subprocess and turns its newline-
// delimited JSON output into typed events.
//
// We shell out rather than importing restic as a library deliberately: restic's
// internals live in internal/ packages with no stable public API, so vendoring
// them would break on every upstream release. The --json protocol is the stable
// surface, so that is what we bind to.
package restic

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Event is any message restic emits on its JSON stream. Callers type-switch.
type Event interface{ isEvent() }

// Status is a periodic progress update during backup, restore or check.
type Status struct {
	Elapsed   time.Duration
	Remaining time.Duration // zero until restic can estimate
	Percent   float64       // 0..1
	FilesDone int64
	Files     int64
	BytesDone int64
	Bytes     int64
	Current   []string // files in flight right now
	Errors    int64
	// Writing is that a restore has got to what is not there yet. Until then it goes through
	// what is.
	Writing bool
}

// ErrorEvent is a non-fatal per-item error. restic keeps going; the run's exit
// code reports whether anything failed overall.
type ErrorEvent struct {
	Message string
	During  string // "archival", "restore", ...
	Item    string
	// Missing marks a path given to back up that is not on disk at all — an
	// unplugged drive, a renamed folder — rather than a file inside one that
	// could not be read. Item is the path. The two mean different things to
	// whoever reads the result: a locked file is in the next backup, a missing
	// folder is in none until someone acts.
	Missing bool
}

// describe renders the event for a failure message. The item is what makes one
// of these actionable — "permission denied" says nothing on its own.
func (e ErrorEvent) describe() string {
	switch {
	case e.Item != "" && e.During != "":
		return fmt.Sprintf("%s (%s, during %s)", e.Message, e.Item, e.During)
	case e.Item != "":
		return fmt.Sprintf("%s (%s)", e.Message, e.Item)
	default:
		return e.Message
	}
}

// BackupSummary is the final message of a successful backup.
type BackupSummary struct {
	SnapshotID      string
	FilesNew        int64
	FilesChanged    int64
	FilesUnmodified int64
	DataAdded       int64 // bytes before pack compression
	DataAddedPack   int64 // bytes actually written to the repo
	FilesProcessed  int64
	BytesProcessed  int64
	Duration        time.Duration
}

// RestoreSummary is the final message of a restore.
type RestoreSummary struct {
	Files         int64 // that there were to write, with the folders among them
	FilesRestored int64
	Bytes         int64
	BytesRestored int64
	Duration      time.Duration

	// Same is how many files were found to be as the backup has them, and SameBytes is how
	// large those are.
	Same, SameBytes int64
}

// add counts what another run for the same restore did as well.
func (s *RestoreSummary) add(o *RestoreSummary) {
	s.Files, s.FilesRestored = s.Files+o.Files, s.FilesRestored+o.FilesRestored
	s.Bytes, s.BytesRestored = s.Bytes+o.Bytes, s.BytesRestored+o.BytesRestored
	s.Same, s.SameBytes = s.Same+o.Same, s.SameBytes+o.SameBytes
	s.Duration += o.Duration
}

// named is what a restore does with a single file or folder: "restored", "updated" or
// "unchanged". There is one for each, so nobody outside hears of them.
type named struct {
	action, item string
	size         int64
}

// Unknown carries a message type we do not model. restic adds message types
// between releases, so an unrecognised one must never be an error — we surface
// it and let the caller ignore it.
type Unknown struct {
	Type string
	Raw  []byte
}

func (Status) isEvent()         {}
func (ErrorEvent) isEvent()     {}
func (BackupSummary) isEvent()  {}
func (RestoreSummary) isEvent() {}
func (named) isEvent()          {}
func (Unknown) isEvent()        {}

// wire mirrors restic's JSON field names across all message types. Decoding
// into one struct keeps the parser to a single pass; fields not present for a
// given message type simply stay zero.
type wire struct {
	MessageType string `json:"message_type"`

	SecondsElapsed   float64  `json:"seconds_elapsed"`
	SecondsRemaining float64  `json:"seconds_remaining"`
	PercentDone      float64  `json:"percent_done"`
	TotalFiles       int64    `json:"total_files"`
	FilesDone        int64    `json:"files_done"`
	TotalBytes       int64    `json:"total_bytes"`
	BytesDone        int64    `json:"bytes_done"`
	CurrentFiles     []string `json:"current_files"`
	ErrorCount       int64    `json:"error_count"`

	// restore uses different names for the same idea
	FilesRestored int64 `json:"files_restored"`
	FilesSkipped  int64 `json:"files_skipped"`
	BytesRestored int64 `json:"bytes_restored"`
	BytesSkipped  int64 `json:"bytes_skipped"`

	// of a single file, with --verbose=2
	Action string `json:"action"`
	Size   int64  `json:"size"`

	Error struct {
		Message string `json:"message"`
	} `json:"error"`
	During string `json:"during"`
	Item   string `json:"item"`
	// Message carries an exit_error's text, which sits at the top level rather
	// than under "error".
	Message string `json:"message"`
	Code    int    `json:"code"`

	SnapshotID          string  `json:"snapshot_id"`
	FilesNew            int64   `json:"files_new"`
	FilesChanged        int64   `json:"files_changed"`
	FilesUnmodified     int64   `json:"files_unmodified"`
	DataAdded           int64   `json:"data_added"`
	DataAddedPacked     int64   `json:"data_added_packed"`
	TotalFilesProcessed int64   `json:"total_files_processed"`
	TotalBytesProcessed int64   `json:"total_bytes_processed"`
	TotalDuration       float64 `json:"total_duration"`
}

// problem is an "error" message as an event. A backup says under "error" what is
// the matter with a file. A check says at the top level what it found damaged,
// with line breaks around it, and that used to arrive here as nothing at all.
func (w wire) problem() ErrorEvent {
	return ErrorEvent{Message: cmp.Or(w.Error.Message, strings.TrimSpace(w.Message)), During: w.During, Item: w.Item}
}

func secs(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// Kind tells the decoder which summary shape to expect, since backup and
// restore both label their final message "summary" with different fields.
type Kind int

const (
	KindBackup Kind = iota
	KindRestore
	KindCheck
)

func decode(line []byte, kind Kind) (Event, error) {
	var w wire
	if err := json.Unmarshal(line, &w); err != nil {
		return nil, fmt.Errorf("restic json: %w", err)
	}

	switch w.MessageType {
	case "status":
		s := Status{
			Elapsed:   secs(w.SecondsElapsed),
			Remaining: secs(w.SecondsRemaining),
			Percent:   w.PercentDone,
			Files:     w.TotalFiles,
			Bytes:     w.TotalBytes,
			Current:   w.CurrentFiles,
			Errors:    w.ErrorCount,
		}
		// restore reports progress under its own field names, and what it found in place
		// already apart from the rest. The folders on the way down to what was chosen are
		// among what it has done, and not among what there is to do.
		if kind == KindRestore {
			s.Files, s.Bytes = s.Files+w.FilesSkipped, s.Bytes+w.BytesSkipped
			s.FilesDone, s.BytesDone = min(w.FilesRestored+w.FilesSkipped, s.Files), w.BytesRestored+w.BytesSkipped
			s.Writing = w.BytesRestored > 0
		} else {
			s.FilesDone, s.BytesDone = w.FilesDone, w.BytesDone
		}
		return s, nil

	case "error":
		return w.problem(), nil

	// restic writes its final fatal as an exit_error, and on stderr rather than
	// stdout. Left undecoded it reached the user as the raw JSON pasted onto
	// the end of a warning line — the whole object, braces and all, in a toast.
	case "exit_error":
		return ErrorEvent{Message: w.Message}, nil

	case "summary":
		if kind == KindRestore {
			return RestoreSummary{
				Files:         w.TotalFiles,
				FilesRestored: w.FilesRestored,
				Bytes:         w.TotalBytes,
				BytesRestored: w.BytesRestored,
				Duration:      secs(w.SecondsElapsed),
				Same:          w.FilesSkipped,
				SameBytes:     w.BytesSkipped,
			}, nil
		}
		return BackupSummary{
			SnapshotID:      w.SnapshotID,
			FilesNew:        w.FilesNew,
			FilesChanged:    w.FilesChanged,
			FilesUnmodified: w.FilesUnmodified,
			DataAdded:       w.DataAdded,
			DataAddedPack:   w.DataAddedPacked,
			FilesProcessed:  w.TotalFilesProcessed,
			BytesProcessed:  w.TotalBytesProcessed,
			Duration:        secs(w.TotalDuration),
		}, nil

	case "verbose_status":
		if kind == KindRestore {
			return named{action: w.Action, item: w.Item, size: w.Size}, nil
		}
		fallthrough

	default:
		raw := make([]byte, len(line))
		copy(raw, line)
		return Unknown{Type: w.MessageType, Raw: raw}, nil
	}
}

// scanJSON reads restic's NDJSON stream and calls emit for each message.
//
// A malformed line is reported as an Unknown rather than aborting the run: a
// backup that has already uploaded 300 GB must not be failed by one unparseable
// progress line.
func scanJSON(r io.Reader, kind Kind, emit func(Event)) error {
	sc := bufio.NewScanner(r)
	// restic's current_files list can make a status line exceed the 64 KiB default
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		ev, err := decode(line, kind)
		if err != nil {
			raw := make([]byte, len(line))
			copy(raw, line)
			emit(Unknown{Type: "unparseable", Raw: raw})
			continue
		}
		emit(ev)
	}
	return sc.Err()
}

// askedAgain is restic on storage that failed to answer once, and on its having
// answered since. Over the internet that is an ordinary day.
var askedAgain = regexp.MustCompile(`returned error, retrying after |operation successful after \d+ retr`)

// passedOn is a line from the ssh or the rclone that restic reaches the storage through: a
// greeting, a warning, or that the connection has ended. What comes of it restic says itself.
var passedOn = regexp.MustCompile(`^(subprocess .+?|rclone): `)

// scanStderr reads restic's stderr. Per-item error events — restic 0.20 puts
// them here rather than on stdout — are decoded and passed to emit; every
// other line, the exit_error included, is kept in text, which is where the
// fatal that stopped the run is read from.
//
// So is what a check says of having had to ask twice, and what ssh or rclone says.
// A backup writes that as it is, and a check as an error event like those for
// damage: one dropped connection made a check of sound storage end in errors, which
// showed it in red and kept it from being pruned until the next. A server that
// greets whoever signs in did that to every check.
func scanStderr(r io.Reader, text io.Writer, emit func(Event)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if t := bytes.TrimSpace(line); len(t) > 0 && t[0] == '{' {
			var w wire
			if json.Unmarshal(t, &w) == nil && w.MessageType == "error" {
				e := w.problem()
				if !askedAgain.MatchString(e.Message) && !passedOn.MatchString(e.Message) {
					emit(e)
					continue
				}
				line = []byte(e.Message)
			}
		}
		_, _ = text.Write(line)
		_, _ = io.WriteString(text, "\n")
	}
	// A line too long to scan is still the fatal text, not something to drop.
	_, _ = io.Copy(text, r)
}
