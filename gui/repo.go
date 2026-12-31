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
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// openRepo is a configured repository as this PC's jobs use it.
//
// The connection count comes from settings rather than a constant so the value
// the user sees in the form is the one actually used — a preference that does
// not take effect is worse than no preference at all.
func openRepo(c *config.Config, name string) (*restic.Repo, error) {
	r, ok := c.Repo(name)
	if !ok && name == "" {
		return nil, config.ErrNoStorage
	}
	if !ok {
		return nil, errors.New(noSuchStorage(name))
	}
	repo, err := storage.Open(c, r)
	if err != nil {
		return nil, err
	}
	repo.Connections = c.Settings.Connections
	if repo.Connections < 1 {
		repo.Connections = restic.SeedConnections
	}
	repo.Streams = c.Settings.Sessions
	if repo.Streams == 0 {
		repo.Streams = defaultSessions
	}
	if r.External {
		externalRepo(repo)
	}
	repo.Watching, repo.Moving = runner.watch, runner.moving
	return repo, nil
}

// noSuchStorage is said of storage that was removed while something still went by its name.
func noSuchStorage(name string) string {
	return "“" + name + "” is not in Spareshelf any more."
}

// watching is what a job says while a lock in its way is watched, which can take
// minutes.
const watching = "waiting to see whether something else is at work in this storage"

// watch has the job that ctx belongs to say so until over is called.
func (j *jobs) watch(ctx context.Context) (over func()) {
	if _, ok := ctx.Value(laneKey{}).(*lane); !ok {
		return func() {} // a page that is being filled
	}
	var before string
	j.progress(ctx, func(s *JobState) { before, s.Phase = s.Phase, watching })
	return func() {
		j.progress(ctx, func(s *JobState) {
			if s.Phase == watching { // and not cancelled meanwhile
				s.Phase = before
			}
		})
	}
}

// ownSnapshots is what this PC stored of one folder in repo, which the settings
// have as repoName, archives included.
//
// The tag alone does not say whose a backup is. Two PCs can share a
// repository, and every install has a "documents": deleting one PC's backups
// of it by tag deleted the other's with them.
func ownSnapshots(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName, sourceID string) ([]restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx, "source="+sourceID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(snaps, func(s restic.Snapshot) bool {
		// A folder's own tags may be anything, another folder's included.
		return madeBy(cfg, repoName, s) != "" || restic.SourceOf(s.Tags) != sourceID
	}), nil
}

// madeBy is the PC that a backup is of, or "" for this one.
//
// Two Windows accounts of one PC that shared a storage before Spareshelf asked about it are both
// in there under the PC's name, and each of them has a "documents". So one that is of folders
// in somebody else's is theirs, unless such a folder is looked after here: somebody may well
// have Spareshelf back up a folder of another account.
func madeBy(cfg *config.Config, repoName string, s restic.Snapshot) string {
	if !cfg.Mine(repoName, s.Hostname) {
		return cmp.Or(s.Hostname, "another PC")
	}
	places := placesOf(cfg, s.Paths)
	who := config.OtherHere(places)
	if who == "" || slices.ContainsFunc(cfg.Sources, func(src config.Source) bool {
		return slices.ContainsFunc(src.Paths, func(p string) bool {
			return slices.ContainsFunc(places, func(at string) bool { return config.Covers(p, at) })
		})
	}) {
		return ""
	}
	return fmt.Sprintf("%s (%s)", s.Hostname, who)
}

// Hetzner refuses an account's eleventh concurrent connection. A restore runs
// alone and takes four; a backup may run beside another, so it takes three,
// and two of them leave room for the Files screen's listing and a lock check.
const (
	defaultSessions = 4
	backupSessions  = 3
)

// forBackup caps a repository's sessions for a backup that may run beside
// another.
func forBackup(repo *restic.Repo) *restic.Repo {
	if repo.Streams > backupSessions {
		repo.Streams = backupSessions
	}
	return repo
}

// externalLockWait is how long work on an external repository waits for the
// other writer's lock. A small nightly backup is done in a minute or two, so
// this rides out a collision without holding the job queue for long.
const externalLockWait = 5 * time.Minute

// externalRepo adjusts a repository something else writes to.
//
// Two connections, not the bulk setting: this is only upkeep, and the other
// writer may share the account and its limit of connections.
func externalRepo(repo *restic.Repo) {
	repo.NoBackup = true
	repo.RetryLock = externalLockWait
	repo.Connections = 2
	repo.Streams = 0
}

// missingSecret is what a repository needs and this PC does not have, or "":
// what its storage asks for first, and then its own password. One that Windows
// does not open any more is as good as none, and has to be typed in again.
func missingSecret(r config.Repo) string {
	store, err := secrets.DefaultStore()
	switch {
	case err != nil:
		return ""
	case r.Account != "" && store.Lacks(r.AccountSecret()):
		return storage.SecretWords(r)
	case store.Lacks(r.Secret):
		return "password"
	}
	return ""
}

// passwordMissing says which it is, and where it is set.
func passwordMissing(r config.Repo) string {
	what, name := missingSecret(r), r.Secret
	if what != "password" {
		name = r.AccountSecret()
	}
	if store, err := secrets.DefaultStore(); err == nil && store.Has(name) {
		return (&storage.NoSecretError{Repo: r.Name, What: what, Sealed: true}).Error()
	}
	return fmt.Sprintf("%s needs its %s — set it on its row in Settings", r.Name, what)
}

// SetRepoPassword stores a repository's password after proving it opens the
// repository.
//
// Proving it first is the point. A mistyped password stored unchecked turns
// into a prune that fails with "wrong password" a week later, long after the
// moment it could have been noticed and fixed.
func (a *App) SetRepoPassword(repoName, password string) string {
	// Trimmed as `spareshelf setup` trims it: a paste from a password manager
	// often carries a newline, and restic would treat it as part of the password.
	password = strings.TrimSpace(password)
	if password == "" {
		return "no password given"
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	r, ok := cfg.Repo(repoName)
	if !ok {
		return noSuchStorage(repoName)
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return err.Error()
	}
	repo.Password = restic.StaticPassword(password)
	repo.Connections = restic.DeltaConnections

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	switch found, err := repo.Look(ctx); {
	case err != nil:
		return "Not stored, because it could not be checked: " + restic.Explain(err.Error())
	case found == restic.FoundLocked:
		return fmt.Sprintf("Not stored — that password does not open %s.", repoName)
	case found == restic.FoundNothing:
		// Written into the settings by hand, before it was made. Nothing is made
		// here: the address may be mistyped, and it would fill the wrong place.
		return fmt.Sprintf("Not stored — there are no backups at %s for a password to open. Check its address, "+
			"or remove it here and make it with Add storage.", storage.Place(r))
	}
	// Whoever owns the storage can put other backups there, whose password they
	// know, and then tell it to the one whose backups are gone.
	if r.ID != "" {
		switch id, err := repo.ID(ctx); {
		case err != nil:
			return "Not stored, because it could not be checked: " + restic.Explain(err.Error())
		case id != r.ID:
			return fmt.Sprintf("Not stored — that password opens other backups than the ones %s was set up with. If somebody "+
				"else told it to you, don't use it: they could read everything you back up. If those are your own, remove "+
				"%s here and add it again.", r.Name, r.Name)
		}
	}

	store, err := secrets.DefaultStore()
	if err != nil {
		return err.Error()
	}
	was, _ := store.Get(r.Secret)
	if err := store.Set(r.Secret, password); err != nil {
		return err.Error()
	}
	if was != "" && was != password { // somebody changed it, on another PC
		if err := a.updateCfg(func(c *config.Config) error {
			if i := slices.IndexFunc(c.Repos, func(o config.Repo) bool { return o.Name == r.Name }); i >= 0 {
				c.Repos[i].OutdateSheet()
			}
			return nil
		}); err != nil {
			log.Printf("storage: %s has a new password, and its recovery sheet still counts as good: %v", r.Name, err)
		}
	}
	// Every screen read without this password showed the repository as
	// unreachable or empty, and kept those figures until something else
	// invalidated them; the dashboard went on saying "no password" after one
	// was stored.
	invalidateViews()
	// Files lists the repository again now rather than after its debounce,
	// which left "no stored password" on screen for minutes.
	go files.relist()
	// The scheduler skips a repository with no password, so look again now
	// rather than at the next tick.
	sched.retry()
	return ""
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
