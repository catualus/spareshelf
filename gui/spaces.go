package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/invite"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// A part of one's own storage for somebody else, and a part of somebody else's
// for this PC. What it is for, and what can go wrong with it, is in
// docs/space-for-others.md.

// tryTimeout is for signing in as somebody else and looking around, over as many
// connections as there are things to find out.
const tryTimeout = 3 * time.Minute

// desk has what the two pages are in the middle of. Each of these has a password
// in it, or what one opens, so the page is told what it shows and no more.
var desk struct {
	sync.Mutex
	passed *Gift       // the last login that was tried and is good
	letter *sealed     // the invitation made of it, to be saved
	opened *openedFile // the last invitation that was opened here
}

type sealed struct {
	name string
	data []byte
	url  string // of the space that it opens
}

type openedFile struct {
	id string
	invite.Invitation
}

// ------------------------------------------------------------------ giving

// SpaceStart is what the page for giving away a part of a storage begins with.
type SpaceStart struct {
	storage.Near
	// From is what the owner called themselves the last time.
	From string `json:"from"`
	// Given is what others have of it already, and FreeBytes and TotalBytes the
	// room there as Home last saw it, zero where that is not known.
	Given      []config.Space `json:"given"`
	FreeBytes  int64          `json:"freeBytes"`
	TotalBytes int64          `json:"totalBytes"`
	Error      string         `json:"error,omitempty"`
}

// SpaceFor is what there is to know before somebody gets a part of a storage.
func (a *App) SpaceFor(ctx context.Context, name string) SpaceStart {
	cfg, err := a.cfg()
	if err != nil {
		return SpaceStart{Error: err.Error()}
	}
	r, ok := cfg.Repo(name)
	switch {
	case !ok:
		return SpaceStart{Error: storageGone(name).Error()}
	case r.LentBy != "":
		return SpaceStart{Error: fmt.Sprintf("That storage belongs to %s. Only they can give a part of it away.", r.LentBy)}
	}
	out := SpaceStart{Near: storage.NearTo(ctx, r), Given: cfg.Given(name)}
	if n := len(cfg.Spaces); n > 0 {
		out.From = cfg.Spaces[n-1].From
	}
	out.FreeBytes, out.TotalBytes = roomOn(r)
	return out
}

// roomOn is how much room there is where a storage is, as Home last saw it. What
// a plan is said to hold does not count: how much else is there nobody knows.
func roomOn(r config.Repo) (free, total int64) {
	d := dashboardCache.peek()
	if r.Host != "" && r.Host == d.Host.Host {
		return d.Host.FreeBytes, d.Host.TotalBytes
	}
	for _, u := range d.Repos {
		if u.Name == r.Name {
			return u.FreeBytes, u.TotalBytes
		}
	}
	return 0, 0
}

// Gift is a part of a storage that somebody else is to have, as its owner
// describes it.
type Gift struct {
	// Storage is the storage it is a part of, by its name here.
	Storage string `json:"storage"`
	// To is who it is for, and From what the owner is called in it.
	To         string `json:"to"`
	From       string `json:"from"`
	LimitBytes int64  `json:"limitBytes"`
	// Login is what they will sign in with.
	Login storage.Draft `json:"login"`
}

// settled is a gift the way it is kept, and the terms that go with it.
func (g Gift) settled() (Gift, storage.Terms, error) {
	g.To, g.From = strings.Join(strings.Fields(g.To), " "), strings.Join(strings.Fields(g.From), " ")
	var bad []error
	if !storage.ShownName(g.To) {
		bad = append(bad, &storage.Problem{Field: "to", Msg: "Type who it is for. Up to 60 characters."})
	}
	terms, err := storage.NewTerms(g.From, g.LimitBytes)
	return g, terms, errors.Join(append(bad, err)...)
}

// nameless is what there was to test of a gift. A name that was misspelt is no
// reason to do that again.
func (g Gift) nameless() Gift {
	g.To, g.From = "", ""
	return g
}

// again is a gift that says nothing of a folder, of a place that was given away when Spareshelf was
// called FileSync. It is the same place still, and not a new one beside it.
func (g Gift) again(cfg *config.Config) Gift {
	was, ok := g.Login.Before()
	if !ok {
		return g
	}
	given := func(d storage.Draft) bool {
		r, err := d.Repo()
		return err == nil && slices.ContainsFunc(cfg.Spaces, func(s config.Space) bool { return s.URL == r.URL })
	}
	if given(was) && !given(g.Login) {
		g.Login = was
	}
	return g
}

// SpaceTrial is what came of trying a login that is meant for somebody else.
type SpaceTrial struct {
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// Where is the place they would get, Passed whether it can be given to them,
	// and Findings what there is to know or to change.
	Where    string            `json:"where"`
	Passed   bool              `json:"passed"`
	Findings []storage.Finding `json:"findings"`
}

// TrySpace signs in with the login somebody else is to have, and finds out how far
// it gets. What it leaves there is nothing.
func (a *App) TrySpace(ctx context.Context, g Gift) SpaceTrial {
	fail := func(err error) SpaceTrial {
		msg, wrong := told(err)
		return SpaceTrial{Error: msg, Wrong: wrong}
	}
	desk.Lock()
	desk.passed = nil
	desk.Unlock()
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	g, _, bad := g.settled()
	g = g.again(cfg)
	r, err := g.Login.Repo()
	if err == nil && r.Folder() == "" {
		err = invite.Suits(g.Login)
	}
	if err := errors.Join(bad, err); err != nil {
		return fail(err)
	}
	if err := cmp.Or(fits(cfg, r), taken(cfg, g, r)); err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(ctx, tryTimeout)
	defer cancel()
	t, err := g.Login.Try(ctx, g.LimitBytes, owns(cfg), allGiven(cfg)...)
	if err != nil {
		return fail(err)
	}
	out := SpaceTrial{Where: storage.Place(t.Repo), Passed: t.Passed(), Findings: append([]storage.Finding{}, t.Findings...)}
	if out.Passed {
		desk.Lock()
		desk.passed = &g
		desk.Unlock()
	}
	return out
}

// owns is every storage of this PC's that can be asked now, for finding out whether a login
// that somebody else is to have gets there.
func owns(cfg *config.Config) (mine []storage.Own) {
	for _, r := range cfg.Repos {
		if repo, err := storage.Open(cfg, r); err == nil { // or it is on a drive that is not plugged in
			mine = append(mine, storage.Own{Name: r.Name, Repo: repo})
		}
	}
	return mine
}

// allGiven is every space that was given away from here, with its login where this PC has it.
func allGiven(cfg *config.Config) []storage.Theirs {
	out := make([]storage.Theirs, len(cfg.Spaces))
	for i, s := range cfg.Spaces {
		g, _ := asGiven(s) // which has all the rest without the login too
		out[i] = storage.Theirs{Name: s.To, Given: g}
	}
	return out
}

// taken is why nobody can be given a login, or a place, because it is somebody else's, or nil.
// Two people with the same one could each delete the other's backups.
//
// The login of a space that was taken back is still theirs, and opens whatever comes to be in
// its place. So it is on the list that keeps it from being used again.
func taken(cfg *config.Config, g Gift, r config.Repo) error {
	for _, s := range cfg.Spaces {
		if strings.EqualFold(s.To, g.To) {
			continue
		}
		or := fmt.Sprintf("If %s is the same person, type %s as the name, or take %s's space off the list under “Spaces you gave” first.",
			g.To, s.To, s.To)
		has, err := asGiven(s)
		switch {
		case err == nil && g.Login.SameLogin(has.Login) && r.Backend == "s3":
			return &storage.Problem{Field: "keyId", Msg: fmt.Sprintf("%s was given this key, and gets in with it until you delete it. "+
				"Make another one for %s. %s", s.To, g.To, or)}
		case err == nil && g.Login.SameLogin(has.Login):
			return &storage.Problem{Field: "user", Msg: fmt.Sprintf("%s was given this login, and gets in with it until you change its "+
				"password. Make another one for %s, or change the password and type the new one. %s", s.To, g.To, or)}
		case s.EmptyAt.IsZero() && storage.Same(config.Repo{URL: s.URL}, r):
			return fmt.Errorf("You gave this place to %s. Take it back first, or use another one for %s. %s", s.To, g.To, or)
		}
	}
	return nil
}

// GivenSpace is what came of giving a space away.
type GivenSpace struct {
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// Code opens the invitation, which is taken until Until. It is shown this
	// once and kept nowhere.
	Code  string    `json:"code,omitempty"`
	Until time.Time `json:"until,omitzero"`
	// Tell is what to write to them instead, where there is no invitation.
	Tell string `json:"tell,omitempty"`
}

// GiveSpace puts the size of a space where it is, and makes the invitation to it.
// Only a login that has just passed its trial can be given away.
func (a *App) GiveSpace(g Gift) GivenSpace {
	fail := func(err error) GivenSpace {
		msg, wrong := told(err)
		return GivenSpace{Error: msg, Wrong: wrong}
	}
	g, terms, err := g.settled()
	if err != nil {
		return fail(err)
	}
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	g = g.again(cfg)
	desk.Lock()
	tried := desk.passed != nil && desk.passed.nameless() == g.nameless()
	desk.Unlock()
	if !tried {
		return fail(errors.New("This login has not been tested yet, or something was changed since. Test it first."))
	}
	r, err := g.Login.Repo()
	if err == nil {
		err = taken(cfg, g, r) // once more: the name can be another one than when it was tested
	}
	if err != nil {
		return fail(err)
	}
	if endingNow(spaceID(r.URL)) {
		return fail(errors.New("The space that was there is being taken back right now. Wait until that is done."))
	}
	done, err := workOnNow(spaceID(r.URL))
	if err != nil {
		return fail(err)
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
	defer cancel()
	if err := g.Login.Give(ctx, terms); err != nil {
		return fail(err)
	}
	out, letter, err := writeTo(g, r)
	if err != nil {
		return fail(err)
	}
	forgetSpace(r.URL) // what is known of one that was at the same place before
	if r.Folder() == "" {
		err = keepLogin(r.URL, g.Login)
	}
	if err == nil {
		err = a.updateCfg(func(c *config.Config) error {
			if _, ok := c.Repo(g.Storage); !ok {
				return storageGone(g.Storage)
			}
			c.Give(config.Space{ID: terms.ID, To: g.To, From: g.From, Repo: g.Storage, URL: r.URL, LimitBytes: g.LimitBytes,
				GivenAt: time.Now(), Until: out.Until})
			return nil
		})
	}
	if err != nil {
		return fail(fmt.Errorf("The space is ready, but Spareshelf could not write down that you gave it away: %w. Try again.", err))
	}
	desk.Lock()
	desk.letter = letter
	desk.Unlock()
	return out
}

// writeTo is what somebody is sent for a space that is ready: an invitation, as a file that
// is still to be saved, or for a folder on a NAS, whose address is in r, what to write.
func writeTo(g Gift, r config.Repo) (GivenSpace, *sealed, error) {
	if r.Folder() != "" {
		return GivenSpace{Tell: tellAbout(g, r)}, nil, nil
	}
	until := time.Now().Add(invite.Lasts)
	file, code, err := invite.New(invite.Invitation{From: g.From, To: g.To, LimitBytes: g.LimitBytes, Until: until, Login: g.Login})
	if err != nil {
		return GivenSpace{}, nil, err
	}
	letter := &sealed{name: asFile("Spareshelf invitation for "+g.To) + invite.Extension, data: file, url: r.URL}
	return GivenSpace{Code: code, Until: until}, letter, nil
}

// tellAbout is what to write to somebody who gets a folder on a NAS. Windows signs
// in there, and not Spareshelf, so there is nothing an invitation could do for them.
//
// r is where the folder is. What was typed may begin with a drive letter, which
// means that folder on no other PC.
func tellAbout(g Gift, r config.Repo) string {
	folder := storage.Picked(r.Folder())
	return fmt.Sprintf(`Hi %s, there is room for your backups on my storage: %s.

1. Open %s in File Explorer. Windows asks for a user name and a password. I will tell you both. Tick “Remember my credentials”.
2. Install Spareshelf, choose Add storage, then “NAS or shared folder”, and type %s.
3. Save the recovery sheet that Spareshelf shows you. Without it nobody can open your backups, and neither can I.

Don't keep the only copy of anything important there. My storage can break too.

%s
`, g.To, restic.Size(g.LimitBytes), folder, folder, g.From)
}

// SaveInvitation saves the invitation that was made last to a file that is asked
// for. Nothing came of it when no path is returned.
func (a *App) SaveInvitation() Picked {
	desk.Lock()
	l := desk.letter
	desk.Unlock()
	if l == nil {
		return Picked{Error: "There is no invitation to save any more. Make it again."}
	}
	path, err := chosen(saveDialog("Save the invitation", l.name, "Invitation", "*"+invite.Extension).PromptForSingleSelection())
	if err != nil || path == "" {
		return picked(path, err)
	}
	if err := os.WriteFile(path, l.data, 0o600); err != nil {
		return Picked{Error: "The invitation could not be saved: " + err.Error()}
	}
	return Picked{Path: path}
}

// --------------------------------------------------------------- accepting

// PickInvitation asks for the invitation somebody was sent.
func (a *App) PickInvitation() Picked {
	return picked(choose(openDialog().CanChooseFiles(true).CanChooseDirectories(false).
		SetTitle("Choose the invitation").
		AddFilter("Invitation", "*"+invite.Extension).
		AddFilter("All files", "*.*")))
}

// Invited is what an invitation says. It is shown before anything is connected to:
// what it leads to is somebody else's choice, and they may be nobody one knows.
type Invited struct {
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// ID is what to call it by to accept it. The login in it stays here.
	ID         string    `json:"id"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	LimitBytes int64     `json:"limitBytes"`
	Until      time.Time `json:"until,omitzero"`
	// Kind is the kind of storage, Parts the exact place, and Name what it could be
	// called here.
	Kind  string         `json:"kind"`
	Parts []storage.Part `json:"parts"`
	Name  string         `json:"name"`
	// Has is what that storage is called where it is set up here already. There is nothing to
	// accept then, but its login can be another one by now, which RenewLogin takes over.
	Has string `json:"has,omitempty"`
}

// OpenInvitation reads an invitation, with the code its sender told apart from it.
func (a *App) OpenInvitation(path, code string) Invited {
	fail := func(field, msg string) Invited { return Invited{Wrong: map[string]string{field: msg}} }
	switch {
	case strings.TrimSpace(path) == "":
		return fail("file", "Choose the file you were sent.")
	case strings.TrimSpace(code) == "":
		return fail("code", "Type the code. Whoever sent you the file tells you what it is.")
	}
	file, err := readInvitation(path)
	if err != nil {
		return fail("file", "The file could not be read: "+err.Error())
	}
	i, err := invite.Open(file, code, time.Now())
	var over *invite.OverError
	switch {
	case errors.Is(err, invite.ErrNoInvitation), errors.Is(err, invite.ErrNewer), errors.Is(err, invite.ErrDamaged), errors.As(err, &over):
		return fail("file", err.Error())
	case err != nil:
		return fail("code", err.Error())
	}
	cfg, err := a.cfg()
	if err != nil {
		return Invited{Error: err.Error()}
	}
	r, err := i.Login.Repo() // which connects to nothing
	if err != nil {
		return Invited{Error: err.Error()}
	}
	has := setUpAs(cfg, r)
	if has == "" {
		if err := fits(cfg, r); err != nil {
			return Invited{Error: err.Error()}
		}
	}
	in := &openedFile{id: rand.Text(), Invitation: i}
	desk.Lock()
	desk.opened = in
	desk.Unlock()
	return Invited{ID: in.id, From: i.From, To: i.To, LimitBytes: i.LimitBytes, Until: i.Until, Kind: i.Login.Kind,
		Parts: storage.Parts(r), Name: suggestedName(cfg, "Your space from "+i.From, true), Has: has}
}

// setUpAs is what the storage is called here that is in the same place, or "".
func setUpAs(cfg *config.Config, r config.Repo) string {
	for _, has := range cfg.Repos {
		if has.TakenBack == nil && storage.Same(has, r) {
			return has.Name
		}
	}
	return ""
}

// RenewLogin takes the login over that the invitation has which was opened last, for storage
// that is set up here already, once it has proved to get in. Whoever gives the room has
// changed it where they made it, and it need not be told or typed.
func (a *App) RenewLogin(id string) string {
	in, err := openedAs(id)
	if err != nil {
		return err.Error()
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	r, err := in.Login.Repo()
	if err != nil {
		return err.Error()
	}
	has := setUpAs(cfg, r)
	if has == "" {
		return "That is not set up here any more. Open the invitation again."
	}
	if msg := a.SetStorageAccount(has, in.Login.KeyID, in.Login.Secret); msg != "" {
		// With this login it may have turned out that they took the space back in between.
		if cfg, err := a.cfg(); err == nil {
			if r, _ := cfg.Repo(has); r.TakenBack != nil {
				return givenAgain(r).Error()
			}
		}
		return msg
	}
	desk.Lock()
	desk.opened = nil
	desk.Unlock()
	return ""
}

// readInvitation reads no more of a file than an invitation can have.
func readInvitation(path string) ([]byte, error) {
	f, err := os.Open(strings.Trim(strings.TrimSpace(path), `"`))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

// Accepted is what came of accepting an invitation: the storage, or what stood in
// the way.
type Accepted struct {
	AddedStorage
	// Found is backups that are there already: this person's own, from another PC
	// or from before. The password they were made with opens them.
	Found bool `json:"found,omitempty"`
}

// AcceptInvitation makes this PC's repository in the space it was invited to, or
// opens the one that is there, and puts it in the settings. password is for the
// latter, and "" until it is known that there is one. So is which, as for AddStorage.
//
// A new one gets a password that is made here. It is in no invitation, and its
// owner never learns it. Nobody is asked to think of one either: they have the
// locked backups in their hands, and all the time there is to guess.
func (a *App) AcceptInvitation(id, name, password, which string) Accepted {
	fail := func(err error) Accepted {
		msg, wrong := told(err)
		return Accepted{AddedStorage: AddedStorage{Error: msg, Wrong: wrong}}
	}
	if !addingStorage.TryLock() {
		return fail(errors.New("Storage is being added right now. Wait until that is done."))
	}
	defer addingStorage.Unlock()

	in, err := openedAs(id)
	if err != nil {
		return fail(err)
	}
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	password = strings.TrimSpace(password)
	create := password == ""
	if name, err = storageName(cfg, name, create); err != nil {
		return fail(err)
	}
	r, err := in.Login.Repo()
	if err == nil {
		err = fits(cfg, r)
	}
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), makeTimeout)
	defer cancel()
	if _, err := restic.BinaryVersion(ctx, cfg.ResticBinary); err != nil {
		return fail(errNoRestic)
	}

	var stored []restic.Snapshot
	if create {
		if password, err = passwordFor(r); err != nil {
			return fail(err)
		}
		terms := storage.Terms{Owner: in.From, LimitBytes: in.LimitBytes}
		at := r
		if r, err = in.Login.Make(ctx, cfg.ResticBinary, password, &terms); errors.Is(err, storage.ErrTaken) {
			forgetBegun(at)
			if has := recognised(ctx, cfg, in.Login); has != nil {
				return Accepted{AddedStorage: AddedStorage{Moved: has}}
			}
			return Accepted{Found: true}
		}
	} else if r, stored, err = in.Login.Join(ctx, cfg.ResticBinary, password); err == nil {
		if r.LentBy == "" { // what its owner wrote down there is gone
			r.LentBy, r.LimitBytes = in.From, in.LimitBytes
		}
		var has *Moved
		if has, err = hereAlready(ctx, cfg, r, stored); has != nil {
			return Accepted{AddedStorage: AddedStorage{Moved: has}}
		}
	}
	if err != nil {
		return fail(err)
	}
	var ask *WhichPC
	if r.PC, ask = nameThere(cfg, stored, which); ask != nil {
		return Accepted{AddedStorage: AddedStorage{Ask: ask}}
	}
	r.Name, r.SheetDue = name, create
	if err := a.saveStorage(r, password, in.Login.Account(r)); err != nil {
		return fail(fmt.Errorf("The space is ready, but Spareshelf could not save it in its settings: %w. Try again.", err))
	}
	forgetBegun(r)
	desk.Lock()
	desk.opened = nil
	desk.Unlock()
	files.added(name, create)
	storageChanged()
	return Accepted{AddedStorage: AddedStorage{Name: name}}
}

// passwordFor is the password for a new repository in somebody else's storage. It
// is on this PC before there is anything it locks, and the same one until forgetBegun.
//
// Made and lost in between, by a power cut, it would leave a repository there that
// nobody can open, and that only the owner of the storage can take away.
func passwordFor(r config.Repo) (string, error) {
	password, err := begunWith(r)
	if password != "" || err != nil {
		return password, err
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		return "", err
	}
	password = storage.NewPassword()
	return password, store.Set(begunAs(r), password)
}

// lentCautions are what to know before anything is kept in somebody else's storage,
// or added to the backups that were found there. ours says that those are known to be this
// PC's own.
func lentCautions(t storage.Terms, found, ours bool) []string {
	var password []string
	switch {
	case ours:
	case found:
		password = []string{"If it wasn't you who made the backups there, use another space. Whoever knows their password can read what you add."}
	default:
		password = []string{fmt.Sprintf("Keep the password that Spareshelf suggests. %s can take as long as they like to guess one of your own.", t.Owner)}
	}
	if t.Stopped {
		return append([]string{fmt.Sprintf("This storage belongs to %s, who has stopped it. You can restore what is there, and nothing "+
			"more can be stored. Ask them about it.", t.Owner)}, password...)
	}
	return append([]string{
		fmt.Sprintf("This storage belongs to %s. You may use %s of it.", t.Owner, restic.Size(t.LimitBytes)),
		onlyCopyAt(t.Owner),
	}, password...)
}

// onlyCopyAt is the rule that matters most with somebody else's storage.
func onlyCopyAt(owner string) string {
	return fmt.Sprintf("Don't keep the only copy of anything important there. The storage can break, and %s can delete it.", owner)
}
