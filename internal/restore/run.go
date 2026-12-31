package restore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/restic"
)

// Storage can lose something: a disk goes bad, an upload was cut short, somebody tidied up
// in the wrong folder. restic names each file that it cannot get back for that, brings back
// all the others, and ends with an error. The whole of a restore used to count as failed then
// and was thrown away: of a hundred films one was damaged, and none came back.

// Lost is a file of a backup, or a folder with everything in it, that a restore did not bring
// back while it did the rest.
type Lost struct {
	// Path is where it is in the backup, as in "/C/Users/ann/film.mkv".
	Path   string
	Folder bool
	// Unsound is that the storage does not have it as it was stored, so that another one with
	// the same in it may do. Otherwise it was this PC that did not take it.
	Unsound bool
	// Moving is set with it where the storage was read without a lock and did not find it. It is
	// damage, or another PC is cleaning up there and has it under another name in a while.
	Moving bool
	// Why is what restic or Windows said of it.
	Why string

	// twin is that what is on disk by that name is another file of the same backup.
	twin bool
}

// Name is what it is called, for a sentence.
func (l Lost) Name() string {
	switch {
	case l.Path == "/":
		return "all of it"
	case l.Folder:
		return "the folder " + restic.Base(l.Path)
	}
	return restic.Base(l.Path)
}

// Reason is why this PC did not take it, in Windows' words. Where that was is left out: it was
// in a folder that is gone by now.
func (l Lost) Reason() string {
	last := l.Why[strings.LastIndex(l.Why, ": ")+1:]
	return cmp.Or(strings.Trim(last, " ."), l.Why)
}

// LostError is a restore of which nothing came back, because of these.
type LostError struct{ Lost []Lost }

func (e *LostError) Error() string { return "nothing was restored: " + Without(e.Lost) }

// Without says in restic's words what a restore did without.
func Without(lost []Lost) string {
	l := lost[0]
	msg := l.Name() + " could not be written here: " + l.Reason()
	switch {
	case l.Moving:
		msg = "what is stored of " + l.Name() + " was not found, which can be another PC that is cleaning up: " + l.Why
	case l.Unsound:
		msg = "what is stored of " + l.Name() + " is damaged: " + l.Why
	}
	if more := len(lost) - 1; more > 0 {
		msg += fmt.Sprintf(" (and %d more like it)", more)
	}
	return msg
}

// PartsOf are the parts of what is stored that a check has to read to come upon the same, one of
// so many each. 0 is among them for what restic did not say it of; see restic.PartOf.
func PartsOf(lost []Lost, parts int) (in []int) {
	for _, l := range lost {
		if part := restic.PartOf(l.Why, parts); !slices.Contains(in, part) {
			in = append(in, part)
		}
	}
	return in
}

// ErrGone is storage that was no longer there before everything had come back from it. As far
// as restic can tell, a drive that is pulled out has lost every file that was on it.
var ErrGone error = GaveUp("The storage was gone before everything had come back from it, so this was given up. " +
	"If it is a drive, plug it in again, then restore once more.")

// came is what a restore has put into a folder that it has to itself.
type came struct {
	// lost is what is not there as the backup has it. If the restore as a whole ended with an
	// error, it is what restic had trouble with until then.
	lost []Lost
	// doubt is why it cannot be said that all the rest is what the backup has, although that
	// was asked for.
	doubt string
	// unlocked is that nothing kept another PC from cleaning up the storage meanwhile.
	unlocked bool
}

// run restores into target, and leaves it to the caller to do something about what is lost:
// in target there may be a file by that name, with the right size and date. An error means that
// nothing is to be made of what is there.
//
// target has to be a folder that was made for this. What is in it is written over, and more
// than once if it does not turn out as it should.
//
// The whole package turns on one piece of judgement: restic exits non-zero for metadata
// failures that leave every byte on disk correct. Restoring a tree whose ACLs deny the current
// user a timestamp write is the common case, and reporting that as a failed restore would send
// someone hunting for damage that is not there. See judge.
func run(ctx context.Context, repo *restic.Repo, snapshotID, target string, opt Options, emit func(restic.Event)) (*came, error) {
	repo, emit = remembering(repo, emit)
	c := &came{}
	defer func() { c.unlocked = repo.NoLock }()
	free, there := freeAt(target), int64(0)
	switch {
	case opt.again && opt.own:
		_, there = fetched(target, opt.Include)
	case opt.again:
		_, there = tally(target)
	}
	fits := func(all int64) error {
		if need := all - there; free > 0 && need > free {
			return noRoom(target, need, free)
		}
		return nil
	}
	emit(restic.Fetching{Again: opt.again})
	what := restic.RestoreOptions{Include: opt.Include, Only: opt.again && opt.own}
	sum, lost, err := pass(ctx, repo, snapshotID, target, what, fits, emit)
	opt.unlock() // whatever came of it, so that a part of a backup can be used and deleted as well
	c.lost = lost
	if all, ok := errors.AsType[*LostError](err); ok {
		lost = all.Lost
	}
	if slices.ContainsFunc(lost, func(l Lost) bool { return l.Unsound }) && wentAway(ctx, repo) {
		if ctx.Err() == nil {
			return c, ErrGone
		}
		for i := range c.lost {
			c.lost[i].Unsound = false // as far as anybody knows
		}
	}
	if err == nil && len(lost) > 0 {
		if _, gone := os.Lstat(target); gone != nil {
			return c, outOfReach(target)
		}
	}
	if err != nil || !opt.Verify {
		return c, err
	}
	return c, c.readBack(ctx, repo, snapshotID, target, sum, opt, emit)
}

// remembering is repo and emit, with which storage that takes no lock is asked for one only
// once. A restore can take restic many runs, and a drive that is failing takes its time to
// refuse something.
func remembering(repo *restic.Repo, emit func(restic.Event)) (*restic.Repo, func(restic.Event)) {
	own := *repo
	return &own, func(ev restic.Event) {
		if _, none := ev.(restic.Unlocked); none {
			own.NoLock = true
		}
		if emit != nil {
			emit(ev)
		}
	}
}

// wentAway reports whether storage that has just failed to come up with something is gone
// altogether. Whoever has cancelled a restore waits only so long for that to be found out, and
// then it is as if it were.
func wentAway(ctx context.Context, repo *restic.Repo) bool {
	if ctx.Err() == nil {
		return repo.WentAway(ctx)
	}
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return repo.WentAway(ctx) || ctx.Err() != nil
}

// What has come is read back with restic's help, which knows what every file is made of. restic
// would do so by itself if it were told to verify, but not once anything has gone wrong, and
// something does with every folder of a person: it may not set the date of the copy of
// C:\Users that it makes on the way down. So nothing that anybody restored of their own was
// ever read back, whatever the setting for it said. Of the rest it says nothing for as long as
// it takes, and after four hours without a sign a job counts as stuck.
const (
	// rounds is how often what came is compared with the backup. In between, what is not the
	// same is written once more.
	rounds = 3
	// byName is how many files restic is given the names of. It compares each file that there
	// is with each name, so more than that takes longer than doing the others as well.
	byName = 1000
)

// breather is how long a file that nobody may open is left alone before it is tried again. A
// virus scanner has every new one to itself for a moment.
var breather = 3 * time.Second

// readBack compares what came with the backup, and has restic write again what is not the same.
// What came is no worse for the storage going meanwhile, or for a file that something here has
// open: that is said, and nothing is taken away for it.
func (c *came) readBack(ctx context.Context, repo *restic.Repo, snapshotID, target string, first *restic.RestoreSummary,
	opt Options, emit func(restic.Event)) error {
	what := opt.Include // which is compared: at first all of it
	files, bytes := first.Files+first.Same, first.Bytes+first.SameBytes
	retry := len(c.lost) <= byName // it may have been the connection
	for round := 1; ; round++ {
		emit(restic.ReadingBack{})
		other, unread, err := compare(ctx, repo, snapshotID, target, what, files, bytes, emit)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			c.doubt = "what came back could not be compared with the backup: " + restic.Explain(err.Error())
			return nil
		}
		c.found(what, other, unread)
		was := c.names()
		for _, e := range unread { // the list of a folder, which it had the first time
			if p := inBackup(e.Item); !slices.ContainsFunc(c.lost, func(l Lost) bool { return under(p, l.Path) }) {
				c.doubt = "part of what came back could not be compared with the backup: " + restic.Explain(e.Message)
			}
		}

		var again, shut []restic.Unlike
		for _, u := range other {
			switch {
			case was[u.Path]:
				if round == 1 && retry {
					again = append(again, u)
				}
			case u.Twin:
				c.lost = append(c.lost, Lost{Path: u.Path, twin: true,
					Why: "the backup has another file there whose name differs from this one only in its capitals, and Windows keeps one of them"})
			case u.Shut:
				shut = append(shut, u)
			case round == rounds:
				c.lost = append(c.lost, Lost{Path: u.Path, Why: spoilt(u)})
			default:
				again = append(again, u)
			}
		}
		if len(again) > 0 {
			if again, err = c.writeAgain(ctx, repo, snapshotID, target, again, opt, emit); err != nil {
				return err
			}
		} else if len(shut) > 0 && round < rounds {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(breather):
			}
		}
		if len(again)+len(shut) == 0 || round == rounds {
			if len(shut) > 0 {
				c.doubt = "what came back could not all be opened to compare it with the backup: " + some(shut)
			}
			return nil
		}
		if next := append(again, shut...); len(next) <= byName {
			what, files, bytes = nil, int64(len(next)), 0
			for _, u := range next {
				what, bytes = append(what, u.Path), bytes+u.Size
			}
		} else {
			what = opt.Include
		}
	}
}

// spoilt is why a file that was written, twice over, is not there as it should be.
func spoilt(u restic.Unlike) string {
	if u.Gone {
		return "something on this PC removed it again, such as a virus scanner"
	}
	return "what is written to the disk here does not read back the same, so that disk may be failing"
}

// some names the first few of the files that something is said of.
func some(files []restic.Unlike) string {
	var names []string
	for _, u := range files[:min(len(files), 3)] {
		names = append(names, restic.Base(u.Path))
	}
	if more := len(files) - len(names); more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(names, ", "), more)
	}
	return strings.Join(names, ", ")
}

func (c *came) names() map[string]bool {
	all := map[string]bool{}
	for _, l := range c.lost {
		all[l.Path] = true
	}
	return all
}

// found takes what is there by now off the list of what is lost. what was compared, other is
// what of that is not as it should be, and of unread nothing can be said.
func (c *came) found(what []string, other []restic.Unlike, unread []restic.ErrorEvent) {
	differs := map[string]bool{}
	for _, u := range other {
		differs[u.Path] = true
	}
	c.lost = slices.DeleteFunc(c.lost, func(l Lost) bool {
		asked := len(what) == 0 || slices.ContainsFunc(what, func(p string) bool { return under(l.Path, p) })
		return asked && !differs[l.Path] &&
			!slices.ContainsFunc(unread, func(e restic.ErrorEvent) bool { return under(l.Path, inBackup(e.Item)) })
	})
}

// compare has restic say what in target is not as the backup has it. unread is what it could
// not say of; an error is that it could say nothing.
func compare(ctx context.Context, repo *restic.Repo, snapshotID, target string, what []string, files, bytes int64,
	emit func(restic.Event)) (other []restic.Unlike, unread []restic.ErrorEvent, err error) {
	other, sum, err := repo.Compare(ctx, snapshotID, target, what, func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status: // which counts only what it has been through so far
			e.Files, e.Bytes = max(e.Files, files), max(e.Bytes, bytes)
			e.Percent = float64(e.BytesDone) / float64(max(e.Bytes, 1))
			emit(e)
		case restic.ErrorEvent:
			if !restic.IsMetadataError(e.Message) {
				unread = append(unread, e)
			}
		}
	})
	if sum != nil && len(unread) > 0 && !slices.ContainsFunc(unread, func(e restic.ErrorEvent) bool { return e.Item == "" }) {
		err = nil
	}
	return other, unread, err
}

// writeAgain has restic write files that are not as they should be, and returns those that it
// says it has. The others are lost, but not the storage's fault if that is gone by now: they
// had come back from there once.
func (c *came) writeAgain(ctx context.Context, repo *restic.Repo, snapshotID, target string, files []restic.Unlike,
	opt Options, emit func(restic.Event)) (written []restic.Unlike, err error) {
	what, was := opt.Include, c.names()
	if len(files) <= byName {
		what = nil
		for _, u := range files {
			what = append(what, u.Path)
		}
	}
	emit(restic.Fetching{Again: true})
	_, lost, err := pass(ctx, repo, snapshotID, target, restic.RestoreOptions{Include: what}, nil, func(ev restic.Event) {
		if e, ok := ev.(restic.ErrorEvent); ok && (restic.IsMetadataError(e.Message) || was[inBackup(e.Item)]) {
			return // it was heard of the first time
		}
		emit(ev)
	})
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	opt.unlock()
	gone := err != nil ||
		slices.ContainsFunc(lost, func(l Lost) bool { return l.Unsound && !was[l.Path] }) && repo.WentAway(ctx)
	for _, u := range files {
		i := slices.IndexFunc(lost, func(l Lost) bool { return under(u.Path, l.Path) })
		switch {
		case i < 0 && !gone:
			written = append(written, u)
		case was[u.Path]: // and still is, for the same reason
		case gone:
			c.lost = append(c.lost, Lost{Path: u.Path, Why: spoilt(u) + "; it could not be fetched once more"})
		default:
			c.lost = append(c.lost, Lost{Path: u.Path, Unsound: lost[i].Unsound, Why: lost[i].Why})
		}
	}
	return written, nil
}

// pass is restic restoring once. lost is what it named as not restored, also if all of it came
// to nothing. Of each of those, emit hears once. fits says why there is not enough room for so
// many bytes.
func pass(ctx context.Context, repo *restic.Repo, snapshotID, target string, what restic.RestoreOptions,
	fits func(int64) error, emit func(restic.Event)) (sum *restic.RestoreSummary, lost []Lost, err error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var real []restic.ErrorEvent
	named := map[string]bool{}
	harmless := 0
	sum, err = repo.Restore(ctx, snapshotID, target, what, func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			if fits != nil {
				if why := fits(e.Bytes); why != nil {
					stop(why)
				}
			}
		case restic.ErrorEvent:
			full := restic.FullHere(e.Message)
			switch {
			case restic.IsMetadataError(e.Message):
				harmless++
			case named[e.Item]:
				return
			case full && !tooLarge(target):
				stop(noRoom(target, 0, 0)) // restic would go on to fetch all the others
			default:
				if full {
					e.Message = "a drive that is formatted as FAT32 takes no file of more than 4 GB"
					ev = e
				}
				named[e.Item] = true
				real = append(real, e)
			}
		}
		emit(ev)
	})
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	} else if lost, err = judge(target, sum != nil, real, harmless, err); err == nil {
		return cmp.Or(sum, &restic.RestoreSummary{}), lost, nil
	}
	lost = nil
	for _, e := range real {
		l, _ := lostOf(target, e)
		lost = append(lost, l)
	}
	return sum, lost, err
}

// judge says what became of a restore that exited with err: which files it did without, or
// why nothing is to be made of it.
//
// Only one that reached its summary finished; one that died on a fatal, a lost lock or a
// dropped connection has none. Of those, it did what could be done if restic named everything
// that went wrong. A non-zero exit with no error events at all is not explained, so it is not
// excused either. Nor is one where the storage as a whole failed, and not a file in it.
//
// The judgement is made from restic's per-item error events and nothing else. It used to fall
// back to looking for "failed to restore timestamp" anywhere in the error text — but restoring
// anything under C:\Users always produces that warning for the staging copy of C:\Users itself,
// so a restore that had also failed to write real files passed as a success, and ToOriginal
// then put the incomplete tree in place of the original.
func judge(target string, summary bool, real []restic.ErrorEvent, harmless int, err error) ([]Lost, error) {
	if err == nil {
		return nil, nil
	}
	var lost []Lost
	untold := false
	for _, e := range real {
		if e.Item == "" || restic.OutOfReach(e.Message) {
			if ofTarget(target, e.Message) {
				return nil, outOfReach(target)
			}
			return nil, fmt.Errorf("restore: %s: %w", e.Message, err)
		}
		l, there := lostOf(target, e)
		lost = append(lost, l)
		// A name that restic has no way to write out. What there is here of that file cannot be
		// told from the rest then, and must not end up among it.
		untold = untold || !there && strings.ContainsRune(l.Path, utf8.RuneError)
	}
	switch {
	case !summary && restic.Unsound(err.Error()):
		return nil, &LostError{[]Lost{{Path: "/", Unsound: true, Why: restic.Clean(err.Error())}}}
	case !summary, len(real)+harmless == 0:
		return nil, fmt.Errorf("restore: %w", err)
	case untold:
		return nil, &LostError{lost}
	}
	return lost, nil
}

// ofTarget reports whether a failure is of the folder that a restore goes to, and not of the
// storage. Windows has the same words for a server that is gone, whichever of them is on it.
func ofTarget(target, msg string) bool {
	plain := func(s string) string {
		return strings.NewReplacer(`\\?\unc\`, `\\`, `\\?\`, ``).Replace(strings.ToLower(s))
	}
	return !restic.OfStorage(msg) && strings.Contains(plain(msg), plain(target))
}

func outOfReach(target string) error {
	return GaveUp(driveOf(target) + " can no longer be reached, so this was given up. Restore once more when it is back.")
}

// inBackup is where something is in a snapshot that restic names.
func inBackup(item string) string { return cmp.Or(restic.SnapshotPath(item), "/") }

// lostOf is what an error of restic's says did not come back, and whether there is anything by
// that name in target.
func lostOf(target string, e restic.ErrorEvent) (Lost, bool) {
	l := Lost{Path: inBackup(e.Item), Unsound: restic.Unsound(e.Message), Why: e.Message}
	info, err := os.Lstat(inside(target, l.Path))
	l.Folder = err == nil && info.IsDir() || strings.Contains(e.Message, "<tree/")
	return l, err == nil
}

// inside is where a path of a snapshot is that was restored into target.
func inside(target, p string) string { return filepath.Join(target, filepath.FromSlash(p)) }

// noRoom is that a restore needs more than there is where it goes to, or, given no figures,
// that nothing was left there before it was through.
func noRoom(target string, need, free int64) error {
	where := driveOf(target)
	if need == 0 {
		return fullError{GaveUp(where + " is full, so this was given up. Make room there, or restore less at once.")}
	}
	return GaveUp(fmt.Sprintf("%s has %s free, and this needs %s, so it was given up. Make room there, or restore less at once.",
		where, restic.Size(free), restic.Size(need)))
}

// fullError is a restore that has filled up the drive.
type fullError struct{ GaveUp }

func (e fullError) Unwrap() error { return e.GaveUp }

// tooLarge reports whether a drive with room to spare has none for a file because of how large
// that is. Windows says that such a drive is full.
func tooLarge(target string) bool {
	return strings.HasPrefix(fileSystemOf(target), "FAT") && freeAt(target) >= 4<<30
}

// take has r say what came of a run of restic's that ended with err. There can be several to
// one restore.
//
// What is damaged in storage is that also if whoever restores it has cancelled it then. Of
// storage that went nothing can be said, and what is not there without a lock another PC may
// just have deleted.
func (r *Result) take(c *came, err error) {
	lost := c.lost
	if all, ok := errors.AsType[*LostError](err); ok {
		lost = all.Lost
		c.lost = lost // for spent, which hears of no error then
	}
	for i, l := range lost {
		lost[i].Moving = l.Unsound && c.unlocked && restic.NotThere(l.Why) // for leaveOut as well
		if l.Unsound && !lost[i].Moving && !errors.Is(err, ErrGone) {
			r.Unsound = append(r.Unsound, l)
		}
	}
	if err == nil {
		r.Doubt = cmp.Or(r.Doubt, c.doubt)
	}
}

// leaveOut takes what did not come back out of what was restored of items into staging, so that
// nothing of the sort ends up among anyone's files, and adds it to what r says is lost. It
// returns the items of which there is something to put in place. c and err are how restoring
// them ended.
//
// spare says of a file that none is needed: the one on disk is the same, or stays in any case.
func (r *Result) leaveOut(staging string, items []string, c *came, err error, spare func(Lost) bool) ([]string, error) {
	r.take(c, err)
	if all, ok := errors.AsType[*LostError](err); ok {
		for _, it := range items {
			r.Lost = append(r.Lost, Lost{Path: it, Unsound: all.Lost[0].Unsound, Moving: all.Lost[0].Moving, Why: all.Lost[0].Why})
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var whole []string
	for _, it := range items {
		at, out, other := stagedAt(staging, it), false, false
		for _, l := range c.lost {
			// Without the list of it, or of a folder further up, nothing in it can be found. What
			// there is of it came with an earlier restore, half a file maybe, and restic has not
			// looked at it. It stays as it is for storage that has the list.
			if l.Unsound && under(it, l.Path) && (l.Folder || l.Path != it) {
				if out = true; l.Path != it {
					l = Lost{Path: it, Unsound: true, Moving: l.Moving, Why: l.Why}
				}
				r.Lost = append(r.Lost, l)
				break
			}
		}
		if out {
			continue
		}
		for _, l := range c.lost {
			switch {
			case l.Folder && !l.Unsound:
				// What is in it came back all the same, or is lost by its own name.
			case l.twin: // what is there by that name came back, and is not this one
				if under(l.Path, it) {
					r.Lost = append(r.Lost, l)
				}
				other = other || l.Path == it
			case under(l.Path, it):
				needed := !spare(l)
				if err := remove(inside(staging, l.Path)); err != nil {
					return nil, fmt.Errorf("%s did not come back whole, and what there is of it cannot be deleted: %w", l.Name(), reason(err))
				}
				if out = true; needed {
					r.Lost = append(r.Lost, l)
				}
			}
		}
		if !other && (!out || holds(at)) {
			whole = append(whole, it)
		}
	}
	return whole, nil
}

// spent is how a restore ended, with err or without, for what is to become of what it fetched.
// Storage that turns out to be damaged ends one without an error, and with nothing of it whole.
// What had come before then is of use to the next that is asked for the same.
func (c *came) spent(whole []string, err error) error {
	if err == nil && len(whole) == 0 && slices.ContainsFunc(c.lost, func(l Lost) bool { return l.Unsound }) {
		return &LostError{c.lost}
	}
	return err
}

// holds reports whether there is any file at p, or in it. Neither it nor tally counts what is
// Spareshelf's own in a folder that a restore fetches into.
func holds(p string) bool {
	found := false
	_ = filepath.WalkDir(p, func(at string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !ours(p, at) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// tally is how many files there are at p, or in it, and how large they are together.
func tally(p string) (files, bytes int64) {
	_ = filepath.WalkDir(p, func(at string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || ours(p, at) {
			return nil
		}
		files++
		if info, err := d.Info(); err == nil {
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes
}

// under reports whether p is dir, or something in it.
func under(p, dir string) bool { return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/") }

// remove deletes what there is of something that did not come back whole. It goes on trying for
// a while if that is in use: antivirus looks at every new file. A folder without a list has
// something in it if that came with an earlier restore.
func remove(p string) error {
	if info, err := os.Lstat(p); err == nil && info.IsDir() {
		return RemoveStaging(p)
	}
	err := patiently(nil, func() error { return os.Remove(p) })
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
