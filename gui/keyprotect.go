package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// Putting a password on policy keys from the Keys screen, and taking the old
// copies without one away. A policy key is one that something is signed with.
// Often there are two: one that signs, and a spare for the day that one is lost.
//
// Two passwords pass through here, and neither is kept: the key's new
// password, which whatever signs with it will ask for, and the vault password that
// opens the copies to update. They are refused if they are the same, and a key
// password that opens another policy key is refused too: the spare is there for
// a key whose password got out.

const protectTimeout = 20 * time.Minute

// ProtectResult is what giving a key its password came to.
type ProtectResult struct {
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
	// Stale is the places that now hold older copies without a password, for
	// the page to offer removing.
	Stale []vault.Place `json:"stale,omitempty"`
}

func protectFail(err error) ProtectResult { return ProtectResult{Error: err.Error()} }

// checkKeyPassword applies the rules for a key's new password.
//
// The other policy key is checked wherever it is: on this PC, or — when it is
// kept on sticks only — in memory, off any plugged-in stick that holds it.
// Protecting one first and the other second must not let the second take the
// first one's password unnoticed.
func checkKeyPassword(ctx context.Context, cfg *config.Config, it config.KeyItem, password, confirm, vaultPassword string) error {
	if password != confirm {
		return errors.New("the two key passwords are different")
	}
	if err := policykey.CheckPassword(password); err != nil {
		return err
	}
	if password == vaultPassword {
		return errors.New("use a different password from the vault password — whoever learns one should not have both")
	}
	opens := func(data []byte) bool {
		if policykey.Inspect(data) != policykey.Protected {
			return false
		}
		_, err := policykey.Open(data, password)
		return err == nil
	}
	for _, other := range cfg.Keys.Items {
		if other.ID == it.ID || !other.IsPolicy() {
			continue
		}
		if data, err := os.ReadFile(other.Path); err == nil {
			if opens(data) {
				return fmt.Errorf("that is %s's password — give each key its own", other.Name)
			}
			continue
		}
		for _, s := range pluggedSticks(cfg) {
			repo := vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false)
			held, err := vault.Holding(ctx, repo)
			if err != nil {
				continue
			}
			h, ok := vault.HolderOf(held, other.Path)
			if !ok {
				continue
			}
			data, err := vault.ReadKey(ctx, repo, h.Snapshot.ID, other.Path)
			if err != nil {
				continue
			}
			same := opens(data)
			zeroBytes(data)
			if same {
				return fmt.Errorf("that is %s's password — give each key its own", other.Name)
			}
		}
	}
	return nil
}

// stickAt is a recorded stick that is plugged in now.
type stickAt struct {
	Root  string
	Label string
	Copy  config.KeyCopy
}

func pluggedSticks(cfg *config.Config) []stickAt {
	var out []stickAt
	drives := listDrives()
	for _, c := range cfg.Keys.USB() {
		for _, d := range drives {
			if d.Serial == c.Serial && d.HasVault {
				out = append(out, stickAt{Root: d.Root, Label: d.Name(), Copy: c})
			}
		}
	}
	return out
}

// openCheck opens a copy with the vault password, before anything changes.
func openCheck(ctx context.Context, repo *restic.Repo, label string) error {
	switch err := vault.Exists(ctx, repo); {
	case err == nil:
		return nil
	case errors.Is(err, vault.ErrWrongPassword):
		return fmt.Errorf("that vault password does not open %s, so nothing was changed", label)
	default:
		return fmt.Errorf("%s could not be opened, so nothing was changed: %s", label, restic.Explain(err.Error()))
	}
}

func staleFor(a *App, id string) []vault.Place {
	cfg, err := a.cfg()
	if err != nil || cfg.Keys == nil {
		return nil
	}
	var out []vault.Place
	for _, c := range cfg.Keys.Copies {
		for _, s := range c.Stale {
			if s == id && c.Fault != config.FaultGone {
				out = append(out, vault.Place{Where: c.Where, Serial: c.Serial, Label: c.Label})
			}
		}
	}
	return out
}

// ProtectKey puts a password on a policy key that is on this PC, then
// writes every copy it can reach again so they hold the protected file.
//
// Every copy is opened with the vault password before the key is touched, so
// a mistyped password or an unreachable box changes nothing. After the key is
// protected, a copy that cannot be written is reported by name, and the Keys
// screen goes on saying that copy has no password until it is written.
func (a *App) ProtectKey(id, password, confirm, vaultPassword string) ProtectResult {
	unlock, err := a.lockKeys()
	if err != nil {
		return protectFail(err)
	}
	defer unlock()
	cfg, err := a.cfg()
	if err != nil {
		return protectFail(err)
	}
	if cfg.Keys == nil {
		return protectFail(errors.New("set up the key vault first"))
	}
	it, ok := cfg.Keys.Item(id)
	if !ok || !it.IsPolicy() {
		return protectFail(fmt.Errorf("%q is not a policy key", id))
	}
	if did, err := vault.SweepLeftovers(it.Path, vault.KeptOffPC(cfg.Keys, it)); err != nil {
		return protectFail(err)
	} else if len(did) > 0 {
		log.Printf("keys: %s", strings.Join(did, "; "))
	}
	data, err := os.ReadFile(it.Path)
	if err != nil {
		return protectFail(fmt.Errorf("%s is not on this PC — use Add password with the stick plugged in", it.Name))
	}
	state := policykey.Inspect(data)
	if state == policykey.NotAKey {
		return protectFail(fmt.Errorf("%s is not a P-256 key in PEM form, so Spareshelf will not touch it", it.Path))
	}
	ctx, cancel := context.WithTimeout(context.Background(), protectTimeout)
	defer cancel()
	if err := checkKeyPassword(ctx, cfg, it, password, confirm, vaultPassword); err != nil {
		return protectFail(err)
	}
	if state == policykey.Protected {
		if _, err := policykey.Open(data, password); err != nil {
			return protectFail(fmt.Errorf("%s already has a password, and that is not it", it.Name))
		}
	}
	_, hasOnline := cfg.Keys.Online()
	online := hasOnline && !it.USBOnly
	if online {
		repo, err := onlineVault(cfg, vaultPassword)
		if err != nil {
			return protectFail(err)
		}
		if err := openCheck(ctx, repo, "the online copy"); err != nil {
			return protectFail(err)
		}
	}
	sticks := pluggedSticks(cfg)
	for _, s := range sticks {
		if err := openCheck(ctx, vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false), s.Label); err != nil {
			return protectFail(err)
		}
	}

	var parts []string
	if state == policykey.Plain {
		if err := vault.ProtectFile(it.Path, password); err != nil {
			return protectFail(err)
		}
		parts = append(parts, fmt.Sprintf("%s now has a password, and opens with it as the same key.", it.Name))
		// Which source backups still hold it without one is told by this.
		// Without it the file's own time stands in, which is the same
		// moment until the key is written again.
		now := time.Now()
		if err := a.updateCfg(func(c *config.Config) error {
			if c.Keys != nil {
				for i := range c.Keys.Items {
					if c.Keys.Items[i].ID == id {
						c.Keys.Items[i].ProtectedAt = now
					}
				}
			}
			return nil
		}); err != nil {
			log.Printf("keys: %s has its password, but recording when failed: %v", it.Name, err)
		}
	} else {
		parts = append(parts, fmt.Sprintf("%s already had that password.", it.Name))
	}

	// The copies. Each is reported; one failing does not stop the next.
	var done, failed []string
	if online {
		if _, err := a.writeOnline(ctx, cfg, vaultPassword, false); err != nil {
			failed = append(failed, "the online copy ("+err.Error()+")")
		} else {
			done = append(done, "the online copy")
		}
	}
	for _, s := range sticks {
		if _, name, err := a.writeStick(ctx, cfg, s.Root, vaultPassword, false); err != nil {
			failed = append(failed, name+" ("+err.Error()+")")
		} else {
			done = append(done, name)
		}
	}
	if len(done) > 0 {
		parts = append(parts, "Written again and read back: "+strings.Join(done, ", ")+".")
	}
	if len(failed) > 0 {
		parts = append(parts, "Not updated, and still without the password: "+strings.Join(failed, "; ")+".")
	}
	if missing := absentSticks(cfg, sticks); len(missing) > 0 {
		parts = append(parts, "Not plugged in, so still without the password: "+strings.Join(missing, ", ")+
			". Copy to them when they are.")
	}
	return ProtectResult{Message: strings.Join(parts, " "), Stale: staleFor(a, id)}
}

func absentSticks(cfg *config.Config, plugged []stickAt) []string {
	var out []string
	for _, c := range cfg.Keys.USB() {
		here := c.Fault == config.FaultGone // and has no copy to give one to
		for _, s := range plugged {
			if s.Copy.Serial == c.Serial {
				here = true
			}
		}
		if !here {
			out = append(out, c.Label)
		}
	}
	return out
}

// ProtectUSBKey puts a password on a policy key kept on sticks only.
//
// The key comes off the stick at root into memory — never into a file on this
// PC — is protected there, and is written back to that stick and to every
// other recorded stick that is plugged in, each read back and compared. The
// online copy is never touched.
func (a *App) ProtectUSBKey(id, root, password, confirm, vaultPassword string) ProtectResult {
	unlock, err := a.lockKeys()
	if err != nil {
		return protectFail(err)
	}
	defer unlock()
	cfg, err := a.cfg()
	if err != nil {
		return protectFail(err)
	}
	if cfg.Keys == nil {
		return protectFail(errors.New("set up the key vault first"))
	}
	it, ok := cfg.Keys.Item(id)
	if !ok || !it.IsPolicy() || !it.USBOnly {
		return protectFail(fmt.Errorf("%q is not a policy key kept on USB only", id))
	}
	if _, err := os.Stat(it.Path); err == nil {
		return protectFail(fmt.Errorf("%s is on this PC — add its password there instead", it.Name))
	}
	// Off the system disk, as for a copy: what is written here becomes the
	// stick's copy of a key kept nowhere else.
	if err := checkStick(root); err != nil {
		return protectFail(err)
	}
	if !vault.HasUSBVault(root) {
		return protectFail(fmt.Errorf("there is no key vault on %s", root))
	}
	_, serial, err := volumeOf(root)
	if err != nil {
		return protectFail(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), protectTimeout)
	defer cancel()
	if err := checkKeyPassword(ctx, cfg, it, password, confirm, vaultPassword); err != nil {
		return protectFail(err)
	}
	targets := []stickAt{{Root: root, Label: stickName(root), Copy: config.KeyCopy{Serial: serial}}}
	for _, s := range pluggedSticks(cfg) {
		if s.Copy.Serial != serial {
			targets = append(targets, s)
		}
	}
	for _, s := range targets {
		if err := openCheck(ctx, vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false), s.Label); err != nil {
			return protectFail(err)
		}
	}

	src := vaultRepo(cfg, vault.USBRepo(root), vaultPassword, false)
	held, err := vault.Holding(ctx, src)
	if err != nil {
		return protectFail(err)
	}
	h, ok := vault.HolderOf(held, it.Path)
	if !ok {
		return protectFail(fmt.Errorf("%s holds no copy of %s", targets[0].Label, it.Name))
	}
	data, err := vault.ReadKey(ctx, src, h.Snapshot.ID, it.Path)
	if err != nil {
		return protectFail(err)
	}
	defer zeroBytes(data)
	var prot []byte
	var key *ecdsa.PrivateKey
	switch policykey.Inspect(data) {
	case policykey.Plain:
		if key, err = policykey.PlainKey(data); err != nil {
			return protectFail(err)
		}
		if prot, err = policykey.Protect(data, password); err != nil {
			return protectFail(err)
		}
	case policykey.Protected:
		if key, err = policykey.Open(data, password); err != nil {
			return protectFail(fmt.Errorf("%s already has a password on %s, and that is not it", it.Name, targets[0].Label))
		}
		prot = append([]byte(nil), data...)
	default:
		return protectFail(fmt.Errorf("the copy of %s is not a P-256 key in PEM form", it.Name))
	}

	var done, failed []string
	for _, s := range targets {
		if err := a.protectOnStick(ctx, cfg, s, it, key, prot, password, vaultPassword); err != nil {
			err = a.stickFailed(ctx, vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false), s.Copy.Serial, s.Label, err)
			failed = append(failed, s.Label+" ("+err.Error()+")")
		} else {
			done = append(done, s.Label)
		}
	}
	var parts []string
	if len(done) > 0 {
		parts = append(parts, fmt.Sprintf("%s now has a password on %s, read back and checked. It never touched this PC's disk or the online copy.",
			it.Name, strings.Join(done, " and ")))
	}
	if len(failed) > 0 {
		parts = append(parts, "Not updated, and still without the password: "+strings.Join(failed, "; ")+".")
	}
	all := append([]stickAt(nil), targets...)
	if missing := absentSticks(cfg, all); len(missing) > 0 {
		parts = append(parts, "Not plugged in, so still without the password: "+strings.Join(missing, ", ")+
			". Plug it in and add the password there too.")
	}
	res := ProtectResult{Message: strings.Join(parts, " "), Stale: staleFor(a, id)}
	if len(done) == 0 {
		res.Error = res.Message
	}
	return res
}

// protectOnStick writes the protected key to one stick, unless its newest
// copy already is exactly that, and records it.
//
// A stick whose newest copy holds a different key is left alone. Two sticks
// can disagree — one holding a key made later than the other's — and nothing
// in sizes or dates tells them apart; writing over the newer one would leave
// its key only in a snapshot that the cleanup after is about to empty.
func (a *App) protectOnStick(ctx context.Context, cfg *config.Config, s stickAt, it config.KeyItem,
	key *ecdsa.PrivateKey, prot []byte, password, vaultPassword string) error {
	repo := vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false)
	_, serial, err := volumeOf(s.Root)
	if err != nil {
		return err
	}
	snap := ""
	held, err := vault.Holding(ctx, repo)
	if err != nil {
		return err
	}
	if h, ok := vault.HolderOf(held, it.Path); ok {
		cur, err := vault.ReadKey(ctx, repo, h.Snapshot.ID, it.Path)
		if err != nil && !errors.Is(err, vault.ErrNotHeld) {
			return err
		}
		if err == nil {
			same, serr := vault.SameKeyAs(cur, password, key)
			there := bytes.Equal(cur, prot)
			zeroBytes(cur)
			switch {
			case serr != nil || !same:
				return fmt.Errorf("it holds a different %s, so Spareshelf left it alone", it.Name)
			case there:
				snap = h.Snapshot.ID // there already, from an earlier run
			}
		}
	}
	if snap == "" {
		if snap, err = vault.WriteFromMemory(ctx, repo, it.Path, prot); err != nil {
			return err
		}
		if err := vault.WritePage(ctx, repo, s.Root, cfg.Keys.Items); err != nil {
			log.Printf("keys: %s: %v", s.Label, err) // it has the copy from before, which is still there
		}
	}
	now := time.Now()
	return recordCopy(a, config.KeyCopy{Where: config.CopyUSB, Label: s.Label, Serial: serial,
		Snapshot: snap, At: now, Vault: vault.Openers(s.Root), Items: map[string]config.Fingerprint{
			it.ID: {Files: 1, Bytes: int64(len(prot)), Newest: now.Unix(), Locked: true}}}, false)
}

// RemoveOldKeyCopies takes the copies of a key that have no password out of
// one place's older snapshots — the online copy ("online", serial "") or a
// stick by its serial, which must be plugged in. Everything else in those
// snapshots stays, and it refuses unless the newest copy there has the
// password and is still there, byte for byte, afterwards.
func (a *App) RemoveOldKeyCopies(id, where, serial, keyPassword, vaultPassword string) KeysResult {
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
	it, ok := cfg.Keys.Item(id)
	if !ok || !it.IsPolicy() {
		return fail(fmt.Errorf("%q is not a policy key", id))
	}
	rec, ok := cfg.Keys.Copy(where, serial)
	if !ok {
		return fail(errors.New("Spareshelf has no record of that copy"))
	}
	if fp, ok := rec.Items[id]; !ok || !fp.Locked {
		return fail(fmt.Errorf("%s's newest copy in %s has no password yet, so nothing was removed", it.Name, rec.Label))
	}
	var repo *restic.Repo
	label, root := rec.Label, ""
	if where == config.CopyOnline {
		if repo, err = onlineVault(cfg, vaultPassword); err != nil {
			return fail(err)
		}
	} else {
		for _, s := range pluggedSticks(cfg) {
			if s.Copy.Serial == serial {
				repo = vaultRepo(cfg, vault.USBRepo(s.Root), vaultPassword, false)
				label, root = s.Label, s.Root
			}
		}
		if repo == nil {
			return fail(fmt.Errorf("plug in %s first", rec.Label))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), protectTimeout)
	defer cancel()
	if err := openCheck(ctx, repo, label); err != nil {
		return fail(err)
	}
	n, kept, err := vault.PurgeUnlocked(ctx, repo, it.Path, keyPassword)
	if err != nil {
		if root != "" {
			err = a.stickFailed(ctx, repo, serial, label, err)
		}
		return fail(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil {
			return errors.New("the key vault was removed while cleaning up")
		}
		c.Keys.ClearStale(where, serial, id)
		return nil
	}); err != nil {
		return fail(err)
	}
	log.Printf("keys: removed %s without a password from %d snapshot(s) in %s", it.Name, n, label)
	msg := fmt.Sprintf("%s: removed %d older copies without a password; the copy with the password is still there.", label, n)
	if kept > 0 {
		msg += fmt.Sprintf(" Kept %d older copies that hold a different %s — an earlier key, perhaps; Spareshelf never removes those.",
			kept, it.Name)
	}
	if root != "" && n > 0 { // the copies it went through have other IDs now, and the page has those
		if err := vault.WritePage(ctx, repo, root, cfg.Keys.Items); err != nil {
			log.Printf("keys: %s: %v", label, err)
			msg += " The page on the stick still names the copies from before. Copy to this stick again to put that right."
		}
	}
	return KeysResult{Message: msg, Removed: n, Kept: kept}
}

// sweepKeys settles what was cut off beside a key: taking it off this PC, and
// for a policy key putting a password on it. Run whenever the Keys screen is
// read, so a crash mid-way is cleared the next time anyone looks.
//
// Skipped while a vault operation runs: one in progress has its own files
// beside the key for a moment, and is not a crash.
func sweepKeys(cfg *config.Config) {
	if cfg.Keys == nil || !keysMu.TryLock() {
		return
	}
	defer keysMu.Unlock()
	for _, it := range cfg.Keys.Items {
		did, err := vault.FinishRemoval(it.Path)
		if it.IsPolicy() {
			swept, serr := vault.SweepLeftovers(it.Path, vault.KeptOffPC(cfg.Keys, it))
			did, err = append(did, swept...), errors.Join(err, serr)
		}
		if err != nil {
			log.Printf("keys: tidying after %s: %v", it.Path, err)
		}
		for _, d := range did {
			log.Printf("keys: %s", d)
		}
	}
}

func stickName(root string) string {
	label, _, _ := volumeOf(root)
	return vault.Drive{Root: root, Label: label}.Name()
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
