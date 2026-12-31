package storage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
)

// Given is a space that somebody was given, as its owner knows it: where it is, what
// opens it, and what they last said of it.
type Given struct {
	URL string
	// Login is what the other one signs in with. The owner gets there with the same one:
	// their own may not see that folder at all, and what this one opens is all there is to
	// tell of. It is empty for a shared folder, which Windows opens.
	Login Draft
	Terms Terms
	// Mark is what told the backups in it from any others when it was last looked at.
	Mark string
	// Ending is that its owner is taking it back, and Cleared that something in it has been
	// deleted for that. What is left by then may be nothing that says whose it was.
	Ending, Cleared bool
}

// Use is what somebody has made of a space, as far as anyone without their password can
// tell.
type Use struct {
	// Held is how much is stored in it, in Files files, and Part that there is more: in a
	// folder that this login is not let into, or because there is no end to it.
	Held  int64 `json:"held"`
	Files int   `json:"files"`
	Part  bool  `json:"part"`
	// Beside is how much the same login has stored somewhere else, where no limit of
	// Spareshelf's holds, and AtLeast that there is more, and it was not counted to the end.
	Beside  int64 `json:"beside"`
	AtLeast bool  `json:"atLeast"`
	// Binned is how much of what was deleted is in a recycle bin there all the same, and
	// BinnedMore that there is more of that. Neither Held nor Beside has it: their Spareshelf
	// takes it for gone.
	Binned     int64 `json:"binned"`
	BinnedMore bool  `json:"binnedMore"`
	// BinnedIn is how much of Binned lies in the space itself, and goes with it.
	BinnedIn int64 `json:"binnedIn"`
	// MovedIn is that their Spareshelf is set up there. Backups is how many there are, and
	// Newest when the last of them was made.
	MovedIn bool      `json:"movedIn"`
	Backups int       `json:"backups"`
	Newest  time.Time `json:"newest,omitzero"`
	// Says is what the note in it says, or nil without one that makes sense, and Mark what
	// tells the backups there from any others.
	Says *Terms `json:"says,omitempty"`
	Mark string `json:"mark,omitempty"`
	// Gone is that not even the folder is there.
	Gone bool `json:"gone"`
	// Theirs is that this is the space that was given, and nothing else that has come to
	// be in its place. Without that, nothing there is touched.
	Theirs bool `json:"theirs"`
	// foreign is that something in it is no part of any backups, and setting how many of Files
	// go by a name that a login has something under from the start, which says nothing about
	// whose place it is.
	foreign bool
	setting int
}

// Empty reports whether there is nothing in it, which is only known of all of it.
func (u Use) Empty() bool { return u.Files == 0 && !u.Part }

// Look finds out what is in a space. It changes nothing.
func (g Given) Look(ctx context.Context) (Use, error) {
	at, err := g.open(ctx)
	if err != nil {
		return Use{}, err
	}
	defer at.Close()
	u, err := at.look(ctx)
	if err != nil || u.Gone {
		return u, err
	}
	err = at.around(ctx, &u)
	return u, err
}

// spot is a space with its folder open.
type spot struct {
	remote.Folder
	of Given
	// missing asks whether the folder is there at all. Storage without folders has none.
	missing func(context.Context) (bool, error)
	// way is where the space is from the top of what the login opens, "" where it is not in
	// there, and in opens a folder by its path from that top. in is nil where the space is all
	// there is, and where there is no end to what is beside it.
	way string
	in  func(at string) remote.Folder
	// older says whether the storage keeps older versions of what was deleted, nil where it
	// has no such thing.
	older func(context.Context) (bool, error)
	why   func(error) error // an error in words for its owner
}

func (g Given) open(ctx context.Context) (*spot, error) {
	if folder := (config.Repo{URL: g.URL}).Folder(); folder != "" {
		return g.openShared(folder)
	}
	d := g.Login
	d.Passed = true
	r, err := d.Repo()
	if err != nil {
		return nil, err
	}
	if r.URL != g.URL {
		return nil, wrong("", "That login leads to another place than this space.")
	}
	why := func(err error) error {
		if err == nil || ctx.Err() != nil {
			return err
		}
		if restic.Refused(err.Error()) {
			return wrong("secret", "The storage does not take this login any more. If its password was changed there, type the "+
				"new one here. If you deleted the login, take this space off the list.")
		}
		return d.explain(r, err)
	}
	repo := d.open("", r, NobodysPassword)
	if config.BackendOf(r.URL) == "s3" {
		at, err := s3To(repo)
		if err != nil {
			return nil, err
		}
		return &spot{Folder: at.In(at.bucket, at.dir), of: g, why: why,
			missing: func(context.Context) (bool, error) { return false, nil },
			way:     at.dir,
			in:      func(dir string) remote.Folder { return at.In(at.bucket, dir) },
			older: func(ctx context.Context) (bool, error) {
				names, err := at.Older(ctx, at.bucket, at.dir)
				return slices.ContainsFunc(names, func(n string) bool { return n != path.Join(at.dir, TermsFile) }), err
			},
		}, nil
	}

	at, err := sshTo(repo)
	if err != nil {
		return nil, err
	}
	files, err := at.Files(ctx)
	if err != nil {
		return nil, why(err)
	}
	start, err := files.Start(ctx)
	if err != nil {
		files.Close()
		return nil, why(err)
	}
	dir := at.dir
	if !path.IsAbs(dir) {
		dir = path.Join(start, dir)
	}
	s := &spot{Folder: files.In(dir), of: g, why: why,
		missing: func(ctx context.Context) (bool, error) {
			_, err := files.Stat(ctx, dir)
			if errors.Is(err, fs.ErrNotExist) {
				return true, nil
			}
			return false, refusal(err)
		},
	}
	if dir != start {
		// All that is in the folder they begin in, wherever theirs is. What is above it is
		// the server's.
		s.in = func(at string) remote.Folder { return files.In(path.Join(start, at)) }
		if top := strings.TrimSuffix(start, "/") + "/"; strings.HasPrefix(dir, top) {
			s.way = dir[len(top):]
		}
	}
	return s, nil
}

// openShared is open for a folder that Windows reaches. Spareshelf has the rights of its
// owner there and not those of whoever it was given to, so nothing that they put in it may
// lead it out.
func (g Given) openShared(folder string) (*spot, error) {
	if err := reach(folder); err != nil {
		return nil, err
	}
	f, err := remote.Within(folder)
	gone := errors.Is(err, fs.ErrNotExist)
	if err != nil && !gone {
		return nil, wrong("", "%s could not be opened: %s.", folder, plainly(err))
	}
	if gone {
		f = remote.Here(folder)
	}
	s := &spot{Folder: f, of: g,
		missing: func(context.Context) (bool, error) { return gone, nil },
		why: func(err error) error {
			if err == nil || len(Problems(err)) > 0 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if restic.Unanswered(err.Error()) {
				return wrong("", "%s", restic.Explain(err.Error()))
			}
			return wrong("", "%s: %s.", folder, plainly(err))
		},
	}
	// A whole drive is not a folder that somebody was let into.
	if top := filepath.VolumeName(folder); strings.HasPrefix(top, `\\`) {
		s.way = filepath.ToSlash(strings.Trim(folder[len(top):], `\`))
		s.in = func(at string) remote.Folder { return remote.Here(filepath.Join(top, filepath.FromSlash(at))) }
	}
	return s, nil
}

// byItself reports whether a folder has something of that name without anybody's doing: the
// settings that every login begins with, or what storage makes there itself.
func byItself(name string) bool {
	return name == ".ssh" || slices.Contains(settingsOfALogin, name) || ofStorage(name)
}

// ofStorage reports whether a folder of that name is one that storage makes among everybody's
// own, for what was deleted, small pictures and older states. Of those each one is as large as
// all there is.
func ofStorage(name string) bool {
	return isBin(name) || slices.ContainsFunc(kept, func(k string) bool { return strings.EqualFold(k, name) }) ||
		slices.ContainsFunc(snapshots, func(s string) bool { return strings.HasPrefix(s+"/", name+"/") })
}

// ofALogin reports whether a file is one that a login has from the start, by its path from
// where that begins. They are small. Whatever else goes by such a name was put there.
func ofALogin(name string, size int64) bool {
	in, ssh := strings.CutPrefix(name, ".ssh/")
	return size < 1<<20 && (ssh && slices.Contains(signInFiles, in) || slices.Contains(settingsOfALogin, name))
}

// besides goes through a folder and leaves one in it out, way, by its path from there. What
// is there by itself is nobody's. more is told when there is no getting to the end of it. bins
// are the recycle bins there, which it leaves alone.
func besides(ctx context.Context, way string, in func(at string) remote.Folder, count func(size int64), more func()) (bins []remote.Folder, err error) {
	at := ""
	for next := range strings.SplitSeq(way, "/") {
		all, err := in(at).List(ctx, "")
		if err := refusal(err); err != nil {
			return bins, err
		}
		for _, e := range all {
			switch {
			case e.Name == next:
			case e.Dir && isBin(e.Name):
				bins = append(bins, in(path.Join(at, e.Name)))
			case e.Dir && ofStorage(e.Name):
			case e.Dir:
				// What cannot be looked into is not theirs either.
				err := in(path.Join(at, e.Name)).Count(ctx, func(name string, f remote.Entry) {
					if !ofALogin(e.Name+"/"+name, f.Size) {
						count(f.Size)
					}
				}, func(name string) {
					if name == "" {
						more()
					}
				})
				if err := refusal(err); err != nil {
					return bins, err
				}
			case !ofALogin(e.Name, e.Size):
				count(e.Size)
			}
			if ctx.Err() != nil {
				return bins, context.Cause(ctx)
			}
		}
		at = path.Join(at, next)
	}
	return bins, nil
}

// onTheWay opens the folders that one is in, from the top on, and that one last. way is its
// path from there.
func onTheWay(way string, in func(at string) remote.Folder) []remote.Folder {
	all, at := []remote.Folder{in("")}, ""
	for next := range strings.SplitSeq(way, "/") {
		if next != "" {
			at = path.Join(at, next)
			all = append(all, in(at))
		}
	}
	return all
}

// inBin reports whether a file that is meant is in a recycle bin of one of some folders. What
// is shared has a bin at its top as a rule, for all that is below it. shut is that there is one
// which this login does not open.
func inBin(ctx context.Context, folders []remote.Folder, meant func(name string) bool) (found, shut bool, err error) {
	for _, f := range folders {
		all, err := f.List(ctx, "")
		if err := refusal(err); err != nil {
			return false, shut, err
		}
		for _, e := range all {
			if !e.Dir || !isBin(e.Name) {
				continue
			}
			if _, err := f.List(ctx, e.Name); err != nil {
				if err := refusal(err); err != nil {
					return false, shut, err
				}
				shut = true
			} else if found, err := has(ctx, f, e.Name, meant); found || err != nil && !errors.Is(err, errTooMany) {
				return found, shut, err
			}
		}
	}
	return false, shut, nil
}

// mostBeside is how many files beside a space are counted. It is enough to say that
// something is there. Whoever gave away a folder in the middle of their own would
// otherwise have all of that gone through, every day.
//
// Replaceable, so that a test need not make that many.
var mostBeside = 20_000

// lookFor is how long the files in a space are counted, and those beside it for half of
// that. There can be a million of them, or a server that takes a second for each folder, and
// what was found by then is more than nothing.
//
// Replaceable, so that a test need not wait for it.
var lookFor = 80 * time.Second

var errEnough = errors.New("there is more than that")

// around adds to what is in the space what there is beside it, and what is in the recycle
// bins there. Those can have all in them that was ever deleted, so they come last.
func (s *spot) around(ctx context.Context, u *Use) error {
	if s.in == nil {
		return nil
	}
	limited, done := context.WithTimeoutCause(ctx, lookFor/2, errEnough)
	defer done()
	within, stop := context.WithCancelCause(limited)
	defer stop(nil)
	files := 0
	bins, err := besides(within, s.way, s.in, func(n int64) {
		if files++; files > mostBeside {
			stop(errEnough)
			return
		}
		u.Beside = remote.Plus(u.Beside, n)
	}, func() { u.AtLeast = true })
	if err != nil && ctx.Err() == nil && context.Cause(within) == errEnough {
		u.AtLeast, err = true, nil
	}
	for _, bin := range bins {
		if err != nil {
			break
		}
		err = refusal(bin.Count(limited, func(_ string, e remote.Entry) { u.Binned = remote.Plus(u.Binned, e.Size) }, func(name string) {
			u.BinnedMore = u.BinnedMore || name == ""
		}))
		if err != nil && ctx.Err() == nil && context.Cause(limited) == errEnough {
			u.BinnedMore, err = true, nil
		}
	}
	return s.why(err)
}

// look goes through the space itself. Whoever has it can do there as they like, so nothing
// that they leave in it may keep the rest from being found, or taken back.
func (s *spot) look(ctx context.Context) (u Use, err error) {
	if u.Gone, err = s.missing(ctx); u.Gone || err != nil {
		u.Theirs = true // whatever it was, there is nothing of anybody else's in it
		return u, s.why(err)
	}
	if u.Says, err = readTerms(ctx, s); err != nil {
		return u, s.why(err)
	}
	sees := func(top string) {
		u.foreign = u.foreign || top != "" && top != TermsFile && !byItself(top) && !slices.Contains(ofBackups, top)
	}
	within, done := context.WithTimeoutCause(ctx, lookFor, errEnough)
	defer done()
	cut := false // whether it ended before all of it was seen
	err = s.Count(within, func(name string, e remote.Entry) {
		top, _, deeper := strings.Cut(name, "/")
		sees(top)
		switch {
		case deeper && isBin(top):
			u.Binned, u.BinnedIn = remote.Plus(u.Binned, e.Size), remote.Plus(u.BinnedIn, e.Size)
			return
		case name == TermsFile, deeper && ofStorage(top), ofALogin(name, e.Size):
			return // and that is nobody's
		case byItself(top):
			u.setting++
		case name == "config":
			u.MovedIn = e.Size > 0
		case path.Dir(name) == "snapshots" && !strings.Contains(e.Name, "-"): // one half sent has a longer name
			u.Backups++
			if e.Changed.After(u.Newest) {
				u.Newest = e.Changed
			}
		}
		u.Files++
		u.Held = remote.Plus(u.Held, e.Size)
	}, func(name string) {
		top, _, _ := strings.Cut(name, "/")
		sees(top)
		cut = cut || name == ""
		u.Part = u.Part || name == "" || !byItself(top)
	})
	if err != nil && ctx.Err() == nil && context.Cause(within) == errEnough {
		cut, u.Part, err = true, true, nil
	}
	if err == nil && cut {
		u.BinnedMore = u.Binned > 0
		// What is at the top decides what can be done about it, and may be what was not reached.
		top, lerr := s.List(ctx, "")
		for _, e := range top {
			sees(e.Name)
			if e.Name == "config" && !e.Dir {
				u.MovedIn = e.Size > 0
			}
		}
		err = refusal(lerr)
	}
	if err == nil && u.MovedIn {
		u.Mark, err = s.mark(ctx)
	}
	u.Theirs = s.of.is(u)
	return u, s.why(err)
}

// mark tells a repository from every other one, by the file that is made with it and never
// changes. What is in that file only its password opens. One that is too large for that is
// none of restic's, and tells nothing.
func (s *spot) mark(ctx context.Context) (string, error) {
	data, err := s.Read(ctx, "config", 64<<10)
	switch {
	case errors.Is(err, remote.ErrTooLarge):
		return "", nil
	case err != nil:
		return "", refusal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16]), nil
}

// is reports whether what was found in the place of a space is still that space. A login
// can be deleted and made again, and a folder used for something else.
func (g Given) is(u Use) bool {
	switch says := u.Says; {
	case says != nil && says.ID != "" && says.ID == g.Terms.ID:
		return true
	case u.Mark != "" && u.Mark == g.Mark: // somebody has changed the note, and the backups are the same
		return true
	case says != nil && says.ID == "" && (g.Terms.ID == "" || g.Ending): // from before a space had one
		return says.Owner == g.Terms.Owner && says.LimitBytes == g.Terms.LimitBytes
	case says == nil && !u.MovedIn:
		// The note may not have fitted in when that began, on storage that was full. What it
		// leaves then is a part of the backups. Anything else can have been put there since.
		return u.Files == u.setting && !u.Part || g.Cleared && !u.foreign
	}
	return false
}

// ofBackups is all that restic has at the top of a repository.
var ofBackups = []string{"config", "data", "index", "keys", "locks", "snapshots"}

// ErrOther is a space with something else in its place.
var ErrOther = wrong("", "What is there now is not what you gave them. Spareshelf leaves it as it is.")

var (
	errGoneSpace = wrong("", "The folder of this space is gone. If you deleted it, take the space off the list.")
	// The same login is on another PC of theirs, or they had it from a copy of their settings.
	errBackElsewhere = wrong("", "The space says that it was taken back already, which was not done from here. Take it back once "+
		"more to delete what is left, or take it off the list.")
)

// Say has a space say what its owner says of it now: another size, or that nothing more
// may be stored. It returns what was written, and it holds from their next backup on.
func (g Given) Say(ctx context.Context, t Terms) (Terms, error) {
	if err := t.check(); err != nil {
		return t, err
	}
	t.Version = termsVersion
	at, err := g.open(ctx)
	if err != nil {
		return t, err
	}
	defer at.Close()
	says, err := at.sure(ctx)
	if err != nil {
		return t, err
	}
	if t.ID == "" {
		t.ID = newID()
	}
	if says != nil && *says == t {
		return t, nil // where there is no room left, it would not take another one
	}
	return t, at.why(at.say(ctx, t))
}

// Shut has a space say that nothing more may be stored in it, because it is about to be
// taken back. That can have to wait for hours, and what is deleted then should be what its
// owner saw, and not a day's backup more.
//
// Storage that is full takes no other note, and neither does a folder that is gone. That is
// no reason not to go on. What is returned are the terms as they are from then on.
func (g Given) Shut(ctx context.Context) (Terms, error) {
	at, err := g.open(ctx)
	if err != nil {
		return g.Terms, err
	}
	defer at.Close()
	says, err := at.sure(ctx)
	switch {
	case err == errGoneSpace, err == errBackElsewhere:
		return g.Terms, nil
	case err != nil:
		return g.Terms, err
	case says != nil && says.ID == g.Terms.ID && (says.Stopped || says.TakenBack):
		return g.Terms, nil
	}
	t := g.Terms
	t.Version, t.ID, t.Stopped = termsVersion, cmp.Or(t.ID, newID()), true
	if err := at.say(ctx, t); err == nil {
		return t, nil
	} else if refusal(err) != nil && len(Problems(err)) == 0 {
		return g.Terms, at.why(err) // it does not answer
	}
	return g.Terms, nil
}

// sure is what the note in a space says, once it is sure that this is still the space that
// was given. Mostly the note settles that, and then nobody waits for every file to be counted.
func (s *spot) sure(ctx context.Context) (*Terms, error) {
	says, err := readTerms(ctx, s)
	if err != nil {
		return nil, s.why(err)
	}
	if says == nil || says.ID == "" || says.ID != s.of.Terms.ID {
		switch u, err := s.look(ctx); {
		case err != nil:
			return nil, err
		case u.Gone:
			return nil, errGoneSpace
		case !u.Theirs:
			return nil, ErrOther
		}
	}
	if says != nil && says.TakenBack && !s.of.Ending {
		return nil, errBackElsewhere
	}
	return says, nil
}

// say writes the note and reads it back.
func (s *spot) say(ctx context.Context, t Terms) error {
	if err := t.write(ctx, s); err != nil {
		return err
	}
	switch said, err := readTerms(ctx, s); {
	case err != nil:
		return err
	case said == nil || *said != t:
		return wrong("", "The storage took the change, but it still says what it said before. Try again in a minute.")
	}
	return nil
}

// Taken is what came of taking a space back.
type Taken struct {
	// Files and Bytes are what was deleted, and Touched that something was, or may have been:
	// the line can drop between a deletion and the answer to it.
	Files   int
	Bytes   int64
	Touched bool
	// Rest is that there is something in it all the same, which came in at the very end, and
	// Left how much.
	Rest bool
	Left int64
	// Older is that the storage keeps older versions, and with them all that was deleted, and
	// Binned that deleted files are in a recycle bin there.
	Older, Binned bool
}

// Taking is who is told of it while a space is taken back.
type Taking struct {
	// Found is told what there is before anything is changed, and what the note will say, and
	// Deleting comes right before the first thing is deleted. An error of theirs ends it there.
	Found    func(Use, Terms) error
	Deleting func() error
	// Gone is told of each file.
	Gone func(size int64)
	// Waits is told when it waits for a backup of theirs to stop, which takes minutes in which
	// nothing else happens.
	Waits func()
}

// theyStop is how long their Spareshelf takes to find out that a space was taken back, and
// to stop what it is storing there.
//
// Replaceable, so that a test need not wait for it.
var theyStop = restic.LentAgain + 30*time.Second

// errStillStoring is for what comes back, or will not go, when their Spareshelf has had the
// time to stop. Another program stores it, or a Spareshelf from before it looked at the note.
// And some storage keeps a file that was on its way for as long as it takes the connection
// for open, which can be long after that was lost.
var errStillStoring = wrong("", "Something is still being stored there, or the storage has not noticed yet that it ended. "+
	"If this happens again in an hour, ask them what it is.")

// TakeBack deletes everything in a space but for the note, which says from then on that
// it was taken back. After an error it can be done again, and goes on, with the terms of
// that note and with Ending set, and Cleared where anything was touched.
func (g Given) TakeBack(ctx context.Context, tell Taking) (t Taken, err error) {
	at, err := g.open(ctx)
	if err != nil {
		return t, err
	}
	defer at.Close()
	note := Terms{Version: termsVersion, ID: g.Terms.ID, Owner: g.Terms.Owner, LimitBytes: g.Terms.LimitBytes, TakenBack: true}
	if note.ID == "" {
		note.ID = newID()
	}
	u, err := at.look(ctx)
	if err == nil && !u.Theirs {
		err = ErrOther
	}
	if err == nil {
		err = tell.Found(u, note)
	}
	if err != nil || u.Gone {
		return t, err
	}
	gone := func(size int64) {
		t.Files++
		t.Bytes = remote.Plus(t.Bytes, size)
		t.Touched = true
		tell.Gone(size)
	}
	// stays is why something would not go, and err why it ends there.
	empty := func() (stays, err error) {
		err = at.Clear(ctx, TermsFile, gone)
		if _, stuck := errors.AsType[remote.Stuck](err); stuck {
			return err, nil
		}
		t.Touched = t.Touched || err != nil
		return nil, at.why(err)
	}

	// Their Spareshelf finds this and says so. On storage that is full it may only fit once
	// something is deleted.
	said, since := at.say(ctx, note), time.Now()
	if refusal(said) != nil && len(Problems(said)) == 0 {
		return t, at.why(said) // it does not answer, and nothing was deleted
	}
	storing, err := at.storing(ctx)
	if err != nil {
		return t, at.why(err)
	}
	if err := tell.Deleting(); err != nil {
		return t, err
	}
	// These two first. Without them nothing can be stored there any more, and what a
	// backup that is on its way still sends is of no use to anyone.
	if err := at.lockOut(ctx, gone, func() { t.Touched = true }); err != nil {
		return t, at.why(err)
	}
	stays, err := empty()
	if err == nil && !storing {
		storing, err = at.sending(ctx, stays)
	}
	if err != nil {
		return t, err
	}
	if said != nil {
		said, since = at.say(ctx, note), time.Now()
	}
	// That backup goes on, into a folder that is emptied under it, until their Spareshelf looks
	// at the note. And on some storage a file that is on its way cannot be deleted before that.
	long := func() time.Duration { return time.Until(since.Add(theyStop)) }
	if storing && said == nil && long() > 0 {
		tell.Waits()
		select {
		case <-time.After(long()):
		case <-ctx.Done():
			return t, context.Cause(ctx)
		}
	}
	stays, err = empty() // once more, for what was sent in the meantime
	if err != nil {
		return t, err
	}
	left, err := at.look(ctx)
	switch {
	case err != nil:
		return t, err
	case left.Empty(): // what stays is there by itself
	case stays != nil:
		if still, err := at.sending(ctx, stays); err != nil || !still {
			return t, cmp.Or(err, at.why(stays))
		}
		return t, errStillStoring
	default:
		t.Rest, t.Left = true, left.Held
	}
	if at.older != nil {
		t.Older, err = at.older(ctx)
	} else {
		in := []remote.Folder{at}
		if at.in != nil {
			in = append(in, onTheWay(at.way, at.in)...)
		}
		t.Binned, _, err = inBin(ctx, in, somebodys)
	}
	return t, at.why(err)
}

// sending reports whether what would not go is something that is being stored: there is
// more of it all the time, or a file that has not the name yet which restic gives it once
// all of it has arrived.
func (s *spot) sending(ctx context.Context, stays error) (on bool, err error) {
	if stays == nil || errors.Is(stays, remote.ErrFilling) {
		return stays != nil, nil
	}
	err = s.Count(ctx, func(name string, _ remote.Entry) { on = on || halfSent.MatchString(name) }, func(string) {})
	return on, s.why(err)
}

// storing reports whether their restic is at something there right now. For as long as it
// is, it writes its lock anew every five minutes. The note was written a moment ago, and so
// it has the time that it is by the clock over there.
func (s *spot) storing(ctx context.Context) (bool, error) {
	top, err := s.List(ctx, "")
	if err := refusal(err); err != nil {
		return false, err
	}
	locks, err := s.List(ctx, "locks")
	if err := refusal(err); err != nil {
		return false, err
	}
	now := time.Now()
	for _, e := range top {
		if e.Name == TermsFile && !e.Changed.IsZero() {
			now = e.Changed
		}
	}
	return slices.ContainsFunc(locks, func(l remote.Entry) bool { return !l.Dir && now.Sub(l.Changed) < 6*time.Minute }), nil
}

// lockOut deletes what every backup needs. Where the storage will not let go of it, Clear
// says so. unsure is told of a deletion that got no answer.
func (s *spot) lockOut(ctx context.Context, gone func(size int64), unsure func()) error {
	top, err := s.List(ctx, "")
	if err := refusal(err); err != nil {
		return err
	}
	keys, err := s.List(ctx, "keys")
	if err := refusal(err); err != nil {
		return err
	}
	remove := func(name string, size int64) error {
		err := s.Remove(ctx, name)
		if err == nil {
			gone(size)
		}
		if err = refusal(err); err != nil {
			unsure()
		}
		return err
	}
	for _, e := range top {
		if e.Name == "config" && !e.Dir {
			if err := remove("config", e.Size); err != nil {
				return err
			}
		}
	}
	for _, e := range keys {
		if !e.Dir && !strings.ContainsAny(e.Name, `/\`) {
			if err := remove("keys/"+e.Name, e.Size); err != nil {
				return err
			}
		}
	}
	return nil
}

// LoginFor is the login of a space as far as its address tells it, which is all but the
// secret, and on S3 the key's ID.
func LoginFor(address string) (Draft, error) {
	d := Draft{Passed: true}
	switch config.BackendOf(address) {
	case "sftp":
		u, err := url.Parse(address)
		if err != nil || u.Host == "" {
			return d, fmt.Errorf("the address %s cannot be read", address)
		}
		d.Kind, d.Host, d.Port, d.User = KindSFTP, u.Hostname(), u.Port(), u.User.Username()
		d.Folder = strings.TrimPrefix(u.Path, "/")
		if strings.HasSuffix(d.Host, boxHost) && d.Port == "22" && d.User+boxHost == d.Host {
			d.Kind, d.Host, d.Port = KindHetzner, "", ""
		}
	case "s3":
		at, _ := s3To(&restic.Repo{URL: address}) // which only misses the key
		if at.bucket == "" {
			return d, fmt.Errorf("the address %s cannot be read", address)
		}
		d.Kind, d.Endpoint, d.Bucket, d.Folder = KindS3, at.Endpoint, at.bucket, at.dir
	default:
		return d, fmt.Errorf("there is no login to %s", address)
	}
	return d, nil
}
