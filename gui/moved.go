package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/invite"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// Storage that is somewhere else than it was.
//
// A drive is copied to a larger one, a NAS gets another name, or a server another address. It is
// the same storage with the same backups in it. It could not be added where it is now, for being
// on the list already. Nor could it be taken off the list with a folder archived in it and
// nowhere else: that was to be restored first, and from the place that is no more.
//
// So it is recognised where somebody wants to add it, and goes on there. Its name, the folders
// that go to it, what is archived in it and all that is known of it stay as they are.

// Moved is storage of the settings that turned out to be in another place as well, or only there.
type Moved struct {
	// Name is what it is called, and From where it was until now.
	Name string `json:"name"`
	From string `json:"from"`
	// LentBy is whose storage it is a part of, who then has moved it, and can get to both places.
	LentBy string `json:"lentBy,omitempty"`
	// Missing is how many of its backups, as far as this PC knows of them, are not in the new
	// place. A copy has none of those that were made after it.
	Missing int `json:"missing,omitempty"`
	// Archives are those that are nowhere else, and not in the new place either.
	Archives []LeftArchive `json:"archives"`
	// Cautions are what there is to know besides.
	Cautions []string `json:"cautions"`
}

// LeftArchive is a folder whose archive is not where its storage is now. When is of an older
// backup there that it would come back from instead, if there is one.
type LeftArchive struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	When string `json:"when,omitempty"`
}

const somethingRuns = "Something is running or waiting its turn. Try again when that is done."

// movable reports whether Spareshelf can go on with storage of the settings somewhere else. That
// takes one that Add storage could have made. Of any other, somebody has written into the
// settings how to get there, and it may be on purpose that this PC can do no more in it.
func movable(r config.Repo) bool {
	if r.External || r.TakenBack != nil {
		return false
	}
	switch config.BackendOf(r.URL) {
	case "local", "sftp", "s3":
		return true
	}
	return false
}

// anotherWay refuses to add storage that has another place in the settings. It would look like a
// second copy of everything, and deleting from one would delete from both.
func anotherWay(has config.Repo) error {
	said := fmt.Sprintf("Those are the backups in “%s”, which is set up here already.", has.Name)
	switch {
	case has.TakenBack != nil:
		return givenAgain(has)
	case movable(has): // which is offered to whoever checks
		return errors.New(said + " Check again.")
	}
	return errors.New(said + " How to get there was written into Spareshelf's settings file by hand. " +
		"To get to them this way instead, change it there.")
}

func givenAgain(has config.Repo) error {
	return fmt.Errorf("%s. If they gave you that space again, remove “%s” in Settings first.", takenBack(has), has.Name)
}

// recognised is what storage of the settings a draft leads to, or nil where it is none: one of
// their passwords opens it. Nobody there learns any of them from that. The storage only hands out
// its keys, and it is here that they are tried.
func recognised(ctx context.Context, cfg *config.Config, d storage.Draft) *Moved {
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil
	}
	tried := map[string]bool{}
	for _, r := range cfg.Repos {
		if !movable(r) {
			continue
		}
		password, err := store.Get(r.Secret)
		if err != nil || tried[password] {
			continue
		}
		tried[password] = true
		in, err := d.Inside(ctx, cfg.ResticBinary, password)
		if err != nil {
			log.Printf("storage: whether it is set up here already could not be found out: %v", err)
			return nil
		}
		if in == nil {
			continue
		}
		if was, known := knownAs(ctx, cfg, in.ID, in.Stored); known && movable(was) {
			m, _ := movedTo(cfg, was, in.Stored)
			return m
		}
	}
	return nil
}

// knownAs is the storage in the settings that has this ID, or one of these backups in it.
//
// What was written into them by hand has no ID there. It is only asked for that when the list of
// what is stored does not tell: where it was, it may not answer any more.
func knownAs(ctx context.Context, cfg *config.Config, id string, stored []restic.Snapshot) (was config.Repo, known bool) {
	i := slices.IndexFunc(cfg.Repos, func(r config.Repo) bool { return id != "" && r.ID == id })
	if i < 0 {
		i = slices.IndexFunc(cfg.Repos, func(r config.Repo) bool {
			return r.ID == "" && slices.ContainsFunc(stored, func(s restic.Snapshot) bool { return files.isListed(r.Name, s.ID) })
		})
	}
	if i < 0 {
		i = slices.IndexFunc(identified(ctx, cfg).Repos, func(r config.Repo) bool { return id != "" && r.ID == id })
	}
	if i < 0 {
		return config.Repo{}, false
	}
	return cfg.Repos[i], true
}

// hereAlready is for storage that somebody has just opened to add it: what they come to if it is
// some that the settings have, and why not where Spareshelf cannot go on with that there.
func hereAlready(ctx context.Context, cfg *config.Config, r config.Repo, stored []restic.Snapshot) (*Moved, error) {
	was, known := knownAs(ctx, cfg, r.ID, stored)
	switch {
	case !known:
		return nil, nil
	case !movable(was):
		return nil, anotherWay(was)
	}
	m, _ := movedTo(cfg, was, stored)
	return m, nil
}

// movedTo is what it means to go on with storage of the settings where it has these backups in
// it, and those as the list has them.
func movedTo(cfg *config.Config, was config.Repo, stored []restic.Snapshot) (*Moved, contents) {
	has := newContents(time.Now(), groupSnapshots(cfg, was.Name, stored))
	m := &Moved{Name: was.Name, From: storage.Place(was), LentBy: was.LentBy, Archives: []LeftArchive{}, Cautions: []string{}}
	for _, g := range files.snapshotGroups() {
		for _, s := range g.Snaps {
			if g.Repo == was.Name && !s.merged() && !has.has(s.ID) {
				m.Missing++
			}
		}
	}
	for _, s := range onlyThere(cfg, lostArchives(cfg), was.Name) {
		in := s.In(was.Name)
		if in.ArchiveSnapshot == "" || has.has(in.ArchiveSnapshot) {
			continue
		}
		there := copyIn(cfg, in, has.folder(was.Name, s.ID))
		if s.ArchiveDropped(was.Name) {
			// The archive was deleted on purpose, and the folder comes back from an older backup.
			if now := archiveCopy(cfg, in); now.Gone || has.has(now.Snapshot) {
				continue
			}
		}
		m.Archives = append(m.Archives, LeftArchive{ID: s.ID, Name: s.Name, When: there.When})
	}

	var others, given []string
	for _, p := range storedBy(cfg, stored) {
		if !cfg.Mine(was.Name, p.Name) {
			others = append(others, "“"+p.Name+"”")
		}
	}
	if n := len(others); n > 0 {
		m.Cautions = append(m.Cautions, fmt.Sprintf("%s %s backups in it as well. If %s still stores there, choose the new "+
			"place on that PC too.", someOf(others), plural(n, "has", "have"), plural(n, "it", "one of them")))
	}
	for _, s := range cfg.Given(was.Name) {
		given = append(given, s.To)
	}
	if n := len(given); n > 0 {
		m.Cautions = append(m.Cautions, fmt.Sprintf("You gave %s space there, which stays on your list with its old address. "+
			"If it has moved as well, give it to them again, so that they get the new one.", someOf(given)))
	}
	return m, has
}

// MoveStorage goes on with storage of the settings where a draft leads, which has turned out to
// be the same. password is for one that this PC has none of, or another. without are the folders
// whose only archive is not there, as whoever wants this has seen: there is no going back to
// where those are but by moving it back.
func (a *App) MoveStorage(d storage.Draft, name, password string, without []string) AddedStorage {
	return a.move(d, name, password, without, nil)
}

// MoveInvited is MoveStorage to where the invitation leads that was opened last. Whoever gave
// this PC a part of their storage has moved it, and sent another one.
func (a *App) MoveInvited(id, name, password string, without []string) AddedStorage {
	in, err := openedAs(id)
	if err != nil {
		return AddedStorage{Error: err.Error()}
	}
	out := a.move(in.Login, name, password, without, &storage.Terms{Owner: in.From, LimitBytes: in.LimitBytes})
	if out.Name != "" {
		desk.Lock()
		desk.opened = nil
		desk.Unlock()
	}
	return out
}

// openedAs is the invitation that was opened last, if it goes by that ID and is still good.
func openedAs(id string) (*openedFile, error) {
	desk.Lock()
	in := desk.opened
	desk.Unlock()
	switch {
	case in == nil || in.id != id:
		return nil, errors.New("Open the invitation again.")
	case time.Now().After(in.Until):
		return nil, &invite.OverError{From: in.From, Until: in.Until}
	}
	return in, nil
}

// move is both of them. given is what an invitation says of whose storage it is.
func (a *App) move(d storage.Draft, name, password string, without []string, given *storage.Terms) AddedStorage {
	fail := func(err error) AddedStorage {
		msg, wrong := told(err)
		return AddedStorage{Error: msg, Wrong: wrong}
	}
	if !addingStorage.TryLock() {
		return AddedStorage{Error: "Storage is being added right now. Wait until that is done."}
	}
	defer addingStorage.Unlock()

	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	was, ok := cfg.Repo(name)
	switch {
	case !ok:
		return fail(storageGone(name))
	case !movable(was):
		return fail(anotherWay(was))
	case runner.busy(): // which is on its way to where it was
		return AddedStorage{Error: somethingRuns}
	}
	r, err := d.Repo()
	if err == nil {
		err = fits(cfg, r)
	}
	if err != nil {
		return fail(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		return fail(err)
	}
	if password = strings.TrimSpace(password); password == "" {
		if password, err = store.Get(was.Secret); err != nil {
			return fail(&storage.Problem{Field: "password", Msg: "Type the password."})
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), makeTimeout)
	defer cancel()
	r, stored, err := d.Join(ctx, cfg.ResticBinary, password)
	if err != nil {
		return fail(err)
	}
	if is, known := knownAs(ctx, cfg, r.ID, stored); !known || is.Name != name {
		return fail(fmt.Errorf("What is there now is not “%s”. Check again.", name))
	}
	if given != nil && r.LentBy == "" && !storage.OwnDrive(r.Folder()) { // what its owner wrote down there is gone
		r.LentBy, r.LimitBytes = given.Owner, given.LimitBytes
	}
	m, has := movedTo(cfg, was, stored)
	if slices.ContainsFunc(m.Archives, func(l LeftArchive) bool { return !slices.Contains(without, l.ID) }) {
		return AddedStorage{Moved: m}
	}
	r.MovedAt = time.Now()
	takingIn.Lock()
	err = a.saveMoved(store, was, r, password, d.Account(r))
	takingIn.Unlock()
	if err != nil {
		return fail(fmt.Errorf("Spareshelf goes on with “%s” where it was, because its settings could not be saved: %w. Try again.", name, err))
	}
	forgetBegun(r)
	log.Printf("storage: %s is somewhere else now, with %d backups in it, and without %d that it had", name, len(stored), m.Missing)

	has.movedAt, has.moved = r.MovedAt, true
	files.replace(name, has)
	a.takeIn(map[string]contents{name: has})
	storageChanged()
	// A copy that somebody made may lack something, and the old one is there for so long only.
	if msg := a.StartCheck(name); msg != "" {
		log.Printf("storage: %s is not checked right away: %s", name, msg)
	}
	return AddedStorage{Name: name}
}

// saveMoved has the settings say where storage of theirs is now, and how to get there. What opens
// it is kept with that, or neither is.
func (a *App) saveMoved(store *secrets.Store, was, now config.Repo, password string, account restic.Account) error {
	type kept struct {
		name, before string
		had          bool
	}
	var changed []kept
	put := func(name, secret string) error {
		before, err := store.Get(name)
		if had := err == nil; !had || before != secret {
			changed = append(changed, kept{name, before, had})
			return store.Set(name, secret)
		}
		return nil // set again, it would only look newer than it is
	}
	err := a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Repos, func(o config.Repo) bool { return o.Name == was.Name })
		switch {
		case i < 0:
			return storageGone(was.Name)
		case runner.busy():
			return errors.New(somethingRuns)
		}
		others := *c
		others.Repos = slices.Delete(slices.Clone(c.Repos), i, i+1)
		if err := fits(&others, now); err != nil {
			return err
		}
		r := &c.Repos[i]
		r.Was = append(r.Was, config.OldPlace{URL: r.URL, Drive: r.Drive})
		r.Was = slices.DeleteFunc(r.Was, func(w config.OldPlace) bool { // where it has moved back to
			return storage.Same(config.Repo{URL: w.URL, Drive: w.Drive}, now)
		})
		r.URL, r.Backend, r.Options, r.Drive = now.URL, now.Backend, now.Options, now.Drive
		r.ID, r.Account = now.ID, now.Account
		r.LentBy, r.LimitBytes, r.LentID, r.Stopped = now.LentBy, now.LimitBytes, now.LentID, now.Stopped
		r.CapacityBytes, r.Host = 0, "" // of the plan and the server that it was on
		if r.Kept == config.KeptAway {
			r.Kept = "" // where it is kept now nobody has said, and this would be a comfort
		}
		r.MovedAt = now.MovedAt
		r.OutdateSheet()
		if r.Account == "" {
			return put(r.Secret, password)
		}
		return cmp.Or(put(r.Secret, password), put(r.AccountSecret(), account.Secret))
	})
	if err != nil {
		for _, k := range changed {
			if k.had {
				_ = store.Set(k.name, k.before)
			} else {
				_ = store.Delete(k.name)
			}
		}
		return err
	}
	if now.Account == "" && was.Account != "" {
		_ = store.Delete(was.AccountSecret()) // which gets nobody in here
	}
	return nil
}
