package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// What a copy of the keys has besides them, and what comes of putting them back. Restoring on
// the Keys page and setting this PC up from a stick have it in common.

// lookUp finds the settings that a PC copied to a stick beside its keys. Nil is that it
// copied none: the first sticks have no settings on them, and the online copy never does.
type lookUp func(host string) (*config.Config, error)

// theirSettings reads them, each once and not before somebody asks.
func theirSettings(ctx context.Context, repo *restic.Repo, where string) lookUp {
	all := sync.OnceValues(func() ([]restic.Snapshot, error) {
		if where != config.CopyUSB {
			return nil, nil
		}
		return vault.Latest(ctx, repo, vault.TagSettings)
	})
	read := map[string]lookUp{}
	return func(host string) (*config.Config, error) {
		key := strings.ToLower(host)
		if read[key] == nil {
			once := sync.OnceValues(func() (*config.Config, error) {
				snaps, err := all()
				i := slices.IndexFunc(snaps, func(s restic.Snapshot) bool { return strings.EqualFold(s.Hostname, host) })
				if err != nil || i < 0 {
					return nil, err
				}
				return settingsIn(ctx, repo, snaps[i].ID)
			})
			read[key] = func(string) (*config.Config, error) { return once() }
		}
		return read[key](host)
	}
}

// settingsIn reads the settings in one snapshot of them.
func settingsIn(ctx context.Context, repo *restic.Repo, snapshot string) (*config.Config, error) {
	data, err := vault.ReadSettings(ctx, repo, snapshot)
	if err != nil {
		return nil, err
	}
	return config.Parse(data)
}

// homed is cfg with every key that is in the folder of a user whom this PC does not have in
// this user's, which is where it comes back to. Settings that were brought here by hand have
// them as they were on the old PC.
func homed(cfg *config.Config) *config.Config {
	if cfg.Keys == nil {
		return cfg
	}
	c, keys := *cfg, *cfg.Keys
	keys.Items = slices.Clone(keys.Items)
	for i := range keys.Items {
		keys.Items[i].Path = config.HomeFor(keys.Items[i].Path)
	}
	c.Keys = &keys
	return &c
}

// signInKeys is the private keys that storage is signed in to with.
func signInKeys(repos []config.Repo) (keys []string) {
	for _, r := range repos {
		for _, o := range r.Options {
			config.InOption(o, func(path string) string {
				keys = append(keys, filepath.Clean(path))
				return path
			})
		}
	}
	return keys
}

// signsInWith reports one of those of this PC. Another PC's key has the same name where
// Spareshelf made both, and the storage here does not take it.
func signsInWith(cfg *config.Config) func(path string) bool {
	keys := append(signInKeys(cfg.Repos), cfg.Settings.MaintenanceKey)
	return func(path string) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, filepath.Clean(path)) })
	}
}

// signIns is the key files on this PC that Spareshelf signs in with, and what for.
func signIns(cfg *config.Config) (out []vault.SignIn) {
	add := func(path, what string) {
		i := slices.IndexFunc(out, func(k vault.SignIn) bool { return strings.EqualFold(k.Path, path) })
		if i < 0 {
			// The program that signs in is named in the same place. A key that is on another
			// PC does not go with this one, and nobody waits here for one that is off.
			if restic.OnNetwork(path) || !vault.HasPrivateKey(path) {
				return
			}
			i, out = len(out), append(out, vault.SignIn{Path: path})
		}
		if !slices.Contains(out[i].For, what) {
			out[i].For = append(out[i].For, what)
		}
	}
	for _, r := range cfg.Repos {
		for _, path := range signInKeys([]config.Repo{r}) {
			add(path, "“"+r.Name+"”")
		}
	}
	if key := cfg.Settings.MaintenanceKey; key != "" {
		add(filepath.Clean(key), "cleanups")
	}
	return out
}

// keysKnown is what the vault's status goes by besides its own records.
func keysKnown(cfg *config.Config) vault.Known {
	return vault.Known{Leaks: keyLeaks(cfg), Passwords: repoPasswordTimes(cfg), SignIns: signIns(cfg)}
}

// itemAt is the key of c that belongs at that place on this PC. c can be another PC's.
func itemAt(c *config.Config, repo *restic.Repo, at string) (config.KeyItem, bool) {
	if c == nil || c.Keys == nil {
		return config.KeyItem{}, false
	}
	i := slices.IndexFunc(c.Keys.Items, func(it config.KeyItem) bool {
		return strings.EqualFold(filepath.Clean(repo.Place(it.Path)), filepath.Clean(at))
	})
	if i < 0 {
		return config.KeyItem{}, false
	}
	return c.Keys.Items[i], true
}

// overlap reports that one of the two is in the other, or that both are the same.
func overlap(a, b string) bool { return config.Covers(a, b) || config.Covers(b, a) }

// usbMarks is what theirs says is kept on USB sticks only, of the keys that come back to at,
// and what c does not know that of: as it goes into the settings here. Without it the next
// backup of the folder that such a key comes back into would take it online.
//
// A key that c has at that very place stays what it is there.
func usbMarks(c, theirs *config.Config, repo *restic.Repo, at string, now time.Time) []config.KeyItem {
	if theirs == nil || theirs.Keys == nil {
		return nil
	}
	var out []config.KeyItem
	for _, it := range theirs.Keys.Items {
		path := filepath.Clean(repo.Place(it.Path))
		known := c.Keys != nil && slices.ContainsFunc(c.Keys.Items, func(h config.KeyItem) bool {
			return strings.EqualFold(filepath.Clean(h.Path), path) || h.USBOnly && config.Covers(h.Path, path)
		})
		if !it.USBOnly || known || !overlap(path, at) {
			continue
		}
		since := it.USBOnlySince
		if _, err := os.Stat(path); err == nil || since.IsZero() {
			since = now // it may have been in this PC's backups until now
		}
		out = append(out, config.KeyItem{Name: it.Name, Path: path, USBOnly: true, USBOnlySince: since,
			// Taken away again as soon as the file is there.
			RemovedAt: now, Policy: it.IsPolicy(), ProtectedAt: it.ProtectedAt})
	}
	return out
}

// lookedAfter is what else theirs has on its list of the keys that come back to at, as it goes
// on the list here.
func lookedAfter(theirs *config.Config, repo *restic.Repo, at string) []config.KeyItem {
	if theirs == nil || theirs.Keys == nil {
		return nil
	}
	var out []config.KeyItem
	for _, it := range theirs.Keys.Items {
		if path := filepath.Clean(repo.Place(it.Path)); !it.USBOnly && overlap(path, at) {
			out = append(out, config.KeyItem{Name: it.Name, Path: path, Policy: it.IsPolicy(), ProtectedAt: it.ProtectedAt})
		}
	}
	return out
}

// chosenKey is a key that a restore was asked for, or a file of one.
type chosenKey struct {
	held vault.Held
	path string // where the copy has it
	at   string // where it belongs on this PC
}

// chooseKeys finds what the page asked for in what a copy holds, the newest of each PC's
// first. Only what the copy was written from can be had, so the page cannot point a restore
// at just any place on the disk.
func chooseKeys(repo *restic.Repo, held []vault.Held, ids []string) ([]chosenKey, error) {
	var out []chosenKey
	order := map[string]int{}
	for _, id := range ids {
		pc, path, _ := strings.Cut(id, "|")
		i := slices.IndexFunc(held, func(h vault.Held) bool {
			return strings.EqualFold(h.PC, pc) && config.Covers(h.Root, path)
		})
		if i < 0 {
			return nil, fmt.Errorf("%s is not in that copy", path)
		}
		k := chosenKey{held: held[i], path: filepath.Clean(path), at: repo.Place(path)}
		for _, o := range out {
			if !strings.EqualFold(o.held.PC, k.held.PC) && overlap(o.at, k.at) {
				return nil, fmt.Errorf("what %s and %s copied belongs at the same place here, %s: choose one of the two",
					cmp.Or(o.held.PC, "this PC"), cmp.Or(k.held.PC, "this PC"), k.at)
			}
		}
		if _, known := order[k.held.Snapshot.ID]; !known {
			order[k.held.Snapshot.ID] = i
		}
		out = append(out, k)
	}
	slices.SortStableFunc(out, func(a, b chosenKey) int {
		return cmp.Compare(order[a.held.Snapshot.ID], order[b.held.Snapshot.ID])
	})
	return out, nil
}

// putBack restores what was chosen, each file from the newest copy that has it. What came
// back before an error is in got all the same.
func putBack(ctx context.Context, repo *restic.Repo, chosen []chosenKey, opt vault.RestoreOptions) (got vault.Restored, err error) {
	opt.Done = map[string]bool{}
	for len(chosen) > 0 {
		snapshot := chosen[0].held.Snapshot.ID
		var paths []string
		for len(chosen) > 0 && chosen[0].held.Snapshot.ID == snapshot {
			paths, chosen = append(paths, chosen[0].path), chosen[1:]
		}
		one, err := vault.Restore(ctx, repo, snapshot, paths, opt)
		got.Add(one)
		if err != nil {
			return got, err
		}
	}
	return got, nil
}

// putBackKeys is putBack for the Keys page: what it was asked for with ids, with what the
// settings here have to say about it afterwards. say is what became of it.
func (a *App) putBackKeys(ctx context.Context, cfg *config.Config, repo *restic.Repo, settings lookUp, ids []string,
	unprotect bool) (got vault.Restored, say []string, err error) {
	held, err := vault.Holding(ctx, repo)
	if err != nil {
		return got, nil, errors.New(copyError(err))
	}
	chosen, err := chooseKeys(repo, held, ids)
	if err != nil {
		return got, nil, err
	}

	// Before the files are there: a backup that begins meanwhile has to leave them out.
	var marks, others []config.KeyItem
	var unread error // the keys are worth more than knowing this of them
	now := time.Now()
	for _, k := range chosen {
		theirs, err := settings(k.held.Snapshot.Hostname)
		if err != nil {
			unread = err
		}
		for _, it := range usbMarks(cfg, theirs, repo, k.at, now) {
			if !slices.ContainsFunc(marks, func(m config.KeyItem) bool { return strings.EqualFold(m.Path, it.Path) }) {
				marks = append(marks, it)
			}
		}
		others = append(others, lookedAfter(theirs, repo, k.at)...)
	}
	started := cfg.Keys == nil
	if len(marks) > 0 {
		if err := a.updateCfg(func(c *config.Config) error {
			if c.Keys == nil {
				c.Keys = &config.KeyVault{RepoPasswords: true}
			}
			for i := range marks {
				marks[i].ID = c.Keys.FreeID(marks[i].Name)
				c.Keys.Items = append(c.Keys.Items, marks[i])
			}
			return nil
		}); err != nil {
			return got, nil, fmt.Errorf("Spareshelf could not write down that %s must not go online, so nothing was put back: %w",
				named(namesOf(marks)), err)
		}
	}

	got, err = putBack(ctx, repo, chosen, vault.RestoreOptions{Unprotect: unprotect, InUse: signsInWith(cfg)})

	// A key put back on this PC is no longer one that was removed from it; left set,
	// the mark kept treating it as meant to be elsewhere. And where it came back to is
	// where it is looked after from now on.
	var kept []config.KeyItem
	cerr := a.updateCfg(func(c *config.Config) error {
		if kept = nil; c.Keys == nil {
			return nil
		}
		there := func(path string) bool { _, err := os.Stat(path); return err == nil }
		c.Keys.Items = slices.DeleteFunc(c.Keys.Items, func(it config.KeyItem) bool {
			marked := slices.ContainsFunc(marks, func(m config.KeyItem) bool { return m.ID == it.ID })
			if marked && there(it.Path) {
				kept = append(kept, it)
			}
			return marked && !there(it.Path)
		})
		for i := range c.Keys.Items {
			it := &c.Keys.Items[i]
			path := config.HomeFor(it.Path)
			if slices.ContainsFunc(chosen, func(k chosenKey) bool { return overlap(path, k.at) }) && there(path) {
				it.Path, it.RemovedAt = path, time.Time{}
			}
		}
		switch {
		case started && len(c.Keys.Items) == 0:
			c.Keys = nil
		case started: // with what it would have been set up with, and the others that came back
			for _, it := range slices.Concat(suggestedKeys(), others) {
				if keyOverlap(c, it.Path) != nil || !there(it.Path) {
					continue
				}
				if it.ID == "" {
					it.ID = c.Keys.FreeID(it.Name)
				}
				c.Keys.Items = append(c.Keys.Items, it)
			}
		}
		return nil
	})
	say = append([]string{filesBack(got, "file", "files")}, aboutKeys(got)...)
	if n := len(kept); n > 0 {
		say = append(say, fmt.Sprintf("%s %s marked “USB only”, as on the PC %s from, so no backup takes %s online.",
			named(namesOf(kept)), plural(n, "is", "are"), plural(n, "it is", "they are"), plural(n, "it", "them")))
	}
	if unread != nil {
		log.Printf("keys: the settings on the stick could not be read: %v", unread)
		say = append(say, "The settings on the stick could not be read, so Spareshelf does not know whether one of these keys was "+
			"kept on USB only. If one was, mark it so again on the Keys page: until then backups take it online.")
	}
	if cerr != nil {
		log.Printf("keys: put back %v but could not record it: %v", ids, cerr)
		say = append(say, "Spareshelf could not record that they are back ("+strings.TrimSuffix(cerr.Error(), ".")+
			"), so the Keys page may still list them as removed: check that the settings file can be written.")
	}
	return got, say, err
}

func namesOf(items []config.KeyItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Name
	}
	return out
}

// filesBack says how many files a restore put back, or "" where it was none.
func filesBack(got vault.Restored, one, many string) string {
	switch {
	case got.Written+got.Same == 0:
		return ""
	case got.Written == 0:
		return fmt.Sprintf("Nothing had to be put back: %s here already, just the same.", count(got.Same, one+" is", many+" are"))
	case got.Same == 0:
		return fmt.Sprintf("Put back %s.", count(got.Written, one, many))
	}
	return fmt.Sprintf("Put back %s. %s here already, just the same.", count(got.Written, one, many), count(got.Same, "was", "were"))
}

// aboutKeys says what else came of putting keys back: where they went, what was in their way
// and what stayed as it was.
func aboutKeys(got vault.Restored) (say []string) {
	if n := len(got.Moved); n > 0 {
		var in []string
		for _, p := range got.Moved {
			dir := filepath.Dir(p)
			if slices.ContainsFunc(in, func(o string) bool { return config.Covers(o, dir) }) {
				continue
			}
			in = append(slices.DeleteFunc(in, func(o string) bool { return config.Covers(dir, o) }), dir)
		}
		they := plural(n, "it belongs", "they belong")
		if n < got.Written+got.Same {
			they = fmt.Sprintf("%d of them %s", n, plural(n, "belongs", "belong"))
		}
		say = append(say, fmt.Sprintf("On this PC %s in %s.", they, someOf(in)))
	}
	if n := len(got.Kept); n > 0 {
		say = append(say, fmt.Sprintf("%s in the way %s now, as %s.", plural(n, "A different file that was", "Different files that were"),
			plural(n, "is beside it", "are beside them"), someOf(got.Kept)))
	}
	for _, f := range got.Beside {
		if !strings.EqualFold(filepath.Ext(f.From), ".pub") { // that one goes with its other half
			say = append(say, fmt.Sprintf("This PC signs in to its storage with another %s, which stays as it is. "+
				"The one from the copy is beside it, as %s.", filepath.Base(f.From), filepath.Base(f.To)))
		}
	}
	if n := len(got.Unprotect); n > 0 {
		var names []string
		for _, f := range got.Unprotect {
			names = append(names, f.To)
		}
		say = append(say, fmt.Sprintf("%s %s: %s a password on this PC and none in the copy.", someOf(names),
			plural(n, "stays as it is", "stay as they are"), plural(n, "it has", "they have")))
	}
	for left := got.Left; len(left) > 0; {
		why, names := left[0].Why, []string(nil)
		left = slices.DeleteFunc(slices.Clone(left), func(l vault.Left) bool {
			if l.Why == why {
				names = append(names, l.To)
			}
			return l.Why == why
		})
		say = append(say, fmt.Sprintf("Not put back: %s. %s.", someOf(names), capital(why)))
	}
	return say
}
