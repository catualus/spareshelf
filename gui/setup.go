package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/vault"
)

// A new PC is set up from a key stick in one step. The stick already holds
// everything the old PC knew: its SSH keys, its repository passwords and a
// copy of its settings, written beside the keys every time they are copied.
// Before this, the settings were written and never read back, so a new PC
// got its keys and passwords and then three default folders, a missing
// restic and no key vault, and the old PC's setup had to be typed in again.

// SetupState is the first-run checklist on Home: what still has to happen
// before backups on this PC are real. It is only sent while the PC has never
// finished a backup; after that, Home's own problem bars say what is wrong.
type SetupState struct {
	// Restic is the version found, or empty with ResticError saying why.
	Restic      string `json:"restic"`
	ResticError string `json:"resticError,omitempty"`
	// NoStorage is a PC that has not been given anywhere to back up to, as on
	// SourcesView, Repos each repository it has and whether it holds everything
	// that opens it, and SheetsDue as on DashboardView.
	NoStorage bool        `json:"noStorage"`
	Repos     []SetupRepo `json:"repos"`
	SheetsDue []string    `json:"sheetsDue"`
	// Folders are the names of what the schedule backs up by itself, now or as
	// soon as there is somewhere to.
	Folders []string `json:"folders"`
	// Paused is that the schedule backs up nothing until somebody resumes it, and Failed the
	// last backup that was tried, where nothing came of it.
	Paused bool         `json:"paused"`
	Failed *SetupFailed `json:"failed,omitempty"`
	// KeyVault is that there is one, and KeysCopied that it is somewhere else as well.
	KeyVault   bool `json:"keyVault"`
	KeysCopied bool `json:"keysCopied"`
	AutoStart  bool `json:"autoStart"`
	Monitoring bool `json:"monitoring"`
	// MaintenanceKey is that key being here, and NeedsMaintenanceKey any of the
	// storage having a use for it.
	MaintenanceKey      bool `json:"maintenanceKey"`
	NeedsMaintenanceKey bool `json:"needsMaintenanceKey"`
	// Sticks are the plugged-in drives with a key vault on them, which the
	// whole PC can be set up from. One that has copied its own keys cannot be.
	Sticks []SetupStick `json:"sticks"`
	// NewVersion and Version are as on DashboardView.
	NewVersion string `json:"newVersion,omitempty"`
	Version    string `json:"version"`
}

type SetupRepo struct {
	Name     string `json:"name"`
	Password bool   `json:"password"`
	// LentBy is whose storage it is, where somebody gave this PC a part of theirs.
	LentBy string `json:"lentBy,omitempty"`
}

type SetupFailed struct {
	Folder string    `json:"folder"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

type SetupStick struct {
	Root  string `json:"root"`
	Label string `json:"label"`
}

// freshInstall is a PC that has never finished a backup and never copied its
// keys anywhere: one that setting up from a stick cannot take anything from.
//
// A key vault without a copy counts for nothing here. The checklist offers to set
// one up, and whoever did so before the stick was at hand had shut themselves out.
func freshInstall(cfg *config.Config) bool { return !keysCopied(cfg) && neverBackedUp() }

func keysCopied(cfg *config.Config) bool { return cfg.Keys != nil && len(cfg.Keys.Copies) > 0 }

func neverBackedUp() bool {
	logf, err := history.Default()
	if err != nil {
		return false
	}
	good, err := logf.LastGoodBySource(history.ActionBackup)
	return err == nil && len(good) == 0
}

// Setup is the checklist, or nil once the PC has finished a backup. Copying the keys, which
// is on it, was the end of it as well, whatever else was still to do.
func (a *App) Setup() *SetupState {
	cfg, err := a.cfg()
	if err != nil || !neverBackedUp() {
		return nil
	}
	var s SetupState
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if v, err := restic.BinaryVersion(ctx, cfg.ResticBinary); err == nil {
		s.Restic = v
	} else {
		s.ResticError = errNoRestic.Error()
	}
	s.NoStorage, s.SheetsDue = cfg.FirstBackupRepo() == "", cfg.SheetsDue()
	for _, r := range cfg.Repos {
		if r.TakenBack == nil {
			s.Repos = append(s.Repos, SetupRepo{Name: r.Name, Password: missingSecret(r) == "", LentBy: r.LentBy})
		}
	}
	for _, src := range cfg.Sources {
		if r := cfg.Resolve(src); comesByItself(r) && !cfg.Settings.SchedulePaused {
			s.Folders = append(s.Folders, r.Name)
		}
	}
	s.Paused, s.Failed = cfg.Settings.SchedulePaused, lastFailed(cfg)
	s.NewVersion, s.Version = versions.notice(cfg), buildVersion
	s.NeedsMaintenanceKey = maintenance.NeedsKey(cfg.Repos)
	s.KeyVault, s.KeysCopied = cfg.Keys != nil, keysCopied(cfg)
	s.AutoStart = autoStartEnabled()
	s.Monitoring = cfg.Settings.HealthchecksURL != ""
	if k := cfg.Settings.MaintenanceKey; k != "" {
		_, err := os.Stat(k)
		s.MaintenanceKey = err == nil
	}
	for _, d := range listDrives() {
		if d.HasVault && !s.KeysCopied {
			s.Sticks = append(s.Sticks, SetupStick{Root: d.Root, Label: d.Name()})
		}
	}
	return &s
}

// lastFailed is the newest failure among the folders whose last backup failed, or nil.
func lastFailed(cfg *config.Config) (f *SetupFailed) {
	logf, err := history.Default()
	if err != nil {
		return nil
	}
	last, err := logf.LastBySource(history.ActionBackup)
	if err != nil {
		return nil
	}
	for _, src := range cfg.Sources {
		if r := last[src.ID]; r.Outcome == history.OutcomeFailed && (f == nil || r.Started.After(f.At)) {
			f = &SetupFailed{Folder: src.Name, At: r.Started, Reason: r.ErrorMessage}
		}
	}
	return f
}

// StickSetup is what setting up from a stick did.
type StickSetup struct {
	Error string `json:"error,omitempty"`
	// Message is several paragraphs, with an empty line between them.
	Message string `json:"message,omitempty"`
	// Ask is set when nothing has been done yet: the PCs that copied their settings
	// to the stick, for the page to ask whose to take and what this one is to it.
	Ask []StickPC `json:"ask,omitempty"`
	// Missing names the folders the old PC backed up that are not on this
	// one. They stay in the list, shown as missing, so their backups can be
	// restored into place or the folder removed.
	Missing []string `json:"missing,omitempty"`
}

// StickPC is a PC whose settings a stick holds.
type StickPC struct {
	Name    string    `json:"name"`
	At      time.Time `json:"at"` // when it copied them
	Folders []string  `json:"folders,omitempty"`
	// Problem is why its settings cannot be read, so that it cannot be taken.
	Problem string `json:"problem,omitempty"`
	// SameName is this PC being called that as well, and Account the folders being
	// of somebody else who has an account on it.
	SameName bool `json:"sameName,omitempty"`
	Account  bool `json:"account,omitempty"`
	// Apart is the name this PC's backups get where both stay in use.
	Apart string `json:"apart"`
	// Likely is the answer to go by where nothing else is known, if one is likely.
	Likely string `json:"likely,omitempty"`
}

// What a PC set up from another's stick is to that one, as the page answers.
const (
	setupReplaces = "replaces" // it takes the other's place, and its backups carry on
	setupBeside   = "beside"   // both stay in use, each with backups of its own
)

// fromNewer is what there is to do about settings on a stick that this Spareshelf is too old for.
const fromNewer = "from a newer Spareshelf. Install that one here, then try again"

// whoseSetup is the PCs whose settings are in snaps, the one that copied last first.
func whoseSetup(ctx context.Context, cfg *config.Config, repo *restic.Repo, snaps []restic.Snapshot) []StickPC {
	apart := cfg.Apart(hostsOf(snaps))
	out := make([]StickPC, len(snaps))
	for i, s := range snaps {
		computer, _, _ := strings.Cut(s.Hostname, " (") // the rest is whose account it was, see config.NewPC
		p := StickPC{Name: s.Hostname, At: s.Time, Apart: apart, SameName: strings.EqualFold(computer, config.ThisPC())}
		theirs, err := settingsIn(ctx, repo, s.ID)
		if err != nil {
			log.Printf("setup: the settings that %s copied could not be read: %v", s.Hostname, err)
			p.Problem = "its settings on the stick can't be read"
			if _, newer := errors.AsType[*config.NewerError](err); newer {
				p.Problem = "its settings on the stick are " + fromNewer
			}
		} else {
			var paths []string
			for _, f := range theirs.Sources {
				p.Folders, paths = append(p.Folders, f.Name), append(paths, f.Paths...)
			}
			p.Account = p.SameName && config.OthersHere(paths)
		}
		switch {
		case p.Account:
			p.Likely = setupBeside
		case p.SameName:
			p.Likely = setupReplaces // the same PC, set up again
		}
		out[i] = p
	}
	slices.SortStableFunc(out, func(a, b StickPC) int { return b.At.Compare(a.At) })
	return out
}

func hostsOf(snaps []restic.Snapshot) []string {
	out := make([]string, len(snaps))
	for i, s := range snaps {
		out[i] = s.Hostname
	}
	return out
}

// SetUpFromStick gives this PC the setup of one that copied its keys to a stick:
// it restores that PC's keys, stores its repository passwords, and replaces
// this PC's settings with the copy on the stick, with the old user folder
// moved to this one. Folders, storage and keys already added here are kept.
//
// from names that PC, since several can copy to one stick, and as says whether this
// one replaces it or is used beside it. Without both answers nothing is changed, and
// Ask comes back: the two store backups differently, and taking the wrong one for
// granted either starts every folder's history again or mixes two PCs' backups into
// one. The name alone does not say either: a second account on the same PC has the
// same one, and so has a copy of a PC.
//
// It is refused on a PC that has finished a backup or has copied its own keys, where
// replacing the settings would throw away what this PC already does; the
// Keys screen restores keys and passwords there without touching settings.
//
// What cannot be put back is named, and is no reason to do without the rest. This is
// the only way to the settings, and the Keys screen can bring a key back any time.
func (a *App) SetUpFromStick(root, password, from, as string) StickSetup {
	fail := func(err error) StickSetup { return StickSetup{Error: strings.TrimSuffix(err.Error(), ".")} }
	unread := func(err error) StickSetup { return fail(errors.New(copyError(err))) }
	unlock, err := a.lockKeys()
	if err != nil {
		return fail(err)
	}
	defer unlock()
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	if !freshInstall(cfg) {
		return fail(errors.New("this PC has backups of its own already, or has copied its keys somewhere, so its settings are " +
			"not replaced. To bring back keys and passwords only, use Restore on the Keys page"))
	}
	if !vault.HasUSBVault(root) {
		return fail(fmt.Errorf("there is no key vault on %s", root))
	}
	if runner.busy() { // with settings that would be other ones by the end of it
		return fail(errors.New("something is running or waiting its turn. Try again when that is done"))
	}
	label, serial, err := volumeOf(root)
	if err != nil {
		return fail(fmt.Errorf("read the drive at %s: %w", root, err))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	bin, copied, err := usableRestic(ctx, cfg.ResticBinary, root)
	if err != nil {
		return fail(err)
	}
	work := *cfg
	work.ResticBinary = bin
	repo := vaultRepo(&work, vault.USBRepo(root), password, false)

	// The settings first: a stick without them was written by a Spareshelf
	// from before they were copied, and setting up from it would leave the
	// default folders where the old PC's should be.
	snaps, err := vault.Latest(ctx, repo, vault.TagSettings)
	if err != nil {
		return unread(err)
	}
	if len(snaps) == 0 {
		return fail(errors.New("that stick holds no copy of Spareshelf's settings: copy the keys to it again from the old PC, then try again"))
	}
	i := slices.IndexFunc(snaps, func(s restic.Snapshot) bool { return strings.EqualFold(s.Hostname, from) })
	if i < 0 || as != setupReplaces && as != setupBeside {
		return StickSetup{Ask: whoseSetup(ctx, cfg, repo, snaps)}
	}
	snap := snaps[i]
	data, err := vault.ReadSettings(ctx, repo, snap.ID)
	if err != nil {
		return unread(err)
	}
	asThere := func(string) (*config.Config, error) { return config.Parse(data) }
	next, err := asThere("")
	if _, newer := errors.AsType[*config.NewerError](err); newer {
		return fail(errors.New("the settings on that stick are " + fromNewer))
	}
	if err != nil {
		return fail(fmt.Errorf("the settings on that stick could not be read: %w", err))
	}

	// What it is called is in its settings, or, where they were written by a
	// Spareshelf that did not keep a name there, on the copy of them.
	other := cmp.Or(next.PC, snap.Hostname)
	next.TakeOver()
	next.ResticBinary = bin
	theirs := whatIn(next)
	about := []string{}
	if as == setupReplaces {
		next.PC = other
	} else {
		about = keepApart(next, other, cfg.Apart(hostsOf(snaps)))
	}

	// Every key that PC copied, each from the newest copy of it. A stick two
	// PCs copy to holds both their C:\Users\<name>\.ssh, and here the two
	// would land in the same folder, one key over the other.
	repo.Host, repo.Here = snap.Hostname, next.Here
	keys, err := keysOn(ctx, repo, next)
	if err != nil {
		return unread(err)
	}
	got, kerr := putBack(ctx, repo, keys.take, vault.RestoreOptions{InUse: signsInWith(cfg), Except: keys.except})
	ps, perr := copiedPasswords(ctx, next, repo, asThere, "")
	if kerr != nil && perr != nil && !errors.Is(perr, errNoPasswords) {
		if n := got.Written; n > 0 {
			kerr = fmt.Errorf("%w. %s back by then, and nothing else was changed", kerr, count(n, "key file was", "key files were"))
		}
		return fail(kerr)
	}

	var stored storedPasswords
	var added, stays []string
	if err := a.updateCfg(func(c *config.Config) error {
		// This PC's own storage before the passwords, because it has its password
		// already, and no other may be put in its place.
		store, err := secrets.DefaultStore()
		if err != nil {
			return err
		}
		stick := len(next.Repos)
		names, same, kept := keepStorage(next, c, as == setupBeside)
		stays = append(kept, keepFolders(next, c, names)...)
		keepSpaces(next, c, names)
		stays = append(stays, keepKeys(next, c)...)
		apartFrom(next, store, ps, stick, same)
		if perr == nil {
			if added, perr = placePasswords(next, ps, got.Beside); perr == nil {
				stored, perr = storePasswords(ps)
			}
		}
		useBeside(next, got.Beside, stick, same)
		if next.Keys != nil {
			for i := range next.Keys.Items {
				// One that is here was not removed from this PC.
				if it := &next.Keys.Items[i]; !it.RemovedAt.IsZero() {
					if _, err := os.Stat(it.Path); err == nil {
						it.RemovedAt = time.Time{}
					}
				}
			}
			dates := maps.Clone(stored.filled)
			maps.Copy(dates, stored.same)
			passwords := len(dates) > 0
			maps.DeleteFunc(dates, func(repo string, _ time.Time) bool { // with where that was, and no longer is
				r, _ := next.Repo(repo)
				return r.MovedAt.After(snap.Time)
			})
			next.Keys.Record(config.KeyCopy{Where: config.CopyUSB, Label: vault.Drive{Root: root, Label: label}.Name(), Serial: serial,
				Snapshot: keys.newest, At: snap.Time, Items: keys.holds(got), Passwords: passwords, PasswordRepos: dates,
				Fault: keys.fault, Broken: keys.fault == config.FaultDamaged, Vault: vault.Openers(root)})
		}
		*c = *next
		return nil
	}); err != nil {
		return fail(fmt.Errorf("the keys and passwords are back, but the settings could not be saved: %w", err))
	}
	invalidateViews()
	// What is in the storage it now has is what most screens go by, whether a
	// new folder's name is taken there among them.
	go files.relist()
	sched.kick()

	if len(stays) > 0 {
		about = append(about, "What you had already added on this PC stays: "+strings.Join(stays, ", ")+".")
	}
	about = append(about, otherPlaces(next)...)
	about = append(about, "\n\n")

	about = append(about, filesBack(got, "key file", "key files"))
	about = append(about, aboutKeys(got)...)
	n := 0
	for _, l := range got.Left {
		if !l.Damaged {
			n++
		}
	}
	if n > 0 {
		about = append(about, fmt.Sprintf("Once that is put right, Restore on the Keys page brings %s back.", plural(n, "it", "them")))
	}
	if kerr != nil {
		about = append(about, fmt.Sprintf("Not every key could be read from the stick (%s). Restore on the Keys page tries it again.",
			strings.TrimSuffix(copyError(kerr), ".")))
	}
	if n := len(keys.stay); n > 0 {
		about = append(about, fmt.Sprintf("On the stick alone %s %s: %s had removed %s from the PC or from its list. "+
			"Restore on the Keys page brings %s back.", plural(n, "stays", "stay"), someOf(keys.stay), other,
			plural(n, "it", "them"), plural(n, "it", "them")))
	}
	about = append(about, "\n\n")

	switch {
	case errors.Is(perr, errNoPasswords):
		if len(next.Repos) > 0 {
			about = append(about, other+" copied no storage passwords to this stick. Type each on its row in Settings: it is on the recovery sheet.")
		}
	case perr != nil:
		about = append(about, aboutPasswords(stored, added)...)
		about = append(about, fmt.Sprintf("The passwords of your storage did not all come back (%s). Restore on the Keys page tries it again, "+
			"or type each on its row in Settings.", strings.TrimSuffix(perr.Error(), ".")))
	case len(ps) > 0:
		about = append(about, aboutPasswords(stored, added)...)
	}
	about = append(about, "\n\n", shutSpaces(next))
	if copied {
		about = append(about, "\n\n", "restic was copied from the stick to "+bin+".")
	}

	first := fmt.Sprintf("This PC now has the settings that %s had on %s", other, snap.Time.Local().Format("2 January 2006"))
	if theirs != "" {
		first += ": " + theirs
	}
	first += ". What was changed there after that isn't among them."

	var missing []string
	for _, s := range next.Sources {
		if s.Archived {
			continue
		}
		for _, p := range s.Paths {
			if _, err := os.Stat(p); err != nil {
				missing = append(missing, s.Name)
				break
			}
		}
	}
	return StickSetup{Message: paragraphs(append([]string{first, "\n\n"}, about...)), Missing: missing}
}

// paragraphs joins sentences, a new paragraph beginning after each "\n\n" among them.
func paragraphs(say []string) string {
	var out []string
	for len(say) > 0 {
		end := slices.Index(say, "\n\n")
		one := say
		if say = nil; end >= 0 {
			one, say = one[:end], one[end+1:]
		}
		if s := strings.Join(slices.DeleteFunc(slices.Clone(one), func(s string) bool { return s == "" }), " "); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n\n")
}

// shutSpaces says which of the spaces that were given to others this PC does not get in to, or
// "". The login of one is kept on the PC that gave it, and no copy on a stick has it.
func shutSpaces(c *config.Config) string {
	var shut []string
	to := ""
	for _, s := range c.Spaces {
		if _, err := asGiven(s); errors.Is(err, errNoLogin) {
			shut, to = append(shut, theirSpace(s)), s.To
		}
	}
	switch len(shut) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("The login of %s is not on the stick. Spareshelf needs it to look into that space or to change anything "+
			"about it: type the one that %s signs in with, in Settings under “Spaces you gave”.", shut[0], to)
	}
	return fmt.Sprintf("The logins of %s are not on the stick. Spareshelf needs them to look into those spaces or to change anything "+
		"about them: type the one that each of them signs in with, in Settings under “Spaces you gave”.", named(shut))
}

// whatIn is what settings have in them, or "".
func whatIn(c *config.Config) string {
	var has []string
	if n := len(c.Sources); n > 0 {
		has = append(has, count(n, "folder", "folders"))
	}
	if len(c.Repos) > 0 {
		var names []string
		for _, r := range c.Repos {
			names = append(names, r.Name)
		}
		has = append(has, "the storage "+named(names))
	}
	return strings.Join(has, " and ")
}

// otherPlaces names the folders that Windows keeps somewhere else here than on the PC the
// settings are from.
func otherPlaces(c *config.Config) (say []string) {
	home, _ := os.UserHomeDir()
	for _, s := range c.Sources {
		if len(s.Paths) != 1 || s.Archived || strings.EqualFold(filepath.Clean(s.Paths[0]), filepath.Clean(home)) {
			continue
		}
		if slices.ContainsFunc(c.Moved, func(m config.Move) bool { return strings.EqualFold(m.To, s.Paths[0]) }) {
			say = append(say, fmt.Sprintf("Windows keeps %s in %s on this PC, so that is what is backed up.", s.Name, s.Paths[0]))
		}
	}
	return say
}

// stickKeys is what a stick has of the keys that settings on it look after.
type stickKeys struct {
	take []chosenKey
	// stay is the names of those that do not come back, and except where on this PC they
	// would be, inside something that does.
	stay, except []string
	newest       string // the last snapshot of keys
	fault        string // of the copy, as KeyCopy has it
	items        map[string]config.Fingerprint
	at           map[string]string // where each of items is
}

// keysOn finds which keys come back with the settings in c, all of whose paths are this
// PC's by now: those that they look after, and whatever its storage is opened with.
//
// A key that had been taken off the old PC, to be on sticks alone, was back on a disk
// after this without a word, and so was one that had been taken off the list there.
func keysOn(ctx context.Context, repo *restic.Repo, c *config.Config) (stickKeys, error) {
	out := stickKeys{items: map[string]config.Fingerprint{}, at: map[string]string{}}
	held, err := vault.Holding(ctx, repo)
	if err != nil {
		return out, err
	}
	held = slices.DeleteFunc(held, func(h vault.Held) bool { return h.PC != "" })
	if len(held) > 0 {
		out.newest = held[0].Snapshot.ID
	}
	listed := map[string][]vault.Entry{}
	for _, h := range held {
		if _, ok := listed[h.Snapshot.ID]; !ok {
			if listed[h.Snapshot.ID], err = vault.Contents(ctx, repo, h.Snapshot.ID); err != nil {
				return out, err
			}
			if slices.ContainsFunc(listed[h.Snapshot.ID], func(e vault.Entry) bool { return e.Damaged }) {
				out.fault = config.FaultDamaged
			}
		}
	}

	needs := signInKeys(c.Repos)
	var items []config.KeyItem
	if c.Keys != nil {
		items = c.Keys.Items
	}
	off := func(it config.KeyItem) bool {
		return it.USBOnly && !it.RemovedAt.IsZero() &&
			!slices.ContainsFunc(needs, func(key string) bool { return config.Covers(it.Path, key) })
	}
	for _, it := range items {
		if off(it) {
			out.except = append(out.except, it.Path)
		}
	}
	comes := func(at string) bool {
		return slices.ContainsFunc(out.take, func(k chosenKey) bool { return config.Covers(k.at, at) }) &&
			!slices.ContainsFunc(out.except, func(p string) bool { return config.Covers(p, at) })
	}
	take := func(h vault.Held, at string) {
		if !comes(at) {
			out.take = append(out.take, chosenKey{held: h, path: h.Was(at), at: at})
		}
	}
	for _, h := range held {
		for _, it := range items {
			switch {
			case off(it):
			case config.Covers(it.Path, h.At):
				take(h, h.At)
			case config.Covers(h.At, it.Path):
				take(h, it.Path)
			}
		}
	}
	if key := c.Settings.MaintenanceKey; key != "" {
		needs = append(needs, key)
	}
	for _, key := range needs {
		for _, at := range []string{key, key + ".pub"} {
			if h, ok := vault.HolderOf(held, at); ok && !slices.ContainsFunc(out.except, func(p string) bool { return config.Covers(p, at) }) {
				take(h, at)
			}
		}
	}

	seen := map[string]bool{}
	for _, h := range held {
		var left []string
		all := true
		for _, e := range listed[h.Snapshot.ID] {
			at := repo.Place(e.Path)
			switch key := strings.ToLower(at); {
			case !config.Covers(h.Root, e.Path) || seen[key]:
			case comes(at):
				all = false
			default:
				seen[key] = true
				left = append(left, filepath.Base(at))
			}
		}
		if len(left) == 0 {
			continue
		}
		if it, ok := itemAt(c, repo, h.At); ok && all {
			left = []string{it.Name}
		} else if all {
			left = []string{filepath.Base(h.At)}
		}
		for _, name := range left {
			if !slices.Contains(out.stay, name) {
				out.stay = append(out.stay, name)
			}
		}
	}

	for _, it := range items {
		h, ok := vault.HolderOf(held, it.Path)
		if !ok {
			continue
		}
		if fp := vault.InCopy(repo, listed[h.Snapshot.ID], it.Path); fp.Files > 0 {
			out.items[it.ID], out.at[it.ID] = fp, it.Path
		}
	}
	return out, nil
}

// holds is what the record of the stick says that it has of each key, once got is back.
// Where that is the very same as what is here now, it is what is here that it goes by: a
// key that was here already has the date it had here.
func (k stickKeys) holds(got vault.Restored) map[string]config.Fingerprint {
	other := func(path string) bool {
		in := func(f vault.File) bool { return config.Covers(path, f.From) || config.Covers(path, f.To) }
		return slices.ContainsFunc(got.Beside, in) || slices.ContainsFunc(got.Unprotect, in) ||
			slices.ContainsFunc(got.Left, func(l vault.Left) bool { return in(l.File) })
	}
	for id, fp := range k.items {
		here, ok, err := vault.Fingerprint(k.at[id])
		if err == nil && ok && here.Files == fp.Files && here.Bytes == fp.Bytes && !other(k.at[id]) {
			k.items[id] = here
		}
	}
	return k.items
}

// keepApart turns another PC's settings into ones for a PC used beside it, whose backups
// go by name, and says what that leaves out.
//
// What it archived stays with it: the archive is the only copy of a folder
// that was on that PC, and with two PCs listing it, deleting it on one would
// take it from the other. So does its Healthchecks address, which goes on
// hearing from whichever PC is on and so never says that one of them stopped.
func keepApart(c *config.Config, other, name string) []string {
	c.PC = name
	for i := range c.Repos {
		c.Repos[i].PC = "" // what the other goes by there
	}
	said := []string{fmt.Sprintf("Its backups are kept apart from %s's, which are in Files under that name.", other)}
	if !strings.EqualFold(name, config.ThisPC()) {
		said = []string{fmt.Sprintf("Its backups go by the name “%s”, apart from %s's, which are in Files under that name.", name, other)}
	}
	var archived []string
	c.Sources = slices.DeleteFunc(c.Sources, func(s config.Source) bool {
		if s.Archived {
			archived = append(archived, s.Name)
		}
		return s.Archived
	})
	if len(archived) > 0 {
		said = append(said, fmt.Sprintf("What %s archived stays with it: %s.", other, strings.Join(archived, ", ")))
	}
	if c.Settings.HealthchecksURL != "" {
		c.Settings.HealthchecksURL = ""
		said = append(said, "Monitoring is off here, because one check can't tell which of two PCs stopped: "+
			"make another in Healthchecks.io and add it in Settings.")
	}
	return said
}

// keepStorage adds to next, the settings from a stick, the storage that someone
// had written into this PC's own, and returns what to call it in a message.
// names is what each of this PC's is called in next, and same the places in next
// of storage that both have.
//
// How this PC gets into such storage was tried here, so that is what counts. beside
// is a PC that has backups of its own, under the name that it settled on there.
func keepStorage(next, here *config.Config, beside bool) (names map[string]string, same map[int]bool, kept []string) {
	names, same = map[string]string{}, map[int]bool{}
	found := make([]int, len(here.Repos)) // before anything in next is another's
	for i, r := range here.Repos {
		found[i] = entryOf(next.Repos, r)
	}
	for i, r := range here.Repos {
		if at := found[i]; at >= 0 {
			n := &next.Repos[at]
			names[r.Name], same[at] = n.Name, true
			n.ID = cmp.Or(n.ID, r.ID)
			if !storage.Same(*n, r) { // it has moved, and the stick has where it was
				n.MovedAt = time.Now()
			}
			n.URL, n.Backend, n.Options, n.Drive = r.URL, r.Backend, r.Options, r.Drive
			n.Was = append(n.Was, r.Was...)
			n.Secret, n.Account = r.Secret, r.Account
			// The recovery sheet that was kept here counts, unless there is a better one: that of
			// the other PC, where this one's is only on it.
			if well := !n.SheetDue && n.SheetAmiss == ""; !r.SheetDue && !(well && r.SheetAmiss == config.SheetHere) {
				n.SheetDue, n.SheetAmiss = false, r.SheetAmiss
			}
			if beside {
				n.PC = r.PC
			}
			continue
		}
		was, said := r.Name, "the storage "+r.Name
		r.Name = config.Unused(was, func(name string) bool { _, taken := next.Repo(name); return taken })
		if r.Name != was {
			said += " (now " + r.Name + ")"
		}
		names[was], kept = r.Name, append(kept, said)
		next.Repos = append(next.Repos, r)
	}
	return names, same, kept
}

// apartFrom gives the passwords of a stick's storage, the first of c's, names that
// nothing on this PC has: neither its own storage, which has its password already, nor
// one that was removed here and whose password is still in the store. same is what is
// this PC's as well.
func apartFrom(c *config.Config, store *secrets.Store, ps []copiedPassword, stick int, same map[int]bool) {
	for i := range c.Repos[:stick] {
		if same[i] {
			continue
		}
		r := &c.Repos[i]
		var with copiedPassword
		for _, p := range ps {
			if p.repo.Name == r.Name && p.repo.Secret == r.Secret {
				with = p
			}
		}
		others := 0
		for _, o := range c.Repos {
			if o.Secret == r.Secret {
				others++
			}
		}
		if r.Secret == "" || others > 1 || leftOver(store, *r, with.password, with.account) {
			r.Secret = freeSecret(c, store, r.Name)
		}
	}
}

// useBeside has everything that came from the stick, which is the first of c's storage
// but for same, go by the names that its keys got beside this PC's own. They are looked
// after under those as well.
func useBeside(c *config.Config, beside []vault.File, stick int, same map[int]bool) {
	for i := range c.Repos[:stick] {
		if !same[i] {
			signInWith(&c.Repos[i], beside)
		}
	}
	for _, f := range beside {
		if strings.EqualFold(filepath.Clean(c.Settings.MaintenanceKey), filepath.Clean(f.From)) {
			c.Settings.MaintenanceKey = f.To
		}
		if c.Keys == nil || strings.EqualFold(filepath.Ext(f.From), ".pub") ||
			slices.ContainsFunc(c.Keys.Items, func(it config.KeyItem) bool { return config.Covers(it.Path, f.To) }) {
			continue
		}
		name := filepath.Base(f.To)
		it := config.KeyItem{ID: c.Keys.FreeID(name), Name: name, Path: f.To}
		for _, o := range c.Keys.Items {
			if config.Covers(o.Path, f.From) {
				it.USBOnly, it.USBOnlySince, it.Policy = o.USBOnly, o.USBOnlySince, o.IsPolicy()
			}
		}
		c.Keys.Items = append(c.Keys.Items, it)
	}
}

// keepFolders adds to next, the settings from a stick, the folders that someone
// had put on this PC's own list, and returns their names. They go on to the
// storage they were to go to; names is what each is called in next. What the
// stick has as well is left to it, and so are the folders Spareshelf starts out
// with, unless something about them was changed.
//
// Nothing had been backed up here yet, so taking the stick's settings was
// thought to lose nothing. It took these off the list without a word.
func keepFolders(next, here *config.Config, names map[string]string) (kept []string) {
	given := config.Default("").Sources
	for _, s := range here.Sources {
		if slices.ContainsFunc(given, func(d config.Source) bool { return reflect.DeepEqual(d, s) }) {
			continue
		}
		if !slices.ContainsFunc(s.Paths, func(p string) bool { _, ok := onList(next, []string{p}); return !ok }) {
			continue
		}
		var to []string
		for _, repo := range here.Resolve(s).Storages() {
			to = append(to, names[repo])
		}
		if _, ok := next.Category(s.Category); !ok && len(next.Categories) > 0 {
			s.Category = next.Categories[0].ID
		}
		if s.Repo, s.Also = "", nil; len(to) > 0 && !slices.Equal(to, next.Resolve(s).Storages()) {
			s.Repo, s.Also = to[0], to[1:]
		}
		var also map[string]string
		for repo, snapshot := range s.ArchivedAlso {
			if also == nil {
				also = map[string]string{}
			}
			also[names[repo]] = snapshot
		}
		s.ArchivedAlso = also
		var gone []string
		for _, repo := range s.ArchiveGone {
			gone = append(gone, names[repo])
		}
		s.ArchiveGone = gone
		var going map[string]string
		for repo, snapshot := range s.ArchiveGoing {
			if going == nil {
				going = map[string]string{}
			}
			going[names[repo]] = snapshot
		}
		s.ArchiveGoing = going
		s.ID = files.freeID(next, s)
		next.Upsert(s)
		kept = append(kept, s.Name)
	}
	return kept
}

// keepSpaces adds to next, the settings from a stick, what was given away here of
// this PC's storage. names is what each of that is called in next. Where the stick has
// the same one, it is the later that holds.
func keepSpaces(next, here *config.Config, names map[string]string) {
	for _, s := range here.Spaces {
		if !slices.ContainsFunc(next.Spaces, func(o config.Space) bool { return o.URL == s.URL && o.GivenAt.After(s.GivenAt) }) {
			s.Repo = names[s.Repo]
			next.Give(s)
		}
	}
}

// keepKeys adds to next, the settings from a stick, the keys that this PC looked after
// itself, none of which was copied anywhere yet, and returns what to call them in a
// message. What was to be kept on USB only here stays so.
func keepKeys(next, here *config.Config) (kept []string) {
	if here.Keys == nil {
		return nil
	}
	if next.Keys == nil {
		next.Keys = &config.KeyVault{RepoPasswords: here.Keys.RepoPasswords}
	}
	v := next.Keys
	v.URL = cmp.Or(v.URL, here.Keys.URL)
	for _, it := range here.Keys.Items {
		if i := slices.IndexFunc(v.Items, func(o config.KeyItem) bool {
			return strings.EqualFold(filepath.Clean(o.Path), filepath.Clean(it.Path))
		}); i >= 0 {
			if o := &v.Items[i]; it.USBOnly && !o.USBOnly {
				o.USBOnly, o.USBOnlySince = true, it.USBOnlySince
			}
			continue
		}
		if slices.ContainsFunc(v.Items, func(o config.KeyItem) bool {
			return config.Covers(o.Path, it.Path) && (o.USBOnly || !it.USBOnly)
		}) {
			continue
		}
		it.ID = v.FreeID(it.Name)
		v.Items, kept = append(v.Items, it), append(kept, "the key "+it.Name)
	}
	return kept
}

// usableRestic is a restic that runs: the configured one, or else the copy
// every stick carries beside its vault, put in Spareshelf's own folder so it
// stays once the stick is unplugged.
func usableRestic(ctx context.Context, bin, root string) (string, bool, error) {
	if _, err := restic.BinaryVersion(ctx, bin); err == nil {
		return bin, false, nil
	}
	src := filepath.Join(root, vault.FolderOn(root), "restic.exe")
	dst, err := home.Local("restic.exe")
	if err != nil {
		return "", false, errors.New("restic isn't installed, and there is nowhere to copy the stick's to")
	}
	if err := copyFile(src, dst); err != nil {
		return "", false, fmt.Errorf("restic isn't installed, and the stick's copy could not be used: %w", err)
	}
	if _, err := restic.BinaryVersion(ctx, dst); err != nil {
		return "", false, fmt.Errorf("the restic on the stick does not run here: %w", err)
	}
	return dst, true, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".restic-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// count is "1 folder", "3 folders".
func count(n int, one, many string) string {
	return fmt.Sprintf("%d %s", n, plural(n, one, many))
}
