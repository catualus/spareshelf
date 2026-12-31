package restic

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// RoomFunc asks storage that somebody gave a limited part of how much may lie
// there and how much does, in bytes.
type RoomFunc func(ctx context.Context) (limit, held int64, err error)

// NoRoomError is a backup that was not begun, because it does not fit into what
// this PC was given. Nothing of it was sent.
type NoRoomError struct {
	// Limit is how much there may be, Held how much there is, and Adds what this
	// backup would have come to on top.
	Limit, Held, Adds int64
	// Others is that it might have fitted without the backups that are running, and
	// then what those may come to is in Held as well.
	Others bool
}

func (e *NoRoomError) Error() string { return e.Of("This") }

// Of is Error where nothing else says what it is about: what is a folder's name.
func (e *NoRoomError) Of(what string) string {
	all, left := Size(e.Limit), e.Limit-e.Held
	room := "nothing is left of the " + all + " there is here"
	switch {
	case left > 0 && Size(left) == all:
		room = "there is only " + all + " here"
	case left > 0:
		room = "only " + Size(left) + " is left of the " + all + " there is here"
	}
	msg := fmt.Sprintf("%s does not fit. It adds %s, and %s. Nothing was sent, and what is stored already stays.",
		what, Size(e.Adds), room)
	switch {
	case e.Others:
		return msg + " Another backup is still being stored. Try again once that is done."
	case left <= 0:
		return msg + " Delete backups you no longer need, or ask for more room."
	}
	return fmt.Sprintf("%s Take at least %s out of the folder, delete backups you no longer need, or ask for more room.",
		msg, Size(e.Adds-left))
}

// Sizing is how far along the look is at what a backup would add. Nothing is
// stored yet.
type Sizing struct{ Status }

func (Sizing) isEvent() {}

// room keeps count of what this program has promised a place in one repository.
//
// Two backups run side by side, and a large one can take days. Counted while it
// runs, half of it is there already and the whole of it still promised, so a
// folder of letters would find no room beside it that is there. So the storage is
// counted while nothing is on its way to it, and what is promised after that is
// added up here.
type room struct {
	mu      sync.Mutex
	running int
	limit   int64
	// held is what was counted last, and what was stored since.
	held int64
	// promised is what the backups that are running may come to.
	promised int64
	// cut is what those may have stored that were cut off since the count, by what
	// they were asked to store. How far one got is not known, so it keeps its place
	// until the storage is counted again. The next try of it goes on from what is
	// there, and takes that place over: with one of its own each time, a backup that
	// kept being cut off would soon have found no room beside itself.
	cut map[string]int64
	// turnedAway are the backups that did not fit, by the same. See stillFull.
	turnedAway map[string]turnedAway
}

type turnedAway struct {
	at         time.Time
	most, adds int64 // the most it could come to, and what it did
}

// full says that need more bytes for a backup do not fit, or is nil. m is locked.
func (m *room) full(key string, need int64) *NoRoomError {
	taken := m.held + m.promised
	for other, place := range m.cut {
		if other != key {
			taken += place
		}
	}
	switch {
	case taken+max(need, m.cut[key]) <= m.limit:
		return nil
	case m.running > 0 && m.held+need <= m.limit:
		return &NoRoomError{Limit: m.limit, Held: taken, Adds: need, Others: true}
	}
	return &NoRoomError{Limit: m.limit, Held: m.held, Adds: need}
}

var rooms = struct {
	sync.Mutex
	at map[string]*room
}{at: map[string]*room{}}

func (r *Repo) room() *room {
	rooms.Lock()
	defer rooms.Unlock()
	m := rooms.at[r.URL]
	if m == nil {
		m = &room{cut: map[string]int64{}, turnedAway: map[string]turnedAway{}}
		rooms.at[r.URL] = m
	}
	return m
}

// besides is what a backup has to know that begins beside another one: how much may lie in
// the storage by now, and whether anything more may come in. 0 is that there is no answer,
// or nothing else on its way there, for then the storage is counted and says so with that.
//
// A large backup takes days, and it isn't counted again until that is through. What its owner
// said on the first of them held for every other one that long: a space that they had
// stopped went on filling up, and one that they had made smaller did up to its old size.
func (r *Repo) besides(ctx context.Context, m *room) (limit int64, err error) {
	m.mu.Lock()
	alone := m.running == 0
	m.mu.Unlock()
	if alone || r.Lent == nil {
		return 0, nil
	}
	said, err := r.Lent(ctx)
	if err != nil {
		return 0, nil // as with the one that is running, that is for the backup to find out about
	}
	return said.Limit, said.Closed
}

// promise keeps a place for need more bytes of a backup, or says that there is none.
func (r *Repo) promise(ctx context.Context, m *room, key string, need int64) (free func(*BackupSummary), err error) {
	// Not with m locked: whatever ends meanwhile would have to wait for the answer.
	limit, err := r.besides(ctx, m)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.running == 0:
		if m.limit, m.held, err = r.Room(ctx); err != nil {
			return nil, fmt.Errorf("find out how much room is left: %w", err)
		}
		clear(m.cut)
	case limit > 0:
		m.limit = limit
	}
	if no := m.full(key, need); no != nil {
		return nil, no
	}
	before := m.cut[key]
	place := max(need, before)
	delete(m.cut, key)
	delete(m.turnedAway, key)
	m.running++
	m.promised += place
	return func(sum *BackupSummary) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.running--
		m.promised -= place
		switch {
		case sum == nil:
			m.cut[key] += place
		case before > 0: // of which this one stored only what the try before it had not
			m.held += max(place, sum.DataAddedPack)
		default:
			m.held += sum.DataAddedPack
		}
	}, nil
}

// fit makes sure that a backup fits into what this PC was given, before any of
// it is sent. args are those restic is about to be run with, and key is the same
// each time this backup is tried, which they are not: a list that is in a file is
// written anew every time, under another name.
//
// restic tells a storage's limit only by running into it, with a part of the
// backup stored that no snapshot refers to, and the next one the same.
func (r *Repo) fit(
	ctx context.Context, key string, args, paths []string, filesFrom string, emit func(Event),
) (free func(*BackupSummary), err error) {
	m := r.room()
	most, err := mostOf(ctx, paths, filesFrom)
	if err != nil {
		return nil, err
	}
	free, err = r.promise(ctx, m, key, most)
	var no *NoRoomError
	if !errors.As(err, &no) {
		return free, err
	}

	// All of it would not. What is there already is not stored twice, though, and
	// restic can say what that leaves. For a folder that has never been backed up
	// it reads every file for that.
	if no := m.stillFull(key, most); no != nil {
		return nil, no
	}
	adds, err := r.wouldAdd(ctx, args, emit)
	if err != nil {
		return nil, err
	}
	free, err = r.promise(ctx, m, key, adds)
	if errors.As(err, &no) && filesFrom == "" { // what is in a list is another matter each time
		m.mu.Lock()
		m.turnedAway[key] = turnedAway{at: time.Now(), most: most, adds: adds}
		m.mu.Unlock()
	}
	return free, err
}

// lookAgain is how long a backup that did not fit is taken not to, if nothing
// that is quickly told says otherwise.
const lookAgain = 24 * time.Hour

// stillFull says once more that a backup does not fit, where that was found out a
// while ago and is still so: no more room is left than there was, or not enough.
// What was taken out of the folder since is taken off what it adds. One that does
// not fit is due again every half hour, and each time it would read everything that
// is new in the folder, only to say the same.
func (m *room) stillFull(key string, most int64) *NoRoomError {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, ok := m.turnedAway[key]
	if !ok || time.Since(was.at) >= lookAgain {
		return nil
	}
	return m.full(key, was.adds-max(0, was.most-most))
}

// wouldAdd is how much storage a backup would take up, without storing any of it.
func (r *Repo) wouldAdd(ctx context.Context, args []string, emit func(Event)) (int64, error) {
	emit(Sizing{}) // restic itself is quiet until it has got somewhere
	var sum *BackupSummary
	err := r.run(ctx, KindBackup, func(ev Event) {
		switch e := ev.(type) {
		case Status:
			emit(Sizing{e})
		case BackupSummary:
			sum = &e
		}
		// What cannot be read is told of by the backup itself, once.
	}, append([]string{"backup", "--dry-run", "--no-lock"}, args[1:]...)...)
	var ee *exec.ExitError
	if err != nil && !(sum != nil && errors.As(err, &ee) && ee.ExitCode() == exitPartial) {
		return 0, err
	}
	if sum == nil {
		return 0, errors.New("restic did not say how much this backup would add")
	}
	return sum.DataAddedPack + aside, nil
}

// aside is for what a backup writes besides: its snapshot, and the index of what
// is where.
const aside = 1 << 20

// mostOf is more than a backup of these paths, or of the files in a list, can come
// to: every file as it is, whether it is there already or skipped, and something
// for each name.
func mostOf(ctx context.Context, paths []string, filesFrom string) (int64, error) {
	total := int64(aside)
	add := func(path string) error {
		return filepath.WalkDir(path, func(_ string, e fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if err != nil {
				return nil // what cannot be looked at cannot be stored either
			}
			total += 1 << 10
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				total += info.Size() + info.Size()/1000
			}
			return nil
		})
	}
	for _, p := range paths {
		if err := add(p); err != nil {
			return 0, err
		}
	}
	if filesFrom == "" {
		return total, nil
	}
	list, err := os.Open(filesFrom)
	if err != nil {
		return 0, err
	}
	defer list.Close()
	lines := bufio.NewScanner(list)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if p := lines.Text(); p != "" {
			if err := add(p); err != nil {
				return 0, err
			}
		}
	}
	return total, lines.Err()
}

// Size is a number of bytes in a sentence, written the way the screens write it.
func Size(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	v, i := float64(n), 0
	for ; v >= 1000 && i < len(units)-1; i++ {
		v /= 1024
	}
	if i == 0 || v >= 9.95 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
