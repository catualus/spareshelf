package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Look is what is where a draft leads.
type Look struct {
	// Repo is the storage as the settings would have it, without a name yet.
	Repo config.Repo
	// Found is FoundNothing where a new repository can be made, and FoundLocked
	// where one is already, which its own password opens.
	Found restic.Found
	// Unused is one that nothing was ever stored in: whoever made it got no further, and
	// may have no password of it either.
	Unused bool
	// Free and Total are the space where it is, zero when that is not known.
	Free, Total int64
	// Cautions are what to know before choosing it.
	Cautions []string
	// Terms is what somebody says there who gave this PC the place, or nil.
	Terms *Terms
}

// NobodysPassword is what a repository is looked at with before anyone has been
// asked for its password. restic wants one, and says whether there is a
// repository before it says that the password is wrong.
const NobodysPassword = "Spareshelf is only looking"

// Look finds out what is there, and leaves it as it is. bin is restic. A space that its owner has
// closed is an error, and then what comes with it has the Terms and nothing else.
func (d Draft) Look(ctx context.Context, bin string) (Look, error) {
	r, err := d.Repo()
	if err != nil {
		return Look{}, err
	}
	l := Look{Repo: r}
	repo := d.open(bin, r, NobodysPassword)
	switch l.Found, err = repo.Look(ctx); {
	case err != nil && strings.Contains(err.Error(), noConfigYet) && cutOff(ctx, repo, false):
		l.Found = restic.FoundNothing // and Make begins it anew
	case err != nil:
		return Look{}, d.explain(r, asked(ctx, repo, err))
	}
	if folder := r.Folder(); folder != "" {
		switch err := writable(folder); {
		case err != nil && l.Found != restic.FoundNothing:
			return Look{}, wrong("path", "%v %s", err, stillReadable(r))
		case err != nil:
			return Look{}, err
		}
		l.Free, l.Total = Space(folder)
		l.Cautions = cautions(folder)
	}
	f, err := filesOf(ctx, repo)
	if err == nil {
		defer f.Close()
		if l.Terms, err = readTerms(ctx, f); OwnDrive(r.Folder()) {
			l.Terms = nil
		}
	}
	if err != nil { // it is asked for once more before anything is made
		log.Printf("storage: whether %s is somebody else's could not be found out: %v", server(r), err)
	} else if l.Found != restic.FoundNothing {
		l.Unused = unused(ctx, f)
	}
	if l.Found == restic.FoundNothing && l.Terms != nil {
		if err := l.Terms.shut(); err != nil {
			return Look{Terms: l.Terms}, err
		}
	}
	return l, nil
}

// Inside is a repository that a password has opened: its ID, and the backups in it.
type Inside struct {
	ID     string
	Stored []restic.Snapshot
}

// Inside looks into what is where a draft leads, and leaves it as it is. It is nil where the
// password opens nothing.
func (d Draft) Inside(ctx context.Context, bin, password string) (*Inside, error) {
	r, err := d.Repo()
	if err != nil {
		return nil, err
	}
	repo := d.open(bin, r, password)
	found, id, err := repo.Identify(ctx)
	switch {
	case err != nil && strings.Contains(err.Error(), noConfigYet) && cutOff(ctx, repo, false):
		return nil, nil // nothing that any password opens
	case err != nil:
		return nil, d.explain(r, asked(ctx, repo, err))
	case found != restic.FoundOpen:
		return nil, nil
	}
	stored, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, d.explain(r, err)
	}
	return &Inside{ID: id, Stored: stored}, nil
}

// open is the repository of a draft, whose secrets are nowhere but in it.
func (d Draft) open(bin string, r config.Repo, password string) *restic.Repo {
	repo := &restic.Repo{
		Binary: bin, URL: r.URL, Backend: r.Backend, Options: r.Options,
		Connections: restic.DeltaConnections, Password: restic.StaticPassword(password),
	}
	if r.Account != "" {
		repo.Account = func() (restic.Account, error) { return d.Account(r), nil }
	}
	return repo
}

// Account is who the storage takes this PC for, with the secret of the draft. r
// is the repository made of it.
func (d Draft) Account(r config.Repo) restic.Account {
	if r.Account == "" {
		return restic.Account{}
	}
	return restic.Account{Name: r.Account, Secret: d.secret()}
}

// ErrTaken is Make where there are backups already, which another password opens.
var ErrTaken = wrong("", "There are backups there already. Check again, and open them with their password.")

var errGone = wrong("", "The backups that were there are gone. Check again.")

// UnfinishedError is Make that got as far as to begin a repository. There may be one by now,
// and the password that it was given is all that opens it.
type UnfinishedError struct{ Err error }

func (e *UnfinishedError) Error() string { return e.Err.Error() }
func (e *UnfinishedError) Unwrap() error { return e.Err }

// Make makes a new repository where a draft leads. It counts as made once it
// has been opened again with its password. Until then it is an UnfinishedError.
//
// given is what somebody said who gave this PC the place, or nil when nobody
// did, as far as anyone here knows.
func (d Draft) Make(ctx context.Context, bin, password string, given *Terms) (config.Repo, error) {
	r, err := d.Repo()
	if err != nil {
		return config.Repo{}, err
	}
	repo := d.open(bin, r, password)
	// Asked again, since the look may have been a while ago. restic would
	// refuse too, but in words for someone at a command line.
	found, err := repo.Look(ctx)
	if err != nil && cutOff(ctx, repo, true) {
		found, err = repo.Look(ctx)
	}
	switch {
	case err != nil:
		return config.Repo{}, d.explain(r, asked(ctx, repo, err))
	case found == restic.FoundLocked:
		return config.Repo{}, ErrTaken
	}
	r, terms, err := lent(ctx, r, repo, given)
	if err == nil {
		err = terms.shut()
	}
	if err != nil {
		return config.Repo{}, err
	}
	unfinished := func(err error) (config.Repo, error) { return config.Repo{}, &UnfinishedError{err} }
	if found == restic.FoundOpen { // made by a try that got this far and no further
		if r, err = d.identified(ctx, repo, r); err != nil {
			return unfinished(err)
		}
		return r, nil
	}
	if r.LentBy != "" && !madeUp.MatchString(password) {
		return config.Repo{}, wrong("password", "This storage belongs to %s, who could take as long as they like to guess "+
			"a password of your own. Use one that Spareshelf makes: “Make another” puts one here.", r.LentBy)
	}
	switch err := begin(ctx, repo, r.LentBy != ""); {
	case err == errNoConfig && r.LentBy != "":
		return config.Repo{}, errNoConfigLent
	case len(Problems(err)) > 0:
		return config.Repo{}, err
	case err != nil:
		return unfinished(d.explain(r, err))
	}
	switch found, err := repo.Look(ctx); {
	case err != nil:
		return unfinished(d.explain(r, err))
	case found != restic.FoundOpen:
		return unfinished(wrong("", "The storage took everything, but it does not give back what was written "+
			"(%s). Do not use it for backups.", found))
	}
	if r, err = d.identified(ctx, repo, r); err != nil {
		return unfinished(err)
	}
	return r, nil
}

// identified is r with its ID, which repo has just been opened to ask for.
func (d Draft) identified(ctx context.Context, repo *restic.Repo, r config.Repo) (config.Repo, error) {
	id, err := repo.ID(ctx)
	if err != nil {
		return config.Repo{}, d.explain(r, err)
	}
	r.ID = id
	return r, nil
}

// Join opens the repository that is where a draft leads, and makes sure that
// more can be stored in it. With it come the backups that are in there, which say
// what PCs made them.
func (d Draft) Join(ctx context.Context, bin, password string) (config.Repo, []restic.Snapshot, error) {
	fail := func(err error) (config.Repo, []restic.Snapshot, error) { return config.Repo{}, nil, err }
	r, err := d.Repo()
	if err != nil {
		return fail(err)
	}
	repo := d.open(bin, r, password)
	switch found, err := repo.Look(ctx); {
	case err != nil:
		return fail(d.explain(r, asked(ctx, repo, err)))
	case found == restic.FoundNothing:
		return fail(errGone)
	case found == restic.FoundLocked:
		return fail(wrong("password", "That password does not open the backups there."))
	}
	switch err := repo.TryWriting(ctx); {
	case err != nil && restic.OnlyReads(err.Error()):
		return fail(wrong("", "The password is right, but Spareshelf may only read there, and has to be able to write as well. %s",
			stillReadable(r)))
	case err != nil:
		return fail(wrong("", "The password is right, but nothing can be added to the backups there. %v", d.explain(r, err)))
	}
	// One that its owner has stopped is taken all the same: what is in it can be restored.
	if r, _, err = lent(ctx, r, repo, nil); err != nil {
		return fail(err)
	}
	if r, err = d.identified(ctx, repo, r); err != nil {
		return fail(err)
	}
	stored, err := repo.Snapshots(ctx)
	if err != nil {
		return fail(d.explain(r, err))
	}
	return r, stored, nil
}

// stillReadable is how to get at the backups in storage that this PC may not write to, such as
// a stick that is failing or a folder that is only shared for reading.
func stillReadable(r config.Repo) string {
	if folder := r.Folder(); folder != "" {
		return fmt.Sprintf("The backups in it are still good. To get at them, copy the folder %s with everything in it to "+
			"another drive, and add the copy here.", folder)
	}
	return "Whoever runs the storage can give this PC the right to. Without it, the last lines of the storage's recovery " +
		"sheet get the files back."
}

// OwnDrive reports whether a folder is on a drive of this PC. No part of one can be given away,
// see Draft.Try, so what an owner says there came along with a copy of their space: whoever saved
// their backups to a drive of their own was held to a limit there by somebody who cannot even
// see it. A letter that leads to the network is no longer one here, see folder. Tests have
// others: they put somebody else's space in a folder of this PC.
var OwnDrive = func(folder string) bool { return folder != "" && !strings.HasPrefix(folder, `\\`) }

// lent is r with whose storage it is and how much of it this PC may use, where it
// is somebody else's. repo is the same storage, and given what an invitation says.
//
// What its owner wrote down there goes before that: they may have changed it
// since. It also holds for someone who only typed in a login, off a recovery sheet
// or because an invitation seemed too much trouble.
//
// Storage counts as one's own from here on, or as somebody else's, and nobody asks
// again. So where it did not answer, nothing is added. Most storage is nobody
// else's, and any that answers in a way Spareshelf does not follow is still taken.
func lent(ctx context.Context, r config.Repo, repo *restic.Repo, given *Terms) (config.Repo, Terms, error) {
	if OwnDrive(r.Folder()) {
		return r, Terms{}, nil
	}
	said, err := termsOf(ctx, repo)
	if err != nil {
		said, err = termsOf(ctx, repo)
	}
	switch {
	case err != nil && silent(r, err):
		return r, Terms{}, wrong("", "The storage stopped answering before Spareshelf knew whether it belongs to somebody else. "+
			"Nothing was added. Try again in a minute.")
	case err != nil:
		log.Printf("storage: whether %s is somebody else's could not be found out: %v", server(r), err)
	case said != nil:
		given = said
	}
	if given == nil {
		return r, Terms{}, nil
	}
	r.LentBy, r.LimitBytes, r.LentID, r.Stopped = given.Owner, given.LimitBytes, given.ID, given.closed() != nil
	return r, *given, nil
}

// silent reports whether an error is storage that did not answer, or that was too
// busy to. ssh says that in many ways, and has other trouble as well.
func silent(r config.Repo, err error) bool {
	if config.BackendOf(r.URL) != "sftp" {
		return refusal(err) != nil
	}
	msg := strings.ToLower(err.Error())
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		restic.Unanswered(msg) || restic.Dropped(msg) || restic.EndedEarly(msg) || ended.MatchString(msg)
}

// ended is a connection of Spareshelf's own that was there and is over, where ssh has
// said nothing about it.
var ended = regexp.MustCompile(`the server ended the connection|^ssh: exit status 255`)

func termsOf(ctx context.Context, repo *restic.Repo) (*Terms, error) {
	f, err := filesOf(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readTerms(ctx, f)
}

// asked is err, or what ssh says itself where restic was gone each time before it had
// passed that on. Mostly it is a wrong password, and whoever typed that was sent to
// look at the port.
func asked(ctx context.Context, repo *restic.Repo, err error) error {
	if !restic.HungUp(err.Error()) {
		return err
	}
	f, why := filesOf(ctx, repo)
	if why != nil {
		return why
	}
	f.Close()
	return err
}

// explain says why the storage of a draft could not be used, to whoever has
// just typed it in. A scheduled backup that finds nobody there is told that the
// next one will try again; here it is the address that comes first.
func (d Draft) explain(r config.Repo, err error) error {
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, `"ssh": executable file not found`):
		return wrong("", noSSH)
	case r.Account != "" && strings.HasPrefix(r.URL, "sftp:") && asksNobody():
		return wrong("", oldSSH)
	case strings.Contains(low, "unprotected private key file"):
		return wrong("keyFile", "%s", restic.Explain(msg))
	case strings.Contains(low, "repository already contains"):
		return wrong("folder", "Something was begun in that folder before and never finished. Use another folder, "+
			"or delete that one first.")
	case restic.LetGo(msg) && d.Kind == KindHetzner:
		return wrong("", "The Storage Box takes this login and then hangs up. It does that while “External reachability” "+
			"is switched off for it, because then only Hetzner's own servers get in. Switch it on at Hetzner: a sub-account "+
			"has a switch of its own, and the main login's is in the box's settings. If it is on already, wait a minute "+
			"and try again.")
	case restic.LetGo(msg):
		return wrong("", "%s takes this login and then hangs up. The server's own log says why. Often it is the folder "+
			"that the login is locked into: that folder and all the ones above it have to belong to root, and nobody else "+
			"may be able to write there.", server(r))
	case restic.Dropped(msg):
		return wrong("", "The connection to %s broke off before Spareshelf was done. Try again in a minute.", server(r))
	case restic.HungUp(low), restic.EndedEarly(low) && !strings.Contains(low, "permission denied"):
		return wrong("", "%s hangs up before anyone can sign in. Check the port: something other than an SSH server may "+
			"be answering there. If it is right, wait a few minutes and try again.", server(r))
	case restic.Unanswered(msg) && d.Kind == KindHetzner:
		return wrong("", "There is no answer from the Storage Box. Check its user name, and that “External "+
			"reachability” is switched on in the box's settings at Hetzner. Without that, only Hetzner's own "+
			"servers get in.")
	case restic.Unanswered(msg):
		return wrong("", "There is no answer from %s. Check the address, and that this PC is online.", server(r))
	}
	return wrong("", "%s", restic.Explain(msg))
}

// server is the part of a repository's address that a person would check.
func server(r config.Repo) string {
	at := r.URL
	if _, rest, ok := strings.Cut(at, "://"); ok {
		at, _, _ = strings.Cut(rest, "/")
	}
	if _, host, ok := strings.Cut(at, "@"); ok {
		at = host
	}
	return at
}

// PasswordLetters has none in it that look alike on paper: no i, l or 1, and no
// o or 0.
const PasswordLetters = "abcdefghjkmnpqrstuvwxyz23456789"

// NewPassword is a password for a new repository, 118 bits of it.
func NewPassword() string { return MadeUp(6) }

// madeUp is one of those.
var madeUp = regexp.MustCompile(`^[` + PasswordLetters + `]{4}(-[` + PasswordLetters + `]{4}){5}$`)

// MadeUp is so many groups of four letters, not quite five bits to each, that
// can be read out or copied from a page.
func MadeUp(groups int) string {
	const each = 4
	// The highest numbers are thrown back, or the first letters would come up
	// more often than the rest.
	const fair = 256 - 256%len(PasswordLetters)
	var b strings.Builder
	var one [1]byte
	for n := 0; n < groups*each; {
		rand.Read(one[:]) // never fails: the program stops instead
		if int(one[0]) >= fair {
			continue
		}
		if n > 0 && n%each == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(PasswordLetters[int(one[0])%len(PasswordLetters)])
		n++
	}
	return b.String()
}
