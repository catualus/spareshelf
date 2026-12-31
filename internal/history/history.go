// Package history records what ran, when, and how it went.
//
// It is an append-only JSON-lines file rather than a database because the whole
// point is that a crash mid-run must not cost the record of earlier runs. Each
// line is independently parseable, so a truncated final line loses one entry
// rather than the file.
package history

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/home"
)

// Outcome is how a run ended.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailed  Outcome = "failed"
	OutcomePartial Outcome = "partial" // finished, but individual items errored
	OutcomeSkipped Outcome = "skipped"
	// OutcomeCancelled is a run someone stopped. It is neither a success nor a
	// failure: it says nothing about whether the source is protected, and it
	// must not be retried half an hour later as though something had gone wrong.
	OutcomeCancelled Outcome = "cancelled"
)

// Action distinguishes the kinds of work worth recording.
type Action string

const (
	ActionBackup  Action = "backup"
	ActionRestore Action = "restore"
	ActionOffload Action = "offload"
	ActionCheck   Action = "check"
	ActionPrune   Action = "prune"
	// ActionDelete is recorded separately from a prune. Both destroy data, but
	// a prune is the retention policy doing what it was configured to do, while
	// a delete is someone choosing to destroy a specific thing. Reading back
	// "why is this gone?" needs to distinguish them.
	ActionDelete Action = "delete"
	// ActionRepair is damaged storage being put right from the copies that there are.
	ActionRepair Action = "repair"
)

// Parts is how many parts a repository's data is read back in, one with each check.
//
// A structural check verifies that the index and the pack list agree, which
// catches a truncated upload but not a flipped bit inside a pack — and a
// flipped bit is exactly the failure nobody notices until a restore. Reading
// an eighth each week covers everything in two months while keeping any one
// run to a fraction of the repository.
const Parts = 8

// Run is one recorded operation.
type Run struct {
	Started    time.Time     `json:"started"`
	Duration   time.Duration `json:"duration"`
	Action     Action        `json:"action"`
	SourceID   string        `json:"sourceId,omitempty"`
	SourceName string        `json:"sourceName,omitempty"`
	Category   string        `json:"category,omitempty"`
	Repo       string        `json:"repo,omitempty"`
	Outcome    Outcome       `json:"outcome"`
	SnapshotID string        `json:"snapshotId,omitempty"`

	Files int64 `json:"files,omitempty"`
	// FilesNew, FilesChanged and FilesUnmodified are restic's own account of
	// a backup: what it found new, changed and the same as last time. Files
	// is all of them together.
	FilesNew        int64  `json:"filesNew,omitempty"`
	FilesChanged    int64  `json:"filesChanged,omitempty"`
	FilesUnmodified int64  `json:"filesUnmodified,omitempty"`
	BytesTotal      int64  `json:"bytesTotal,omitempty"`
	BytesStored     int64  `json:"bytesStored,omitempty"`
	BytesFreed      int64  `json:"bytesFreed,omitempty"`
	ErrorCount      int    `json:"errorCount,omitempty"`
	ErrorMessage    string `json:"error,omitempty"`
	// Unchanged is a scheduled backup that found the source exactly as its
	// last snapshot holds it, and so did not run restic. SnapshotID is that
	// snapshot, and Files and BytesTotal are its size, which is not written
	// down again: see measure.
	Unchanged bool `json:"unchanged,omitempty"`
	// Missing are the source's paths that were not on disk at all, and so are
	// in none of this run's snapshot. Such a run is partial, which a locked
	// file also makes it; this is what tells an unplugged drive apart.
	Missing []string `json:"missing,omitempty"`
	// Warnings are what a run that succeeded still had to say: a restore's
	// files left as they were, an archive's leftovers it could not remove.
	// They went only to the log, which is not where anyone reading Activity
	// looks.
	Warnings []string `json:"warnings,omitempty"`
	// Interrupted is a run stopped by something other than the work or a
	// person: Spareshelf quitting, or the PC sleeping under it. It is shown,
	// but counts as neither done nor failed, so the work is still due and no
	// alert is raised for it.
	Interrupted bool `json:"interrupted,omitempty"`
	// Removed is how many backups a prune removed: it is the one thing done on
	// a schedule that destroys history, so the record says how much.
	Removed int `json:"removed,omitempty"`
	// Emptied is a deletion that left nothing in the repository which is a backup of its
	// source as that is now, looked up there rather than taken from what was asked for.
	Emptied bool `json:"emptied,omitempty"`
	// Part is which part of a repository's data a check read back, counted from
	// one. They take turns; see Parts.
	Part int `json:"part,omitempty"`
	// Whole is a check that read back all of them.
	Whole bool `json:"whole,omitempty"`
	// Read is how many of the Pieces of its part a check had read back and found sound when
	// it ended before the last of them. The next one goes on from there: see CutOffCheck.
	Read   int `json:"read,omitempty"`
	Pieces int `json:"pieces,omitempty"`
	// Damaged is a check that found something wrong with what is stored, and not
	// one that failed because it could not look.
	Damaged bool `json:"damaged,omitempty"`
	// Also are the other parts with damage in them, where a restore came upon it. That goes
	// by the files it wants, and not by parts.
	Also []int `json:"also,omitempty"`
	// Broken are the files of the storage that it found broken, so that a repair need not
	// read everything back to find them again.
	Broken []string `json:"broken,omitempty"`
	// Lost is, of a repair, what is still missing from backups at the end of it.
	Lost *Missing `json:"lost,omitempty"`
	// NoRoom is a backup or an archive that was not begun, because it did not
	// fit into the part of somebody's storage that this PC was given.
	NoRoom bool `json:"noRoom,omitempty"`
	// Stopped is one that nothing came of because whoever the storage belongs to has
	// stopped it. That is no trouble of the source's, and it stays so until they change
	// their mind, however often it is tried.
	Stopped bool `json:"stopped,omitempty"`
	// Unfinished is one that was cut off after it had begun to send. What had
	// arrived by then is in no snapshot; the next one goes on from there.
	Unfinished bool `json:"unfinished,omitempty"`
	// Found is when this PC came upon something that it knew nothing of. That can be a backup
	// of one of its own folders, as the PC whose place it took made it: Started is when that
	// was, and how it went is not known. Of a deletion, it is that backups which this PC had
	// made are gone, and that it was not the one to delete them.
	Found time.Time `json:"found,omitzero"`
	// Left is, of a deletion that did not get everything, when the newest run was whose backup
	// is still there. What was stored between that and the deletion is gone.
	Left time.Time `json:"left,omitzero"`
	// LeftBehind is, of a deletion, that nobody deleted anything. The storage is somewhere else
	// since, and what it had up to then, or the newest of that, was not copied there.
	LeftBehind bool `json:"leftBehind,omitempty"`
	// Gone is said by LastByPlace, and never written down: what this backup stored turned out
	// not to be there any more.
	Gone bool `json:"-"`

	// Snapshots, Oldest and Newest describe a repository as a maintenance run
	// left it, with its size in BytesTotal. Recorded for an external
	// repository, whose contents nothing else in the application looks at.
	Snapshots int       `json:"snapshots,omitempty"`
	Oldest    time.Time `json:"oldest,omitzero"`
	Newest    time.Time `json:"newest,omitzero"`
}

// Missing is what backups in a storage lack, and no copy was found of.
type Missing struct {
	Files int      `json:"files,omitempty"`
	Names []string `json:"names,omitempty"` // of the first few of those files
	// Folders is how many there are of which nothing says any more what was in them, and
	// FolderNames the first few. That can't be put back from another copy. FolderIn is the
	// storage that has such a folder whole, in its own backups.
	Folders     int      `json:"folders,omitempty"`
	FolderNames []string `json:"folderNames,omitempty"`
	FolderIn    []string `json:"folderIn,omitempty"`
	// Backups is how many can't be read at all.
	Backups int `json:"backups,omitempty"`
	// Unasked is the storage that could not be asked for a copy.
	Unasked []string `json:"unasked,omitempty"`
	// NoRoomHere is how many more files there are, with a copy that this PC has no room for on its
	// way from one storage to the other, and NoRoomNames the first few.
	NoRoomHere  int      `json:"noRoomHere,omitempty"`
	NoRoomNames []string `json:"noRoomNames,omitempty"`
	// Refused is how many more there are with a copy that this PC could not read or write,
	// RefusedNames the first few, and RefusedWhy what it said of the first.
	Refused      int      `json:"refused,omitempty"`
	RefusedNames []string `json:"refusedNames,omitempty"`
	RefusedWhy   string   `json:"refusedWhy,omitempty"`
	// Others are the other PCs that some of these backups are of. They may still have the files.
	Others []string `json:"others,omitempty"`
}

// Worked reports a backup that protected its source: it made its snapshot, whole
// or partial.
func (r Run) Worked() bool {
	return !r.Interrupted && (r.Outcome == OutcomeSuccess || r.Outcome == OutcomePartial)
}

// Rate returns the effective throughput in bits per second, or 0 when it cannot
// be computed. Uses bytes actually stored, since that is what crossed the wire.
func (r Run) Rate() float64 {
	if r.Duration <= 0 || r.BytesStored <= 0 {
		return 0
	}
	return float64(r.BytesStored) * 8 / r.Duration.Seconds()
}

// Log is the on-disk history.
type Log struct {
	Path string
	// Running is the folder with a note of each run that is under way, or empty for
	// none. See Begin.
	Running string
}

// Default puts history beside the configuration. The notes are not in the roaming
// profile with it, since a process ID means nothing anywhere else.
func Default() (*Log, error) {
	path, err := home.Roaming("history.jsonl")
	if err != nil {
		return nil, fmt.Errorf("locate config dir: %w", err)
	}
	running, err := home.Local("running")
	if err != nil {
		return nil, fmt.Errorf("locate cache dir: %w", err)
	}
	return &Log{Path: path, Running: running}, nil
}

// Append records a run. A failure to write history must never fail the run it
// describes, so callers are expected to log and continue.
func (l *Log) Append(r Run) error {
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return fmt.Errorf("create history dir: %w", err)
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open history: %w", err)
	}
	defer f.Close()

	// restic's stderr can run to megabytes; the history is not where it lives.
	if len(r.ErrorMessage) > maxErrorMessage {
		r.ErrorMessage = r.ErrorMessage[:maxErrorMessage] + "…"
	}
	// Nor is a restore's every warning, when a whole folder was left alone.
	if n := len(r.Warnings); n > maxWarnings {
		r.Warnings = append(r.Warnings[:maxWarnings:maxWarnings], fmt.Sprintf("and %d more, in the log", n-maxWarnings))
	}
	r.Missing = r.Missing[:min(len(r.Missing), MostMissing)]
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// A crash or a full disk part-way through the last write leaves the file
	// ending in half a line. Appending straight after it joined this record
	// onto the fragment, the joined line failed to parse, and the first run
	// recorded after a crash was lost with the one the crash interrupted — so
	// the scheduler ran it again. Starting on a fresh line confines the damage
	// to the fragment.
	if torn, err := endsMidLine(f); err != nil {
		return fmt.Errorf("read history: %w", err)
	} else if torn {
		line = append([]byte{'\n'}, line...)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write history: %w", err)
	}
	return f.Sync()
}

const maxErrorMessage = 4 << 10

const maxWarnings = 20

// MostMissing is how many missing paths are written down of a run. There can be a drive with
// thousands of files that links lead to.
const MostMissing = 100

// endsMidLine reports whether a non-empty file's last byte is anything but a
// newline.
func endsMidLine(f *os.File) (bool, error) {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false, err
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], info.Size()-1); err != nil {
		return false, err
	}
	return b[0] != '\n', nil
}

// parsed holds the last parse of each history file, keyed by path, and reused
// while the file's size and modification time are unchanged. The scheduler
// asks every minute and several screens ask on every visit; each of them read
// and decoded the whole file, which only ever grows. Once something is added, that
// is all that is read: ten folders that go to two storages every hour add a line every
// few minutes, and after a year there are 175,000 of them.
var parsed = struct {
	sync.Mutex
	m map[string]parsedLog
}{m: map[string]parsedLog{}}

type parsedLog struct {
	size int64
	mod  time.Time
	runs []Run // newest first

	// whole is where the last line ends, and last is that line, with the time of a run in
	// it. The next read goes on from there, if that is still what the file has there. 0 is
	// that it reads everything: the file ended in something else than a run and a new line.
	whole int64
	last  []byte
}

// Recent returns the newest runs first, at most limit of them.
//
// Unparseable lines are skipped rather than failing the read: a partially
// written final line is an expected consequence of a crash, and losing the
// whole history view because of it would be the wrong trade.
func (l *Log) Recent(limit int) ([]Run, error) {
	runs, err := l.all()
	return limited(runs, limit), err
}

// all is every run, newest first, straight from the cache and not copied. It
// is for this package's own read-only passes over the whole history, which
// have no reason to copy thousands of runs to find a handful.
func (l *Log) all() ([]Run, error) {
	info, err := os.Stat(l.Path)
	if err != nil {
		p, err := l.read(parsedLog{})
		return p.runs, err
	}
	parsed.Lock()
	known, ok := parsed.m[l.Path]
	parsed.Unlock()
	if ok && known.size == info.Size() && known.mod.Equal(info.ModTime()) {
		return known.runs, nil
	}
	if info.Size() <= known.size {
		known = parsedLog{} // it has only ever been added to, so this is another one
	}
	p, err := l.read(known)
	if err == nil {
		p.size, p.mod = info.Size(), info.ModTime()
		parsed.Lock()
		parsed.m[l.Path] = p
		parsed.Unlock()
	}
	return p.runs, err
}

// limited is a copy, so a caller cannot reorder or edit what is cached.
func limited(runs []Run, limit int) []Run {
	if limit > 0 && len(runs) > limit {
		runs = runs[:limit]
	}
	return append([]Run(nil), runs...)
}

// read parses what the file holds beyond what is known of it. That is the whole file where
// nothing is, or where it is not the one that is known.
func (l *Log) read(known parsedLog) (parsedLog, error) {
	f, err := os.Open(l.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return parsedLog{}, nil
		}
		return parsedLog{}, fmt.Errorf("open history: %w", err)
	}
	defer f.Close()
	if !known.begins(f) {
		known = parsedLog{}
	}
	if _, err := f.Seek(known.whole, io.SeekStart); err != nil {
		return parsedLog{}, fmt.Errorf("read history: %w", err)
	}

	// No line-length limit: a Scanner stops at its first overlong line and
	// fails the read, and every source then looked as if it had never run —
	// which had the scheduler start them all again, back to back.
	p, at := known, known.whole
	var added []Run
	br := bufio.NewReader(f)
	for err == nil {
		var line []byte
		line, err = br.ReadBytes('\n')
		at += int64(len(line))
		r, ok := parseLine(line)
		if ok {
			added = append(added, r)
		}
		switch {
		case ok && err == nil:
			p.whole, p.last = at, line
		case len(line) > 0:
			p.whole, p.last = 0, nil
		}
	}
	if len(added) > 0 {
		p.runs = merged(known.runs, added)
		measure(p.runs)
	}
	if err != io.EOF {
		return p, err
	}
	return p, nil
}

// begins reports whether the file begins with what is known.
func (p parsedLog) begins(f io.ReaderAt) bool {
	if p.whole == 0 {
		return false
	}
	there := make([]byte, len(p.last))
	_, err := f.ReadAt(there, p.whole-int64(len(there)))
	return err == nil && bytes.Equal(there, p.last)
}

// merged is a new list, newest first, of the runs that are known, which are in that order, and
// those that were added, in the order in which they were written down. Of two that began at the
// same moment the one written down later comes first. What is known stays as it is, since
// somebody may be reading it.
func merged(known, added []Run) []Run {
	slices.Reverse(added) // nearly in order then
	slices.SortStableFunc(added, func(a, b Run) int { return b.Started.Compare(a.Started) })
	if len(known) == 0 {
		return added
	}
	all := make([]Run, 0, len(known)+len(added))
	for len(added) > 0 && len(known) > 0 {
		if known[0].Started.After(added[0].Started) {
			all, known = append(all, known[0]), known[1:]
		} else {
			all, added = append(all, added[0]), added[1:]
		}
	}
	return append(append(all, added...), known...)
}

// measure gives a run that found nothing changed the size of the backup that it found the
// source to be the same as, since restic did not run to say one. The newest run of most
// sources is one of these, and whoever asks it how large the source is was told nothing.
func measure(runs []Run) {
	made := map[string]Run{}
	for _, r := range runs {
		if !r.Unchanged && r.SnapshotID != "" && (r.Action == ActionBackup || r.Action == ActionOffload) {
			made[r.SnapshotID] = r
		}
	}
	for i := range runs {
		if r := &runs[i]; r.Unchanged {
			r.Files, r.BytesTotal = made[r.SnapshotID].Files, made[r.SnapshotID].BytesTotal
		}
	}
}

// parseLine decodes one line of the file.
//
// A file written before Append learned to start a fresh line after a torn one
// can hold a fragment with a whole record joined on behind it. Every record
// begins with its start time — the first field of Run — and a string inside
// one cannot hold that unescaped, so the last place a record begins is where
// the whole one starts; the fragment before it is what the crash cost.
func parseLine(line []byte) (Run, bool) {
	var r Run
	if err := json.Unmarshal(line, &r); err == nil {
		return r, true
	}
	if i := bytes.LastIndex(line, recordStart); i > 0 {
		if err := json.Unmarshal(line[i:], &r); err == nil {
			return r, true
		}
	}
	return Run{}, false
}

var recordStart = []byte(`{"started":`)

// Place is where a run left something, or took it from: a source in a repository. A
// source that goes to several has a place in each, and how it went in one says nothing
// about another.
type Place struct{ Source, Repo string }

func place(r Run) Place { return Place{r.SourceID, r.Repo} }

// ByPlace is one run for each place.
type ByPlace map[Place]Run

// In is the run of a source in repo. The first versions did not write down where a run
// was, so one of theirs may have been there, and counts for as long as it is the newest.
func (m ByPlace) In(source, repo string) Run {
	return later(m[Place{source, repo}], m[Place{source, ""}])
}

// Anywhere reports whether a source has a run in any place at all.
func (m ByPlace) Anywhere(source string) bool {
	for p := range m {
		if p.Source == source {
			return true
		}
	}
	return false
}

// later is the newer of two runs, either of which may be none. One dated in the future is
// not, as long as there is another; see newest.
func later(a, b Run) Run {
	if a.Started.IsZero() || b.Started.IsZero() {
		if a.Started.IsZero() {
			return b
		}
		return a
	}
	if wrong := ahead(a); wrong != ahead(b) {
		if wrong {
			return b
		}
		return a
	}
	if b.Started.After(a.Started) {
		return b
	}
	return a
}

// LastBySource returns the most recent run per source, wherever it was, and
// cancelled ones included.
func (l *Log) LastBySource(action Action) (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	return newest(runs, func(r Run) string {
		if r.Action != action || r.Interrupted {
			return ""
		}
		return r.SourceID
	}), nil
}

// LastByPlace returns the most recent run of each source in each repository,
// cancelled ones included — what the scheduler needs to know when deciding
// whether to start something again.
//
// A backup that turned out to be gone since is Gone. One that was deleted on this PC is not:
// whoever did that was told that the source has its turn as always.
func (l *Log) LastByPlace(action Action) (ByPlace, error) {
	return l.byPlace(func(r Run) bool { return r.Action == action && !r.Interrupted })
}

// LastSettledByPlace is LastByPlace without cancelled runs, for "is this
// protected" questions. A cancel says nothing either way, so status and
// overdue checks look past it to the last run that ended on its own — else
// cancelling a failing backup would hide the failure.
func (l *Log) LastSettledByPlace(action Action) (ByPlace, error) {
	return l.byPlace(func(r Run) bool {
		return r.Action == action && !r.Interrupted && r.Outcome != OutcomeCancelled
	})
}

// byPlace is the newest run in each place of those that count.
func (l *Log) byPlace(counts func(Run) bool) (ByPlace, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	last, taken := newestIn(runs, counts), TakenBy(runs)
	for at, r := range last {
		if d, gone := taken(r); gone && r.Action == ActionBackup && r.Worked() {
			r.Gone = vanished(d) || d.LeftBehind
			last[at] = r
		}
	}
	return last, nil
}

func newestIn(runs []Run, counts func(Run) bool) ByPlace {
	return newest(runs, func(r Run) Place {
		if r.SourceID == "" || !counts(r) {
			return Place{}
		}
		return place(r)
	})
}

// LastGoodBySource is the newest run per source that protected it: one that
// made its snapshot, whole or partial, wherever that is, and whether or not it
// has been deleted since.
func (l *Log) LastGoodBySource(action Action) (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	return newest(runs, func(r Run) string {
		if (action != "" && r.Action != action) || !r.Worked() {
			return ""
		}
		return r.SourceID
	}), nil
}

// Standing is how well a source is backed up now, in one place. The runs alone don't
// say: the last good backup may be one that somebody has deleted since. Overdue is
// measured from the good one, not from the last run, so a source failing every half
// hour for a week is late, not "last run 20 minutes ago".
type Standing struct {
	// Last is the last run that ended on its own, and Good the last that made a
	// backup which is still stored. A backup that is gone is passed over in both.
	Last, Good Run
	// Deleted is a source with no backup left there, though it had one.
	Deleted bool
	// Went is the last deletion that got to any which were made after Good, or to all of
	// them. It is over with once there is a new one.
	Went Run
}

// Vanished reports that the newest backup of a source is gone from there, or all of them, and
// that it was not this PC that deleted them.
func (s Standing) Vanished() bool { return vanished(s.Went) }

// Standings is how each source stands in each place that it was ever backed up to.
type Standings map[Place]Standing

// In is how a source stands in repo. A run that does not say where it was counts, as in
// ByPlace.
func (m Standings) In(source, repo string) Standing {
	st, unsaid := m[Place{source, repo}], m[Place{source, ""}]
	st.Last, st.Good = later(st.Last, unsaid.Last), later(st.Good, unsaid.Good)
	st.Deleted = (st.Deleted || unsaid.Deleted) && st.Good.Started.IsZero()
	if st.Went = later(st.Went, unsaid.Went); st.Good.Started.After(st.Went.Started) {
		st.Went = Run{}
	}
	return st
}

// Anywhere is the last backup of a source that is still stored, in whatever storage that
// is: it may be one that nothing of the source goes to any more. deleted is that there is
// none left, though there was one.
func (m Standings) Anywhere(source string) (good Run, deleted bool) {
	for p, st := range m {
		if p.Source == source {
			good, deleted = later(good, st.Good), deleted || st.Deleted
		}
	}
	return good, deleted && good.Started.IsZero()
}

// Standings is how everything stands that was ever backed up.
func (l *Log) Standings() (Standings, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	return StandingsBy(runs), nil
}

// StandingsBy is Standings, going by these runs, newest first.
func StandingsBy(runs []Run) Standings {
	taken := TakenBy(runs)
	backups := func(counts func(Run) bool) ByPlace {
		return newestIn(runs, func(r Run) bool { return r.Action == ActionBackup && !r.Interrupted && counts(r) })
	}
	settled := backups(func(r Run) bool { return r.Outcome != OutcomeCancelled })
	good := backups(Run.Worked)
	stored := backups(func(r Run) bool {
		_, gone := taken(r)
		return !gone && r.Worked()
	})
	went := ByPlace{}
	for _, r := range runs {
		at := place(r)
		if r.Action != ActionBackup || !r.Worked() || !r.Started.After(stored[at].Started) || ahead(r) {
			continue
		}
		if d, gone := taken(r); gone {
			went[at] = later(went[at], d)
		}
	}

	out := make(Standings, len(settled))
	for at, last := range settled {
		st := Standing{Last: last, Good: stored[at], Went: went[at]}
		if last.Worked() {
			st.Last = st.Good
		}
		_, had := good[at]
		st.Deleted = had && st.Good.Started.IsZero()
		out[at] = st
	}
	return out
}

// vanished is a deletion that was only found out here.
func vanished(d Run) bool { return d.Action == ActionDelete && !d.Found.IsZero() }

// TakenBy tells of each of these runs, newest first, which deletion got to what it stored: the
// first that did, as far as they know, and since that was last seen there. There is none for as
// long as it is where it was.
func TakenBy(runs []Run) func(Run) (d Run, gone bool) {
	type backup struct{ repo, id string }
	deletions, seen := map[Place][]Run{}, map[backup]time.Time{}
	for _, r := range runs {
		switch at := (backup{r.Repo, r.SnapshotID}); {
		case r.Action == ActionDelete && (r.Emptied || !r.Left.IsZero() || vanished(r)) && !ahead(r):
			deletions[place(r)] = append(deletions[place(r)], r)
		case r.Action == ActionBackup && r.SnapshotID != "" && r.Found.After(seen[at]):
			seen[at] = r.Found // it was gone, and is back
		}
	}
	return func(r Run) (first Run, gone bool) {
		known := r.Started
		if again := seen[backup{r.Repo, r.SnapshotID}]; again.After(known) {
			known = again
		}
		for _, at := range [...]Place{place(r), throughout(r.Repo)} {
			for _, d := range slices.Backward(deletions[at]) {
				if !d.Started.After(known) || !r.Started.After(d.Left) {
					continue
				}
				if !gone || d.Started.Before(first.Started) {
					first, gone = d, true
				}
				break
			}
		}
		return first, gone
	}
}

// Newest is the last of these runs in each place whose backup is in there, by its ID. That
// can be one that found nothing changed since that was made, and one of which the others say
// that it was deleted.
func Newest(runs []Run, there func(repo, snapshotID string) bool) ByPlace {
	return newestIn(runs, func(r Run) bool {
		return r.Action == ActionBackup && r.Worked() && r.SnapshotID != "" && there(r.Repo, r.SnapshotID)
	})
}

// DeletedSince reports whether anything of what r's source has in its repository
// may have been deleted since r. A deletion that was cut off counts: which of the
// backups it had got to is not known here.
func (l *Log) DeletedSince(r Run) (bool, error) {
	runs, err := l.all()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(runs, func(d Run) bool {
		return d.Action == ActionDelete && (place(d) == place(r) || place(d) == throughout(r.Repo)) &&
			d.Started.After(r.Started) && !ahead(d)
	}), nil
}

// RepoID is what the runs go by that are about a repository and no one source in it. A
// deletion of that name is of all that was there.
func RepoID(repo string) string { return "repo:" + repo }

// throughout is the place of whatever was done to all of a repository.
func throughout(repo string) Place { return Place{RepoID(repo), repo} }

// ahead reports a run dated in the future, which would come after everything
// done until then; see newest.
func ahead(r Run) bool { return r.Started.After(clock().Add(clockSlack)) }

// LastByRepo returns the most recent run of one action per repository — when
// each was last checked, say, or pruned.
//
// It looks through the whole history. Looking at only the newest few hundred
// runs, a busy month of hourly backups pushed a monthly prune out of view, and
// the repository then looked never pruned and was pruned again early.
func (l *Log) LastByRepo(action Action) (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	return newest(runs, func(r Run) string {
		if r.Action != action || r.Interrupted {
			return ""
		}
		return r.Repo
	}), nil
}

// LastCheck is the last check of each repository that ended on its own, sound or not. One that
// somebody cancelled says nothing of the storage, and neither does one that found it locked.
func (l *Log) LastCheck() (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	return newest(runs, func(r Run) string {
		if r.Action != ActionCheck || r.Interrupted || r.Outcome == OutcomeCancelled || r.Outcome == OutcomeSkipped {
			return ""
		}
		return r.Repo
	}), nil
}

// InVain is the checks of a repository since the last one that got to its end.
type InVain struct {
	Since time.Time // when the first of them began
	Last  time.Time // when the one before them did, or zero if there was none
	Why   string    // what is said of the newest of them
}

// CheckedInVain is that for each repository whose last check did not get to its end. One that
// found damage did.
func (l *Log) CheckedInVain() (map[string]InVain, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out, settled := map[string]InVain{}, map[string]bool{}
	for _, r := range runs { // newest first
		if r.Action != ActionCheck || ahead(r) || settled[r.Repo] {
			continue
		}
		v, seen := out[r.Repo]
		if r.Damaged || r.Outcome == OutcomeSuccess {
			settled[r.Repo] = true
			if seen {
				v.Last = r.Started
				out[r.Repo] = v
			}
			continue
		}
		if !seen {
			v.Why = r.ErrorMessage
		}
		v.Since = r.Started
		out[r.Repo] = v
	}
	return out, nil
}

// keptRead is for how long what a check read before it was cut off need not be read again.
const keptRead = 30 * 24 * time.Hour

// CutOffCheck is the last check of a part of a repository, where it ended before it had read
// all of its pieces and found nothing wrong until then. A check of large storage takes longer
// than somebody has their PC on. It began again from nothing every evening, and never came to
// its end.
//
// One that ended before it read anything takes nothing away from that: with the server
// switched off for an evening, twenty pieces were read again. Damage in what holds the data
// together does, wherever it was found. Only the first piece is read by what the storage has of
// that, and all the others by what this PC has kept of it, which may well be whole.
func (l *Log) CutOffCheck(repo string, part int) (Run, bool, error) {
	runs, err := l.all()
	if err != nil {
		return Run{}, false, err
	}
	i := slices.IndexFunc(runs, func(r Run) bool { // newest first
		if r.Action != ActionCheck || r.Repo != repo || ahead(r) {
			return false
		}
		if r.Damaged && (r.Part == 0 || slices.Contains(r.Also, 0)) {
			return true
		}
		return (r.Part == part || r.Whole || slices.Contains(r.Also, part)) &&
			(r.Damaged || r.Pieces > 0 || r.Outcome == OutcomeSuccess)
	})
	if i < 0 || !runs[i].cutOff() || runs[i].Damaged {
		return Run{}, false, nil
	}
	return runs[i], true, nil
}

// HalfChecked is the last check of each repository where it made way for something else, or
// was cut off with the PC, with a part of its work done. The rest is still to be read, whether
// or not it would be time for the next one.
func (l *Log) HalfChecked() (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	last := newest(runs, func(r Run) string {
		if r.Action != ActionCheck {
			return ""
		}
		return r.Repo
	})
	maps.DeleteFunc(last, func(_ string, r Run) bool { return !r.Interrupted || r.Read == 0 || !r.cutOff() })
	return last, nil
}

// cutOff reports a check that ended before the last piece of its part, not so long ago that
// what it did read would have to be read again.
func (r Run) cutOff() bool { return r.Read < r.Pieces && clock().Sub(r.Started) <= keptRead }

// LastSound is when each part of a repository's data was last read back and found sound.
func (l *Log) LastSound() (map[string]map[int]time.Time, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out := map[string]map[int]time.Time{}
	for _, r := range slices.Backward(runs) { // the newest last
		if r.Action != ActionCheck || r.Part == 0 && !r.Whole || r.Outcome != OutcomeSuccess || ahead(r) {
			continue
		}
		if out[r.Repo] == nil {
			out[r.Repo] = map[int]time.Time{}
		}
		for part := 1; part <= Parts; part++ {
			if r.Whole || part == r.Part {
				out[r.Repo][part] = r.Started
			}
		}
	}
	return out, nil
}

// Damage is what is known to be wrong with what is in a repository.
type Damage struct {
	Found time.Time // the last of it
	// Since is when the first of it was found after the repository had last been sound, and Named
	// when a file of the storage was last found broken. A repair before Since was about something
	// else, and one before Named has not seen all of it.
	Since, Named time.Time
	// Parts are those of the data that it is in, the one looked at longest ago first. 0 is for
	// what is in none that is known.
	Parts []int
	// Broken are the files of the storage that were found broken, of which a repair since may
	// have taken out some. Unread are those of the Parts where nobody noted which they are.
	Broken []string
	Unread []int
}

// LastDamaged is what checks and restores found wrong with each repository, and no check found
// sound since. One that could not look says nothing either way: after a night with the storage
// switched off, the damage of the week before would be forgotten.
//
// Nor does one that looked elsewhere. A restore came upon damage in two parts, the next check
// read one of them, which had been mended, and the other was sound as well.
func (l *Log) LastDamaged() (map[string]Damage, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	says := func(r Run) bool { return r.Action == ActionCheck && (r.Damaged || r.Outcome == OutcomeSuccess) }
	// One dated in the future counts where it is all there is; see newest.
	others := map[string]bool{}
	for _, r := range runs {
		if says(r) && !ahead(r) {
			others[r.Repo] = true
		}
	}
	found := map[string]map[int]time.Time{}
	broken := map[string]map[int][]string{} // by the part again, and nil for one that was sound since
	since, named := map[string]time.Time{}, map[string]time.Time{}
	for _, r := range slices.Backward(runs) {
		switch {
		case !says(r) || ahead(r) && others[r.Repo]:
		case r.Damaged:
			if len(found[r.Repo]) == 0 {
				found[r.Repo], broken[r.Repo], since[r.Repo] = map[int]time.Time{}, map[int][]string{}, r.Started
			}
			if len(r.Broken) > 0 {
				named[r.Repo] = r.Started
			}
			for _, part := range append([]int{r.Part}, r.Also...) {
				if _, still := found[r.Repo][part]; !still {
					broken[r.Repo][part] = nil
				}
				found[r.Repo][part] = r.Started
				broken[r.Repo][part] = append(broken[r.Repo][part], r.Broken...)
			}
		case r.Whole:
			delete(found, r.Repo)
		default:
			delete(found[r.Repo], r.Part)
			delete(found[r.Repo], 0) // every check looks at what holds the data together
		}
	}
	out := map[string]Damage{}
	for repo, in := range found {
		if len(in) == 0 {
			continue
		}
		parts := slices.SortedFunc(maps.Keys(in), func(a, b int) int { return cmp.Or(in[a].Compare(in[b]), a-b) })
		d := Damage{Found: in[parts[len(parts)-1]], Since: since[repo], Named: named[repo], Parts: parts}
		for _, part := range parts {
			// What holds the data together is looked at by every repair, and is in no part.
			if part > 0 && !slices.ContainsFunc(broken[repo][part], func(name string) bool { return partOf(name) == part }) {
				d.Unread = append(d.Unread, part)
			}
			d.Broken = append(d.Broken, broken[repo][part]...)
		}
		slices.Sort(d.Broken)
		d.Broken = slices.Compact(d.Broken)
		out[repo] = d
	}
	return out, nil
}

// partOf is the part that a check reads a file of the storage with, which goes by the first
// byte of its name, or 0 for what is no such name.
func partOf(name string) int {
	first, err := strconv.ParseUint(name[:min(2, len(name))], 16, 8)
	if err != nil {
		return 0
	}
	return int(first)%Parts + 1
}

// LastRepair is the last repair of each repository, where that got to its end. One that did not
// can have changed what the one before it had to say.
func (l *Log) LastRepair() (map[string]Run, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	last := newest(runs, func(r Run) string {
		if r.Action != ActionRepair {
			return ""
		}
		return r.Repo
	})
	maps.DeleteFunc(last, func(_ string, r Run) bool { return !r.Worked() })
	return last, nil
}

// LastFull is when each repository last had no room for something.
func (l *Log) LastFull() (map[string]time.Time, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for repo, r := range newest(runs, func(r Run) string {
		if !r.NoRoom {
			return ""
		}
		return r.Repo
	}) {
		out[repo] = r.Started
	}
	return out, nil
}

// LastUnfinished is when each repository was last being sent something that is not
// all there yet. A folder that was stored since is done, and one there turned out to
// be no room for is not on its way there any more.
func (l *Log) LastUnfinished() (map[string]time.Time, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, r := range newestIn(runs, func(r Run) bool {
		if r.Action != ActionBackup && r.Action != ActionOffload {
			return false
		}
		return r.Unfinished || r.NoRoom || r.SnapshotID != "" // or it got nowhere, and all is as it was
	}) {
		if r.Unfinished && r.Started.After(out[r.Repo]) {
			out[r.Repo] = r.Started
		}
	}
	return out, nil
}

// Made is how each backup this PC has stored went, by the backup's own ID.
//
// One that is stored under this PC's name and is not in here was made by
// something else: the PC this one replaced, this one before it was set up
// again, or another that goes by the same name. Nothing here says how it went.
func (l *Log) Made() (map[string]Outcome, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out := map[string]Outcome{}
	for _, r := range runs {
		// A restore names the backup it came from, and a check that found
		// nothing changed the one that still holds it all.
		if r.SnapshotID != "" && !r.Unchanged && r.Found.IsZero() && (r.Action == ActionBackup || r.Action == ActionOffload) {
			out[r.SnapshotID] = r.Outcome
		}
	}
	return out, nil
}

// FirstByRepo is when this PC first did anything with each repository.
func (l *Log) FirstByRepo() (map[string]time.Time, error) {
	runs, err := l.all()
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, r := range runs {
		at := r.Started
		if !r.Found.IsZero() {
			at = r.Found // another did it, a good while before
		}
		if first, seen := out[r.Repo]; r.Repo != "" && (!seen || at.Before(first)) {
			out[r.Repo] = at
		}
	}
	return out, nil
}

// clockSlack matches schedule.ClockSlack: a run dated further ahead than this
// was recorded while the clock was wrong.
const clockSlack = 10 * time.Minute

// clock is time.Now, replaceable in tests.
var clock = time.Now

// newest picks the most recent run under each key, skipping runs without one.
//
// A run dated in the future — recorded while the clock was ahead, and
// corrected since — is passed over for the newest one that is not. History is
// ordered by start time, so such a run stayed "last" whatever ran after it,
// until the clock caught up: the scheduler, measuring from it, found nothing
// due, and once it was taught to treat a future run as due, would have found
// the same source due again on every tick. It is still used where it is all
// there is, so the source is due rather than "never run".
func newest[K comparable](runs []Run, key func(Run) K) map[K]Run {
	limit := clock().Add(clockSlack)
	out := map[K]Run{}
	ahead := map[K]Run{}
	var none K
	for _, r := range runs { // newest first, so first seen wins
		k := key(r)
		if k == none {
			continue
		}
		into := out
		if r.Started.After(limit) {
			into = ahead
		}
		if _, seen := into[k]; !seen {
			into[k] = r
		}
	}
	for k, r := range ahead {
		if _, ok := out[k]; !ok {
			out[k] = r
		}
	}
	return out
}

// LastStored is the last time that restic itself backed each source up to each
// repository successfully — a run that found nothing changed and skipped restic
// does not count. One dated in the future would hold off the weekly real run
// until the clock caught up with it; see newest.
func (l *Log) LastStored() (ByPlace, error) {
	return l.byPlace(func(r Run) bool {
		return r.Action == ActionBackup && r.Outcome == OutcomeSuccess && !r.Unchanged
	})
}

// Quiet keeps only the newest of each unbroken run of "unchanged" checks of a
// source in a repository, then the first limit runs. An hourly source that did
// not change all day would otherwise be twenty-four identical rows, pushing
// everything that did happen off the list. Nor does it keep a check that was cut
// off part of the way and that the next one went on from: one of large storage
// makes way for backups many times.
func Quiet(runs []Run, limit int) []Run {
	out := make([]Run, 0, limit)
	// Runs are newest first; streak is whether the newer neighbour in each place
	// was an unchanged check, and next is the check that came after.
	streak := map[Place]bool{}
	next := map[string]Run{}
	for _, r := range runs {
		if r.Action == ActionCheck {
			after := next[r.Repo]
			next[r.Repo] = r
			if r.Interrupted && r.Read > 0 && after.Part == r.Part {
				continue
			}
		}
		if r.Action == ActionBackup && r.SourceID != "" {
			was := streak[place(r)]
			streak[place(r)] = r.Unchanged
			if r.Unchanged && was {
				continue
			}
		}
		out = append(out, r)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}
