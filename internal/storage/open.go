// Package storage is where backups are kept: it opens the repositories in the
// settings, finds out what is at an address someone has typed in, and makes a
// new repository there.
package storage

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
)

// Open is one of the settings' repositories, ready for restic: where it is
// now, how it is reached, and what opens it. How many connections and streams
// a job may take of it is the caller's to say; it starts out with one.
//
// Everything that turns the settings into a repository goes through here. There
// were four of them, and whatever one kind of storage needs was missing from at
// least one: without the option that starts the far end, every figure on Home
// read zero while the repositories were in perfect health.
func Open(c *config.Config, r config.Repo) (*restic.Repo, error) {
	if r.URL == "" {
		return nil, fmt.Errorf("the storage %q has no address: give it a \"url\" in config.json", r.Name)
	}
	if r.TakenBack != nil {
		return nil, &ClosedError{Owner: r.LentBy, TakenBack: true}
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil, err
	}
	url, err := Find(r)
	if err != nil {
		return nil, err
	}
	repo := &restic.Repo{
		Binary: c.ResticBinary, URL: url, Backend: r.Backend, Options: r.Options, Host: cmp.Or(r.PC, c.PC),
		Here: c.Here, Connections: restic.DeltaConnections, Never: Never(c), Aside: c.LeftoverGuards(),
		Upload: UploadLimit(c, r),
		Password: func() (string, error) {
			pw, err := store.Get(r.Secret)
			return pw, lacking(r, "password", err)
		},
	}
	if r.Account != "" {
		repo.Account = func() (restic.Account, error) {
			secret, err := store.Get(r.AccountSecret())
			return restic.Account{Name: r.Account, Secret: secret}, lacking(r, SecretWords(r), err)
		}
	}
	if r.LimitBytes > 0 {
		repo.Room = room(r, repo)
	}
	if r.LentBy != "" {
		repo.Lent = lender(r, repo)
	}
	repo.Sweep = sweeper(repo)
	return repo, nil
}

// NoSecretError is a repository this PC does not have everything for: its own
// password, or the one its storage asks for first.
type NoSecretError struct {
	Repo, What string
	// Sealed is one that was stored here and that Windows does not open any more.
	Sealed bool
}

func (e *NoSecretError) Error() string {
	if e.Sealed {
		return fmt.Sprintf("Windows does not open the stored %s of %s any more. It is on the recovery sheet: "+
			"set it again on its row in Settings", e.What, e.Repo)
	}
	return fmt.Sprintf("no stored %s for %s — set it on its row in Settings", e.What, e.Repo)
}

// lacking is what the store said about one of a repository's secrets, as a NoSecretError
// where that is what it comes to.
func lacking(r config.Repo, what string, err error) error {
	if sealed := errors.Is(err, secrets.ErrSealed); sealed || errors.Is(err, secrets.ErrNotFound) {
		return &NoSecretError{Repo: r.Name, What: what, Sealed: sealed}
	}
	return err
}

// SecretWords is what the secret that goes with a repository's account is
// called by whoever gave it out.
func SecretWords(r config.Repo) string {
	if config.BackendOf(r.URL) == "s3" {
		return "secret access key"
	}
	return "sign-in password"
}

// Same reports whether two repositories are the same one, going by what the
// settings say about them.
//
// The address alone does not always tell: everything served over SSH by a
// program on the other end is at "rclone:", and whose it is, is in the command
// that reaches it. And a drive is the drive, whatever letter it had when it was
// written down.
func Same(a, b config.Repo) bool {
	at, bt := a.Folder(), b.Folder()
	if at != "" && bt != "" {
		if a.Drive != nil && b.Drive != nil {
			at = a.Drive.Serial + at[len(filepath.VolumeName(at)):]
			bt = b.Drive.Serial + bt[len(filepath.VolumeName(bt)):]
		}
		// Clean leaves the backslash at the end of a whole drive or shared folder.
		plain := func(p string) string { return strings.TrimSuffix(filepath.Clean(p), `\`) }
		return strings.EqualFold(plain(at), plain(bt))
	}
	return a.URL == b.URL && (config.BackendOf(a.URL) != "rclone" || slices.Equal(a.Options, b.Options))
}

// Before is a repository in each of the places that it was in before it moved.
func Before(r config.Repo) (out []config.Repo) {
	for _, was := range r.Was {
		out = append(out, config.Repo{Name: r.Name, URL: was.URL, Backend: config.BackendOf(was.URL), Drive: was.Drive})
	}
	return out
}

// Whereabouts is a repository's place in one line, for what is kept of one that has no name
// yet. A drive goes by itself there as well: the next time it can have another letter.
func Whereabouts(r config.Repo) string {
	at := r.Folder()
	if at == "" {
		return r.URL
	}
	if r.Drive != nil {
		at = r.Drive.Serial + at[len(filepath.VolumeName(at)):]
	}
	return strings.ToLower(strings.TrimSuffix(filepath.Clean(at), `\`))
}

// Never is what no backup may hold, whichever folder happens to have it in it:
// keys that are to be on USB sticks only, and the storage itself.
func Never(c *config.Config) []string { return append(c.NeverOnline(), Folders(c)...) }

// Folders is where the settings' repositories are on this PC's drives, as they
// are plugged in now. A backup that held one would store all the backups before
// it once more, and an archive would delete it with the folder around it.
//
// One on another computer counts only where a folder that is backed up is there
// as well. It cannot be in any other, and looking whether it is would have every
// backup wait for a NAS that is off.
//
// Where a repository was before it moved, it mostly still is, until somebody has made
// sure of the new one and deletes it.
func Folders(c *config.Config) []string {
	remote := slices.ContainsFunc(c.Sources, func(s config.Source) bool {
		return slices.ContainsFunc(s.Paths, func(p string) bool {
			vol := filepath.VolumeName(p)
			return len(vol) > 2 || vol != "" && onNetwork(vol)
		})
	})
	var out []string
	add := func(r config.Repo, old bool) {
		if r.Folder() == "" || !remote && len(filepath.VolumeName(r.Folder())) > 2 {
			return
		}
		at, err := Find(r)
		if err != nil {
			return // not plugged in, so nothing can store or delete it either
		}
		// Something else can be in the old place by now. A NAS is not asked.
		if vol := filepath.VolumeName(at); old && len(vol) == 2 && !onNetwork(vol) && !IsRepository(at) {
			return
		}
		r.URL = at
		out = append(out, filepath.Clean(r.Folder()))
	}
	for _, r := range c.Repos {
		add(r, false)
		for _, was := range Before(r) {
			add(was, true)
		}
	}
	return out
}

// AbsentError is storage on a drive that is not there right now. Nothing is
// wrong with it, and nothing about it can be said until it is back.
type AbsentError struct {
	// Drive is the drive as someone would know it: "the drive BACKUP".
	Drive string
}

func (e *AbsentError) Error() string {
	return strings.ToUpper(e.Drive[:1]) + e.Drive[1:] + " is not plugged in. Plug it in, and unlock it if it is encrypted."
}

// Find is a repository's address as it is now. For one on a drive that is where
// the drive is plugged in today, and an AbsentError while it is not: the letter
// it had may be another drive's by now, and that one is not to be looked for a
// repository on, let alone be given one.
//
// It asks Windows about drives only, and nothing on the network, so it is quick
// enough to be asked before anything that uses a repository.
func Find(r config.Repo) (string, error) {
	folder := r.Folder()
	letter := strings.ToUpper(filepath.VolumeName(folder))
	if len(letter) != 2 {
		return r.URL, nil // not a drive: another computer, or no folder at all
	}
	if r.Drive == nil {
		if driveThere(letter) {
			return r.URL, nil
		}
		return "", &AbsentError{Drive: "drive " + letter}
	}
	here := func(l string) bool { _, serial := volumeAt(l); return serial == r.Drive.Serial }
	if here(letter) {
		return r.URL, nil
	}
	for _, l := range driveLetters() {
		if l != letter && here(l) {
			return l + folder[len(letter):], nil
		}
	}
	if r.Drive.Label == "" {
		return "", &AbsentError{Drive: "the drive that was " + letter}
	}
	return "", &AbsentError{Drive: "the drive " + r.Drive.Label}
}

// Absent is the settings' storage that is on a drive which is not plugged in, by its name,
// and the drive that is missing.
func Absent(c *config.Config) map[string]string {
	out := map[string]string{}
	for _, r := range c.Repos {
		_, err := Find(r)
		if at, ok := errors.AsType[*AbsentError](err); ok {
			out[r.Name] = at.Drive
		}
	}
	return out
}

// AtHand is a resolved source once for each storage that it is to be backed up to now, given
// what is absent. A drive that is not plugged in is left out as long as there is another
// storage: one that is kept in a drawer has nothing waiting for it, and gets its backup when
// it is back. There is always at least one, which has something in its way if they all have.
func AtHand(c *config.Config, absent map[string]string, s config.Source) []config.Source {
	all := s.Each()
	open := slices.DeleteFunc(slices.Clone(all), func(in config.Source) bool { return !c.Backupable(in) })
	if len(open) == 0 {
		return all[:1]
	}
	here := slices.DeleteFunc(slices.Clone(open), func(in config.Source) bool { return absent[in.Repo] != "" })
	if len(here) == 0 {
		return open
	}
	return here
}
