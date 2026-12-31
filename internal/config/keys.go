package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// KeyVault is where secret keys are kept safe: signing keys, SSH keys and the
// like.
//
// It is not a source. A source is backed up on a schedule under a password
// this machine stores, which is right for documents and wrong for a key: a
// hacked PC holds that password too, so the backup protects the key against
// a dead drive and nothing else. The vault's password is typed each time and
// never saved, so the copies it writes stay closed to whoever has this PC.
type KeyVault struct {
	// URL is the online repository, beside the backups but under its own
	// password. Empty when there is none: the vault is then kept on USB sticks
	// alone, which is all it takes to get the keys back.
	URL   string    `json:"url"`
	Items []KeyItem `json:"items"`
	// Copies is every verified write of the vault: the online repository and
	// each USB stick, newest state of each.
	Copies []KeyCopy `json:"copies,omitempty"`
	// RepoPasswords puts Spareshelf's own repository passwords on USB copies.
	// They exist on this machine only, wrapped with DPAPI, so a dead drive
	// would otherwise take every backup with it.
	RepoPasswords bool `json:"repoPasswords"`
}

// KeyItem is one thing the vault looks after: a key file, or a folder of them.
type KeyItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	// USBOnly keeps an item off everything online — the vault's own online
	// copy and every source's backups alike. It goes to USB copies only, and
	// once one is verified Spareshelf offers to take it off this PC.
	USBOnly bool `json:"usbOnly,omitempty"`
	// USBOnlySince is when USBOnly was switched on. Backups made after it
	// left the item out, so only older ones can still hold it.
	USBOnlySince time.Time `json:"usbOnlySince,omitzero"`
	// RemovedAt is when the PC copy was removed after a verified USB copy, so
	// that its absence reads as intended rather than as a loss.
	RemovedAt time.Time `json:"removedAt,omitzero"`
	// Policy marks a policy key, which something is signed with: a P-256
	// PKCS#8 file that should carry a password, which Spareshelf can add.
	// Like Repo.External, it is only ever written into the settings by hand.
	Policy bool `json:"policy,omitempty"`
	// ProtectedAt is when Spareshelf put a password on a policy key. Backups
	// of its folder made before then hold it without one.
	ProtectedAt time.Time `json:"protectedAt,omitzero"`
}

// IsPolicy reports a policy key, which Spareshelf offers to put a password on.
// Never inferred from the file alone: many keys are the same kind of PEM, and a
// password on one would stop a tool that can't ask for it.
func (it KeyItem) IsPolicy() bool { return it.Policy }

// MarkedAt is when the item became USB-only. Unknown counts as now, so that
// every backup is suspected of holding it rather than none.
func (it KeyItem) MarkedAt() time.Time {
	if it.USBOnlySince.IsZero() {
		return time.Now()
	}
	return it.USBOnlySince
}

// KeyCopy is one verified write of the vault.
type KeyCopy struct {
	// Where is "online" or "usb".
	Where string `json:"where"`
	// Label is what to call it: "online", or the stick's name and letter.
	Label string `json:"label"`
	// Serial identifies a stick by its volume serial number, which survives a
	// change of drive letter.
	Serial   string    `json:"serial,omitempty"`
	Snapshot string    `json:"snapshot"`
	At       time.Time `json:"at"`
	// Items is what each item looked like when this copy was written and
	// checked, by item ID. An item absent here is not in this copy.
	Items map[string]Fingerprint `json:"items"`
	// Passwords is set when the copy holds the repository passwords.
	Passwords bool `json:"passwords,omitempty"`
	// PasswordRepos is which repositories' passwords the copy holds, each with
	// when this PC's password for it was set, as it was when copied. A
	// password set since, or a repository whose password was not on this PC
	// then, makes the copy out of date. It records nothing about the
	// passwords themselves.
	PasswordRepos map[string]time.Time `json:"passwordRepos,omitempty"`
	// Stale is the items whose older copies here have no password, though the
	// newest one does: put there before the key got its password, and still
	// there until they are removed.
	Stale []string `json:"stale,omitempty"`
	// Verified is when the copy was last read back in full without being
	// written to: a check of a stick that only sits in a drawer.
	Verified time.Time `json:"verified,omitzero"`
	// Fault is why this is no copy to rely on: one of those below, or "". It lasts until the
	// copy is found whole, or a new one takes its place.
	Fault string `json:"fault,omitempty"`
	// Broken is that damage was found in it. A stick whose folder is away for a while has it
	// as damaged as before when it is back.
	Broken bool `json:"broken,omitempty"`
	// Vault is which vault on a stick this copy is in, by the names of the files that open it.
	// Where another PC copies there too, it may be deleted and made anew from that one.
	Vault []string `json:"vault,omitempty"`
	// Others is the other PCs that had copied to the same stick by then.
	Others []string `json:"others,omitempty"`
}

// Elsewhere reports whether the vault that these files open is another than the one that this
// copy is in. Not knowing which one that is, it is not.
func (c KeyCopy) Elsewhere(vault []string) bool {
	return len(c.Vault) > 0 && len(vault) > 0 &&
		!slices.ContainsFunc(vault, func(name string) bool { return slices.Contains(c.Vault, name) })
}

const (
	FaultDamaged = "damaged" // a check found some of it broken
	FaultGone    = "gone"    // the stick was plugged in, and had no such folder on it
)

// ReadBackAt is when this copy was last read back and found whole. Every
// write reads the whole copy back, so it is the later of the last write and
// the last check on its own.
func (c KeyCopy) ReadBackAt() time.Time {
	if c.Verified.After(c.At) {
		return c.Verified
	}
	return c.At
}

// Fingerprint says whether an item has changed since a copy was made, from
// sizes and times alone, and whether it has a password. It holds nothing
// derived from the key itself.
type Fingerprint struct {
	Files  int   `json:"files"`
	Bytes  int64 `json:"bytes"`
	Newest int64 `json:"newest"` // Unix seconds of the latest modification
	// Locked is a key file with a password on it.
	Locked bool `json:"locked,omitempty"`
}

// SameFile reports whether two fingerprints describe the same file, leaving
// Locked out: a record written before Locked existed has it false for a key
// that already had its password, and the sizes and times say that it is
// still the very same file.
func (f Fingerprint) SameFile(o Fingerprint) bool {
	return f.Files == o.Files && f.Bytes == o.Bytes && f.Newest == o.Newest
}

// LeftoverGuards is every vault item's path. A password being added leaves
// the key's old file beside it for a moment, renamed, and a restore moves a
// different file in its way aside for good; restic.Repo.Aside keeps those
// names out of every backup, wherever the key is kept.
//
// Every item, not only policy keys: what a restore moves aside is as often
// the older copy of any key, and it is no less a key for its new name.
func (c *Config) LeftoverGuards() []string {
	if c.Keys == nil {
		return nil
	}
	var out []string
	for _, it := range c.Keys.Items {
		if it.Path != "" {
			out = append(out, filepath.Clean(it.Path))
		}
	}
	return out
}

// Where a copy lives.
const (
	CopyOnline = "online"
	CopyUSB    = "usb"
)

// FreeID is an ID for a key of that name which none of the others has. Two files by the same
// name had one between them: what was asked of the second was done to the first, and a copy's
// record of the two was of one.
func (v *KeyVault) FreeID(name string) string { return v.free(NewID("key", name)) }

func (v *KeyVault) free(id string) string {
	return Unused(id, func(id string) bool {
		_, taken := v.Item(id)
		return taken
	})
}

// tellApart gives keys that share an ID one each, which is how two of the same name were
// saved until now. What a record says of the ID is of the first from then on. Every load
// does this, and always in the same way, until the settings are saved the next time.
func (v *KeyVault) tellApart() {
	seen := map[string]bool{}
	for i := range v.Items {
		if seen[v.Items[i].ID] {
			v.Items[i].ID = v.free(v.Items[i].ID)
		}
		seen[v.Items[i].ID] = true
	}
}

// dropEmpty forgets what was written down as a copy of a folder that had nothing in it. It
// counted as one that is safe.
func (v *KeyVault) dropEmpty() {
	for _, c := range v.Copies {
		maps.DeleteFunc(c.Items, func(_ string, was Fingerprint) bool { return was.Files == 0 })
	}
}

// Item returns the item with that ID.
func (v *KeyVault) Item(id string) (KeyItem, bool) {
	for _, it := range v.Items {
		if it.ID == id {
			return it, true
		}
	}
	return KeyItem{}, false
}

// Online is the record of the online copy, if one was ever written.
func (v *KeyVault) Online() (KeyCopy, bool) {
	for _, c := range v.Copies {
		if c.Where == CopyOnline {
			return c, true
		}
	}
	return KeyCopy{}, false
}

// USB is every stick the vault has been copied to.
func (v *KeyVault) USB() []KeyCopy {
	var out []KeyCopy
	for _, c := range v.Copies {
		if c.Where == CopyUSB {
			out = append(out, c)
		}
	}
	return out
}

// Record replaces the record for the same place — the online copy, or the
// stick with that serial — or adds it.
//
// An item the new copy left out keeps its entry from the old record. Copies
// only ever add snapshots, so the place still holds it: a key removed from
// the PC is in every copy made before that, and one marked USB-only stays in
// the online copy until it is purged from there. Dropping the entry would
// report a key on a stick as having no copy anywhere.
//
// A key that had no password in the old record and has one in the new is
// marked Stale here: the place now holds both, and the old one should go.
func (v *KeyVault) Record(c KeyCopy) {
	for i := range v.Copies {
		old := v.Copies[i]
		if old.Where != c.Where || old.Serial != c.Serial {
			continue
		}
		stale := map[string]bool{}
		for _, id := range old.Stale {
			if _, still := v.Item(id); still {
				stale[id] = true
			}
		}
		for _, id := range c.Stale {
			stale[id] = true
		}
		for id, fp := range c.Items {
			// The same file is not a new version, whatever an older record
			// said about its password.
			if was, ok := old.Items[id]; ok && !was.Locked && fp.Locked && !was.SameFile(fp) {
				stale[id] = true
			}
		}
		c.Stale = nil
		for id := range stale {
			c.Stale = append(c.Stale, id)
		}
		sort.Strings(c.Stale)
		// The repository passwords stay on a stick once copied there: a
		// write of one key alone does not take them off. Which ones they are
		// is the newest write's that held any.
		if !c.Passwords {
			c.PasswordRepos = old.PasswordRepos
		}
		c.Passwords = c.Passwords || old.Passwords
		if c.Others == nil {
			c.Others = old.Others
		}
		for id, fp := range old.Items {
			if _, kept := c.Items[id]; kept {
				continue
			}
			if _, still := v.Item(id); !still {
				continue
			}
			if c.Items == nil {
				c.Items = map[string]Fingerprint{}
			}
			c.Items[id] = fp
		}
		v.Copies[i] = c
		return
	}
	v.Copies = append(v.Copies, c)
}

// Replace records a copy written to a repository that was created for it,
// dropping whatever the place's earlier record said.
//
// Record's carrying forward rests on copies only ever adding snapshots to a
// repository that was already there. A repository made new — a stick whose
// vault folder was deleted, which keeps its volume serial, or an online
// vault recreated on the box — holds this copy and nothing older, so the old
// record's items and its repository passwords are not there. Carried
// forward, a USB-only key removed from the PC would read as safe on a stick
// that no longer holds it anywhere.
func (v *KeyVault) Replace(c KeyCopy) {
	for i := range v.Copies {
		if v.Copies[i].Where == c.Where && v.Copies[i].Serial == c.Serial {
			v.Copies[i] = c
			return
		}
	}
	v.Copies = append(v.Copies, c)
}

// Drop forgets that a place holds items: they were purged from the online copy, or what is
// there was looked through without finding them.
func (v *KeyVault) Drop(where, serial string, ids ...string) {
	v.at(where, serial, func(c *KeyCopy) {
		for _, id := range ids {
			delete(c.Items, id)
		}
	})
}

// DropPasswords forgets that a place holds the passwords of the storage.
func (v *KeyVault) DropPasswords(where, serial string) {
	v.at(where, serial, func(c *KeyCopy) { c.Passwords, c.PasswordRepos = false, nil })
}

// ClearStale records that a place no longer holds an item's old copies
// without a password.
func (v *KeyVault) ClearStale(where, serial, id string) {
	for i := range v.Copies {
		c := &v.Copies[i]
		if c.Where != where || c.Serial != serial {
			continue
		}
		var keep []string
		for _, s := range c.Stale {
			if s != id {
				keep = append(keep, s)
			}
		}
		c.Stale = keep
	}
}

// MarkVerified records that a place's copy was read back whole at at.
func (v *KeyVault) MarkVerified(where, serial string, at time.Time) bool {
	return v.at(where, serial, func(c *KeyCopy) { c.Verified, c.Fault, c.Broken = at, "", false })
}

// SetFault records what is wrong with a place's copy, or that nothing is as far as can be
// seen. Damage that was found in it once is still there then: only reading it back says more.
func (v *KeyVault) SetFault(where, serial, fault string) bool {
	return v.at(where, serial, func(c *KeyCopy) {
		if c.Broken = c.Broken || fault == FaultDamaged; c.Broken && fault == "" {
			fault = FaultDamaged
		}
		c.Fault = fault
	})
}

// SetVault records which vault a stick's copy is in.
func (v *KeyVault) SetVault(serial string, vault []string) bool {
	return v.at(CopyUSB, serial, func(c *KeyCopy) { c.Vault = vault })
}

// SetOthers records which other PCs copied to the same stick.
func (v *KeyVault) SetOthers(serial string, names []string) bool {
	return v.at(CopyUSB, serial, func(c *KeyCopy) { c.Others = names })
}

func (v *KeyVault) at(where, serial string, change func(*KeyCopy)) bool {
	i := slices.IndexFunc(v.Copies, func(c KeyCopy) bool { return c.Where == where && c.Serial == serial })
	if i >= 0 {
		change(&v.Copies[i])
	}
	return i >= 0
}

// Forget takes the record of a place out. A stick that is lost, broken or formatted counted as
// a safe copy for good.
func (v *KeyVault) Forget(where, serial string) bool {
	n := len(v.Copies)
	v.Copies = slices.DeleteFunc(v.Copies, func(c KeyCopy) bool { return c.Where == where && c.Serial == serial })
	return len(v.Copies) < n
}

// Copy is the record for one place.
func (v *KeyVault) Copy(where, serial string) (KeyCopy, bool) {
	for _, c := range v.Copies {
		if c.Where == where && c.Serial == serial {
			return c, true
		}
	}
	return KeyCopy{}, false
}

// NeverOnline is every path that must stay out of every online backup.
//
// It is enforced in restic.Repo.Backup, the one place every backup, archive
// and offload passes through, rather than by each source remembering an
// exclude: a key that is meant never to be online must not reach a repository
// because one source somewhere happens to cover its folder.
func (c *Config) NeverOnline() []string {
	if c.Keys == nil {
		return nil
	}
	var out []string
	for _, it := range c.Keys.Items {
		if it.USBOnly && it.Path != "" {
			out = append(out, filepath.Clean(it.Path))
		}
	}
	return out
}

// Covers reports whether path is root or lies beneath it, ignoring case as
// Windows does.
func Covers(root, path string) bool {
	r := strings.ToLower(filepath.Clean(root))
	p := strings.ToLower(filepath.Clean(path))
	if r == p {
		return true
	}
	if !strings.HasSuffix(r, `\`) {
		r += `\`
	}
	return strings.HasPrefix(p, r)
}

// SuggestedKeys is what a new vault starts with: the keys found on this
// machine, or none, rather than a page of missing files.
func SuggestedKeys() []KeyItem {
	ssh := filepath.Join(homeDir(), ".ssh")
	if _, err := os.Stat(ssh); err != nil {
		return nil
	}
	return []KeyItem{{ID: "ssh", Name: "SSH keys", Path: ssh}}
}
