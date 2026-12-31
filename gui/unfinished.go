package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/procgroup"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// A restore of a few hundred gigabytes takes days on a home connection, and what it has fetched
// when it is cut off stays for a week: see internal/restore. What this PC was asked for is
// written down here, so that Home can offer to go on with it. That is also known then after the
// PC has lost its power in the middle.

// halfRestore is a restore that is under way, or was cut off after some of it had come.
type halfRestore struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Repo string `json:"repo"` // that it was being fetched from last
	// After is the ID of the one that this goes on with. That stays until this one has got
	// somewhere as well.
	After string `json:"after,omitempty"`
	// JobID is what it goes by in the queue, and PID the Spareshelf that is at it.
	JobID string    `json:"jobId"`
	PID   int       `json:"pid"`
	Began time.Time `json:"began"`
	// Ended is when it was cut off, and zero until then. Why is what cut it off.
	Ended time.Time `json:"ended,omitzero"`
	Why   string    `json:"why,omitempty"`
	// Folders is where that is which had come. Bytes is about how much, of Total, which is 0
	// where that is only a part of it all.
	Folders []string `json:"folders,omitempty"`
	Bytes   int64    `json:"bytes,omitempty"`
	Total   int64    `json:"total,omitempty"`

	// One of these three is what was asked for.
	Archive *askedArchive `json:"archive,omitempty"`
	Files   *askedFiles   `json:"files,omitempty"`
	Backup  *askedBackup  `json:"backup,omitempty"`
}

// askedArchive is an archived folder that was to come back.
type askedArchive struct {
	Source string `json:"source"`
	Repo   string `json:"repo,omitempty"` // or any that has it
	// Last is the storage that it was coming from when it was cut off, after others had failed
	// maybe. Going on begins with that.
	Last     string           `json:"last,omitempty"`
	Conflict restore.Conflict `json:"conflict"`
	Asked    time.Time        `json:"asked"` // see restore.FileOptions
}

// askedFiles is what was chosen in Files.
type askedFiles struct {
	Key      string           `json:"key"`
	Snapshot string           `json:"snapshot"`
	Rels     []string         `json:"rels"`
	Dest     string           `json:"dest,omitempty"` // or where they came from
	Conflict restore.Conflict `json:"conflict"`
	Asked    time.Time        `json:"asked"`
	// Through is which of several backups it had all of already, and Into the folders that it
	// made of them; see restore.FileOptions.
	Through []throughBackup   `json:"through,omitempty"`
	Into    map[string]string `json:"into,omitempty"`
}

type throughBackup struct {
	Snapshot string         `json:"snapshot"`
	Placed   []string       `json:"placed,omitempty"`
	Lost     []restore.Lost `json:"lost,omitempty"` // what it did without, to be said at the end
}

// askedBackup is a whole backup that was to go into a folder.
type askedBackup struct {
	Of   restic.Snapshot `json:"of"`
	Dest string          `json:"dest"`
}

// dest is where it was to go, or "" for where it came from.
func (h halfRestore) dest() string {
	switch {
	case h.Files != nil:
		return h.Files.Dest
	case h.Backup != nil:
		return h.Backup.Dest
	}
	return ""
}

// through is how many of several backups it had all of.
func (h halfRestore) through() int {
	if h.Files == nil {
		return 0
	}
	return len(h.Files.Through)
}

// halves is held while the list of them is read or changed.
var halves sync.Mutex

func halvesPath() (string, error) { return home.Local("unfinished.json") }

// halfRestores is all of them, those under way included.
func halfRestores() []halfRestore {
	halves.Lock()
	defer halves.Unlock()
	return readHalves()
}

func readHalves() (all []halfRestore) {
	path, err := halvesPath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil // mostly there has been none
	}
	if err := json.Unmarshal(data, &all); err != nil {
		log.Printf("restore: what was cut off can't be read: %v", err)
		return nil
	}
	return all
}

// changeHalves has do change the list.
func changeHalves(do func([]halfRestore) []halfRestore) {
	halves.Lock()
	defer halves.Unlock()
	path, err := halvesPath()
	if err != nil {
		return
	}
	was := readHalves()
	if all := do(slices.Clone(was)); len(all) > 0 {
		writeFigures(path, all)
	} else if len(was) > 0 {
		_ = os.Remove(path)
	}
}

// changeHalf has do change the one with that ID, if it is there.
func changeHalf(id string, do func(*halfRestore)) {
	changeHalves(func(all []halfRestore) []halfRestore {
		for i := range all {
			if all[i].ID == id {
				do(&all[i])
			}
		}
		return all
	})
}

// underWay is a restore that this Spareshelf is at, for as long as that takes.
type underWay struct {
	mu    sync.Mutex
	half  halfRestore
	had   int // how many backups it was through with when it began
	saved time.Time
}

// beginRestore writes down that a restore begins.
func beginRestore(h halfRestore) *underWay {
	h.ID, h.PID, h.Began = strconv.FormatInt(time.Now().UnixNano(), 36), os.Getpid(), time.Now()
	// It clears away what has lain there for a week, on a drive as well that was plugged in just
	// now. One that does not answer is not waited for.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, o := range halfRestores() {
			o.renew()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return &underWay{half: h, had: h.through()}
}

// renew has what had come of one that was cut off count from then on, wherever it can be reached.
// It could not be when that happened if the drive had been pulled out.
func (h halfRestore) renew() {
	if h.Ended.IsZero() {
		return
	}
	for _, dir := range h.Folders {
		restore.Renew(dir, h.Ended)
	}
}

// save writes it down as it is now. Nothing is until there is something to go on from.
func (u *underWay) save() {
	u.saved = time.Now()
	h := u.half
	h.Folders = slices.Clone(h.Folders)
	changeHalves(func(all []halfRestore) []halfRestore {
		if i := slices.IndexFunc(all, func(o halfRestore) bool { return o.ID == h.ID }); i >= 0 {
			all[i] = h
			return all
		}
		return append(all, h)
	})
}

// fetching is for restore.Options and restore.FileOptions.
func (u *underWay) fetching(dir string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.Contains(u.half.Folders, dir) {
		u.half.Folders = append(u.half.Folders, dir)
		// What is counted from here on is this folder's, with what an earlier one has fetched
		// into it, which may be more than this one gets to look at.
		u.half.Bytes, u.half.Total = 0, 0
		for _, o := range halfRestores() {
			if o.ID != u.half.ID && slices.Contains(o.Folders, dir) {
				u.half.Bytes, u.half.Total = max(u.half.Bytes, o.Bytes), max(u.half.Total, o.Total)
			}
		}
	}
	u.save()
}

// wanted is for restore.FileOptions: whether what is in dir is for one that waits in the queue.
func (u *underWay) wanted(dir string) bool {
	return slices.ContainsFunc(halfRestores(), func(o halfRestore) bool {
		return o.JobID != u.half.JobID && slices.Contains(o.Folders, dir) && runner.holds("restore", o.JobID)
	})
}

// from is that an archived folder is asked of that storage now.
func (u *underWay) from(repoName string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ask := *u.half.Archive
	ask.Last = repoName
	u.half.Archive, u.half.Repo = &ask, repoName
}

// heard is emit, which writes down now and then how much has come.
func (u *underWay) heard(emit func(restic.Event)) func(restic.Event) {
	return func(ev restic.Event) {
		if s, ok := ev.(restic.Status); ok {
			u.mu.Lock()
			// The most of it, since it counts from the beginning again when it reads back what came.
			u.half.Bytes, u.half.Total = max(u.half.Bytes, s.BytesDone), max(u.half.Total, s.Bytes)
			if len(u.half.Folders) > 0 && time.Since(u.saved) > 15*time.Second {
				u.save()
			}
			u.mu.Unlock()
		}
		emit(ev)
	}
}

// stillToCome is why there is something to go on with although a restore has ended without an
// error, or "". It did what it could: one of two drives was not there, or one of several backups
// is damaged, and what had come of that before is kept.
func stillToCome(res *restore.Result) string {
	for _, l := range res.Lost {
		switch {
		case res.Unreached && !l.Unsound:
			return capital(l.Why)
		case res.Left != "" && l.Unsound:
			return capital(restore.Without([]restore.Lost{l}))
		}
	}
	return ""
}

// discard deletes what had come of the restore with that ID, unless another one goes on with it.
func discard(dir, id string) error {
	if slices.ContainsFunc(halfRestores(), func(o halfRestore) bool { return o.ID != id && slices.Contains(o.Folders, dir) }) {
		return nil
	}
	return restore.Discard(dir)
}

// over is that it has ended, with err. It returns what to say about what had come, if that stays.
func (u *underWay) over(res *restore.Result, err error) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	defer learned()
	defer superseded(u.half.ID)
	more := stillToCome(res)
	if err == nil && more == "" {
		forgetHalf(u.half.ID)
		if res.Left != "" {
			// Another storage gave all of it without going on from there.
			if derr := discard(res.Left, u.half.ID); derr != nil {
				log.Printf("restore %s: what an earlier try had fetched stays for now: %v", u.half.Name, derr)
			}
		}
		// All of it is there now, so nothing is left to go on with.
		for _, o := range halfRestores() {
			if !o.Ended.IsZero() && (o.ID == u.half.After || o.JobID == u.half.JobID && strings.EqualFold(o.dest(), u.half.dest())) {
				// Unless that is where all of it is: something had a file open there.
				o.Folders = slices.DeleteFunc(o.Folders, func(dir string) bool { return strings.EqualFold(dir, res.Target) })
				if derr := o.drop(); derr != nil {
					log.Printf("restore %s: %v", o.Name, derr)
				}
			}
		}
		return ""
	}
	left := res.Left
	if res.LeftBefore {
		left = "" // that is still the other one's, and Home says so
	}
	if left == "" && u.half.through() == u.had {
		forgetHalf(u.half.ID)
		return ""
	}
	u.half.Ended = time.Now()
	u.half.partly()
	if u.half.Folders = nil; left != "" {
		u.half.Folders = []string{left}
		u.half.Bytes = max(u.half.Bytes, res.LeftBytes)
	} else {
		u.half.Bytes, u.half.Total = 0, 0
	}
	switch {
	case err == nil:
		u.half.Why = more
	case !errors.Is(err, errCancelled):
		u.half.Why = text(err)
	case runner.isClosing():
		u.half.Why = "Spareshelf was quit in the middle of it."
	}
	u.save()
	much := "What had come by then"
	if u.half.Bytes > 0 {
		much = "The " + humanBytes(u.half.Bytes) + " that had come by then"
	}
	switch {
	case left == "":
		return "“Go on” on Home fetches the rest"
	case u.half.Backup != nil:
		return fmt.Sprintf("%s is in %s, where files may still be incomplete. “Go on” on Home fetches the rest",
			much, left)
	}
	return much + " is kept until " + u.half.until().Local().Format("2 January") + ". “Go on” on Home fetches the rest"
}

// partly leaves out of how much it had come where that is only of one part of it.
func (h *halfRestore) partly() {
	if len(h.Folders) > 1 || h.through() > 0 {
		h.Total = 0
	}
}

// superseded forgets those that were cut off and have nothing more to go on with: the one with
// this ID has it all now. It has taken over their folder, or is the same begun once more.
func superseded(id string) {
	all := halfRestores()
	var by halfRestore // or none, if there is nothing left of it either
	if i := slices.IndexFunc(all, func(h halfRestore) bool { return h.ID == id }); i >= 0 {
		by = all[i]
	}
	var gone, more []string
	has := map[string][]string{} // what those that stay have to themselves still
	for _, o := range all {
		if o.ID == id || o.Ended.IsZero() {
			continue
		}
		left := slices.DeleteFunc(slices.Clone(o.Folders), func(dir string) bool {
			return slices.Contains(by.Folders, dir) || nothingAt(dir)
		})
		switch {
		case by.After != "" && o.ID == by.After:
			gone, more = append(gone, o.ID), left
		case len(left) == 0 && o.through() == 0:
			gone = append(gone, o.ID)
		case len(left) < len(o.Folders):
			has[o.ID] = left
		}
	}
	if len(gone)+len(has) == 0 {
		return
	}
	changeHalves(func(all []halfRestore) []halfRestore {
		for i := range all {
			if all[i].ID == id {
				all[i].Folders = append(all[i].Folders, more...)
			}
			if left, some := has[all[i].ID]; some {
				if all[i].Folders = left; len(left) == 0 {
					all[i].Bytes, all[i].Total = 0, 0
				}
			}
		}
		return slices.DeleteFunc(all, func(o halfRestore) bool { return slices.Contains(gone, o.ID) })
	})
}

// until is when what had come is deleted.
func (h halfRestore) until() time.Time { return h.Ended.Add(restore.Kept) }

// HalfRestore is a restore on Home that was cut off.
type HalfRestore struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Repo  string `json:"repo"`
	Why   string `json:"why,omitempty"`
	Bytes int64  `json:"bytes"` // about how much had come, or 0 if that is not known
	Total int64  `json:"total"` // or 0
	// Kept is that something had come which is not where it belongs yet. Without it, what did is
	// there, and the rest was not begun.
	Kept bool `json:"kept"`
	// Settled is why there is nothing to go on with, although something is kept.
	Settled string `json:"settled,omitempty"`
	// Folder is where that is, for a whole backup that went into a folder. It stays there. The
	// others are kept until then.
	Folder string    `json:"folder,omitempty"`
	Ended  time.Time `json:"ended"`
	Until  time.Time `json:"until"`
	// Dest is where it was to go, if not where it came from.
	Dest string `json:"dest,omitempty"`
}

// cutOffRestores is what Home shows of them, the latest first. One that is on again is none.
func cutOffRestores(cfg *config.Config) []HalfRestore {
	out, all := []HalfRestore{}, halfRestores()
	var taken []string // by one that is under way
	for _, h := range all {
		if h.Ended.IsZero() {
			taken = append(taken, h.Folders...)
		}
	}
	for _, h := range all {
		if h.Ended.IsZero() || runner.holds("restore", h.JobID) ||
			slices.ContainsFunc(h.Folders, func(dir string) bool { return slices.Contains(taken, dir) }) {
			continue
		}
		v := HalfRestore{ID: h.ID, Name: h.Name, Repo: h.Repo, Why: h.Why, Bytes: h.Bytes, Total: h.Total,
			Kept: len(h.Folders) > 0, Ended: h.Ended, Until: h.until(), Dest: h.dest()}
		if h.Backup != nil && v.Kept {
			v.Folder = h.Folders[0]
		}
		if h.Archive != nil {
			switch src, ok := cfg.Source(h.Archive.Source); {
			case !ok:
				v.Settled = "The folder has been taken off the list since."
			case !src.Archived:
				v.Settled = "The folder is no longer archived."
			}
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b HalfRestore) int { return b.Ended.Compare(a.Ended) })
	return out
}

func halfRestoreOf(id string) (halfRestore, error) {
	for _, h := range halfRestores() {
		if h.ID == id {
			return h, nil
		}
	}
	return halfRestore{}, errors.New("what had come of that restore is no longer here, so restore it anew")
}

// queuedAs has the one that a restore goes on with be known by the job that does so, which can
// have to wait for hours. All of several archives as one goes by another ID each night.
func queuedAs(after, jobID string) {
	if after != "" {
		changeHalf(after, func(h *halfRestore) { h.JobID = jobID })
	}
}

// GoOnRestoring asks for the same again as a restore that was cut off. What had come of it is
// not fetched once more.
func (a *App) GoOnRestoring(id string) string {
	h, err := halfRestoreOf(id)
	if err != nil {
		learned()
		return err.Error()
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	switch {
	case h.Archive != nil:
		return a.restoreArchived(*h.Archive, id)
	case h.Files != nil:
		ask := *h.Files
		if g := files.group(ask.Key); g != nil {
			if _, there := g.snap(ask.Snapshot); !there {
				// All of several archives as one goes by another ID once there is one more or less.
				if !strings.HasPrefix(ask.Snapshot, mergedID) || !g.latest().merged() {
					return "the backup that this came from has been cleaned up since. Restore the same from another one in Files: what had come is used for that"
				}
				ask.Snapshot = g.latest().ID
			}
		}
		return a.restoreFiles(ask, id)
	case h.Backup != nil:
		repo, err := openRepo(cfg, h.Repo)
		if err != nil {
			return err.Error()
		}
		return a.restoreInto(cfg, repo, h.Repo, &h.Backup.Of, h.Backup.Dest, id)
	}
	return "Spareshelf has no note of what was to be restored, so restore it anew"
}

// DropRestore deletes what had come of a restore that was cut off.
func (a *App) DropRestore(id string) string {
	h, err := halfRestoreOf(id)
	if err != nil {
		learned()
		return ""
	}
	if runner.holds("restore", h.JobID) {
		return h.Name + " is being restored right now. Cancel that first."
	}
	defer learned()
	return text(h.drop())
}

// drop deletes what had come, and then the note of it. What can't be reached stays, and the
// error says so.
func (h halfRestore) drop() error {
	away := ""
	for _, dir := range h.Folders {
		if _, err := os.Lstat(dir); err != nil && !nothingAt(dir) {
			away = dir
			continue
		}
		if err := discard(dir, h.ID); err != nil {
			return err
		}
	}
	forgetHalf(h.ID)
	switch {
	case away == "":
		return nil
	case h.Backup != nil:
		return fmt.Errorf("%s can't be reached right now, so it stays there. Delete it when it can be", away)
	}
	return fmt.Errorf("%s can't be reached right now, so it stays there. "+
		"The first restore to there that is more than a week from now deletes it", away)
}

// away reports whether a folder of it is on a drive or a server that is not there for now.
func (h halfRestore) away() bool {
	return slices.ContainsFunc(h.Folders, func(dir string) bool {
		_, err := os.Lstat(dir)
		return err != nil && !nothingAt(dir)
	})
}

func forgetHalf(id string) {
	changeHalves(func(all []halfRestore) []halfRestore {
		return slices.DeleteFunc(all, func(o halfRestore) bool { return o.ID == id })
	})
}

// nothingAt reports whether nothing is at p any more, and not only for now because the drive that
// it is on is not there.
func nothingAt(p string) bool {
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	_, err := os.Stat(filepath.VolumeName(p) + string(os.PathSeparator))
	return err == nil
}

// awayFor is how long after its week one stays on Home that is on a drive which is not there.
const awayFor = 3 * restore.Kept

// tidyHalves goes through what was cut off: what ended without a word, as when the PC lost its
// power, is found, and what nobody has gone on with for a week is deleted. Some of it can be on
// a drive or a server that takes its time to answer.
func tidyHalves(now time.Time) {
	changed := false
	// These first: one that went on for days with what another had left has kept it from going, and
	// the other's week was over long ago.
	for _, h := range halfRestores() {
		if h.Ended.IsZero() {
			if procgroup.Running(h.PID, h.Began) {
				continue // by its ID alone it would be this Spareshelf now and then, after a restart
			}
			changed = true
			folders := slices.DeleteFunc(slices.Clone(h.Folders), func(dir string) bool {
				if nothingAt(dir) {
					return true
				}
				_, err := os.Lstat(dir)
				return err == nil && !restore.Came(dir) && discard(dir, h.ID) == nil
			})
			if len(folders) == 0 && h.through() == 0 {
				forgetHalf(h.ID)
				continue
			}
			changeHalf(h.ID, func(h *halfRestore) {
				if h.partly(); len(folders) == 0 {
					h.Bytes, h.Total = 0, 0
				}
				h.Folders, h.Ended = folders, now
				h.Why = "The PC was turned off, or Spareshelf was ended, in the middle of it."
			})
			h.Folders, h.Ended = folders, now
			h.renew()
			superseded(h.ID)
		}
	}
	for _, h := range halfRestores() {
		var late string
		switch {
		case h.Ended.IsZero(), runner.holds("restore", h.JobID):
			continue
		case len(h.Folders) > 0 && !slices.ContainsFunc(h.Folders, func(dir string) bool { return !nothingAt(dir) }):
			// Deleted by hand, or by a restore that needed the room.
			if h.through() > 0 && now.Before(h.until()) {
				changeHalf(h.ID, func(h *halfRestore) { h.Folders, h.Bytes, h.Total = nil, 0, 0 })
			} else {
				forgetHalf(h.ID)
			}
			changed = true
			continue
		case now.Before(h.until()):
			h.renew()
			continue
		case h.away() && now.Before(h.until().Add(awayFor)): // it goes once that is there again
			continue
		case h.Backup != nil:
			forgetHalf(h.ID) // it is in a folder that somebody chose, by a name that says what it is
			changed = true
			continue
		case h.away():
			late = ", as far as it can be reached"
		}
		if err := h.drop(); err != nil && late == "" {
			log.Printf("restore: what had come of %s stays for now: %v", h.Name, err)
			continue
		}
		log.Printf("restore: what had come of %s was deleted%s, since nobody has gone on with it", h.Name, late)
		changed = true
	}
	if changed {
		learned()
	}
}

// watchHalves does so at the start, and from then on every few hours.
func watchHalves(ctx context.Context) {
	for {
		tidyHalves(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

// throughWith is what came of one of several backups, if all that was chosen of it had come when
// the restore was cut off, and is there still.
func (f askedFiles) throughWith(snapshotID string) (throughBackup, bool) {
	i := slices.IndexFunc(f.Through, func(t throughBackup) bool {
		return t.Snapshot == snapshotID && !slices.ContainsFunc(t.Placed, nothingAt)
	})
	if i < 0 {
		return throughBackup{}, false
	}
	return f.Through[i], true
}

// through is that all that was chosen of one backup has come, as far as storage has it.
func (u *underWay) through(snapshotID string, r *restore.FilesResult) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ask := *u.half.Files
	ask.Through = append(slices.Clone(ask.Through), throughBackup{snapshotID, slices.Concat(r.Placed, r.Merged), slices.Clone(r.Lost)})
	u.half.Files = &ask
}

// into is which folders were made by now for what was chosen, and has all of it written down.
func (u *underWay) into(made map[string]string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ask := *u.half.Files
	ask.Into = maps.Clone(made)
	u.half.Files = &ask
	if len(u.half.Folders) > 0 {
		u.save()
	}
}
