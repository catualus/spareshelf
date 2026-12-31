package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/gaming"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// The spaces that others were given, as whoever gave them sees them: how much is in each,
// and what can be changed about it. What holds for a space is written down in the space
// itself, where their Spareshelf reads it before every backup. The settings here have a note
// of the same, and what was found there the last time is in a file of its own.

// SpaceView is a space that somebody was given.
type SpaceView struct {
	ID         string    `json:"id"`
	To         string    `json:"to"`
	Storage    string    `json:"storage"` // which it is a part of, by its name here
	LimitBytes int64     `json:"limitBytes"`
	GivenAt    time.Time `json:"givenAt"`
	Until      time.Time `json:"until,omitzero"`
	StoppedAt  time.Time `json:"stoppedAt,omitzero"`
	BackAt     time.Time `json:"backAt,omitzero"`
	// Login is what they sign in with, without the secret that goes with it. For a folder
	// on a NAS it is only that folder. Where is the place in one line.
	Login storage.Draft `json:"login"`
	Where string        `json:"where"`

	// State is one of those below, or "" while it is not known whether anybody is in it.
	State string `json:"state"`
	// Seen is when it was looked at the last time, zero if it never was, and Use what was
	// found. Used is all that is theirs there, whoever put it there, and Over how much more
	// that is than they were given.
	Seen time.Time   `json:"seen,omitzero"`
	Use  storage.Use `json:"use"`
	Used int64       `json:"used"`
	Over int64       `json:"over"`
	// Other is that something else is in its place now. Note is what is wrong with what the
	// space says of itself: "missing", or "other" than here.
	Other bool   `json:"other"`
	Note  string `json:"note"`
	// Cleared is that something in it was deleted to take it back, or may have been, and they
	// cannot keep it any more. Elsewhere is that it was not from here that it was taken back.
	Cleared   bool `json:"cleared"`
	Elsewhere bool `json:"elsewhere"`

	// NoLogin is that this PC does not have their login and cannot look, Refused that the
	// storage does not take the one it has, and Error why it could not look just now.
	NoLogin bool   `json:"noLogin"`
	Refused bool   `json:"refused"`
	Error   string `json:"error,omitempty"`
}

// What can be said of a space.
const (
	spaceInvited = "invited" // nobody has moved in, and they still can
	spaceExpired = "expired" // the invitation ran out before anybody did
	spaceUsed    = "used"
	spaceStopped = "stopped" // nothing more may be stored in it
	spaceEnding  = "ending"  // it is being taken back, or that waits for its turn
	spaceKeeping = "keeping" // that was called off, and the space is being told so
	spaceCut     = "cut"     // it is to be taken back, and that did not get to the end
	spaceBack    = "back"    // it is taken back, and what is left to do is at the storage
)

// SpacesView is all of them, in the order they were given.
type SpacesView struct {
	Spaces []SpaceView `json:"spaces"`
	// CanGive is the storage that a part of can be given to somebody, by its names.
	CanGive []string `json:"canGive"`
	Error   string   `json:"error,omitempty"`
}

// SpaceAnswer is a space after something about it was changed, or what stood in the way.
type SpaceAnswer struct {
	Space SpaceView         `json:"space"`
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// Changed is that the login is another one now than this PC had. Whoever has the space
	// still signs in with the one before.
	Changed bool `json:"changed,omitempty"`
}

// spaceID is what a space is called between here and the page, by its address.
func spaceID(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:8])
}

// spaceJob is what a job is about that takes a space back.
func spaceJob(id string) string { return "space:" + id }

func endingNow(id string) bool { return runner.holds("delete", spaceJob(id)) }

// theirSpace is what a space is called in a sentence.
func theirSpace(s config.Space) string { return s.To + "'s space" }

func onNAS(s config.Space) bool { return (config.Repo{URL: s.URL}).Folder() != "" }

// termsOf is what a space is to say. One that is to be taken back is stopped until then.
func termsOf(s config.Space) storage.Terms {
	return storage.Terms{ID: s.ID, Owner: s.From, LimitBytes: s.LimitBytes, Stopped: !s.StoppedAt.IsZero() || !s.BackAt.IsZero()}
}

// ----------------------------------------------------------- what is remembered

// seenSpace is what was found in a space the last time.
type seenSpace struct {
	At  time.Time   `json:"at"`
	Use storage.Use `json:"use"`
	// Told is that its owner knows that it is over its size.
	Told bool `json:"told,omitempty"`
}

var spaceMemory struct {
	mu   sync.Mutex
	path string // where seen was read from
	seen map[string]seenSpace
}

// seenSpaces is what is remembered of the spaces, by their IDs. change may be nil, and
// otherwise what it leaves is what is remembered from then on.
func seenSpaces(change func(map[string]seenSpace)) map[string]seenSpace {
	m := &spaceMemory
	m.mu.Lock()
	defer m.mu.Unlock()
	path, _ := home.Local("spaces.json")
	if m.seen == nil || m.path != path {
		m.path, m.seen = path, map[string]seenSpace{}
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &m.seen)
		}
		if m.seen == nil { // which "null" in that file makes of it
			m.seen = map[string]seenSpace{}
		}
	}
	if change != nil {
		change(m.seen)
		if path != "" {
			writeFigures(path, m.seen)
		}
	}
	return maps.Clone(m.seen)
}

// loginFile is what the login of a space is called among this PC's passwords.
func loginFile(url string) string { return "given-" + spaceID(url) }

// keepLogin keeps the login that somebody was given. What this PC signs in with for its own
// backups may not be let into that folder, and at some storage it cannot get there at all.
func keepLogin(url string, d storage.Draft) error {
	store, err := secrets.DefaultStore()
	if err != nil {
		return err
	}
	data, err := json.Marshal(d.Spelled())
	if err != nil {
		return err
	}
	return store.Set(loginFile(url), string(data))
}

func dropLogin(url string) error {
	store, err := secrets.DefaultStore()
	if err != nil {
		return err
	}
	return store.Delete(loginFile(url))
}

// forgetSpace drops what is kept of a space beside the settings.
func forgetSpace(url string) {
	seenSpaces(func(all map[string]seenSpace) { delete(all, spaceID(url)) })
	spaceTries.Delete(spaceID(url))
	if err := dropLogin(url); err != nil {
		log.Printf("spaces: a login that is not needed any more could not be deleted: %v", err)
	}
}

var (
	errSpaceGone = errors.New("That space is not on the list any more.")
	errNoLogin   = &storage.Problem{Field: "secret", Msg: "This PC does not have their login, so Spareshelf cannot look into the space. Type it again."}
)

// asGiven is a space with what opens it. Without that it is errNoLogin.
func asGiven(s config.Space) (storage.Given, error) {
	g := storage.Given{URL: s.URL, Terms: termsOf(s), Mark: seenSpaces(nil)[spaceID(s.URL)].Use.Mark,
		Ending: !s.BackAt.IsZero(), Cleared: !s.ClearedAt.IsZero()}
	if onNAS(s) {
		return g, nil
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		return g, err
	}
	data, err := store.Get(loginFile(s.URL))
	if err == nil {
		err = json.Unmarshal([]byte(data), &g.Login)
		g.Login, _ = g.Login.Before() // one without a folder was kept by FileSync
	}
	if err != nil {
		if !errors.Is(err, secrets.ErrNotFound) {
			log.Printf("spaces: the login of %s could not be read: %v", theirSpace(s), err)
		}
		return g, errNoLogin
	}
	return g, nil
}

// ------------------------------------------------------------------ the list

// space is one of the settings' spaces.
func (a *App) space(id string) (config.Space, error) {
	cfg, err := a.cfg()
	if err != nil {
		return config.Space{}, err
	}
	i := slices.IndexFunc(cfg.Spaces, func(s config.Space) bool { return spaceID(s.URL) == id })
	if i < 0 {
		return config.Space{}, errSpaceGone
	}
	return cfg.Spaces[i], nil
}

// Spaces is every space that was given away here, as it was the last time each was looked
// at. That is there at once.
func (a *App) Spaces() SpacesView {
	out := SpacesView{Spaces: []SpaceView{}, CanGive: []string{}}
	cfg, err := a.cfg()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	for _, r := range cfg.Repos {
		if r.LentBy == "" && !r.External { // what is one's own, and written from here
			out.CanGive = append(out.CanGive, r.Name)
		}
	}
	seen := seenSpaces(nil)
	for _, s := range cfg.Spaces {
		out.Spaces = append(out.Spaces, viewSpace(s, seen[spaceID(s.URL)], time.Now()))
	}
	return out
}

func viewSpace(s config.Space, seen seenSpace, now time.Time) SpaceView {
	id := spaceID(s.URL)
	back, ending := !s.BackAt.IsZero(), endingNow(id)
	switch {
	case !s.EmptyAt.IsZero(): // what is there now, if anything is, has nothing to do with it
		seen = seenSpace{}
	case !s.ClearedAt.IsZero() && !ending && !seen.At.After(s.ClearedAt):
		seen = seenSpace{} // from before anything was deleted, and nobody knows how far that came
	}
	says := seen.Use.Says
	v := SpaceView{ID: id, To: s.To, Storage: s.Repo, LimitBytes: s.LimitBytes, GivenAt: s.GivenAt, Until: s.Until,
		StoppedAt: s.StoppedAt, BackAt: s.BackAt, Seen: seen.At, Use: seen.Use, Cleared: !s.ClearedAt.IsZero(),
		// Only as long as the space says so: whoever has it can write there what they like.
		Elsewhere: !back && seen.Use.Theirs && says != nil && says.TakenBack,
		Where:     storage.Place(config.Repo{URL: s.URL, Backend: config.BackendOf(s.URL)})}
	v.Use.Mark = "" // which says nothing to anybody
	if onNAS(s) {
		v.Login = storage.Draft{Kind: storage.KindNAS, Path: (config.Repo{URL: s.URL}).Folder()}
	} else {
		v.Login, _ = storage.LoginFor(s.URL)
		g, err := asGiven(s)
		v.Login.KeyID, v.NoLogin = g.Login.KeyID, err != nil
	}
	known := !seen.At.IsZero()
	switch {
	case ending:
		v.State = spaceEnding
	case keptNow(id):
		v.State = spaceKeeping
	case !s.EmptyAt.IsZero(), v.Elsewhere && seen.Use.Empty():
		v.State = spaceBack
	case back, v.Elsewhere:
		v.State = spaceCut
	case !s.StoppedAt.IsZero():
		v.State = spaceStopped
	case !known:
	case seen.Use.MovedIn:
		v.State = spaceUsed
	case !s.Until.IsZero() && now.After(s.Until):
		v.State = spaceExpired
	default:
		v.State = spaceInvited
	}
	if !known {
		return v
	}
	v.Used = remote.Plus(seen.Use.Held, seen.Use.Beside)
	v.Other = !seen.Use.Theirs
	v.Over = over(s, seen.Use)
	switch want := termsOf(s); {
	case back || v.Elsewhere || v.Other || seen.Use.Gone:
	case says == nil:
		v.Note = "missing"
	case says.LimitBytes != want.LimitBytes || says.Stopped != want.Stopped:
		v.Note = "other"
	}
	return v
}

// over is how much more is in a space than whoever has it was given. Spareshelf's own figures
// about each backup come on top of what it is told it may store, so a little is nothing.
func over(s config.Space, u storage.Use) int64 {
	if !u.Theirs || !s.BackAt.IsZero() || u.Says != nil && u.Says.TakenBack {
		return 0
	}
	most := max(s.LimitBytes, s.KeptBytes)
	if more := remote.Plus(u.Held, u.Beside) - most; more > most/100 {
		return more
	}
	return 0
}

// SpaceDue is a space that its owner should look at, and Why one of those below.
type SpaceDue struct {
	ID         string `json:"id"`
	To         string `json:"to"`
	Storage    string `json:"storage"`
	Why        string `json:"why"`
	LimitBytes int64  `json:"limitBytes"`
	Used       int64  `json:"used"`
	// Since is when Spareshelf last got into it, zero if it never did.
	Since time.Time `json:"since,omitzero"`
}

// What can be the matter with a space. Where there are several of them, it is the first.
const (
	dueOther  = "other"  // something else is in its place
	dueGone   = "gone"   // not even its folder is there
	dueCut    = "cut"    // it is to be taken back, and what is left in it still takes up room
	dueOver   = "over"   // there is more in it than they were given
	dueUnseen = "unseen" // Spareshelf has not got into it for days, so nobody would know if there was
	duePart   = "part"   // nor would anybody here, since not all of it could be counted
)

const spaceUnseenAfter = 7 * 24 * time.Hour

// spaceTries are the spaces that could not be looked into the last time that was tried, by
// their IDs. Those that nobody has tried yet are not among them: after three weeks away,
// Spareshelf gets to that in a few minutes, and until then there is nothing to tell.
var spaceTries sync.Map

func spacesDue(cfg *config.Config, now time.Time) []SpaceDue {
	out := []SpaceDue{}
	if len(cfg.Spaces) == 0 {
		return out
	}
	seen := seenSpaces(nil)
	for _, s := range cfg.Spaces {
		id := spaceID(s.URL)
		v := viewSpace(s, seen[id], now)
		_, failed := spaceTries.Load(id)
		last := v.Seen
		if last.IsZero() {
			last = s.GivenAt
		}
		d := SpaceDue{ID: id, To: v.To, Storage: v.Storage, LimitBytes: v.LimitBytes, Used: v.Used, Since: v.Seen}
		switch {
		case v.State == spaceEnding, v.State == spaceKeeping, v.State == spaceBack:
			continue
		case v.Other:
			d.Why = dueOther
		case v.Use.Gone:
			d.Why = dueGone
		case v.State == spaceCut:
			d.Why = dueCut
		case v.Over > 0:
			d.Why = dueOver
		case (failed || v.NoLogin) && now.Sub(last) > spaceUnseenAfter:
			d.Why = dueUnseen
		case v.Use.Part:
			d.Why = duePart
		default:
			continue
		}
		out = append(out, d)
	}
	return out
}

// -------------------------------------------------------------------- looking

// LookAtSpace finds out what is in a space now. What went wrong is in what it returns,
// beside what was known before.
func (a *App) LookAtSpace(ctx context.Context, id string) SpaceView {
	s, err := a.space(id)
	if err != nil {
		return SpaceView{Error: err.Error()}
	}
	// One that is being taken back changes by the second, and is looked into in the end. What is
	// in the place of one that is taken back is no longer it.
	if !endingNow(id) && s.EmptyAt.IsZero() {
		ctx, cancel := context.WithTimeout(ctx, tryTimeout)
		defer cancel()
		began := time.Now()
		var g storage.Given
		var u storage.Use
		if g, err = asGiven(s); err == nil {
			if u, err = g.Look(ctx); err == nil && !endingNow(id) {
				a.saw(s, u, began)
			}
		}
		if err != nil && ctx.Err() != context.Canceled { // nobody left the page meanwhile
			spaceTries.Store(id, true)
		}
	}
	return a.spaceNow(id, err)
}

// spaceNow is a space as it is after something was tried with it that ended in err.
func (a *App) spaceNow(id string, err error) SpaceView {
	s, gone := a.space(id)
	if gone != nil {
		return SpaceView{Error: gone.Error()}
	}
	v := viewSpace(s, seenSpaces(nil)[id], time.Now())
	if err != nil && !v.NoLogin {
		v.Error = inWords(err)
		v.Refused = slices.ContainsFunc(storage.Problems(err), func(p *storage.Problem) bool { return p.Field == "secret" })
	}
	return v
}

// inWords is an error in one line, whichever field it is about.
func inWords(err error) string {
	found := storage.Problems(err)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "The storage gave no answer in time. Try again later."
	case len(found) == 0:
		return text(err)
	}
	all := make([]string, len(found))
	for i, p := range found {
		all[i] = p.Msg
	}
	return strings.Join(all, " ")
}

// unchanged reports whether a space is still what it was, as far as the settings know.
func unchanged(was, now config.Space) bool {
	return now.ID == was.ID && now.URL == was.URL && now.LimitBytes == was.LimitBytes && now.GivenAt.Equal(was.GivenAt) &&
		now.StoppedAt.Equal(was.StoppedAt) && now.BackAt.Equal(was.BackAt) && now.ClearedAt.Equal(was.ClearedAt) &&
		now.EmptyAt.Equal(was.EmptyAt)
}

// saw keeps what was found in a space. If something about it was changed since, it is of a
// space that is no more.
func (a *App) saw(was config.Space, u storage.Use, at time.Time) {
	id := spaceID(was.URL)
	now, err := a.space(id)
	if err != nil || !unchanged(was, now) {
		return
	}
	spaceTries.Delete(id)
	seenSpaces(func(all map[string]seenSpace) {
		if !u.Theirs || u.Mark == "" {
			// What tells their backups from any others is known, and stays it. With that of what
			// is there now, this would be theirs by the next look.
			u.Mark = all[id].Use.Mark
		}
		all[id] = seenSpace{At: at, Use: u, Told: over(now, u) > 0}
	})
	// One that is to be taken back, and that has nothing in it any more. If that is only because
	// nobody ever moved in, it still says that it is stopped, and they can still have it.
	if done := !now.ClearedAt.IsZero() || u.Gone || u.Says == nil || u.Says.TakenBack; done && !now.BackAt.IsZero() && u.Theirs && u.Empty() {
		if err := a.emptied(now); err != nil {
			log.Printf("spaces: that %s is taken back could not be written down: %v", theirSpace(now), err)
		}
	}
}

// emptied writes down that nothing is left in a space that was taken back.
func (a *App) emptied(s config.Space) error {
	return a.updateCfg(func(c *config.Config) error {
		for i, o := range c.Spaces {
			if o.URL == s.URL && o.BackAt.Equal(s.BackAt) && o.EmptyAt.IsZero() {
				c.Spaces[i].EmptyAt = time.Now()
			}
		}
		return nil
	})
}

const (
	spaceLookEvery = 24 * time.Hour
	spaceTryEvery  = 3 * time.Hour
)

// watchSpaces looks into every space once a day, so that nobody has to open the page to
// find out that somebody stores more than they were given.
func watchSpaces(a *App) {
	tried := map[string]time.Time{}
	for {
		time.Sleep(15 * time.Minute)
		a.lookAtDue(time.Now(), tried)
	}
}

// lookAtDue looks into the spaces that have not been looked into for a day. tried is when
// each was last tried, whatever came of it.
func (a *App) lookAtDue(now time.Time, tried map[string]time.Time) {
	cfg, err := a.cfg()
	if err != nil {
		return
	}
	for _, s := range cfg.Spaces {
		id := spaceID(s.URL)
		had := seenSpaces(nil)[id]
		if !s.BackAt.IsZero() || now.Sub(had.At) < spaceLookEvery || now.Sub(tried[id]) < spaceTryEvery {
			continue
		}
		if cfg.Settings.ThrottleWhileGaming && gaming.GameRunning() || runner.isClosing() {
			return
		}
		if _, err := asGiven(s); err != nil {
			continue
		}
		if _, waits := awaited(config.Repo{URL: s.URL}); waits != "" {
			continue // the storage is off, or this PC is not on the network
		}
		tried[id] = now
		v := a.LookAtSpace(context.Background(), id)
		switch {
		case v.Error != "":
			log.Printf("spaces: %s could not be looked into: %s", theirSpace(s), v.Error)
			continue
		case v.Over > 0 && !had.Told:
			raise(fmt.Sprintf("%s has more in %s than you gave them", v.To, v.Storage),
				fmt.Sprintf("%s of %s. Home in Spareshelf says what you can do.", restic.Size(v.Used), restic.Size(v.LimitBytes)))
		}
		spacesChanged()
	}
}

// spacesChanged has the pages ask for the spaces again: something about one changed that
// none of them asked for.
func spacesChanged() {
	if app := application.Get(); app != nil {
		app.Event.Emit("spaces", nil)
		app.Event.Emit(dashboardCache.event, nil) // Home has those that somebody should look at
	}
}

// ------------------------------------------------------------------- changing

var spaceWork sync.Map // of *sync.Mutex, by the space's ID

// workOn is held while a space is changed. Two changes at once could leave one thing in the
// settings and another in the space. Each space has its own: taking one back can take an
// hour, and the others are no part of that.
func workOn(id string) *sync.Mutex {
	own, _ := spaceWork.LoadOrStore(id, new(sync.Mutex))
	return own.(*sync.Mutex)
}

// keptSpaces are those that were to be taken back, and that are being left to whoever has
// them after all, by their IDs.
var keptSpaces sync.Map

func keptNow(id string) bool {
	_, is := keptSpaces.Load(id)
	return is
}

var errSpaceWork = errors.New("Another change to this space is under way. Try again when that is done.")

// workOnNow is workOn for whoever does not wait: done is called at the end of the change.
func workOnNow(id string) (done func(), err error) {
	work := workOn(id)
	if keptNow(id) || !work.TryLock() {
		return nil, errSpaceWork
	}
	return work.Unlock, nil
}

func refusedChange(err error) SpaceAnswer {
	msg, wrong := told(err)
	return SpaceAnswer{Error: msg, Wrong: wrong}
}

// noteSpace writes a space down in the settings, in place of what was there of it.
func (a *App) noteSpace(s config.Space) error {
	return a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Spaces, func(o config.Space) bool { return o.URL == s.URL })
		if i < 0 {
			return errSpaceGone
		}
		c.Spaces[i] = s
		return nil
	})
}

// changeSpace has a space say something else, and then the settings. Whoever has it finds
// that at their next backup.
//
// It takes no context of the page's: leaving the page in between would leave the two apart.
func (a *App) changeSpace(id string, change func(s *config.Space, seen storage.Use)) SpaceAnswer {
	done, err := workOnNow(id)
	if err != nil {
		return refusedChange(err)
	}
	defer done()
	s, err := a.space(id)
	if err != nil {
		return refusedChange(err)
	}
	if err := stillGiven(s); err != nil {
		return refusedChange(err)
	}
	g, err := asGiven(s)
	if err != nil {
		return refusedChange(err)
	}
	change(&s, seenSpaces(nil)[id].Use)
	if err := a.sayInSpace(g, &s); err != nil {
		return refusedChange(err)
	}
	return SpaceAnswer{Space: a.spaceNow(id, nil)}
}

// stillGiven is nil for a space that was not taken back.
func stillGiven(s config.Space) error {
	if s.BackAt.IsZero() && !endingNow(spaceID(s.URL)) {
		return nil
	}
	return fmt.Errorf("You have taken this space back. To give %s another one, give them space again.", s.To)
}

// sayInSpace writes what the settings are to say of a space into the space first. The other
// way round, somebody could go on storing what the list here says they cannot.
func (a *App) sayInSpace(g storage.Given, s *config.Space) error {
	ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
	defer cancel()
	says, err := g.Say(ctx, termsOf(*s))
	switch {
	case err != nil && len(storage.Problems(err)) == 0:
		return errors.New(inWords(err))
	case err != nil:
		return err
	}
	s.ID = says.ID
	if err := a.noteSpace(*s); err != nil {
		return fmt.Errorf("The space says so now, but Spareshelf could not write it down here: %w. Try again.", err)
	}
	seenSpaces(func(all map[string]seenSpace) {
		id := spaceID(s.URL)
		if seen, ok := all[id]; ok {
			seen.Use.Says, seen.Told = &says, over(*s, seen.Use) > 0
			all[id] = seen
		}
	})
	return nil
}

// SetSpaceSize gives somebody more room, or less. Nothing is deleted for that. With the size
// it has, it puts right what the space says of itself.
func (a *App) SetSpaceSize(id string, limitBytes int64) SpaceAnswer {
	return a.changeSpace(id, func(s *config.Space, seen storage.Use) {
		if limitBytes == s.LimitBytes {
			return
		}
		s.LimitBytes, s.KeptBytes = limitBytes, 0
		if used := remote.Plus(seen.Held, seen.Beside); used > limitBytes {
			s.KeptBytes = used // they may keep that, and nobody is to be told of it every day
		}
	})
}

// StopSpace has nothing more stored in a space, or has it go on.
func (a *App) StopSpace(id string, stop bool) SpaceAnswer {
	return a.changeSpace(id, func(s *config.Space, _ storage.Use) {
		switch {
		case !stop:
			s.StoppedAt = time.Time{}
		case s.StoppedAt.IsZero():
			s.StoppedAt = time.Now()
		}
	})
}

// SetSpaceLogin keeps the login of a space that this PC does not have, or not as it is now,
// once it has proved to get in. The address has all of it but the secret, and on S3 storage
// the key's ID, which is made anew with every secret: "" is the one that is known.
//
// It is in the next invitation to that space. So another key has to pass the same trial as
// the first one: the owner's own opens the space too, and all of their backups.
func (a *App) SetSpaceLogin(ctx context.Context, id, keyID, secret string) SpaceAnswer {
	done, err := workOnNow(id) // without that, a space could be taken off the list meanwhile, and its login be back
	if err != nil {
		return refusedChange(err)
	}
	defer done()
	s, err := a.space(id)
	switch {
	case err != nil:
		return refusedChange(err)
	case onNAS(s):
		return refusedChange(errors.New("Windows signs in there, and not Spareshelf."))
	}
	g, err := asGiven(s)
	was, had := g.Login, err == nil
	if err != nil {
		if g.Login, err = storage.LoginFor(s.URL); err != nil {
			return refusedChange(err)
		}
	}
	if keyID = strings.TrimSpace(keyID); keyID != "" && g.Login.Kind == storage.KindS3 {
		g.Login.KeyID = keyID
	}
	g.Login.Secret = secret
	ctx, cancel := context.WithTimeout(ctx, tryTimeout)
	defer cancel()
	began := time.Now()
	u, err := g.Look(ctx)
	if err == nil {
		err = a.opensNoMore(ctx, g.Login)
	}
	if err == nil {
		err = keepLogin(s.URL, g.Login)
	}
	if err != nil {
		_, wrong := told(err)
		out := SpaceAnswer{Wrong: wrong}
		if len(wrong) == 0 {
			out.Error = inWords(err)
		}
		return out
	}
	a.saw(s, u, began)
	return SpaceAnswer{Space: a.spaceNow(id, nil), Changed: had && !was.SameLogin(g.Login)}
}

// opensNoMore is nil for a login that opens nothing but the space it is for.
func (a *App) opensNoMore(ctx context.Context, d storage.Draft) error {
	cfg, err := a.cfg()
	if err != nil {
		return err
	}
	t, err := d.Beyond(ctx, owns(cfg), allGiven(cfg)...)
	if err != nil {
		return err
	}
	for _, f := range t.Findings {
		if f.Stops {
			return &storage.Problem{Field: "keyId", Msg: f.What + " " + f.Do}
		}
	}
	return nil
}

// InviteAgain makes another invitation into a space that somebody has: for one that ran out
// or got lost, and for whoever has a new PC. The one before it goes on working for as long as
// it says.
func (a *App) InviteAgain(id string) GivenSpace {
	fail := func(err error) GivenSpace { return GivenSpace{Error: inWords(err)} }
	done, err := workOnNow(id)
	if err != nil {
		return fail(err)
	}
	defer done()
	s, err := a.space(id)
	if err == nil {
		err = stillGiven(s)
	}
	if err != nil {
		return fail(err)
	}
	g, err := asGiven(s)
	if err != nil {
		return fail(err)
	}
	out, letter, err := writeTo(Gift{To: s.To, From: s.From, LimitBytes: s.LimitBytes, Login: g.Login}, config.Repo{URL: s.URL})
	if err != nil {
		return fail(err)
	}
	s.Until = out.Until
	if err := a.sayInSpace(g, &s); err != nil { // which proves that the login gets there
		return fail(err)
	}
	desk.Lock()
	desk.letter = letter
	desk.Unlock()
	return out
}

var errPartGone = errors.New("Part of it is deleted already, so they cannot keep it any more. Take it back again to delete the rest.")

// KeepSpace leaves somebody a space that was to be taken back, as long as nothing in it is
// deleted.
func (a *App) KeepSpace(id string) SpaceAnswer {
	done, err := workOnNow(id)
	if err != nil {
		return refusedChange(err)
	}
	defer done()
	s, err := a.space(id)
	switch {
	case err != nil:
		return refusedChange(err)
	case endingNow(id):
		return refusedChange(errors.New("It is being taken back right now. Stop that first."))
	case s.BackAt.IsZero():
		return SpaceAnswer{Space: a.spaceNow(id, nil)}
	}
	g, err := asGiven(s)
	if err == nil {
		err = untouched(s)
	}
	if err != nil {
		return refusedChange(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
	defer cancel()
	began := time.Now()
	u, err := g.Look(ctx)
	if err != nil {
		return SpaceAnswer{Error: inWords(err)}
	}
	a.saw(s, u, began)
	// Of what they have, the file goes first that says that they have moved in. Another PC of
	// the same owner can have begun with that.
	if u.Theirs && u.Says != nil && u.Says.TakenBack && !u.MovedIn && !u.Empty() {
		return refusedChange(errPartGone)
	}
	if err := a.giveBack(id); err != nil {
		return refusedChange(err)
	}
	return SpaceAnswer{Space: a.spaceNow(id, nil)}
}

// giveBack leaves somebody a space that was to be taken back, for whoever has it to
// themselves. It says again what it said before.
func (a *App) giveBack(id string) error {
	s, err := a.space(id)
	if err == nil {
		err = untouched(s)
	}
	if err != nil {
		return err
	}
	g, err := asGiven(s)
	if err != nil {
		return err
	}
	s.BackAt = time.Time{}
	return a.sayInSpace(g, &s)
}

// untouched is nil for a space in which nothing was deleted to take it back.
func untouched(s config.Space) error {
	switch {
	case !s.EmptyAt.IsZero():
		return fmt.Errorf("Nothing is left of this space. To give %s another one, give them space again.", s.To)
	case !s.ClearedAt.IsZero():
		return errPartGone
	}
	return nil
}

// ForgetSpace takes a space off the list, with the login that is kept for it. At the storage
// nothing changes.
func (a *App) ForgetSpace(id string) string {
	done, err := workOnNow(id)
	if err != nil {
		return err.Error()
	}
	defer done()
	if endingNow(id) {
		return "It is being taken back right now. Wait until that is done."
	}
	s, err := a.space(id)
	if err != nil {
		return ""
	}
	// The login goes first. Without its place on the list, nothing here would lead to it any more.
	if err := dropLogin(s.URL); err != nil {
		return fmt.Sprintf("The login that Spareshelf keeps for it could not be deleted, so it stays on the list: %v. Try again.", err)
	}
	err = a.updateCfg(func(c *config.Config) error {
		c.Spaces = slices.DeleteFunc(c.Spaces, func(o config.Space) bool { return o.URL == s.URL })
		return nil
	})
	if err != nil {
		return err.Error()
	}
	forgetSpace(s.URL)
	return ""
}

// --------------------------------------------------------------- taking it back

// TakeBackSpace deletes everything in a space, after whatever is running now. Nobody can
// bring that back. empty is that its owner was told that there is nothing in it.
//
// Its turn may come only in hours. So the space says from now on that nothing more may be
// stored in it, and what goes in the end is what they saw when they decided that. If they
// think better of it before anything is deleted, it says again what it said before.
func (a *App) TakeBackSpace(id string, empty bool) string {
	if endingNow(id) {
		return "It is being taken back already."
	}
	done, err := workOnNow(id)
	if err != nil {
		return err.Error()
	}
	defer done()
	was, g, err := a.mayTakeBack(id)
	if err != nil {
		return inWords(err)
	}
	s, again := was, !was.BackAt.IsZero()
	if !again {
		ctx, cancel := context.WithTimeout(context.Background(), tryTimeout)
		defer cancel()
		says, err := g.Shut(ctx)
		if err != nil {
			return inWords(err)
		}
		s.ID, s.BackAt = says.ID, time.Now()
		if err := a.noteSpace(s); err != nil {
			return fmt.Sprintf("Spareshelf could not write down that you take it back: %v. Try again.", err)
		}
		desk.Lock()
		if desk.letter != nil && desk.letter.url == s.URL {
			desk.letter = nil // which would only lead to a space that is stopped
		}
		desk.Unlock()
	}
	var dropped func()
	if !again {
		dropped = func() { a.keepAfterAll(id) }
	}
	return runner.add(queued{QueuedJob: QueuedJob{Kind: "delete", Target: theirSpace(s), TargetID: spaceJob(id)},
		run: func(ctx context.Context) { a.takeBack(ctx, id, again, empty) }, dropped: dropped})
}

// keepAfterAll is for a space whose owner took it out of the queue again. The storage may
// take its time to answer, and nobody waits for that.
func (a *App) keepAfterAll(id string) {
	keptSpaces.Store(id, true)
	go func() {
		work := workOn(id)
		work.Lock()
		err := a.giveBack(id)
		work.Unlock()
		keptSpaces.Delete(id)
		if err != nil {
			log.Printf("spaces: one that was not to be taken back after all still says that it is stopped: %v", err)
		}
		spacesChanged()
	}()
}

// mayTakeBack is a space whose contents are nobody's but theirs to lose, and what opens it.
func (a *App) mayTakeBack(id string) (config.Space, storage.Given, error) {
	s, err := a.space(id)
	if err == nil && !s.EmptyAt.IsZero() {
		err = errors.New("This space is taken back already, and Spareshelf leaves alone what is there now.")
	}
	if err != nil {
		return s, storage.Given{}, err
	}
	cfg, err := a.cfg()
	if err != nil {
		return s, storage.Given{}, err
	}
	at := config.Repo{URL: s.URL, Backend: config.BackendOf(s.URL)}
	for _, r := range cfg.Repos {
		own, folder := r.Folder(), at.Folder()
		if storage.Same(r, at) || own != "" && folder != "" && (config.Covers(folder, own) || config.Covers(own, folder)) {
			return s, storage.Given{}, fmt.Errorf("Your storage “%s” is in the same place, so Spareshelf deletes nothing there. If the "+
				"backups in it are %s's, remove “%s” in Settings first.", r.Name, s.To, r.Name)
		}
	}
	g, err := asGiven(s)
	return s, g, err
}

// errMovedIn is why a space is not taken back whose owner was told that it is empty.
var errMovedIn = errors.New("something came into it meanwhile")

// takeBack is the job of TakeBackSpace. again is that it was tried before and did not get to
// the end.
func (a *App) takeBack(ctx context.Context, id string, again, empty bool) {
	work := workOn(id)
	work.Lock()
	defer work.Unlock()
	start := time.Now()
	s, g, err := a.mayTakeBack(id) // once more: it waited for its turn
	if errors.Is(err, errSpaceGone) {
		runner.finish(ctx, true, err.Error())
		return
	}
	may := err == nil
	var taken storage.Taken
	if may {
		runner.progress(ctx, func(j *JobState) { j.Phase = "looking at what is in it" })
		cleared := s.ClearedAt
		taken, err = g.TakeBack(ctx, a.taking(ctx, &s, empty))
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		if !taken.Touched && !s.ClearedAt.Equal(cleared) {
			s.ClearedAt = cleared // it was about to begin with that
			if err := a.noteSpace(s); err != nil {
				log.Printf("spaces: that nothing of %s was deleted could not be written down: %v", theirSpace(s), err)
			}
		}
	}
	kept := false
	look := may && !runner.isClosing() // the page looks by itself once Spareshelf runs again
	switch {
	case err == nil && !taken.Rest:
		seenSpaces(func(all map[string]seenSpace) { delete(all, id) })
		if err := a.emptied(s); err != nil {
			log.Printf("spaces: that %s is taken back could not be written down: %v", theirSpace(s), err)
		} else {
			look = false
		}
	case again || taken.Touched || runner.isClosing():
	case errors.Is(err, errCancelled), errors.Is(err, errMovedIn):
		if err := a.giveBack(id); err != nil {
			log.Printf("spaces: %s still says that it is stopped: %v", theirSpace(s), err)
		} else {
			kept, look = true, false
		}
	}
	if look {
		// What is left, for the list. A job that was cancelled has no context any more.
		after, stop := context.WithTimeout(context.Background(), lookTimeout)
		at := time.Now()
		g.Terms.ID, g.Ending, g.Cleared = s.ID, true, !s.ClearedAt.IsZero()
		if u, err := g.Look(after); err != nil {
			log.Printf("spaces: what is left of %s could not be looked at: %v", theirSpace(s), err)
		} else {
			a.saw(s, u, at)
		}
		stop()
	}
	msg := cameOf(s, taken, kept, err)
	run := history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionDelete, SourceID: spaceJob(id),
		SourceName: theirSpace(s), Repo: s.Repo, Outcome: classify(err, 0), Files: int64(taken.Files), BytesFreed: taken.Bytes,
	}
	if err != nil {
		run.ErrorMessage = msg
	} else if taken.Rest || taken.Older || taken.Binned {
		run.Warnings = []string{msg}
	}
	recordRun(run)
	// One that was called off in time is what they asked for.
	runner.finish(ctx, err != nil && (taken.Touched || !errors.Is(err, errCancelled)), msg)
}

// taking is what taking back the space s tells the settings and the job bar on its way.
func (a *App) taking(ctx context.Context, s *config.Space, empty bool) storage.Taking {
	return storage.Taking{
		Found: func(u storage.Use, note storage.Terms) error {
			if empty && !u.Empty() {
				return errMovedIn
			}
			if s.ID != note.ID { // by which it is known once the note is all there is
				s.ID = note.ID
				if err := a.noteSpace(*s); err != nil {
					return fmt.Errorf("Spareshelf could not write down that you take it back: %w", err)
				}
			}
			runner.progress(ctx, func(j *JobState) { j.Phase, j.Files, j.Bytes = "", int64(u.Files), u.Held }) // deleting, as the job is called
			return nil
		},
		Deleting: func() error {
			s.ClearedAt = time.Now()
			if err := a.noteSpace(*s); err != nil {
				return fmt.Errorf("Spareshelf could not write down that you take it back: %w", err)
			}
			return nil
		},
		Gone: func(size int64) {
			runner.progress(ctx, func(j *JobState) {
				j.Phase = ""
				j.FilesDone++
				j.BytesDone = remote.Plus(j.BytesDone, size)
				if j.Bytes > 0 {
					j.Percent = min(float64(j.BytesDone)/float64(j.Bytes), 1)
				}
			})
		},
		Waits: func() {
			runner.progress(ctx, func(j *JobState) { // without a percentage: nothing gets further meanwhile
				j.Phase, j.Percent = "waiting for a backup of theirs to stop, for up to 3 minutes", 0
			})
		},
	}
}

// cameOf is what came of taking a space back, for whoever did. kept is that they have it
// again as it was.
func cameOf(s config.Space, t storage.Taken, kept bool, err error) string {
	gone := fmt.Sprintf("%s, %s,", count(t.Files, "file", "files"), restic.Size(t.Bytes))
	if err != nil {
		var msg string
		switch {
		case errors.Is(err, errCancelled):
			msg = "Cancelled"
		case errors.Is(err, errMovedIn):
			msg = fmt.Sprintf("There is something in %s now, and there was nothing when you decided to take it back", theirSpace(s))
		default:
			msg = strings.TrimRight(inWords(err), ".")
		}
		switch {
		case kept:
			return fmt.Sprintf("%s. Nothing was deleted, and %s keeps the space.", msg, s.To)
		case !t.Touched:
			return msg + ". Nothing was deleted."
		case t.Files == 0:
			return msg + ". Part of it may be deleted already. Take it back again to delete the rest."
		}
		return fmt.Sprintf("%s. %s had been deleted by then. Take it back again to delete the rest.", msg, gone)
	}
	msg := theirSpace(s) + " is taken back. "
	if t.Files == 0 {
		msg += "There was nothing in it."
	} else {
		msg += gone + " " + plural(t.Files, "was", "were") + " deleted."
	}
	if t.Rest {
		msg += fmt.Sprintf(" %s came in meanwhile, from a backup that was still on its way. Take it back again to delete that too.",
			restic.Size(t.Left))
	}
	if t.Older {
		msg += " The bucket keeps older versions, so all of it is still there and takes up room until you delete the bucket."
	}
	if t.Binned {
		msg += " Deleted files are in a recycle bin there, and take up room until somebody empties it."
	}
	return msg
}
