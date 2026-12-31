package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/vault"
)

// The Keys screen.
//
// Every operation here takes the vault password as an argument and drops it
// when it returns. It is never stored, never logged and never sent back to
// the page: a vault whose password sat on this PC would protect the keys
// against a dead drive and against nothing else.

// keysMu keeps vault operations one at a time. Two writes racing would each
// record a copy the other had not checked.
var keysMu sync.Mutex

const (
	onlineTimeout = 5 * time.Minute
	// A first copy to a slow stick includes restic.exe, about 25 MB.
	usbTimeout = 10 * time.Minute
	// minVaultPassword guards every key there is, against anyone who gets
	// hold of a copy and can guess at leisure.
	minVaultPassword = 12
)

// checkStick, listDrives and volumeOf are the vault's, replaceable so a test
// can use temporary folders as sticks — two of them, with serials of their own.
// removeFromPC is too, so a test can save a change while it runs.
var (
	checkStick   = vault.CheckStick
	listDrives   = vault.Drives
	volumeOf     = vault.VolumeOf
	removeFromPC = vault.RemoveFromPC
)

// KeysView is the Keys screen.
type KeysView struct {
	vault.Status
	URL           string          `json:"url"`
	RepoPasswords bool            `json:"repoPasswords"`
	Online        *config.KeyCopy `json:"online,omitempty"`
	Sticks        []StickView     `json:"sticks"`
	Drives        []DriveView     `json:"drives"`
	// Covering names, per key, the sources whose folders hold it: the ones
	// that would back it up online if it stopped being USB-only.
	Covering map[string][]string `json:"covering,omitempty"`
	Error    string              `json:"error,omitempty"`
}

// StickView is a USB stick the vault was copied to.
type StickView struct {
	Label     string    `json:"label"`
	Serial    string    `json:"serial"`
	At        time.Time `json:"at"`
	Items     int       `json:"items"`
	Passwords bool      `json:"passwords"`
	// ReadBack is when it was last read back whole: written, or checked.
	ReadBack time.Time `json:"readBack"`
	// Root is where it is plugged in now, empty when it is not.
	Root string `json:"root,omitempty"`
	// Folder is what the folder with the copy is called, while it is plugged in.
	Folder string `json:"folder,omitempty"`
	// Fault is why it does not count as a copy: "damaged", "gone" or "".
	Fault string `json:"fault,omitempty"`
	// Others is the other PCs that copied to it too.
	Others []string `json:"others,omitempty"`
	// Lost is the keys that are nowhere without this stick, and Bare those that would be on
	// this PC alone. LastPasswords is that no other stick has the passwords of the storage.
	Lost          []string `json:"lost,omitempty"`
	Bare          []string `json:"bare,omitempty"`
	LastPasswords bool     `json:"lastPasswords"`
}

// DriveView is a drive a copy could go to.
type DriveView struct {
	vault.Drive
	Name string `json:"name"`
}

// Keys reads the vault's state from this PC alone; nothing touches the network.
func (a *App) Keys() KeysView {
	cfg, err := a.cfg()
	if err != nil {
		return KeysView{Error: err.Error()}
	}
	sweepKeys(cfg)
	drives := listDrives()
	cfg = a.followSticks(cfg, drives)
	v := KeysView{Status: vault.CheckWith(cfg.Keys, keysKnown(cfg))}
	for _, d := range drives {
		v.Drives = append(v.Drives, DriveView{Drive: d, Name: d.Name()})
	}
	if cfg.Keys == nil {
		return v
	}
	v.URL, v.RepoPasswords = cfg.Keys.URL, cfg.Keys.RepoPasswords
	v.Covering = map[string][]string{}
	for _, it := range cfg.Keys.Items {
		for _, s := range coveringSources(cfg, it) {
			v.Covering[it.ID] = append(v.Covering[it.ID], s.Name)
		}
	}
	if c, ok := cfg.Keys.Online(); ok {
		v.Online = &c
	}
	for _, c := range cfg.Keys.USB() {
		s := StickView{Label: c.Label, Serial: c.Serial, At: c.At, Items: len(c.Items), Passwords: c.Passwords,
			ReadBack: c.ReadBackAt(), Fault: c.Fault, Others: c.Others}
		s.Lost, s.Bare, s.LastPasswords = vault.OnlyOn(cfg.Keys, c.Serial)
		for _, d := range drives {
			if d.Serial == c.Serial {
				s.Root, s.Folder = d.Root, vault.FolderOn(d.Root)
			}
		}
		v.Sticks = append(v.Sticks, s)
	}
	return v
}

// LookAfterKey adds a key that Spareshelf signs in with and that the vault did not look after:
// one of those that Status names as Loose.
func (a *App) LookAfterKey(path string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	if !slices.ContainsFunc(signIns(cfg), func(k vault.SignIn) bool { return k.Path == path }) {
		return "Spareshelf does not sign in with that key any more"
	}
	path = vault.BehindLink(path)
	if err := checkKeyPath(path); err != nil {
		return err.Error()
	}
	return errText(a.updateCfg(func(cfg *config.Config) error { return appendKey(cfg, path) }))
}

// KeysSummary is the vault's status for the dashboard.
func (a *App) KeysSummary() vault.Status {
	cfg, err := a.cfg()
	if err != nil {
		return vault.Status{State: vault.StateBad, Summary: []string{err.Error()}}
	}
	if cfg.Keys == nil && len(suggestedKeys()) == 0 && len(signIns(cfg)) == 0 {
		// Most people have none, and it asked them to keep theirs safe all the same.
		return vault.Status{State: vault.StateOK}
	}
	return vault.CheckWith(cfg.Keys, keysKnown(cfg))
}

// SetUpKeys starts the vault with the keys found on this PC, and those that Spareshelf signs
// in with. It writes nothing anywhere but the configuration, and names no online copy: whose
// storage that would be is not something to assume.
func (a *App) SetUpKeys() string {
	items := suggestedKeys()
	return errText(a.updateCfg(func(cfg *config.Config) error {
		if cfg.Keys != nil {
			return nil
		}
		cfg.Keys = &config.KeyVault{Items: items, RepoPasswords: true}
		for _, k := range vault.CheckWith(cfg.Keys, vault.Known{SignIns: signIns(cfg)}).Loose {
			if err := appendKey(cfg, vault.BehindLink(k.Path)); err != nil {
				log.Printf("keys: %v", err) // then the page names it, with a button to add it
			}
		}
		return nil
	}))
}

// suggestedKeys is the keys found on this PC, as a vault that begins now has them.
func suggestedKeys() (items []config.KeyItem) {
	for _, it := range config.SuggestedKeys() {
		it.Path = vault.BehindLink(it.Path)
		if it.ID == "ssh" && !vault.HasPrivateKey(it.Path) {
			continue
		}
		items = append(items, it)
	}
	return items
}

// AddKey asks for a key file, or a folder of keys, and adds it.
func (a *App) AddKey(folder bool) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	if cfg.Keys == nil {
		return "set up the key vault first"
	}
	d := openDialog().CanChooseDirectories(folder).CanChooseFiles(!folder).
		ShowHiddenFiles(true)
	if folder {
		d = d.SetTitle("Choose a folder of keys")
	} else {
		d = d.SetTitle("Choose a key file")
	}
	path, err := choose(d)
	if err != nil {
		return err.Error()
	}
	if path == "" {
		return "" // cancelled
	}
	// Read before taking the settings lock, not under it: a folder too large
	// for the vault is only known to be once it has been read, and every
	// screen, the scheduler and the heartbeat waited on that lock meanwhile.
	path = vault.BehindLink(filepath.Clean(path))
	if err := checkKeyPath(path); err != nil {
		return err.Error()
	}
	// Added to the configuration as it is after the dialog, not as it was
	// before it: the dialog can stay open for as long as anyone likes.
	return errText(a.updateCfg(func(cfg *config.Config) error { return appendKey(cfg, path) }))
}

// addKey adds path to the vault, reading it first. See AddKey for why the
// two halves run apart there.
func addKey(cfg *config.Config, path string) error {
	path = vault.BehindLink(filepath.Clean(path))
	if err := keyOverlap(cfg, path); err != nil {
		return err
	}
	if err := checkKeyPath(path); err != nil {
		return err
	}
	return appendKey(cfg, path)
}

// checkKeyPath reads path and says why it cannot be a key, or nil.
func checkKeyPath(path string) error {
	if restic.OnShare(path) { // of which a copy could be made, and not read back
		return fmt.Errorf("the key vault can't take a key by the name of a network share. Give %s a drive letter in Windows, "+
			"then add the key from there", filepath.VolumeName(path))
	}
	fp, ok, err := vault.Fingerprint(path)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(path + " does not exist")
	}
	if fp.Files == 0 {
		return errors.New("there is no file in " + path)
	}
	if fp.Bytes > vault.MaxItemBytes {
		return fmt.Errorf("%s is %d MiB — too large for the key vault; back up the folder it is in instead",
			path, fp.Bytes>>20)
	}
	return nil
}

// keyOverlap says which key already covers path, or nil.
func keyOverlap(cfg *config.Config, path string) error {
	if cfg.Keys == nil {
		return errors.New("set up the key vault first")
	}
	for _, it := range cfg.Keys.Items {
		if config.Covers(it.Path, path) || config.Covers(path, it.Path) {
			return fmt.Errorf("%s is already looked after, as %q", path, it.Name)
		}
	}
	return nil
}

// appendKey adds a path already read by checkKeyPath. Quick: it runs under
// the settings lock.
func appendKey(cfg *config.Config, path string) error {
	if err := keyOverlap(cfg, path); err != nil {
		return err
	}
	name := filepath.Base(path)
	for _, it := range cfg.Keys.Items {
		if strings.EqualFold(it.Name, name) { // two rows that read the same say nothing
			name = fmt.Sprintf("%s (%s)", name, filepath.Base(filepath.Dir(path)))
			break
		}
	}
	cfg.Keys.Items = append(cfg.Keys.Items, config.KeyItem{ID: cfg.Keys.FreeID(name), Name: name, Path: path})
	return nil
}

// RemoveKey stops looking after a key. Its file and its copies stay.
//
// Refused for a USB-only key that is still somewhere. Being in the vault is what
// keeps it out of every source's backups, so forgetting it would let the next
// backup of its folder carry it online. Switching USB-only off first is the
// deliberate way.
func (a *App) RemoveKey(id string) string {
	return a.editKeys(func(v *config.KeyVault) error {
		for i, it := range v.Items {
			if it.ID == id {
				if vault.Guarded(v, it) {
					return fmt.Errorf("%s is USB only, and the vault is what keeps it out of every backup — "+
						"switch USB only off first if it really may go online", it.Name)
				}
				v.Items = append(v.Items[:i], v.Items[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("no key %q", id)
	})
}

// SetKeyUSBOnly keeps a key off everything online, or lets it back.
func (a *App) SetKeyUSBOnly(id string, on bool) string {
	return a.editKeys(func(v *config.KeyVault) error {
		for i := range v.Items {
			if v.Items[i].ID == id {
				if v.Items[i].USBOnly == on {
					return nil
				}
				v.Items[i].USBOnly = on
				v.Items[i].USBOnlySince = time.Time{}
				if on {
					v.Items[i].USBOnlySince = time.Now()
				} else {
					// Not kept off the PC any more, so its having been
					// removed from it no longer says anything.
					v.Items[i].RemovedAt = time.Time{}
				}
				return nil
			}
		}
		return fmt.Errorf("no key %q", id)
	})
}

// SetKeysRepoPasswords switches the repository passwords on USB copies.
func (a *App) SetKeysRepoPasswords(on bool) string {
	return a.editKeys(func(v *config.KeyVault) error { v.RepoPasswords = on; return nil })
}

// editKeys changes the vault's configuration, never while a copy is being
// written: marking a key USB-only halfway through an online backup would let
// that backup carry it and record it as safe.
func (a *App) editKeys(fn func(*config.KeyVault) error) string {
	unlock, err := a.lockKeys()
	if err != nil {
		return err.Error()
	}
	defer unlock()
	return errText(a.updateCfg(func(cfg *config.Config) error {
		if cfg.Keys == nil {
			return errors.New("set up the key vault first")
		}
		return fn(cfg.Keys)
	}))
}

// errText is an error as the page shows it: "" for none.
func errText(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}

// KeysResult is what a vault operation came to.
type KeysResult struct {
	Error string `json:"error,omitempty"`
	// Faulty is that the error is about what is on a stick, and not about getting at it.
	Faulty bool `json:"faulty,omitempty"`
	// NeedConfirm means there is no vault there yet: ask for the password a
	// second time, and call again with it, to create one.
	NeedConfirm bool   `json:"needConfirm,omitempty"`
	Message     string `json:"message,omitempty"`
	// Partly is that not everything came back that was to, which Message goes on to name.
	Partly bool `json:"partly,omitempty"`
	// Removable is USB-only keys still on this PC that a checked USB copy now
	// holds exactly.
	Removable []KeyRef `json:"removable,omitempty"`
	// Unprotect is keys a restore left alone: this PC's has a password, the
	// copy's has none. Calling again with their IDs and allowUnprotect puts
	// them back.
	Unprotect []KeyRef `json:"unprotect,omitempty"`
	// Removed and Kept count what RemoveOldKeyCopies took out and what it
	// left because it holds a different key. The page decides what to say
	// from these, not from the wording of Message.
	Removed int `json:"removed,omitempty"`
	Kept    int `json:"kept,omitempty"`
	// OtherPCs is who else keeps something online at the path PurgeOnlineKey
	// cleared: their copies stay, so the key may still be online in them.
	OtherPCs []string `json:"otherPCs,omitempty"`
}

// KeyRef names a key.
type KeyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

func fail(err error) KeysResult {
	if d, ok := errors.AsType[damagedCopy](err); ok {
		return KeysResult{Error: d.advice(), Faulty: true}
	}
	return KeysResult{Error: err.Error()}
}

// vaultRepo opens a vault copy with a typed password.
func vaultRepo(cfg *config.Config, url, password string, online bool) *restic.Repo {
	r := &restic.Repo{
		Binary: cfg.ResticBinary, URL: url, Backend: config.BackendOf(url), Connections: 2,
		Host: cfg.PC, Here: cfg.Here, Password: restic.StaticPassword(password),
		Alone: !online,
	}
	if online {
		r.Never = cfg.NeverOnline()
	}
	return r
}

// errNoOnlineVault is the answer to anything asked of the online copy on an
// install that keeps its keys on USB sticks alone.
var errNoOnlineVault = errors.New("no online storage has been set up for your keys, " +
	"so there is no online copy. A copy on a USB stick keeps them safe.")

// onlineVault opens the online copy with a typed password.
func onlineVault(cfg *config.Config, password string) (*restic.Repo, error) {
	if cfg.Keys == nil || cfg.Keys.URL == "" {
		return nil, errNoOnlineVault
	}
	return vaultRepo(cfg, cfg.Keys.URL, password, true), nil
}

// newVaultPassword checks a password for a vault about to be created.
func newVaultPassword(password, confirm string) error {
	if confirm != password {
		return errors.New("the two passwords are different")
	}
	if len([]rune(password)) < minVaultPassword {
		return fmt.Errorf("use at least %d characters — this password guards every key you have", minVaultPassword)
	}
	return nil
}

// samePassword refuses a new copy whose password would differ from the
// copies already made. One password for every copy is the whole of what has
// to be remembered; two would be a way to lose one.
//
// Only a definite "wrong password" refuses. A storage box that cannot be
// reached is not a reason to stop someone making a USB copy.
func samePassword(ctx context.Context, cfg *config.Config, password, except string) error {
	if cfg.Keys == nil {
		return nil
	}
	var try []*restic.Repo
	if _, ok := cfg.Keys.Online(); ok && except != config.CopyOnline {
		if online, err := onlineVault(cfg, password); err == nil {
			try = append(try, online)
		}
	}
	for _, c := range cfg.Keys.USB() {
		for _, d := range listDrives() {
			if d.Serial == c.Serial && d.Serial != except && d.HasVault {
				try = append(try, vaultRepo(cfg, vault.USBRepo(d.Root), password, false))
			}
		}
	}
	for _, r := range try {
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := vault.Exists(cctx, r)
		cancel()
		switch {
		case err == nil:
			return nil
		case errors.Is(err, vault.ErrWrongPassword):
			return errors.New("that is not the password your other key vault copies use — " +
				"use the same one everywhere, so one password opens every copy")
		default:
			log.Printf("keys: could not compare the password with %s: %v", r.URL, err)
		}
	}
	return nil
}

func (a *App) lockKeys() (func(), error) {
	if !keysMu.TryLock() {
		return nil, errors.New("another key vault operation is still running")
	}
	return keysMu.Unlock, nil
}

// BackUpKeys writes the online copy and reads it back.
func (a *App) BackUpKeys(password, confirm string) KeysResult {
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
	repo, err := onlineVault(cfg, password)
	if err != nil {
		return fail(err)
	}
	if password == "" {
		return fail(errors.New("no password given"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), onlineTimeout)
	defer cancel()

	create := false
	switch err := vault.Exists(ctx, repo); {
	case err == nil:
	case errors.Is(err, vault.ErrNoVault):
		if confirm == "" {
			return KeysResult{NeedConfirm: true}
		}
		if err := newVaultPassword(password, confirm); err != nil {
			return fail(err)
		}
		if err := samePassword(ctx, cfg, password, config.CopyOnline); err != nil {
			return fail(err)
		}
		create = true
	case errors.Is(err, vault.ErrWrongPassword):
		return fail(errors.New("that password does not open your online key vault"))
	default:
		return fail(errors.New("the online key vault could not be reached: " + restic.Explain(err.Error())))
	}

	res, err := a.writeOnline(ctx, cfg, password, create)
	if err != nil {
		return fail(err)
	}
	return KeysResult{Message: copied(res) + " online and read back: identical to this PC." + leftOut(res)}
}

// CopyKeysToUSB writes a USB copy to the drive at root and reads it back.
func (a *App) CopyKeysToUSB(root, password, confirm string) KeysResult {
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
	if password == "" {
		return fail(errors.New("no password given"))
	}
	if err := checkStick(root); err != nil {
		return fail(err)
	}
	if _, err := os.Stat(root); err != nil {
		return fail(fmt.Errorf("%s is not there — is the stick plugged in?", root))
	}
	_, serial, err := volumeOf(root)
	if err != nil {
		return fail(fmt.Errorf("read the drive at %s: %w", root, err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbTimeout)
	defer cancel()

	create := !vault.HasUSBVault(root)
	if vault.CopyFault(root, config.KeyCopy{}) == config.FaultDamaged {
		return fail(a.stickDamaged(ctx, vaultRepo(cfg, vault.USBRepo(root), password, false), serial, stickName(root)))
	}
	if create {
		if confirm == "" {
			return KeysResult{NeedConfirm: true}
		}
		if err := newVaultPassword(password, confirm); err != nil {
			return fail(err)
		}
		if err := samePassword(ctx, cfg, password, serial); err != nil {
			return fail(err)
		}
	}

	res, name, err := a.writeStick(ctx, cfg, root, password, create)
	if err != nil {
		return fail(err)
	}

	out := KeysResult{Message: fmt.Sprintf("%s to %s and read them back: identical to this PC.", copied(res), name)}
	if res.Passwords && len(res.Items) > 0 {
		out.Message += " The passwords of your storage are on it too."
	}
	if n := len(res.Before); n > 0 {
		out.Message += fmt.Sprintf(" The %s of %s on it %s that the stick had before: this PC does not have %s any more, or Windows "+
			"does not open %s. Restore on this page brings %s back.", plural(n, "password", "passwords"), named(res.Before),
			plural(n, "is the one", "are the ones"), plural(n, "it", "them"), plural(n, "it", "them"), plural(n, "it", "them"))
	}
	if n := len(res.Sealed); n > 0 {
		out.Message += fmt.Sprintf(" Not on it: the %s of %s, which Windows does not open any more. Type %s again in Settings, "+
			"from the recovery sheet, and copy to this stick once more.", plural(n, "password", "passwords"), named(res.Sealed),
			plural(n, "it", "them"))
	}
	out.Message += leftOut(res)
	if cfg, err = a.cfg(); err == nil && cfg.Keys != nil {
		in := signIns(cfg)
		for _, it := range cfg.Keys.Items {
			if it.USBOnly && vault.HeldOnUSB(cfg.Keys, it) && len(vault.NeededFor(it.Path, in)) == 0 {
				out.Removable = append(out.Removable, KeyRef{ID: it.ID, Name: it.Name, Path: it.Path})
			}
		}
	}
	return out
}

// writeOnline writes the online copy, reads it back, and records it.
func (a *App) writeOnline(ctx context.Context, cfg *config.Config, password string, create bool) (vault.Result, error) {
	repo, err := onlineVault(cfg, password)
	if err != nil {
		return vault.Result{}, err
	}
	if err := a.followKeys(cfg); err != nil {
		return vault.Result{}, err
	}
	res, err := vault.Write(ctx, repo, cfg.Keys.Items, vault.WriteOptions{Create: create})
	if err != nil {
		return res, err
	}
	return res, recordCopy(a, config.KeyCopy{Where: config.CopyOnline, Label: "online",
		Snapshot: res.Snapshot, At: time.Now(), Items: res.Items}, res.Created)
}

// writeStick writes a stick's copy — restic.exe and the restore page with it
// — reads it back, and records it. It returns the stick's name.
func (a *App) writeStick(ctx context.Context, cfg *config.Config, root, password string, create bool) (vault.Result, string, error) {
	label, serial, err := volumeOf(root)
	if err != nil {
		return vault.Result{}, "", fmt.Errorf("read the drive at %s: %w", root, err)
	}
	name := vault.Drive{Root: root, Label: label}.Name()
	bin, err := resticPath(cfg.ResticBinary)
	if err != nil {
		return vault.Result{}, name, err
	}
	if err := a.followKeys(cfg); err != nil {
		return vault.Result{}, name, err
	}
	if err := vault.PrepareUSB(root, bin); err != nil {
		return vault.Result{}, name, err
	}
	repo := vaultRepo(cfg, vault.USBRepo(root), password, false)
	var pw []byte
	var held map[string]time.Time
	var sealed, before []string
	if cfg.Keys.RepoPasswords {
		var ps []vault.RepoPassword
		if ps, held, sealed, err = repoPasswords(cfg); err != nil {
			return vault.Result{}, name, err
		}
		if !create {
			ps, before = withBefore(ctx, repo, cfg.Repos, ps)
			sealed = slices.DeleteFunc(sealed, func(s string) bool { return slices.Contains(before, s) })
			if rec, ok := cfg.Keys.Copy(config.CopyUSB, serial); ok {
				for _, name := range before {
					if at, ok := rec.PasswordRepos[name]; ok {
						held[name] = at
					}
				}
			}
		}
		if len(ps) > 0 {
			pw = vault.FormatPasswords(ps, time.Now(), cfg.PC)
		}
	}
	// The settings go too: the repositories, sources and keys, and where
	// each lives. With the passwords and the keys they are what a new PC
	// needs to be this one again, and the settings file itself is on the
	// PC that may be the thing lost.
	settings, err := cfg.ForStick()
	if err != nil {
		return vault.Result{}, name, err
	}
	res, err := vault.Write(ctx, repo, cfg.Keys.Items,
		vault.WriteOptions{USB: true, Passwords: pw, Settings: settings, Create: create})
	res.Sealed, res.Before = sealed, before
	if err == nil {
		err = vault.WritePage(ctx, repo, root, cfg.Keys.Items)
	}
	c := config.KeyCopy{Where: config.CopyUSB, Label: name, Serial: serial,
		Snapshot: res.Snapshot, At: time.Now(), Items: maps.Clone(res.Items), Passwords: res.Passwords, Vault: vault.Openers(root)}
	if err == nil {
		c.Others, err = otherPCs(ctx, repo)
	}
	var gone []string
	if err == nil && !res.Created {
		gone, err = a.stillThere(ctx, repo, cfg, &c, &res)
	}
	if err != nil {
		if errors.Is(err, vault.ErrWrongPassword) {
			return res, name, errors.New("that password does not open the key vault on this stick")
		}
		return res, name, a.stickFailed(ctx, repo, serial, name, err)
	}
	if res.Passwords {
		c.PasswordRepos = held
	}
	return res, name, recordCopy(a, c, res.Created, gone...)
}

// stillThere looks for the keys that a copy just made left out, because they are not on this
// PC, in the copies before it on the same stick. The record went on saying that the stick had
// them, with the date of the new copy, and nobody had looked. One that it has and the record
// does not know of, on a stick that was off the list for a while, goes into c, and what the
// record has and the stick does not is gone.
func (a *App) stillThere(ctx context.Context, repo *restic.Repo, cfg *config.Config, c *config.KeyCopy, res *vault.Result) (gone []string, err error) {
	left := slices.DeleteFunc(slices.Clone(cfg.Keys.Items), func(it config.KeyItem) bool {
		_, copied := c.Items[it.ID]
		return copied
	})
	rec, _ := cfg.Keys.Copy(c.Where, c.Serial)
	var has map[string]config.Fingerprint
	if !rec.Elsewhere(c.Vault) { // or what is there at the same places is another PC's
		if has, err = vault.HeldThere(ctx, repo, left); err != nil {
			return nil, err
		}
	}
	for _, it := range left {
		_, known := rec.Items[it.ID]
		switch fp, ok := has[it.ID]; {
		case ok && !known:
			c.Items[it.ID] = fp
		case !ok && known:
			gone, res.Gone = append(gone, it.ID), append(res.Gone, it.Name)
		}
	}
	return gone, nil
}

// copied is how a sentence about a copy begins. Without a key it is one of what else
// there is to lose with this PC.
func copied(res vault.Result) string {
	switch {
	case len(res.Items) > 0:
		return fmt.Sprintf("Copied %s (%s)", count(len(res.Items), "key", "keys"), count(res.Files, "file", "files"))
	case res.Passwords:
		return "Copied the passwords of your storage and Spareshelf's settings"
	}
	return "Copied Spareshelf's settings"
}

// leftOut says what of the vault a copy does not have, in sentences to go on with.
func leftOut(res vault.Result) (say string) {
	if len(res.Missing) > 0 {
		say += " Not on this PC, so not copied: " + strings.Join(res.Missing, ", ") + "."
	}
	if len(res.Gone) > 0 {
		say += " The stick had a copy of " + named(res.Gone) + " before, and has none any more."
	}
	if len(res.Empty) > 0 {
		say += " There is nothing in " + named(res.Empty) + ", so nothing of it was copied."
	}
	if n := len(res.Links); n > 0 {
		say += fmt.Sprintf(" What %s to is not in it, because %s. If that is a key, add it itself.",
			someOf(res.Links)+plural(n, " leads", " lead"), plural(n, "that is a link", "those are links"))
	}
	return say
}

// followKeys has the vault look after what an item leads to where it is a link, such as a
// .ssh folder that is kept with the other settings. A copy of the link has no key in it.
func (a *App) followKeys(cfg *config.Config) error {
	to := map[string]string{}
	for _, it := range cfg.Keys.Items {
		if path := vault.BehindLink(it.Path); path != it.Path {
			to[it.ID] = path
		}
	}
	follow := func(c *config.Config) error {
		for i := 0; c.Keys != nil && i < len(c.Keys.Items); i++ {
			it := &c.Keys.Items[i]
			it.Path = cmp.Or(to[it.ID], it.Path)
		}
		return nil
	}
	if len(to) == 0 {
		return nil
	}
	return errors.Join(follow(cfg), a.updateCfg(follow))
}

// recordCopy stores a checked copy against the configuration as it is now,
// so an edit made on the screen while the copy ran is not undone by it.
//
// created is a repository the write made new, for a stick whose vault
// folder was deleted or an online vault recreated: its copy replaces the
// place's record rather than adding to it, because nothing the old record
// lists is in the new repository. gone is what else of that is not there.
func recordCopy(a *App, c config.KeyCopy, created bool, gone ...string) error {
	return a.updateCfg(func(cfg *config.Config) error {
		if cfg.Keys == nil {
			return errors.New("the key vault was removed while copying")
		}
		if was, _ := cfg.Keys.Copy(c.Where, c.Serial); created || was.Elsewhere(c.Vault) {
			cfg.Keys.Replace(c)
		} else {
			cfg.Keys.Record(c)
			cfg.Keys.Drop(c.Where, c.Serial, gone...)
		}
		return nil
	})
}

// resticPath is the restic binary as a file, to copy onto a stick.
func resticPath(bin string) (string, error) {
	p := restic.Program(bin)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("restic.exe could not be found to put on the stick: %w", err)
	}
	return p, nil
}

// withBefore is ps with what they lack of this PC's storage and its last copy in repo has,
// and the names of that storage. A restore goes by the newest copy, and where this PC has
// lost a password, or Windows does not open it any more, the copy before may be the last
// place that has it. Made without it, the new one would have hidden it.
func withBefore(ctx context.Context, repo *restic.Repo, repos []config.Repo, ps []vault.RepoPassword) (all []vault.RepoPassword, names []string) {
	of := func(ps []vault.RepoPassword, r config.Repo) int {
		return slices.IndexFunc(ps, func(p vault.RepoPassword) bool { return p.Secret == r.Secret })
	}
	lacking := func(r config.Repo) bool {
		i := of(ps, r)
		return r.Secret != "" && (i < 0 || r.Account != "" && ps[i].AccountSecret == "")
	}
	if !slices.ContainsFunc(repos, lacking) {
		return ps, nil
	}
	was, err := lastPasswords(ctx, repo)
	if err != nil {
		log.Printf("keys: the passwords in the copy before could not be read: %v", err)
		return ps, nil
	}
	for _, r := range repos {
		old := of(was, r)
		if !lacking(r) || old < 0 {
			continue
		}
		p := vault.RepoPassword{Repo: r.Name, URL: r.URL, Options: r.Options, Secret: r.Secret, Password: was[old].Password}
		i := of(ps, r)
		if i >= 0 {
			p.Password = ps[i].Password
		}
		if p.Account = r.Account; r.Account != "" && was[old].Account == r.Account {
			p.AccountSecret = was[old].AccountSecret
		}
		switch {
		case i < 0:
			ps = append(ps, p)
		case p.AccountSecret == "":
			continue
		default:
			ps[i] = p
		}
		names = append(names, r.Name)
	}
	return ps, names
}

// lastPasswords reads the newest passwords that this PC copied to repo.
func lastPasswords(ctx context.Context, repo *restic.Repo) ([]vault.RepoPassword, error) {
	snaps, err := vault.Latest(ctx, repo, vault.TagPasswords)
	if err != nil || len(snaps) == 0 || vault.PCOf(repo, snaps[0]) != "" {
		return nil, err
	}
	data, err := vault.ReadPasswords(ctx, repo, snaps[0].ID)
	if err != nil {
		return nil, err
	}
	return vault.ParsePasswords(data)
}

// repoPasswords collects Spareshelf's own repository passwords for a USB copy,
// and when each was set on this PC, for the stick's record (see
// repoPasswordTimes). sealed names the repositories that go without one, since
// Windows does not open it any more: they are no reason to leave the others,
// and the keys, without a copy.
func repoPasswords(cfg *config.Config) (ps []vault.RepoPassword, held map[string]time.Time, sealed []string, err error) {
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil, nil, nil, err
	}
	held = map[string]time.Time{}
	for _, r := range cfg.Repos {
		// When it was set is read before the password itself: a password
		// set in between then reads as newer than the copy, not older.
		at, err := passwordSet(store, r)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read the password of %q: %w", r.Name, err)
		}
		pw, err := store.Get(r.Secret)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			continue
		case errors.Is(err, secrets.ErrSealed):
			sealed = append(sealed, r.Name)
			continue
		case err != nil:
			return nil, nil, nil, fmt.Errorf("read the password of %q: %w", r.Name, err)
		}
		p := vault.RepoPassword{Repo: r.Name, URL: r.URL, Options: r.Options, Secret: r.Secret, Password: pw}
		held[r.Name] = at
		if r.Account != "" {
			p.Account = r.Account
			p.AccountSecret, err = store.Get(r.AccountSecret())
			switch {
			case errors.Is(err, secrets.ErrSealed):
				sealed = append(sealed, r.Name)
				delete(held, r.Name) // what gets in first is missing, so this is not all of it
			case err != nil && !errors.Is(err, secrets.ErrNotFound):
				return nil, nil, nil, fmt.Errorf("read the %s of %q: %w", storage.SecretWords(r), r.Name, err)
			}
		}
		ps = append(ps, p)
	}
	return ps, held, sealed, nil
}

// repoPasswordTimes is when each repository password on this PC was set, by
// repository: what a stick's copy has to match to hold the current ones. It
// is nil when the password store cannot be read, which leaves the Keys
// screen checking only that some stick holds some passwords.
func repoPasswordTimes(cfg *config.Config) map[string]time.Time {
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, r := range cfg.Repos {
		at, err := passwordSet(store, r)
		switch {
		case err == nil:
			out[r.Name] = at
		case !errors.Is(err, secrets.ErrNotFound):
			// There, but unreadable: no copy can be shown to hold it.
			out[r.Name] = time.Time{}
		}
	}
	return out
}

// passwordSet is when a repository's password was set on this PC, or what its
// storage asks for before that, or where that is, whichever was the last: a copy
// from before then does not get anyone in.
func passwordSet(store *secrets.Store, r config.Repo) (time.Time, error) {
	at, err := store.Modified(r.Secret)
	if err != nil {
		return at, err
	}
	if r.MovedAt.After(at) {
		at = r.MovedAt
	}
	if r.Account == "" {
		return at, nil
	}
	account, err := store.Modified(r.AccountSecret())
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return at, nil
	case err == nil && account.After(at):
		return account, nil
	}
	return at, err
}

// RemoveKeyFromPC takes a USB-only key off this PC, after reading the stick
// at root and finding it holds exactly what is on the PC.
func (a *App) RemoveKeyFromPC(id, root, password string) string {
	unlock, err := a.lockKeys()
	if err != nil {
		return err.Error()
	}
	defer unlock()
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	if cfg.Keys == nil {
		return "set up the key vault first"
	}
	// The copy that justifies deleting the PC's has to be offline. The page
	// only offers drives off the system disk, but this side does not trust
	// the root it is given: a vault folder copied by hand to C:\, or to
	// another partition of the same SSD, would otherwise be taken for the
	// stick, and the only offline copy of the key would be one that dies with
	// this PC.
	if err := checkStick(root); err != nil {
		return err.Error()
	}
	if !vault.HasUSBVault(root) {
		return fmt.Sprintf("there is no key vault on %s — plug in the stick with the copy", root)
	}
	if it, ok := cfg.Keys.Item(id); ok {
		if need := vault.NeededFor(it.Path, signIns(cfg)); len(need) > 0 {
			return fmt.Sprintf("Spareshelf signs in with it for %s, and could not any more. Have that use another key first", someOf(need))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbTimeout)
	defer cancel()
	usb := vaultRepo(cfg, vault.USBRepo(root), password, false)
	err = removeFromPC(ctx, cfg.Keys, id, usb)
	if _, gone := errors.AsType[*vault.StillThereError](err); err != nil && !gone {
		if errors.Is(err, vault.ErrWrongPassword) {
			return "that password does not open the key vault on this stick"
		}
		_, serial, _ := volumeOf(root)
		return fail(a.stickFailed(ctx, usb, serial, stickName(root), err)).Error
	}
	// Recorded against the configuration as it is now. The one loaded above
	// is as old as the stick's read, up to usbTimeout, and saving it would
	// undo whatever else was saved meanwhile — an archive's Archived flag and
	// the snapshot that brings its files back, for one.
	return errText(cmp.Or(a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil {
			return errors.New("the key vault was removed while the stick was read")
		}
		for i := range c.Keys.Items {
			if c.Keys.Items[i].ID == id {
				c.Keys.Items[i].RemovedAt = time.Now()
			}
		}
		return nil
	}), err))
}

// PurgeOnlineKey takes a USB-only key out of the online key vault, where a
// copy made before it was marked USB-only put it. The other keys, and their
// history, stay, and so does everything another PC keeps in the same vault.
func (a *App) PurgeOnlineKey(id, password string) KeysResult {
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
	if !ok {
		return fail(fmt.Errorf("no key %q", id))
	}
	if !it.USBOnly {
		return fail(fmt.Errorf("%s is meant to be online; only USB-only keys are taken out", it.Name))
	}
	repo, err := onlineVault(cfg, password)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), onlineTimeout)
	defer cancel()
	if err := vault.Exists(ctx, repo); err != nil {
		return KeysResult{Error: copyError(err)}
	}
	others, err := vault.Purge(ctx, repo, []string{it.Path})
	if err != nil {
		return fail(err)
	}
	// The purge takes minutes; record it against the configuration as it is
	// now, as RemoveKeyFromPC does.
	if err := a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil {
			return errors.New("the key vault was removed while the online copy was purged")
		}
		c.Keys.Drop(config.CopyOnline, "", id)
		return nil
	}); err != nil {
		return fail(err)
	}
	return KeysResult{OtherPCs: others}
}

// KeyGroup is one key, or folder of keys, a copy holds.
type KeyGroup struct {
	// ID is what RestoreKeys is asked for it with: the PC whose copy it is in,
	// and where it was there.
	ID   string `json:"id"`
	Path string `json:"path"` // where it belongs on this PC
	Name string `json:"name"`
	// PC is another PC that copied it there. "" is this one.
	PC      string    `json:"pc,omitempty"`
	Files   int       `json:"files"`
	Damaged int       `json:"damaged,omitempty"` // of Files, those that don't come back
	Bytes   int64     `json:"bytes"`
	OnPC    bool      `json:"onPc"`
	USBOnly bool      `json:"usbOnly"`
	At      time.Time `json:"at"` // when the copy it comes from was made
	// Locked is a single key file with a password; PCLocked, the file on
	// this PC. Both let the page say plainly which version comes back.
	Locked   bool `json:"locked"`
	PCLocked bool `json:"pcLocked"`
}

// CopiedBy is a PC that copied something to a place, and when it last did. ""
// is this one.
type CopiedBy struct {
	PC string    `json:"pc,omitempty"`
	At time.Time `json:"at"`
}

// KeyContents is what a copy in one place holds: every key it was ever
// written with, each from the newest snapshot that has it.
type KeyContents struct {
	Error  string     `json:"error,omitempty"`
	At     time.Time  `json:"at,omitzero"` // the newest copy
	Groups []KeyGroup `json:"groups,omitempty"`
	// Passwords is who copied those of their storage there, this PC first. Each
	// PC has its own, so there is no newest of them that stands for all.
	Passwords []CopiedBy `json:"passwords,omitempty"`
}

// copyRepo opens the copy at where: "online", or a USB drive's root.
//
// For the online one, root is the address typed on a PC that has none written
// down. With the old PC and every stick gone, that address and the password
// are all there is to get the keys back with.
func (a *App) copyRepo(cfg *config.Config, where, root, password string) (*restic.Repo, error) {
	if where == config.CopyOnline {
		repo, err := onlineVault(cfg, password)
		if root = strings.TrimSpace(root); err != nil && root != "" {
			return vaultRepo(cfg, root, password, true), nil
		}
		return repo, err
	}
	if !vault.HasUSBVault(root) {
		return nil, fmt.Errorf("there is no key vault on %s", root)
	}
	return vaultRepo(cfg, vault.USBRepo(root), password, false), nil
}

func copyTimeout(where string) time.Duration {
	if where == config.CopyOnline {
		return onlineTimeout
	}
	return usbTimeout
}

// KeyCopyContents lists what a copy in one place holds.
func (a *App) KeyCopyContents(where, root, password string) KeyContents {
	cfg, err := a.cfg()
	if err != nil {
		return KeyContents{Error: err.Error()}
	}
	cfg = homed(cfg)
	repo, err := a.copyRepo(cfg, where, root, password)
	if err != nil {
		return KeyContents{Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), copyTimeout(where))
	defer cancel()

	held, err := vault.Holding(ctx, repo)
	if err != nil {
		return KeyContents{Error: copyError(err)}
	}
	var out KeyContents
	settings := theirSettings(ctx, repo, where)
	// One listing per snapshot, however many keys come from it.
	listed := map[string][]vault.Entry{}
	for _, h := range held {
		entries, ok := listed[h.Snapshot.ID]
		if !ok {
			if entries, err = vault.Contents(ctx, repo, h.Snapshot.ID); err != nil {
				return KeyContents{Error: copyError(err)}
			}
			listed[h.Snapshot.ID] = entries
		}
		g := groupOf(h, entries)
		// A key taken out with Purge leaves its path in the snapshot's list
		// of what was backed up — restic rewrite keeps that list — but no
		// file under it.
		if g.Files == 0 {
			continue
		}
		it, ok := itemAt(cfg, repo, h.At)
		if h.PC != "" || !ok { // not one that is looked after here
			theirs, err := settings(h.Snapshot.Hostname)
			if err != nil {
				log.Printf("keys: the settings that %s copied could not be read: %v", h.Snapshot.Hostname, err)
			}
			it, ok = itemAt(theirs, repo, h.At)
		}
		if ok {
			g.Name, g.USBOnly = it.Name, it.USBOnly
		}
		out.Groups = append(out.Groups, g)
		if h.Snapshot.Time.After(out.At) {
			out.At = h.Snapshot.Time
		}
	}
	if where == config.CopyUSB && slices.ContainsFunc(out.Groups, func(g KeyGroup) bool { return g.Damaged > 0 }) {
		_, serial, _ := volumeOf(root)
		a.markDamaged(serial, stickName(root))
	}
	ps, err := vault.Latest(ctx, repo, vault.TagPasswords)
	if err != nil {
		return KeyContents{Error: copyError(err)}
	}
	for _, s := range ps {
		out.Passwords = append(out.Passwords, CopiedBy{PC: vault.PCOf(repo, s), At: s.Time})
	}
	if len(out.Groups) == 0 && len(out.Passwords) == 0 {
		out.Error = "that copy holds nothing yet"
	}
	return out
}

// groupOf describes one key a copy holds, by what is in the copy and what is
// at its place on this PC.
func groupOf(h vault.Held, entries []vault.Entry) KeyGroup {
	g := KeyGroup{ID: h.PC + "|" + h.Root, Path: h.At, Name: filepath.Base(h.Root), PC: h.PC, At: h.Snapshot.Time}
	for _, e := range entries {
		if config.Covers(h.Root, e.Path) {
			g.Files++
			g.Bytes += e.Bytes
			g.Locked = e.Locked
			if e.Damaged {
				g.Damaged++
			}
		}
	}
	if g.Files != 1 {
		g.Locked = false
	}
	if fp, ok, _ := vault.Fingerprint(h.At); ok {
		g.PCLocked = fp.Locked
	}
	if _, err := os.Stat(h.At); err == nil {
		g.OnPC = true
	}
	return g
}

func copyError(err error) string {
	switch {
	case errors.Is(err, vault.ErrWrongPassword):
		return "that password does not open this copy"
	case errors.Is(err, vault.ErrNoVault):
		return "there is no key vault there yet"
	}
	return restic.Explain(err.Error())
}

// RestoreKeys puts chosen keys back where they belong on this PC, each from the
// newest snapshot that holds it, and fills in repository passwords this PC
// lacks. ids are KeyCopyContents' own, or those of an answer's Unprotect, and
// passwords names the PCs whose to take: "" is this one.
//
// A key on this PC with a password is not replaced by a copy without one
// unless allowUnprotect is set; such keys come back in Unprotect, for the
// page to ask about and call again.
//
// An answer can have both: an Error, and in Message what was put back all the
// same.
func (a *App) RestoreKeys(where, root, password string, ids, passwords []string, allowUnprotect bool) KeysResult {
	unlock, err := a.lockKeys()
	if err != nil {
		return fail(err)
	}
	defer unlock()
	if len(ids) == 0 && len(passwords) == 0 {
		return fail(errors.New("nothing was chosen"))
	}
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	cfg = homed(cfg)
	repo, err := a.copyRepo(cfg, where, root, password)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), copyTimeout(where))
	defer cancel()

	var out KeysResult
	var say, wrong []string
	var beside []vault.File
	settings := theirSettings(ctx, repo, where)
	if len(ids) > 0 {
		got, about, err := a.putBackKeys(ctx, cfg, repo, settings, ids, allowUnprotect)
		say, beside = about, got.Beside
		out.Partly = len(got.Left) > 0
		for _, f := range got.Unprotect {
			pc, _, _ := strings.Cut(ids[0], "|")
			for _, id := range ids {
				if of, path, _ := strings.Cut(id, "|"); config.Covers(path, f.From) {
					pc = of
				}
			}
			out.Unprotect = append(out.Unprotect, KeyRef{ID: pc + "|" + f.From, Name: filepath.Base(f.To), Path: f.To})
		}
		switch {
		case err != nil:
			wrong = append(wrong, err.Error())
		case got.Written+got.Same+len(got.Unprotect) == 0:
			wrong, say = append(wrong, cmp.Or(strings.Join(say, " "), "that copy holds nothing of what was chosen")), nil
		}
	}
	for _, pc := range passwords {
		got, about, err := a.takePasswords(ctx, cfg, repo, settings, pc, beside)
		if pc == "" && where == config.CopyUSB {
			a.redatePasswords(root, got.filled)
		}
		say = append(say, about...)
		if err != nil {
			wrong = append(wrong, "the passwords of your storage did not all come back: "+strings.TrimSuffix(err.Error(), "."))
		}
	}
	out.Message = strings.Join(slices.DeleteFunc(say, func(s string) bool { return s == "" }), " ")
	for i := 1; i < len(wrong); i++ {
		wrong[i] = capital(wrong[i])
	}
	out.Error = sentences(wrong...)
	return out
}

// redatePasswords has the record of the stick at root say that it holds the
// passwords just stored from it. That dates each by when it was set on the PC it
// was copied from, so without this the Keys screen called the copy out of date
// the moment it had been restored from. It is, of storage that has moved since.
func (a *App) redatePasswords(root string, filled map[string]time.Time) {
	_, serial, err := volumeOf(root)
	if err != nil || len(filled) == 0 {
		return
	}
	err = a.updateCfg(func(c *config.Config) error {
		if c.Keys == nil {
			return nil
		}
		for i := range c.Keys.Copies {
			cp := &c.Keys.Copies[i]
			if cp.Where != config.CopyUSB || cp.Serial != serial || !cp.Passwords {
				continue
			}
			for repo, at := range filled {
				r, _ := c.Repo(repo)
				if _, held := cp.PasswordRepos[repo]; held && !r.MovedAt.After(cp.At) {
					cp.PasswordRepos[repo] = at
				}
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("keys: stored passwords from %s but could not record it: %v", root, err)
	}
}

// takePasswords stores the repository passwords that pc copied, as far as this PC
// does not have them, and adds the storage that it does not know. beside is the
// keys that this restore put beside others of their name. say is what became of
// it all.
func (a *App) takePasswords(ctx context.Context, cfg *config.Config, repo *restic.Repo, settings lookUp, pc string,
	beside []vault.File) (got storedPasswords, say []string, err error) {
	ps, err := copiedPasswords(ctx, cfg, repo, settings, pc)
	if err != nil {
		return got, nil, err
	}
	// A repository this PC's settings do not have — added on the old PC
	// after this one was set up, or a new PC set up from scratch — is
	// made from what the copy says about it, so its password has
	// something to open. That comes first, because it settles what each
	// password is stored under.
	var added []string
	if err := a.updateCfg(func(c *config.Config) (err error) {
		added, err = placePasswords(c, ps, beside)
		return err
	}); err != nil && len(added) > 0 {
		log.Printf("keys: could not add repositories from the copy: %v", err)
		return got, nil, fmt.Errorf("Spareshelf could not add %s to its settings (%w): check that the settings file "+
			"can be written, then restore the passwords again", someOf(added), err)
	}
	got, err = storePasswords(ps)
	// As when a password is set by hand: every screen still says there is
	// no way into this storage, or none at all, and the scheduler with it.
	if len(got.filled)+len(added) > 0 {
		storageChanged()
	}
	return got, aboutPasswords(got, added), err
}

// aboutPasswords says what came of storing the passwords in a copy, and which
// storage was added for them.
func aboutPasswords(got storedPasswords, added []string) (say []string) {
	filled := slices.Sorted(maps.Keys(got.filled))
	switch n := len(filled); {
	case n > 0:
		say = append(say, fmt.Sprintf("Stored the %s of %s.", plural(n, "password", "passwords"), named(filled)))
	case len(got.differ) > 0:
	case len(got.same) > 0:
		say = append(say, "This PC had the passwords in the copy already.")
	default:
		say = append(say, "The copy has no password that this PC has a use for.")
	}
	if len(added) > 0 {
		say = append(say, fmt.Sprintf("Added the storage this PC did not know, as the copy describes it: %s.", someOf(added)))
	}
	if n := len(got.differ); n > 0 {
		say = append(say, fmt.Sprintf("Left as %s, because this PC has %s for %s. If that no longer opens the storage, "+
			"type the right one on its row in Settings: it is on the recovery sheet.",
			plural(n, "it was", "they were"), plural(n, "another password", "other passwords"), named(got.differ)))
	}
	return say
}

// copiedPassword is one of the repository passwords in a copy of the keys, and
// the repository it opens. placePasswords makes that the one this PC has.
type copiedPassword struct {
	repo     config.Repo
	password string
	account  string // what goes with repo.Account, where it has one
	// theirs is the name of the PC whose backups are in that repository, where
	// it is not this one.
	theirs string
}

// errNoPasswords is what the name of a PC goes before.
var errNoPasswords = errors.New("copied no storage passwords there")

// copiedPasswords reads the repository passwords that pc copied to repo. Those of
// another PC never stand in for them: that one may have storage of the same name,
// which its password opens and this PC's does not.
func copiedPasswords(ctx context.Context, cfg *config.Config, repo *restic.Repo, settings lookUp, pc string) ([]copiedPassword, error) {
	snaps, err := vault.Latest(ctx, repo, vault.TagPasswords)
	if err != nil {
		return nil, errors.New(copyError(err))
	}
	i := slices.IndexFunc(snaps, func(s restic.Snapshot) bool { return strings.EqualFold(vault.PCOf(repo, s), pc) })
	if i < 0 {
		return nil, fmt.Errorf("%s %w", cmp.Or(pc, "this PC"), errNoPasswords)
	}
	data, err := vault.ReadPasswords(ctx, repo, snaps[i].ID)
	if err != nil {
		return nil, err
	}
	ps, err := vault.ParsePasswords(data)
	if err != nil {
		return nil, err
	}
	host := snaps[i].Hostname
	theirs, err := settings(host)
	if err != nil {
		log.Printf("keys: the settings copied with the passwords could not be read, "+
			"so a missing repository is added as the passwords file describes it: %v", err)
	}
	var known []config.Repo
	var folders []string
	if theirs != nil {
		known = theirs.Repos
		for _, s := range theirs.Sources {
			folders = append(folders, s.Paths...)
		}
	}
	out := withTheirRepos(ps, known, cfg.Here)
	// The name alone does not say that these are this PC's own. Until every account on a
	// PC got one of its own, they all went by the computer's.
	if pc != "" || config.OthersHere(folders) {
		for i := range out {
			out[i].theirs = cmp.Or(out[i].repo.PC, host)
		}
	}
	return out, nil
}

// placePasswords finds which repository of c's each password opens, and adds
// those that c does not have, returning what to call them. beside is keys that
// were put beside others of the same name, which the ones added sign in with.
//
// It goes by what a repository is, and then by its name, because the PC the
// copy is from may keep the same password under another name than this one does.
// Under that one nothing here looked for it; or another repository's password
// was there already, and was taken for this one's. The name alone is not enough
// either: most people call the box they rent the same.
func placePasswords(c *config.Config, ps []copiedPassword, beside []vault.File) (added []string, err error) {
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil, err
	}
	for i := range ps {
		p := &ps[i]
		r := &p.repo
		here := entryOf(c.Repos, *r)
		if here < 0 {
			here = slices.IndexFunc(c.Repos, func(k config.Repo) bool {
				if k.Name != r.Name {
					return false
				}
				have, err := store.Get(k.Secret)
				return !says(k) || !says(*r) || err == nil && have == p.password
			})
		}
		switch {
		case here >= 0:
			*r = c.Repos[here]
			continue
		case r.Name == "" || r.URL == "":
			r.Secret = "" // it says too little to be added, so this opens nothing
			continue
		}
		was := r.Name
		r.Name = config.Unused(was, func(name string) bool {
			return slices.ContainsFunc(c.Repos, func(k config.Repo) bool { return strings.EqualFold(k.Name, name) })
		})
		if secretTaken(c, store, *r, p.password, p.account) {
			r.Secret = freeSecret(c, store, r.Name)
		}
		if p.theirs != "" { // under that name this PC's would be taken for that one's
			if r.PC = ""; strings.EqualFold(p.theirs, c.PC) {
				r.PC = c.Apart([]string{p.theirs})
			}
		}
		signInWith(r, beside)
		c.Repos = append(c.Repos, *r)
		if name := "“" + r.Name + "”"; r.Name == was {
			added = append(added, name)
		} else {
			added = append(added, fmt.Sprintf("%s (“%s” there)", name, was))
		}
	}
	return added, nil
}

// signInWith has a repository that came from a copy name the keys that were put beside
// others by the names they have now.
func signInWith(r *config.Repo, beside []vault.File) {
	for i, o := range r.Options {
		r.Options[i] = config.InOption(o, func(path string) string {
			for _, f := range beside {
				if strings.EqualFold(filepath.Clean(path), filepath.Clean(f.From)) {
					return f.To
				}
			}
			return path
		})
	}
}

// secretTaken reports that the name which a repository's password goes by is another's: of
// one that c has, or of one that it had. Storage that was removed left its password there,
// which may be the only copy of it.
func secretTaken(c *config.Config, store *secrets.Store, r config.Repo, password, account string) bool {
	return r.Secret == "" || slices.ContainsFunc(c.Repos, func(k config.Repo) bool { return k.Secret == r.Secret }) ||
		leftOver(store, r, password, account)
}

// leftOver is that of what is in the store alone.
func leftOver(store *secrets.Store, r config.Repo, password, account string) bool {
	other := func(name, secret string) bool {
		have, err := store.Get(name)
		return err == nil && have != secret
	}
	return other(r.Secret, password) || r.Account != "" && account != "" && other(r.AccountSecret(), account)
}

// freeSecret is a name for the password of storage called that, which neither c nor the
// store has.
func freeSecret(c *config.Config, store *secrets.Store, name string) string {
	return config.Unused(config.NewID("repo", name), func(s string) bool {
		return store.Has(s) || store.Has(config.Repo{Secret: s}.AccountSecret()) ||
			slices.ContainsFunc(c.Repos, func(k config.Repo) bool { return k.Secret == s })
	})
}

// entryOf is which of repos is of the same repository as r, or -1. Where
// neither its address nor the command that reaches it says whose it is, only a
// name tells two of them apart.
//
// Its ID comes before all that, where both have one: it can be somewhere else by now than
// r says, or have been then. Where one has none, it may be where the other was before.
func entryOf(repos []config.Repo, r config.Repo) int {
	if i := slices.IndexFunc(repos, func(k config.Repo) bool { return r.ID != "" && k.ID == r.ID }); i >= 0 {
		return i
	}
	i := slices.IndexFunc(repos, func(k config.Repo) bool { return k.Name == r.Name && storage.Same(k, r) })
	if i < 0 && says(r) {
		i = slices.IndexFunc(repos, func(k config.Repo) bool { return storage.Same(k, r) })
	}
	if i < 0 {
		wasAt := func(a, b config.Repo) bool {
			return slices.ContainsFunc(storage.Before(a), func(was config.Repo) bool { return storage.Same(was, b) })
		}
		i = slices.IndexFunc(repos, func(k config.Repo) bool { return (k.ID == "" || r.ID == "") && (wasAt(k, r) || wasAt(r, k)) })
	}
	return i
}

// says reports that the settings say whose storage a repository is in.
func says(r config.Repo) bool {
	return len(r.Options) > 0 || strings.TrimPrefix(r.URL, "rclone:") != ""
}

// storedPasswords is what became of the passwords in a copy, by the repository
// that they are of here. The dates are when the store says each was set.
type storedPasswords struct {
	filled map[string]time.Time // this PC did not have them, and now has
	same   map[string]time.Time // it had the very same
	differ []string             // it has another, which it keeps
}

// storePasswords stores the passwords that this PC does not have, or has and
// can no longer read. One it has and that differs is left alone: it may have
// been changed since the copy was made, and overwriting the working password
// with an older one would lock the repository away.
//
// One that cannot be stored is no reason to do without the others, and is in err.
func storePasswords(ps []copiedPassword) (out storedPasswords, err error) {
	out = storedPasswords{filled: map[string]time.Time{}, same: map[string]time.Time{}}
	store, err := secrets.DefaultStore()
	if err != nil {
		return out, err
	}
	var wrong []error
	for _, p := range ps {
		if p.repo.Secret == "" {
			continue
		}
		held := map[string]string{p.repo.Secret: p.password}
		if p.repo.Account != "" && p.account != "" {
			held[p.repo.AccountSecret()] = p.account
		}
		var stored, other bool
		var failed error
		for name, secret := range held {
			have, err := store.Get(name)
			switch {
			case err == nil:
				other = other || have != secret
			case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrSealed):
				if err := store.Set(name, secret); err != nil {
					failed = err
				}
				stored = true
			default:
				failed = err
			}
		}
		at, err := passwordSet(store, p.repo)
		if failed == nil {
			failed = err
		}
		switch {
		case other:
			out.differ = append(out.differ, p.repo.Name)
		case failed != nil:
			wrong = append(wrong, fmt.Errorf("%s: %w", p.repo.Name, failed))
		case stored:
			out.filled[p.repo.Name] = at
		default:
			out.same[p.repo.Name] = at
		}
	}
	return out, errors.Join(wrong...)
}

// withTheirRepos is each password with the repository it is of: as known, the
// settings copied with them, has it, or else as the passwords file itself
// describes it. here is where on this PC a path of the other one belongs, for
// the keys that it names and for storage that is a folder.
//
// The settings say more. A repository that another machine writes to has to
// come back as that: taken for an ordinary one, it would be somewhere for this
// PC to put its own backups.
func withTheirRepos(ps []vault.RepoPassword, known []config.Repo, here func(string) string) []copiedPassword {
	out := make([]copiedPassword, 0, len(ps))
	for _, p := range ps {
		r := config.Repo{Name: p.Repo, URL: p.URL, Backend: config.BackendOf(p.URL), Options: p.Options, Account: p.Account}
		if i := slices.IndexFunc(known, func(k config.Repo) bool { return k.Name == p.Repo && k.URL == p.URL }); i >= 0 {
			r = known[i]
			if r.SheetAmiss == config.SheetHere { // which was on that PC
				r.SheetDue, r.SheetAmiss = true, ""
			}
		}
		r.Secret = p.Secret
		r.Options = slices.Clone(r.Options)
		for i, o := range r.Options {
			r.Options[i] = config.InOption(o, here)
		}
		if at := r.Folder(); at != "" && here(at) != at {
			r.URL, r.Drive = here(at), nil // the drive it is on is this PC's own
		}
		out = append(out, copiedPassword{repo: r, password: p.Password, account: p.AccountSecret})
	}
	return out
}

// keyLeaks finds USB-only keys that a source has backed up online.
//
// It reads the run history rather than the repositories: a backup recorded
// after the last deletion of that source's backups is a backup that is still
// there, unless whoever listed what is stored since did not find it. That costs
// nothing, where asking every repository would mean a round trip to the box per
// snapshot each time the screen opened.
func keyLeaks(cfg *config.Config) []vault.Leak {
	if cfg.Keys == nil {
		return nil
	}
	var runs []history.Run
	if log, err := history.Default(); err == nil {
		runs, _ = log.Recent(0)
	}
	return leaksIn(cfg, runs, files.snapshotGroups())
}

// leaksIn is keyLeaks over a given history, newest run first, and a given list of what is
// stored. Each storage that holds a key is a leak of its own, since its backups are deleted
// by themselves. That can be one the folder goes to no more, or one that is not in the
// settings any longer.
//
// A folder that was taken off the list, or is another one by now, has its backups all the
// same. The history does not say what was in them, but the list does. Without that, the
// warning went with the folder, and so did the button that deletes them.
func leaksIn(cfg *config.Config, runs []history.Run, listed []*filesGroup) []vault.Leak {
	var out []vault.Leak
	without := readKeyless()
	for _, it := range cfg.Keys.Items {
		cutoff, ok := heldUpTo(it)
		if !ok {
			continue
		}
		plain := !it.USBOnly
		final, asked := restic.FinalPath(it.Path), map[string]bool{}
		holds := func(folder string) bool { // the same few, in every backup
			in, known := asked[folder]
			if !known {
				in = holdsKey(placeOf(cfg, folder), it.Path, final)
				asked[folder] = in
			}
			return in
		}
		covered := map[string]bool{}
		for _, rs := range coveringSources(cfg, it) {
			covered[rs.ID] = true
			var in []vault.Leak // by storage
			count := func(repo string, made time.Time) {
				i := slices.IndexFunc(in, func(l vault.Leak) bool { return l.Repo == repo })
				if i < 0 {
					_, known := cfg.Repo(repo)
					i, in = len(in), append(in, vault.Leak{ItemID: it.ID, ItemName: it.Name, SourceID: rs.ID, SourceName: rs.Name,
						Repo: repo, Forgotten: !known, Plain: plain, Last: made, OnlyKeys: onlyKeys(cfg, rs)})
				}
				if in[i].Backups++; made.After(in[i].Last) {
					in[i].Last = made
				}
			}
			seen := map[string]bool{}
			emptied := map[string]bool{} // storage that everything older was deleted from
			for _, r := range runs {     // newest first
				if r.SourceID != rs.ID && r.SourceID != history.RepoID(r.Repo) {
					continue
				}
				repo := cmp.Or(r.Repo, rs.Repo)
				if r.Action == history.ActionDelete && r.Outcome == history.OutcomeSuccess {
					// One that turned out later may have left some, or they are there again.
					// Then they are on the list. So are those that a deletion of some has left.
					if r.Found.IsZero() && r.SnapshotID == "" && r.Left.IsZero() || r.Emptied && !slices.ContainsFunc(listed, func(g *filesGroup) bool {
						return g.Key == sourceKey(repo, rs.ID)
					}) {
						emptied[repo] = true
					}
					continue
				}
				// Archiving a source backs it up too, and records it as an offload.
				stored := r.Action == history.ActionBackup || r.Action == history.ActionOffload
				if !stored || r.SnapshotID == "" || seen[r.SnapshotID] || emptied[repo] {
					continue
				}
				// A backup that failed for there being nothing in it holds no key. An archive
				// that went wrong had stored everything before it did.
				if r.Outcome != history.OutcomeSuccess && r.Outcome != history.OutcomePartial && r.Files == 0 {
					continue
				}
				// A backup made after the key was put on USB only left it out;
				// one made after it got its password holds it with one.
				if r.Started.After(cutoff) || without.of(it, r.SnapshotID) || without.of(it, calledNow(listed, repo, r.SnapshotID)) || thinnedOut(listed, repo, r) {
					continue
				}
				seen[r.SnapshotID] = true
				count(repo, r.Started)
			}
			// A PC that has taken the place of another knows the last of its backups and none of
			// those before, and the list has them all. That something was taken out of one since
			// doesn't say that it was this key: a repair does it too, and leaves the key in.
			for _, g := range listed {
				if g.Key != sourceKey(g.Repo, rs.ID) && g.Key != g.Repo+"/rest:"+rs.ID || deletedSince(runs, g) {
					continue
				}
				for _, s := range g.Snaps {
					if s.Empty || s.merged() || s.Time.After(cutoff) || !slices.ContainsFunc(s.Paths, holds) || without.of(it, s.ID) {
						continue
					}
					// What was archived later is in the history as a backup of the folder. Once those
					// were all deleted it was passed over up there, and is stored all the same.
					counted := slices.ContainsFunc(runs, func(r history.Run) bool {
						return s.was(r.SnapshotID) && (g.Kind == "source" || seen[r.SnapshotID])
					})
					if !counted {
						count(g.Repo, s.Time)
					}
				}
			}
			out = append(out, in...)
		}
		for _, g := range listed {
			if g.Kind != "source" && g.Kind != "rest" || g.PC != "" || covered[groupID(g)] || deletedSince(runs, g) {
				continue
			}
			_, known := cfg.Repo(g.Repo)
			l := vault.Leak{ItemID: it.ID, ItemName: it.Name, SourceID: groupID(g), SourceName: g.Name,
				Repo: g.Repo, Forgotten: !known, Plain: plain, Gone: true}
			for _, s := range g.Snaps { // newest first
				if s.Empty || s.merged() || s.Time.After(cutoff) || !slices.ContainsFunc(s.Paths, holds) || without.of(it, s.ID) {
					continue
				}
				if l.Backups++; l.Backups == 1 {
					l.Last = s.Time
				}
			}
			if l.Backups == 0 {
				continue
			}
			// A folder and what was archived of it later are one, as they are for the button.
			same := slices.IndexFunc(out, func(o vault.Leak) bool { return o.ItemID == l.ItemID && o.SourceID == l.SourceID && o.Repo == l.Repo })
			if same < 0 {
				out = append(out, l)
				continue
			}
			o := &out[same]
			if o.Backups += l.Backups; l.Last.After(o.Last) {
				o.Last = l.Last
			}
			if g.Kind == "source" {
				o.SourceName = l.SourceName
			}
		}
	}
	return out
}

// was reports whether a backup has this ID, or had it before something was taken out of it.
func (s groupSnap) was(id string) bool {
	return id != "" && (strings.HasPrefix(s.ID, id) || strings.HasPrefix(s.Original, id))
}

// calledNow is the ID that the list has of a backup that was called this once, or "".
func calledNow(listed []*filesGroup, repo, id string) string {
	for _, g := range listed {
		if g.Repo != repo {
			continue
		}
		if i := slices.IndexFunc(g.Snaps, func(s groupSnap) bool { return s.was(id) }); i >= 0 {
			return g.Snaps[i].ID
		}
	}
	return ""
}

// thinnedOut reports whether the backup that a run made is known to have gone from its
// storage since, as old ones do. The history has no more of that than how many went. Taken to
// be there still, such a backup was warned of for good, and the button for it deleted the
// ones that were made since and have no key in them.
func thinnedOut(listed []*filesGroup, repo string, r history.Run) bool {
	var of, any time.Time // when the storage was asked what it has of that folder, or of anything
	for _, g := range listed {
		switch {
		case g.Repo != repo:
			continue
		case slices.ContainsFunc(g.Snaps, func(s groupSnap) bool { return s.was(r.SnapshotID) }):
			return false
		case g.Key == sourceKey(repo, r.SourceID):
			of = g.Read
		case any.IsZero() || g.Read.Before(any):
			any = g.Read
		}
	}
	if of.IsZero() { // so there is nothing of it
		of = any
	}
	return of.After(r.Started.Add(r.Duration))
}

// deletedSince reports whether a saved thing was deleted after it was listed.
func deletedSince(runs []history.Run, g *filesGroup) bool {
	return slices.ContainsFunc(runs, func(r history.Run) bool {
		return r.Action == history.ActionDelete && r.Outcome == history.OutcomeSuccess && r.Repo == g.Repo &&
			(r.SourceID == groupID(g) || r.SourceID == history.RepoID(g.Repo)) && r.Started.Add(r.Duration).After(g.Read)
	})
}

// protectedSince is when a policy key on this PC got the password it has
// now, or false when it has none or is not here. A key given its password
// before Spareshelf recorded the time is dated by its file, which protecting
// it rewrote.
func protectedSince(it config.KeyItem) (time.Time, bool) {
	fp, onPC, err := vault.Fingerprint(it.Path)
	if err != nil || !onPC || !fp.Locked {
		return time.Time{}, false
	}
	if !it.ProtectedAt.IsZero() {
		return it.ProtectedAt, true
	}
	return time.Unix(fp.Newest, 0), true
}

// coveringSources is every source whose folders hold the item, or lie inside
// it.
func coveringSources(cfg *config.Config, it config.KeyItem) []config.Source {
	var out []config.Source
	final := restic.FinalPath(it.Path)
	for _, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		if slices.ContainsFunc(rs.Paths, func(p string) bool { return holdsKey(p, it.Path, final) }) {
			out = append(out, rs)
		}
	}
	return out
}

// holdsKey reports whether a folder holds the key at path, or lies inside it. final is what
// Windows really names that path.
//
// Compared as written and as Windows really names them both (restic.FinalPath):
// a source added under a short 8.3 name, a subst letter or a junction holds
// the key all the same, and a leak through it is still a leak.
func holdsKey(folder, path, final string) bool {
	if config.Covers(folder, path) || config.Covers(path, folder) {
		return true
	}
	// A network share is not asked, whether by its UNC name or a
	// mapped letter: one that is offline would hold up the Keys
	// screen and the dashboard for as long as Windows takes to give
	// up on it. The backup itself still resolves it
	// (restic.Spellings), so a key reached that way stays out.
	if restic.OnNetwork(folder) {
		return false
	}
	really := restic.FinalPath(folder)
	return config.Covers(really, final) || config.Covers(final, really)
}

// onlyKeys reports whether every file in a source is looked after by the
// vault, which makes the source redundant once its backups are gone.
func onlyKeys(cfg *config.Config, s config.Source) bool {
	n := 0
	for _, root := range s.Paths {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if n++; n > 1000 {
				return errors.New("too many files to be a folder of keys")
			}
			for _, it := range cfg.Keys.Items {
				if config.Covers(it.Path, p) {
					return nil
				}
			}
			return errors.New("not a key")
		})
		if err != nil {
			return false
		}
	}
	return true
}
