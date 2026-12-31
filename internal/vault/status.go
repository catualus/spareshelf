package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
)

// ReadBackDays is how long a stick may go unread before the keys only it
// holds are no longer counted as safe without a word.
const ReadBackDays = 90

// Leak is a USB-only item that the backups of a source in one storage hold.
type Leak struct {
	ItemID     string `json:"itemId"`
	ItemName   string `json:"itemName"`
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`
	Repo       string `json:"repo"`
	// Forgotten is that Spareshelf does not have that storage any more, so it cannot
	// delete them there.
	Forgotten bool      `json:"forgotten,omitempty"`
	Backups   int       `json:"backups"`
	Last      time.Time `json:"last"`
	// OnlyKeys means everything in the source is looked after by the vault,
	// so the source can go once its backups are deleted.
	OnlyKeys bool `json:"onlyKeys"`
	// Plain is a policy key that now has a password, held without one by
	// backups made before it got it. Not USB-only, so being online is not
	// the problem; being readable there without the password is.
	Plain bool `json:"plain,omitempty"`
	// Gone is that no source on the list holds it any more: that one was taken off, or is
	// another folder now. Its backups are still there.
	Gone bool `json:"gone,omitempty"`
}

// Item states, worst last.
const (
	StateOK   = "ok"
	StateWarn = "warn"
	StateBad  = "bad"
)

// ItemStatus is one item as the Keys screen shows it.
type ItemStatus struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	USBOnly bool   `json:"usbOnly"`
	OnPC    bool   `json:"onPc"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`

	// Online is "current", "changed", "none", or "never" for a USB-only item —
	// or "held" for a USB-only item the online copy still holds from before.
	// "off" is a vault that has nowhere online to keep one.
	Online   string    `json:"online"`
	OnlineAt time.Time `json:"onlineAt,omitzero"`
	// USBCurrent counts sticks holding this version; USBOlder, sticks holding
	// an older one.
	USBCurrent int       `json:"usbCurrent"`
	USBOlder   int       `json:"usbOlder"`
	USBAt      time.Time `json:"usbAt,omitzero"`
	RemovedAt  time.Time `json:"removedAt,omitzero"`
	// Removable is a USB-only item still on this PC that a checked USB copy
	// holds exactly, so it can be taken off. One that this PC signs in with is not.
	Removable bool `json:"removable"`
	// Guarded is a key that the vault can't stop looking after, because that is what keeps
	// it out of every backup. See Guarded.
	Guarded bool `json:"guarded"`

	// Policy is a policy key, which can carry a password.
	Policy bool `json:"policy"`
	// Password is "yes" or "no" for a policy key, "" when it cannot be told.
	Password string `json:"password,omitempty"`
	// Protect says where a password can be added: "pc", or "usb" for a key
	// kept on sticks only. Empty when there is nothing to add.
	Protect string `json:"protect,omitempty"`
	// NoPassword is the places whose newest copy still has no password while
	// the key now has one: they need copying to again.
	NoPassword []string `json:"noPassword,omitempty"`
	// StaleIn is the places still holding older copies without a password.
	StaleIn []Place `json:"staleIn,omitempty"`
	// Leftovers is older copies of it on this PC under other names: files a
	// restore moved out of its way, or an old copy without a password that
	// was left beside a key kept off this PC.
	Leftovers []string `json:"leftovers,omitempty"`

	State    string   `json:"state"`
	Problems []string `json:"problems,omitempty"`
}

// Place names one copy: the online one, or a stick by its serial.
type Place struct {
	Where  string `json:"where"`
	Serial string `json:"serial,omitempty"`
	Label  string `json:"label"`
}

// Status is the whole vault at a glance. It reads only this PC and the
// configuration — nothing on the network — so the dashboard can show it at once.
type Status struct {
	SetUp bool         `json:"setUp"`
	Items []ItemStatus `json:"items"`
	// Summary is a short line per kind of problem, worst first, for the
	// dashboard. Empty means every key is safe.
	Summary []string `json:"summary,omitempty"`
	State   string   `json:"state"`
	Leaks   []Leak   `json:"leaks,omitempty"`
	// PasswordsOnUSB is set when a USB copy holds the repository passwords.
	PasswordsOnUSB bool `json:"passwordsOnUsb"`
	// PasswordsOutdated is the repositories whose password on this PC no USB
	// copy is known to hold: set or changed since the last copy, or not on
	// this PC when it was made. One that is somewhere else since is among them,
	// as the copy leads to where it was.
	PasswordsOutdated []string `json:"passwordsOutdated,omitempty"`
	// Loose is the keys that this PC signs in with and no item covers.
	Loose []SignIn `json:"loose,omitempty"`
}

// SignIn is a key file that this PC signs in with, and what for.
type SignIn struct {
	Path string   `json:"path"`
	For  []string `json:"for"`
}

// Known is what the vault's status goes by besides the vault and the files on this PC. It
// comes from whoever has the storage and the history of its backups.
type Known struct {
	Leaks []Leak
	// Passwords is when each storage's password on this PC was last set, by the storage's
	// name. nil is not knowing, which checks only that some stick holds some passwords.
	//
	// That was the only check there was, and the flag behind it is never cleared, so a
	// password set after the last copy was never on any stick, and the dashboard went on
	// saying the passwords were on USB. After the PC dies, that is a repository nobody can
	// open. A stick record from before Spareshelf noted which passwords it holds counts as
	// holding none of them: it cannot be shown to hold the current ones.
	Passwords map[string]time.Time
	// SignIns is the keys that this PC signs in with. A server that was added after the vault
	// was set up has one that no copy holds.
	SignIns []SignIn
}

// Check works out the vault's status from its list, this PC's files and the leaks.
func Check(v *config.KeyVault, leaks []Leak) Status { return CheckWith(v, Known{Leaks: leaks}) }

// CheckWith is Check for whoever knows the rest as well.
func CheckWith(v *config.KeyVault, known Known) Status {
	leaks, passwords := known.Leaks, known.Passwords
	st := Status{State: StateOK, Leaks: leaks}
	if v == nil {
		st.State = StateWarn
		st.Summary = []string{"Your secret keys have no safe copy yet. Set up the key vault on the Keys screen."}
		return st
	}
	st.SetUp = true

	online, hasOnline := v.Online()
	// Two sticks of one make have the same name, and get the same letter one after the other.
	named := func(c config.KeyCopy) string {
		if slices.ContainsFunc(v.USB(), func(o config.KeyCopy) bool { return o.Label == c.Label && o.Serial != c.Serial }) {
			return c.Label + " of " + c.At.Local().Format("2 Jan 2006")
		}
		return c.Label
	}
	var sticks, faulty []config.KeyCopy
	for _, c := range v.USB() {
		if c.Fault != "" {
			faulty = append(faulty, c)
			continue
		}
		sticks = append(sticks, c)
		if c.Passwords {
			st.PasswordsOnUSB = true
		}
	}
	for _, k := range known.SignIns {
		if !slices.ContainsFunc(v.Items, func(it config.KeyItem) bool { return within(it.Path, k.Path) }) {
			st.Loose = append(st.Loose, k)
		}
	}

	var missing, shut, needOnline, needUSB, removable, heldOnline, noPassword, stale, leftover, removing, unread, nothing []string
	for _, it := range v.Items {
		is := ItemStatus{ID: it.ID, Name: it.Name, Path: it.Path, USBOnly: it.USBOnly,
			RemovedAt: it.RemovedAt, State: StateOK, Policy: it.IsPolicy(), Guarded: Guarded(v, it)}
		fp, onPC, err := Fingerprint(BehindLink(it.Path))
		if err != nil {
			is.State = StateBad
			is.Problems = append(is.Problems, "Spareshelf could not read it: "+err.Error())
			st.Items = append(st.Items, is)
			shut = append(shut, it.Name)
			continue
		}
		// What was in the folder is what counts, and that is gone.
		empty := onPC && fp.Files == 0
		onPC = onPC && !empty
		is.OnPC, is.Files, is.Bytes = onPC, fp.Files, fp.Bytes

		// Where copies of it are, and whether they hold this version.
		var anyCopy bool
		if _, held := online.Items[it.ID]; it.USBOnly && hasOnline && held {
			// Written online before it was marked USB-only. Every online
			// copy since has left it out, but the old ones still hold it.
			is.Online = "held"
		} else if it.USBOnly {
			is.Online = "never"
		} else if have, ok := online.Items[it.ID]; hasOnline && ok {
			anyCopy = true
			is.OnlineAt = online.At
			switch {
			case !onPC || have.SameFile(fp):
				is.Online = "current"
			case is.Policy && fp.Locked && !have.Locked:
				// The key got its password and the online copy has not been
				// written since: not a stray change, and said as what it is.
				is.Online = "nopassword"
				is.NoPassword = append(is.NoPassword, "online")
			default:
				is.Online = "changed"
			}
		} else if v.URL == "" && !hasOnline {
			// Nothing the person can put right by backing up, so not something
			// to warn about: a stick is a safe copy on its own.
			is.Online = "off"
		} else {
			is.Online = "none"
		}
		var lastRead time.Time // the most recent read-back of a stick holding it
		var usbLocked, usbPlain int
		var newest config.KeyCopy // the stick with the latest version, where the PC has none
		for _, c := range sticks {
			have, ok := c.Items[it.ID]
			if ok && have.Locked {
				usbLocked++
			} else if ok {
				usbPlain++
			}
			if ok && have.Newest > newest.Items[it.ID].Newest {
				newest = c
			}
		}
		var behind []string // the sticks with an older one than that
		for _, c := range sticks {
			have, ok := c.Items[it.ID]
			if !ok {
				continue
			}
			anyCopy = true
			switch {
			case !onPC && is.Policy && usbLocked > 0 && !have.Locked:
				// Kept on sticks only, and protected on another stick
				// already: this one still holds it without a password.
				is.USBOlder++
				is.NoPassword = append(is.NoPassword, c.Label)
			case !onPC && have.Newest < newest.Items[it.ID].Newest && !(is.Policy && have.Locked):
				// Of a key that got its password on the sticks, one after the other, each has
				// a date of its own, and no size or date tells it from another key.
				is.USBOlder++
				behind = append(behind, named(c))
			case !onPC || have.SameFile(fp):
				is.USBCurrent++
				if r := c.ReadBackAt(); r.After(lastRead) {
					lastRead = r
				}
			default:
				is.USBOlder++
				if is.Policy && fp.Locked && !have.Locked {
					is.NoPassword = append(is.NoPassword, c.Label)
				}
			}
			if c.At.After(is.USBAt) {
				is.USBAt = c.At
			}
		}
		var broken []string
		for _, c := range faulty {
			if _, ok := c.Items[it.ID]; ok && c.Fault == config.FaultDamaged {
				broken = append(broken, named(c))
			}
		}
		if is.Policy {
			switch {
			case onPC && fp.Files == 1:
				// Only a PEM private key can take a password; anything else
				// at that path is not offered one it could not use.
				switch keyState(it.Path) {
				case policykey.Protected:
					is.Password = "yes"
				case policykey.Plain:
					is.Password, is.Protect = "no", "pc"
				}
			case !onPC && usbLocked+usbPlain > 0:
				is.Password = "yes"
				if usbPlain > 0 {
					is.Password = "no"
					if it.USBOnly {
						is.Protect = "usb"
					}
				}
			}
		}
		for _, c := range v.Copies {
			for _, s := range c.Stale {
				if s == it.ID && c.Fault != config.FaultGone {
					is.StaleIn = append(is.StaleIn, Place{Where: c.Where, Serial: c.Serial, Label: c.Label})
				}
			}
		}

		warn := func(s string) {
			is.Problems = append(is.Problems, s)
			if is.State == StateOK {
				is.State = StateWarn
			}
		}
		switch {
		case !onPC && it.USBOnly && is.USBCurrent > 0:
			// Kept on USB only, as intended — whether Spareshelf removed it or
			// the person moved it off by hand. Those sticks are its only home,
			// so one nobody has read in months is not known to be one.
			if days := int(time.Since(lastRead).Hours() / 24); days > ReadBackDays {
				warn(fmt.Sprintf("Its only copies are on USB, and none has been read back for %d days. "+
					"Plug a stick in and check it.", days))
				unread = append(unread, it.Name)
			}
		case !onPC && !anyCopy && len(broken) > 0:
			is.State = StateBad
			is.Problems = append(is.Problems, fmt.Sprintf("It is not on this PC, and what holds a copy of it is damaged: %s. "+
				"Restore may still get it back from there.", list(broken)))
			missing = append(missing, it.Name)
		case !onPC && anyCopy:
			is.State = StateBad
			is.Problems = append(is.Problems, "It is not on this PC. Restore it from a copy.")
			missing = append(missing, it.Name)
		case empty:
			warn("There is nothing in it. Take it off the list, or put your keys there.")
			nothing = append(nothing, it.Name)
		case !onPC:
			is.State = StateBad
			is.Problems = append(is.Problems, "It is not on this PC, and there is no copy of it.")
			missing = append(missing, it.Name)
		default:
			if fp.Bytes > MaxItemBytes {
				is.State = StateBad
				is.Problems = append(is.Problems, fmt.Sprintf("It is %d MiB, too large for the key vault.", fp.Bytes>>20))
			}
			switch is.Online {
			case "none":
				warn("It has no online copy.")
				needOnline = append(needOnline, it.Name)
			case "changed":
				warn("It changed since its online copy.")
				needOnline = append(needOnline, it.Name)
			case "nopassword":
				warn("Its online copy has no password yet. Back up now to replace it.")
				needOnline = append(needOnline, it.Name)
			}
			sticksNoPw := len(is.NoPassword)
			if is.Online == "nopassword" {
				sticksNoPw--
			}
			switch {
			case sticksNoPw > 0:
				warn(fmt.Sprintf("Its copy on %s has no password yet. Copy to that stick again to replace it.",
					list(is.NoPassword[len(is.NoPassword)-sticksNoPw:])))
				needUSB = append(needUSB, it.Name)
			case is.USBCurrent == 0 && is.USBOlder > 0:
				warn("It changed since its USB copy.")
				needUSB = append(needUSB, it.Name)
			case is.USBCurrent == 0:
				warn("It has no USB copy.")
				needUSB = append(needUSB, it.Name)
			}
			if need := NeededFor(it.Path, known.SignIns); it.USBOnly && is.USBCurrent > 0 && len(need) > 0 {
				is.Problems = append(is.Problems, fmt.Sprintf("It stays on this PC, because Spareshelf signs in with it for %s.", list(need)))
			} else if it.USBOnly && is.USBCurrent > 0 {
				is.Removable = true
				warn("It is still on this PC. A checked USB copy holds it, so it can be removed.")
				removable = append(removable, it.Name)
			}
		}
		for _, old := range behind { // said, and no alarm: a stick in a drawer may stay like that
			say := fmt.Sprintf("%s has an older version of it than %s.", old, named(newest))
			if it.USBOnly {
				say += fmt.Sprintf(" To bring that up to date, restore it from %s, copy to %s, and remove it from this PC again.",
					named(newest), old)
			}
			if !slices.Contains(is.Problems, say) {
				is.Problems = append(is.Problems, say)
			}
		}
		if is.Policy && is.Password == "no" {
			switch {
			case onPC:
				warn("It has no password. Add one.")
			case usbLocked == 0:
				warn("Its USB copy has no password. Add one — it needs the stick plugged in.")
			default:
				warn(fmt.Sprintf("%s still holds it without a password. Plug that stick in and add the password there too.",
					list(is.NoPassword)))
			}
			noPassword = append(noPassword, it.Name)
		}
		if len(is.StaleIn) > 0 {
			var where []string
			for _, p := range is.StaleIn {
				if p.Where == config.CopyOnline {
					where = append(where, "the online copy")
				} else {
					where = append(where, p.Label)
				}
			}
			warn(fmt.Sprintf("Older copies without a password are still in %s. Remove them once you are happy with the new one.",
				list(where)))
			stale = append(stale, it.Name)
		}
		is.Leftovers = leftoversOf(it.Path, onPC)
		if len(is.Leftovers) > 0 {
			warn(fmt.Sprintf("Older copies of it are still on this PC: %s. "+
				"Delete them once you are sure the key you have is the right one.", strings.Join(is.Leftovers, ", ")))
			leftover = append(leftover, it.Name)
		}
		if left := unremoved(it.Path); len(left) > 0 {
			warn(fmt.Sprintf("Not all of it is off this PC yet, because Windows does not let go of %s. "+
				"Spareshelf tries again whenever you open Keys.", strings.Join(left, ", ")))
			removing = append(removing, it.Name)
		}
		if is.Online == "held" {
			is.State = StateBad
			is.Problems = append(is.Problems,
				"The online key vault still holds it, from before it was marked USB only. Remove it from there.")
			heldOnline = append(heldOnline, it.Name)
		}
		st.Items = append(st.Items, is)
	}

	for _, l := range leaks {
		for i := range st.Items {
			is := &st.Items[i]
			if is.ID != l.ItemID {
				continue
			}
			if l.Plain {
				is.Problems = append(is.Problems, fmt.Sprintf(
					"%s of “%s” in “%s”, from before it had a password, hold it without one.",
					plural(l.Backups, "backup"), l.SourceName, l.Repo))
				if is.State == StateOK {
					is.State = StateWarn
				}
				continue
			}
			is.State = StateBad
			is.Problems = append(is.Problems, fmt.Sprintf(
				"It is in %s of “%s” in “%s”. It should only be on USB.",
				plural(l.Backups, "backup"), l.SourceName, l.Repo))
		}
	}

	// The dashboard's lines, worst first.
	var plain []string
	for _, l := range leaks {
		if l.Plain {
			if in := fmt.Sprintf("%s (in “%s”)", l.ItemName, l.SourceName); !slices.Contains(plain, in) {
				plain = append(plain, in)
			}
			continue
		}
		st.Summary = append(st.Summary, fmt.Sprintf("%s is in a backup of “%s” in “%s”, but should only be on USB.",
			l.ItemName, l.SourceName, l.Repo))
	}
	if len(heldOnline) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("The online key vault still holds %s, which should only be on USB.",
			list(heldOnline)))
	}
	if len(missing) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Missing from this PC: %s.", list(missing)))
	}
	if len(shut) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Spareshelf could not read: %s.", list(shut)))
	}
	for _, c := range faulty {
		if c.Fault == config.FaultGone {
			st.Summary = append(st.Summary, named(c)+" had a copy, and has none any more.")
		} else {
			st.Summary = append(st.Summary, "The copy on "+named(c)+" is damaged, so it doesn't count any more.")
		}
	}
	for _, k := range st.Loose {
		st.Summary = append(st.Summary, fmt.Sprintf("The key for %s has no copy: the key vault doesn't look after it.", list(k.For)))
	}
	if len(needUSB) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Need a USB copy: %s.", list(needUSB)))
	}
	if len(needOnline) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Need an online copy: %s.", list(needOnline)))
	}
	if len(removable) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Still on this PC, though kept on USB only: %s.", list(removable)))
	}
	if len(unread) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Kept on USB only, on sticks not checked for over %d days: %s.",
			ReadBackDays, list(unread)))
	}
	// Whoever has lost the one stick does not notice before the day it is needed.
	var lastRead time.Time
	for _, c := range sticks {
		if at := c.ReadBackAt(); at.After(lastRead) {
			lastRead = at
		}
	}
	if days := int(time.Since(lastRead).Hours() / 24); len(sticks) > 0 && len(unread) == 0 && days > 2*ReadBackDays {
		st.Summary = append(st.Summary, fmt.Sprintf("No USB copy has been read back for %d days. Plug a stick in and check it.", days))
	}
	if len(nothing) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Folders with nothing in them: %s.", list(nothing)))
	}
	if len(noPassword) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("No password yet: %s.", list(noPassword)))
	}
	if len(plain) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Older backups hold keys without their password: %s.",
			list(plain)))
	}
	if len(stale) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Old copies without a password are still kept: %s.", list(stale)))
	}
	if len(leftover) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Older copies are still on this PC beside: %s.", list(leftover)))
	}
	if len(removing) > 0 {
		st.Summary = append(st.Summary, fmt.Sprintf("Not all off this PC yet: %s.", list(removing)))
	}
	// A PC with no passwords stored has none to copy. Told that they have no
	// copy, its owner makes one, and is told the same again.
	if v.RepoPasswords && !st.PasswordsOnUSB && (passwords == nil || len(passwords) > 0) {
		st.Summary = append(st.Summary, "The passwords of your storage have no USB copy.")
	}
	if v.RepoPasswords && st.PasswordsOnUSB {
		for _, repo := range sortedRepos(passwords) {
			held := false
			for _, c := range sticks {
				if at, ok := c.PasswordRepos[repo]; c.Passwords && ok && at.Equal(passwords[repo]) {
					held = true
				}
			}
			if !held {
				st.PasswordsOutdated = append(st.PasswordsOutdated, repo)
			}
		}
		if len(st.PasswordsOutdated) > 0 {
			st.Summary = append(st.Summary, fmt.Sprintf(
				"No USB copy has the current address and password of %s. Copy to a stick again.",
				list(st.PasswordsOutdated)))
		}
	}

	for _, is := range st.Items {
		if rank(is.State) > rank(st.State) {
			st.State = is.State
		}
	}
	if len(st.Summary) > 0 && st.State == StateOK {
		st.State = StateWarn
	}
	return st
}

// Guarded reports a key that is kept on USB only and is still somewhere. Being on the vault's
// list is what keeps it out of the backups of its folder, so it can't be taken off the list.
// One that is nowhere any more can, or its row would be red for good.
func Guarded(v *config.KeyVault, it config.KeyItem) bool {
	if !it.USBOnly {
		return false
	}
	if _, err := os.Lstat(it.Path); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return slices.ContainsFunc(v.Copies, func(c config.KeyCopy) bool {
		_, holds := c.Items[it.ID]
		return holds && c.Fault != config.FaultGone
	})
}

// NeededFor is what this PC signs in to with a key at path, or in it. Taken off the PC, it
// would have every backup there fail.
func NeededFor(path string, keys []SignIn) (out []string) {
	for _, k := range keys {
		if within(path, k.Path) {
			for _, f := range k.For {
				if !slices.Contains(out, f) {
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// within reports whether a key is at a path or in it, whichever of its names each has: ssh can
// be told a key by the name of a link to the folder that the vault looks after.
func within(path, key string) bool {
	return config.Covers(path, key) ||
		!restic.OnNetwork(path) && !restic.OnNetwork(key) && config.Covers(restic.FinalPath(path), restic.FinalPath(key))
}

// OnlyOn is what has no other copy than the one on the stick with that serial: lost is the
// keys that are not on this PC either, and bare those that are.
func OnlyOn(v *config.KeyVault, serial string) (lost, bare []string, passwords bool) {
	this, _ := v.Copy(config.CopyUSB, serial)
	if this.Fault == config.FaultGone {
		return nil, nil, false // not there either
	}
	others := slices.DeleteFunc(slices.Clone(v.Copies), func(c config.KeyCopy) bool {
		return c.Where == config.CopyUSB && c.Serial == serial || c.Fault != ""
	})
	for _, it := range v.Items {
		if _, ok := this.Items[it.ID]; !ok || slices.ContainsFunc(others, func(c config.KeyCopy) bool {
			_, ok := c.Items[it.ID]
			return ok
		}) {
			continue
		}
		if fp, onPC, err := Fingerprint(BehindLink(it.Path)); err == nil && (!onPC || fp.Files == 0) {
			lost = append(lost, it.Name)
		} else {
			bare = append(bare, it.Name)
		}
	}
	return lost, bare, this.Passwords && !slices.ContainsFunc(others, func(c config.KeyCopy) bool { return c.Passwords })
}

// leftoversOf finds older copies of the item at path left on this PC under
// other names, which nothing else tidies away: the files a restore moved
// aside ("<name>.before-restore") or was writing when it stopped
// ("<name>.restore-*"), beside a key or inside a folder of keys. For a key
// that is not on this PC it also finds an old copy without a password that
// the sweep left beside it, because the key is meant to be gone.
//
// They are kept out of every backup (restic.Repo.Aside), but each may be a
// key without its password, and only the person can tell whether it is the
// one to keep.
func leftoversOf(path string, onPC bool) []string {
	if path == "" {
		return nil
	}
	path = filepath.Clean(path)
	leftover := func(name, base string) bool {
		name, base = strings.ToLower(name), strings.ToLower(base)
		if strings.HasPrefix(name, base+".before-restore") || strings.HasPrefix(name, base+".restore-") {
			return true
		}
		return !onPC && strings.HasPrefix(name, base+sufUnprotected)
	}
	var out []string
	dir, base := filepath.Split(path)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && leftover(e.Name(), base) {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrPermission) {
					return nil
				}
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			name := strings.ToLower(d.Name())
			if strings.Contains(name, ".before-restore") || strings.Contains(name, ".restore-") {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

func sortedRepos(m map[string]time.Time) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// keyState reads a small key file's PEM label. Nothing is decrypted.
func keyState(path string) policykey.State {
	info, err := os.Stat(path)
	if err != nil || info.Size() > 64<<10 {
		return policykey.NotAKey
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return policykey.NotAKey
	}
	defer zero(data)
	return policykey.Inspect(data)
}

func rank(s string) int {
	switch s {
	case StateBad:
		return 2
	case StateWarn:
		return 1
	}
	return 0
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func list(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	out := ""
	for i, n := range names {
		switch {
		case i == 0:
			out = n
		case i == len(names)-1:
			out += " and " + n
		default:
			out += ", " + n
		}
	}
	return out
}
