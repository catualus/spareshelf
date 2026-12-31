package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// The sticks that the keys were copied to: which of them still count as a copy, and what to
// do about one that does not.

// damagedCopy is a stick whose copy is broken.
type damagedCopy struct {
	name   string
	folder string   // what the folder with the copy is called
	lost   []string // the keys that are nowhere else
	others []string // the PCs that copied to it too
	theirs []string // the keys that those keep on sticks alone, each with its PC
	unread []string // the PCs of which that could not be found out
}

func (damagedCopy) Error() string { return "some of what is stored on it is damaged" }

// advice is what to do now. Copying to it again does not help: restic takes what is damaged
// for stored, and the check after every copy fails as this one did.
func (d damagedCopy) advice() string {
	say := fmt.Sprintf("Some of what is stored on %s is damaged, so Spareshelf doesn't count it as a copy.", d.name)
	if n := len(d.lost); n > 0 {
		say += fmt.Sprintf(" Nothing else has %s: see first whether Restore on this page still brings %s back.",
			named(d.lost), plural(n, "it", "them"))
	}
	// Copying to it again from there does not bring back what that PC has not got either.
	if n := len(d.theirs); n > 0 {
		say += fmt.Sprintf(" This may be the only place that has %s: see first whether Restore on this page still brings %s back.",
			someOf(d.theirs), plural(n, "it", "them"))
	}
	if len(d.unread) > 0 {
		say += fmt.Sprintf(" Look on %s first whether this stick is the only place that has one of its keys, and restore that.",
			named(d.unread))
	}
	say += " To put the stick right, delete its “" + d.folder + "” folder and copy to it again. " +
		"Another stick is better, because this one may be wearing out."
	if len(d.others) > 0 {
		say += fmt.Sprintf(" What %s copied to it goes with that folder, so copy from there again too.", named(d.others))
	}
	return say
}

// markDamaged writes down that the copy on a stick is broken, if it is one on the list.
func (a *App) markDamaged(serial, name string) {
	if err := a.updateCfg(func(c *config.Config) error {
		if c.Keys != nil {
			c.Keys.SetFault(config.CopyUSB, serial, config.FaultDamaged)
		}
		return nil
	}); err != nil {
		log.Printf("keys: could not write down that the copy on %s is damaged: %v", name, err)
	}
}

// stickDamaged is markDamaged, and returns what to say of it.
func (a *App) stickDamaged(ctx context.Context, repo *restic.Repo, serial, name string) error {
	a.markDamaged(serial, name)
	d := damagedCopy{name: name, folder: filepath.Base(filepath.Dir(filepath.FromSlash(repo.URL)))}
	if cfg, err := a.cfg(); err == nil && cfg.Keys != nil {
		d.lost, _, _ = vault.OnlyOn(cfg.Keys, serial)
		rec, _ := cfg.Keys.Copy(config.CopyUSB, serial)
		d.others = slices.Clone(rec.Others)
	}
	if now, err := otherPCs(ctx, repo); err == nil {
		for _, pc := range now {
			if !slices.ContainsFunc(d.others, func(o string) bool { return strings.EqualFold(o, pc) }) {
				d.others = append(d.others, pc)
			}
		}
	}
	if len(d.others) > 0 {
		if err := a.updateCfg(func(c *config.Config) error {
			if c.Keys != nil {
				c.Keys.SetOthers(serial, d.others)
			}
			return nil
		}); err != nil {
			log.Printf("keys: could not write down who else copied to %s: %v", name, err)
		}
	}
	of := theirSettings(ctx, repo, config.CopyUSB)
	for _, pc := range d.others {
		cfg, err := of(pc)
		if err != nil || cfg == nil {
			d.unread = append(d.unread, pc)
			continue
		}
		if cfg.Keys == nil {
			continue
		}
		for _, it := range cfg.Keys.Items {
			if it.USBOnly {
				d.theirs = append(d.theirs, fmt.Sprintf("“%s” of “%s”", it.Name, pc))
			}
		}
	}
	return d
}

// otherPCs is the other PCs that have something in a vault.
func otherPCs(ctx context.Context, repo *restic.Repo) (names []string, err error) {
	last, err := vault.Latest(ctx, repo)
	for _, s := range last {
		if pc := vault.PCOf(repo, s); pc != "" {
			names = append(names, pc)
		}
	}
	return names, err
}

// stickFailed is what a copy to a stick or a look at it failed with. Only damage says
// something of what is on it: a stick can be pulled out, and a password be another one. A
// check calls it by another name than whoever reads a file back.
func (a *App) stickFailed(ctx context.Context, repo *restic.Repo, serial, name string, err error) error {
	if msg := err.Error(); !restic.Damaged(msg) && (!restic.Unsound(msg) && !restic.Unopened(msg) || repo.WentAway(ctx)) {
		return err
	}
	log.Printf("keys: the copy on %s is damaged: %v", name, err)
	return a.stickDamaged(ctx, repo, serial, name)
}

// CheckKeyStick reads a plugged-in stick's copy back in full and checks it
// still holds every key Spareshelf recorded on it. It writes nothing there.
//
// What it finds is written down, or a stick that did not pass would go on
// counting as a safe copy as soon as the page is closed.
func (a *App) CheckKeyStick(serial, password string) KeysResult {
	unlock, err := a.lockKeys()
	if err != nil {
		return fail(err)
	}
	defer unlock()
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	if cfg.Keys == nil {
		return fail(errors.New("set up the key vault first"))
	}
	rec, ok := cfg.Keys.Copy(config.CopyUSB, serial)
	if !ok {
		return fail(errors.New("that stick is not on the list any more"))
	}
	drives := listDrives()
	i := slices.IndexFunc(drives, func(d vault.Drive) bool { return d.Serial == serial })
	if i < 0 {
		return fail(fmt.Errorf("plug in %s first", rec.Label))
	}
	root, name := drives[i].Root, drives[i].Name()
	repo := vaultRepo(cfg, vault.USBRepo(root), password, false)
	ctx, cancel := context.WithTimeout(context.Background(), usbTimeout)
	defer cancel()

	switch vault.CopyFault(root, rec) {
	case config.FaultGone:
		if err := a.updateCfg(func(c *config.Config) error {
			if c.Keys != nil {
				c.Keys.SetFault(config.CopyUSB, serial, config.FaultGone)
			}
			return nil
		}); err != nil {
			return fail(err)
		}
		return KeysResult{Faulty: true, Error: fmt.Sprintf("there is no copy on %s any more. "+
			"Copy to it again, or take it off the list with Forget.", name)}
	case config.FaultDamaged:
		return fail(a.stickDamaged(ctx, repo, serial, name))
	}

	err = vault.VerifyCopy(ctx, repo, cfg.Keys.Items, rec)
	lost, _ := errors.AsType[*vault.LostError](err)
	switch {
	case err == nil || lost != nil:
	case errors.Is(err, vault.ErrWrongPassword):
		return fail(fmt.Errorf("that vault password does not open %s", name))
	default:
		err = a.stickFailed(ctx, repo, serial, name, err)
		if _, ok := errors.AsType[damagedCopy](err); ok {
			return fail(err)
		}
		log.Printf("keys: checking %s: %v", name, err)
		return fail(fmt.Errorf("%s. That says nothing about what is on the stick", strings.TrimSuffix(copyError(err), ".")))
	}

	now := time.Now()
	if err := a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil || !c.Keys.MarkVerified(config.CopyUSB, serial, now) {
			return errors.New("the stick's record was removed while it was being checked")
		}
		if lost == nil {
			c.Keys.SetVault(serial, vault.Openers(root)) // which copies from before did not note
		} else {
			c.Keys.Drop(config.CopyUSB, serial, lost.IDs...)
			if lost.Passwords {
				c.Keys.DropPasswords(config.CopyUSB, serial)
			}
		}
		return nil
	}); err != nil {
		return KeysResult{Error: fmt.Sprintf("%s was read in full, but Spareshelf could not record that: %v", name, err)}
	}
	if lost != nil {
		log.Printf("keys: %s: %v", name, lost)
		return KeysResult{Faulty: true, Error: notOnIt(name, lost, cfg.Keys, serial)}
	}
	log.Printf("keys: %s read back whole", name)
	if len(rec.Items) == 0 { // somebody's without a key, for the passwords and the settings
		return KeysResult{Message: name + " read back whole."}
	}
	return KeysResult{Message: fmt.Sprintf("%s read back whole: every key Spareshelf recorded on it is there.", name)}
}

// notOnIt says what a whole copy lacks of what v has a record of.
func notOnIt(name string, lost *vault.LostError, v *config.KeyVault, serial string) string {
	var what []string
	for _, key := range lost.Names {
		what = append(what, "“"+key+"”")
	}
	n := len(what)
	if lost.Passwords {
		what, n = append(what, "the passwords of your storage"), n+2 // they are several by themselves
	}
	say := fmt.Sprintf("%s can be read, but %s %s not on it any more as Spareshelf copied %s.", name, someOf(what),
		plural(n, "is", "are"), plural(n, "it", "them"))
	only, _, _ := vault.OnlyOn(v, serial)
	only = slices.DeleteFunc(only, func(n string) bool { return !slices.Contains(lost.Names, n) })
	if len(only) == len(what) {
		return say + " Spareshelf knows of no other copy."
	}
	say += " Copy to it again, or to another stick."
	if len(only) > 0 {
		say += " Spareshelf knows of no other copy of " + named(only) + "."
	}
	return say
}

// followSticks writes down which of the sticks that are plugged in have no copy to count on
// any more, and which have theirs back, and returns the settings as they are after that. A
// stick that somebody had tidied up went on counting as a safe copy.
func (a *App) followSticks(cfg *config.Config, drives []vault.Drive) *config.Config {
	if cfg.Keys == nil || !keysMu.TryLock() {
		return cfg // one that is being copied to has none for a moment
	}
	defer keysMu.Unlock()
	now, in := map[string]string{}, map[string][]string{}
	for _, c := range cfg.Keys.USB() {
		for _, d := range drives {
			if d.Serial != c.Serial {
				continue
			}
			fault := vault.CopyFault(d.Root, c)
			ours := len(c.Vault) > 0 || vault.CopyThere(d.Root, c.Snapshot)
			if fault != "" && fault != c.Fault || fault == "" && c.Fault == config.FaultGone && ours {
				now[c.Serial] = fault
			}
			if fault == "" && len(c.Vault) == 0 && ours {
				in[c.Serial] = vault.Openers(d.Root) // a copy from before that was noted
			}
		}
	}
	if len(now)+len(in) == 0 {
		return cfg
	}
	if err := a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil {
			return nil
		}
		for serial, fault := range now {
			c.Keys.SetFault(config.CopyUSB, serial, fault)
		}
		for serial, names := range in {
			c.Keys.SetVault(serial, names)
		}
		return nil
	}); err != nil {
		log.Printf("keys: could not write down which sticks still have their copy: %v", err)
		return cfg
	}
	if is, err := a.cfg(); err == nil {
		return is
	}
	return cfg
}

// ForgetKeyStick takes a stick off the list. What is on it stays: if it turns up again, the
// next copy to it counts all of that again.
func (a *App) ForgetKeyStick(serial string) string {
	return a.editKeys(func(v *config.KeyVault) error {
		if !v.Forget(config.CopyUSB, serial) {
			return errors.New("that stick is not on the list any more")
		}
		return nil
	})
}
