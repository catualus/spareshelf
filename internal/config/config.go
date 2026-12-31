// Package config is the application's model: repositories, categories and the
// sources that get backed up into them.
//
// It replaces an earlier "profile" package. A source is a set of paths someone
// picked.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/home"
)

// Priority drives the order sources run in and, set on one folder, how much
// history that folder keeps next to the rest of its category (see
// Category.Keeps), so it is a behavioural setting rather than a label.
type Priority string

const (
	// PriorityCritical is data that cannot be reconstructed. Runs first, keeps
	// the deepest history.
	PriorityCritical Priority = "critical"
	// PriorityNormal is the default.
	PriorityNormal Priority = "normal"
	// PriorityBulk is large and replaceable — game installs, media rips. Runs
	// last so it never delays anything irreplaceable, and keeps minimal history
	// because versioning a game install is waste.
	PriorityBulk Priority = "bulk"
)

func (p Priority) order() int {
	switch p {
	case PriorityCritical:
		return 0
	case PriorityBulk:
		return 2
	default:
		return 1
	}
}

// Valid reports whether p is a known priority, defaulting unknown values rather
// than rejecting a hand-edited config outright.
func (p Priority) Valid() bool {
	return p == PriorityCritical || p == PriorityNormal || p == PriorityBulk
}

// Kind distinguishes how a source's paths are determined.
type Kind string

const (
	// KindFolder is a set of paths the user picked.
	KindFolder Kind = "folder"
)

// ScheduleManual marks a source as deliberately unscheduled.
//
// An empty Schedule means "inherit from the category", and every default
// category carries one, so there would otherwise be no way to say that this
// one source runs only when asked. A sentinel is used rather than a *string
// because it survives a hand-edited config legibly: "manual" reads as intent,
// whereas null reads as damage.
const ScheduleManual = "manual"

// Retention is how many backups a cleanup leaves: the newest of each of this
// many days, weeks and months. All zero means keep everything, which is the
// safe reading of a policy nobody has set.
type Retention struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

func (r Retention) IsZero() bool { return r.Daily == 0 && r.Weekly == 0 && r.Monthly == 0 }

// Unlimited reports a history with a count below zero, which keeps every
// backup. No screen accepts one, but a file edited by hand can hold it:
// whoever wrote it did not mean none, and keeping too much can be put right.
func (r Retention) Unlimited() bool { return min(r.Daily, r.Weekly, r.Monthly) < 0 }

// String is the history in words: "7 daily, 4 weekly, 12 monthly".
func (r Retention) String() string {
	var parts []string
	for _, k := range []struct {
		n    int
		kind string
	}{{r.Daily, "daily"}, {r.Weekly, "weekly"}, {r.Monthly, "monthly"}} {
		if k.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", k.n, k.kind))
		}
	}
	if len(parts) == 0 || r.Unlimited() {
		return "everything"
	}
	return strings.Join(parts, ", ")
}

// Deeper is the most of each count: a history that keeps what both would.
func (r Retention) Deeper(o Retention) Retention {
	switch {
	case r.Unlimited():
		return r
	case o.Unlimited():
		return o
	}
	return Retention{max(r.Daily, o.Daily), max(r.Weekly, o.Weekly), max(r.Monthly, o.Monthly)}
}

// Shallower is the least of each count.
func (r Retention) Shallower(o Retention) Retention {
	switch {
	case r.Unlimited():
		return o
	case o.Unlimited():
		return r
	}
	return Retention{min(r.Daily, o.Daily), min(r.Weekly, o.Weekly), min(r.Monthly, o.Monthly)}
}

// Within reports whether everything r keeps, o keeps as well.
func (r Retention) Within(o Retention) bool { return o.Unlimited() || r.Shallower(o) == r }

// DefaultFor is the retention a priority implies when nothing else says.
func DefaultFor(p Priority) Retention {
	switch p {
	case PriorityCritical:
		return Retention{Daily: 14, Weekly: 8, Monthly: 24}
	case PriorityBulk:
		// One current copy. A game install has exactly one meaningful state.
		return Retention{Daily: 1}
	default:
		return Retention{Daily: 7, Weekly: 4, Monthly: 12}
	}
}

// Repo is a restic repository.
type Repo struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Backend string `json:"backend"`
	Secret  string `json:"secret"`
	// ID is what restic calls the repository, which is the same whatever way
	// leads to it. Storage that was not added with Add storage has none here.
	ID string `json:"id,omitempty"`
	// CapacityBytes is the plan's size, used for the capacity gauge. Zero means
	// unknown, in which case usage is reported without a denominator rather
	// than against a guess.
	CapacityBytes int64 `json:"capacityBytes,omitempty"`
	// Host is an optional SSH alias used to read real usage from the storage
	// server, which is more honest than summing restic's own accounting.
	Host string `json:"host,omitempty"`
	// PC is the name that this PC's backups are stored under in this one, where that
	// is not Config.PC: it goes on there in the place of a PC that was called something
	// else, or another PC has the name.
	PC string `json:"pc,omitempty"`
	// Options are extra restic -o settings for this repository, such as the
	// rclone.program that launches `rclone serve restic --stdio` on the far end.
	Options []string `json:"options,omitempty"`
	// Account is the name this PC signs in to the storage with, where that takes
	// a secret besides the repository's own password: the ID of an S3 access
	// key, or the user of an SFTP server that asks for a password. The secret is
	// kept with the passwords, under AccountSecret.
	Account string `json:"account,omitempty"`
	// Drive is the drive a repository in a folder is on. Windows gives a USB
	// drive whatever letter is free as it is plugged in, so the one in URL is
	// only the letter it had, and the same letter may be another drive today.
	Drive *Volume `json:"drive,omitempty"`
	// MovedAt is when Spareshelf was told that the repository is somewhere else than it was.
	// What is known from before is of the old place: that a check found nothing missing,
	// and what a key stick has of how to get there.
	MovedAt time.Time `json:"movedAt,omitzero"`
	// Was is the places that it was in before that, where a key stick may have it yet. What is
	// still in one belongs into a backup as little as the repository itself.
	Was []OldPlace `json:"was,omitempty"`
	// SheetDue is a repository that Spareshelf made and whose recovery sheet has
	// been neither saved nor copied. What opens it is on this PC and nowhere
	// else, so it would be lost along with what it is a backup of.
	SheetDue bool `json:"sheetDue,omitempty"`
	// SheetAmiss is what is wrong with the recovery sheet that was kept, SheetHere or
	// SheetOld, or "". Unlike SheetDue it holds nothing up.
	SheetAmiss string `json:"sheetAmiss,omitempty"`
	// LentBy is the person whose storage this is, where it is not this PC's own
	// and they gave it a part of theirs. LimitBytes is how much of it: not what
	// CapacityBytes is, which holds nobody back. LentID is what they know that part by.
	// Once it is given away anew in the same place, it is another one. Stopped is that they
	// let nothing more be stored there. The size and that are what they said last, and
	// what a backup goes by is what they say then.
	LentBy     string `json:"lentBy,omitempty"`
	LimitBytes int64  `json:"limitBytes,omitempty"`
	LentID     string `json:"lentId,omitempty"`
	Stopped    bool   `json:"stopped,omitempty"`
	// Kept is KeptHome or KeptAway, where somebody has said which it is. Until then its
	// address does: a drive or a NAS is taken to be where this PC is, and a server on the
	// internet not to be.
	Kept string `json:"kept,omitempty"`

	// External marks a repository that something else writes to and Spareshelf
	// only maintains: it is verified and pruned here, and never backed up into.
	// A server that stores dumps of its database is the case this exists for: it
	// holds an append-only key and so can never delete, which leaves ageing its
	// snapshots out to a machine that can. It is only ever written into the
	// settings file by hand.
	//
	// The sources' retention policies say nothing about such a repository, so it
	// carries its own: KeepWithin and SnapshotHost below.
	External bool `json:"external,omitempty"`
	// KeepWithin is restic's --keep-within for an external repository ("30d").
	KeepWithin string `json:"keepWithin,omitempty"`
	// SnapshotHost limits an external repository's retention to snapshots made
	// by that host (restic's --host). Required, so a policy written for one
	// writer cannot age out another's history.
	SnapshotHost string `json:"snapshotHost,omitempty"`
	// PruneEveryDays overrides Settings.PruneEveryDays for this repository; 0
	// inherits. An external repository is pruned more often than the monthly
	// default, because "keep 30 days" pruned once a month keeps up to 60.
	PruneEveryDays int `json:"pruneEveryDays,omitempty"`
	// QuietHours is a span of local time, "HH:MM-HH:MM", in which no scheduled
	// check or prune of this repository starts. Both take restic's exclusive
	// lock, which would make the other writer's own run fail.
	QuietHours string `json:"quietHours,omitempty"`

	// TakenBack is set once whoever lent this PC a part of their storage has taken it
	// back. What was in it is deleted, and nothing here connects to it any more.
	TakenBack *TakenBack `json:"takenBack,omitempty"`
}

// Where storage is kept: with this PC, so that a fire or a burglar can take both, or
// somewhere else.
const (
	KeptHome = "home"
	KeptAway = "away"
)

const (
	// SheetHere is a recovery sheet that is on this PC and nowhere else, and it is for when
	// this PC is gone.
	SheetHere = "here"
	// SheetOld is one from before something on it changed: where the storage is, or what
	// opens it.
	SheetOld = "old"
)

// OutdateSheet writes down that something on a repository's recovery sheet has changed.
func (r *Repo) OutdateSheet() {
	if !r.SheetDue {
		r.SheetAmiss = SheetOld
	}
}

// TakenBack is what is left of storage that its owner took back.
type TakenBack struct {
	// At is when this PC found out.
	At time.Time `json:"at"`
	// Archived are the folders that were archived there, by name. That was their only copy.
	Archived []string `json:"archived,omitempty"`
}

// OldPlace is where a repository was before it moved: its URL and Drive from then.
type OldPlace struct {
	URL   string  `json:"url"`
	Drive *Volume `json:"drive,omitempty"`
}

// Volume is a drive by what stays the same wherever it is plugged in.
type Volume struct {
	Serial string `json:"serial"`
	Label  string `json:"label,omitempty"`
}

// AccountSecret is the name the secret half of Account is kept under. It has a
// dot in it, which a name made by FreeSecret never does.
func (r Repo) AccountSecret() string { return r.Secret + ".account" }

// Folder is where a repository in an ordinary folder is, on a drive or on
// another computer in the network, or "" for one that is reached some other
// way. Whoever writes it into the settings file may do so with forward
// slashes, as a backslash has to be doubled there.
func (r Repo) Folder() string {
	if BackendOf(r.URL) != "local" {
		return ""
	}
	return filepath.FromSlash(strings.TrimPrefix(r.URL, "local:"))
}

// ExternalPolicy reports whether an external repository's retention is complete
// enough to apply, and what is missing if not.
func (r Repo) ExternalPolicy() error {
	switch {
	case !r.External:
		return fmt.Errorf("repository %q is not an external repository", r.Name)
	case strings.TrimSpace(r.SnapshotHost) == "":
		return fmt.Errorf("“%s” has no snapshotHost in the settings file, so a cleanup could delete other computers' backups", r.Name)
	case strings.TrimSpace(r.KeepWithin) == "":
		return fmt.Errorf("“%s” has no keepWithin in the settings file, so nothing says how long its backups are kept", r.Name)
	}
	return nil
}

// Category groups sources and supplies defaults they can override.
type Category struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Colour is a hex string used by the UI for the category's accent.
	Colour string `json:"colour"`
	// Icon is a short name the frontend maps to a glyph.
	Icon string `json:"icon,omitempty"`

	// Repo is where its folders go. Empty on a new install, until there is
	// somewhere (see nameStorage). Also is what other storage they go to besides,
	// with a backup of their own in each; see Source.Each. A Spareshelf from before that
	// goes on with the first.
	Repo      string    `json:"repo"`
	Also      []string  `json:"also,omitempty"`
	Priority  Priority  `json:"priority"`
	Schedule  string    `json:"schedule,omitempty"` // "HH:MM" local, empty = manual
	Retention Retention `json:"retention"`
}

// Keeps is how much history a folder in this category keeps when its own
// importance is own, or "" for the same as the rest of them.
//
// Adding a folder asks how important it is and says that decides this. It did
// not: every category has a history of its own, and a folder got that one
// whatever was answered. A folder that matters more than its category now
// keeps at least what its importance is worth, and one that matters less keeps
// no more than that. The category's own history still counts towards both, so
// changing it moves these folders too.
func (c Category) Keeps(own Priority) Retention {
	keep := c.Retention
	if keep.IsZero() {
		keep = DefaultFor(c.Priority)
	}
	switch {
	case !own.Valid() || own.order() == c.Priority.order():
		return keep
	case own.order() < c.Priority.order():
		return keep.Deeper(DefaultFor(own))
	}
	if less := keep.Shallower(DefaultFor(own)); !less.IsZero() {
		return less
	}
	// They have no kind of backup in common, and none at all would mean
	// keeping everything.
	return DefaultFor(own)
}

// Source is one backup job.
type Source struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     Kind     `json:"kind"`
	Category string   `json:"category"`
	Paths    []string `json:"paths"`
	Excludes []string `json:"excludes,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Enabled  bool     `json:"enabled"`

	// SkipOnline leaves out what is only online, in OneDrive or a service like it, until it is
	// on this PC. A backup has to read a file, and that has all of them downloaded.
	SkipOnline bool `json:"skipOnline,omitempty"`

	// Empty fields inherit from the category, so changing a category's schedule
	// moves everything in it without editing each source. Also goes with Repo: a
	// source with none of its own has both from its category.
	Repo      string    `json:"repo,omitempty"`
	Also      []string  `json:"also,omitempty"`
	Priority  Priority  `json:"priority,omitempty"`
	Schedule  string    `json:"schedule,omitempty"`
	Retention Retention `json:"retention,omitempty"`

	// Archived records that this source's files have been stored remotely and
	// removed from disk. It is set by an archive run and cleared by a restore.
	//
	// Freeing space while keeping the data is half of what this application
	// is for.
	Archived   bool      `json:"archived,omitempty"`
	ArchivedAt time.Time `json:"archivedAt,omitempty"`
	// ArchiveSnapshot is the snapshot the files can be brought back from, in
	// Repo, and ArchivedAlso the one in each other storage that it was archived
	// to, by the storage's name.
	ArchiveSnapshot string            `json:"archiveSnapshot,omitempty"`
	ArchivedAlso    map[string]string `json:"archivedAlso,omitempty"`
	// ArchiveGone is the storage that somebody had Spareshelf delete the archive from while an
	// older backup stayed there, which the folder comes back from now. It is not lost.
	ArchiveGone []string `json:"archiveGone,omitempty"`
	// ArchiveGoing is the archive that somebody is having Spareshelf delete, by the storage's name,
	// for as long as nobody has looked what is there after that. Cut off with the storage or the
	// PC, a delete could say nothing any more, and what it had deleted counted as lost.
	ArchiveGoing map[string]string `json:"archiveGoing,omitempty"`
	// RestBack is what was archived of it later, beside its archive, and put back on this disk
	// since. That the folder is not archived does not say so: somebody can have it backed up again
	// with other files in it, and a restore brings back only what was archived since the last time.
	RestBack []RestBack `json:"restBack,omitempty"`

	// FollowLinks backs up the targets of symlinks and junctions found inside
	// this source, as paths in their own right.
	//
	// restic has no option to follow links, by design, so without this a
	// junction inside a backed-up folder is stored as a link and its contents
	// are in no snapshot — visible in Explorer, absent from the backup, with
	// nothing reporting a problem. A pointer so that "unset" can mean the
	// default rather than "off": a config written before this field existed
	// should start protecting that data, not silently keep skipping it.
	FollowLinks *bool `json:"followLinks,omitempty"`

	// AgeOut moves files of some types off the disk once they are old enough,
	// after each successful backup. The rest of the source is backed up as
	// usual; only what matches is archived and removed.
	AgeOut *AgeOut `json:"ageOut,omitempty"`
}

// AgeOut is which files a source archives and deletes, and when.
type AgeOut struct {
	Days       int      `json:"days"`
	Extensions []string `json:"extensions"`
}

// Config is the whole file.
type Config struct {
	Version int `json:"version"`

	// ResticBinary is a restic to use before any other. New settings leave it
	// empty, and restic.Program finds the one that came with Spareshelf or was
	// installed apart from it.
	ResticBinary string `json:"resticBinary"`

	// PC is the name this PC's backups are stored under, and the only thing
	// that tells them from another PC's in the same storage: both have a
	// "Documents" with the same ID, because every install starts with one.
	// Deleting one took the other's with it, and the cleanup thinned both.
	//
	// The computer's name when Spareshelf was set up, and kept from then on, so
	// renaming the computer does not cut its backups in two. A PC set up to
	// replace another carries on under the other's name, and one storage can know it
	// by another name than the rest: see Repo.PC and Mine.
	PC string `json:"pc,omitempty"`

	// Places is where the PC that these settings are from has the user's own folders. It
	// is in the copy on a stick and nowhere else.
	Places map[string]string `json:"places,omitempty"`
	// Moved is where the folders went of the PC whose place this one took. Its backups,
	// and the keys on its stick, have them where they were there. See Here.
	Moved Moves `json:"moved,omitempty"`

	Repos      []Repo     `json:"repos"`
	Categories []Category `json:"categories"`
	Sources    []Source   `json:"sources"`

	Settings Settings `json:"settings"`

	// Keys is the key vault, nil until it is set up.
	Keys *KeyVault `json:"keys,omitempty"`

	// Spaces are the parts of this PC's storage that other people were given.
	Spaces []Space `json:"spaces,omitempty"`
}

// Space is a part of one's own storage that somebody else backs up to. It is a
// note of who was given what, and nothing in it opens anything.
type Space struct {
	// ID is what the space itself says that it is, empty for one from before they had
	// any. A login that was made again leads to the same address, and to another space.
	ID string `json:"id,omitempty"`
	// To is who it was given to, and From what the owner called themselves.
	To   string `json:"to"`
	From string `json:"from"`
	// Repo is the storage it is a part of, by its name here, and URL its address.
	Repo       string    `json:"repo"`
	URL        string    `json:"url"`
	LimitBytes int64     `json:"limitBytes"`
	GivenAt    time.Time `json:"givenAt"`
	// KeptBytes is what was in it when it was made smaller than that. They may keep it.
	KeptBytes int64 `json:"keptBytes,omitempty"`
	// Until is how long the invitation is taken, zero where there is none.
	Until time.Time `json:"until,omitzero"`
	// StoppedAt is since when nothing more may be stored in it, and BackAt when its owner
	// decided to take it back. Both are zero for one that is in use.
	StoppedAt time.Time `json:"stoppedAt,omitzero"`
	BackAt    time.Time `json:"backAt,omitzero"`
	// ClearedAt is when what is in it began to be deleted for that, the last time it was
	// tried, and EmptyAt when nothing was left. Until the first they can still keep it, and
	// after the second whatever comes to be in the same place is something else.
	ClearedAt time.Time `json:"clearedAt,omitzero"`
	EmptyAt   time.Time `json:"emptyAt,omitzero"`
}

// Settings are application-wide preferences.
type Settings struct {
	// Connections for bulk transfers. Hetzner caps a Storage Box account at 10
	// concurrent and errors above it; 6 leaves headroom for restic's own lock
	// and metadata connections.
	Connections int `json:"connections"`
	// ReadConcurrency is how many local files restic reads at once.
	//
	// restic defaults to 2, which assumes a spinning disk where parallel reads
	// cause seek thrashing. On an SSD the opposite is true: a source of many
	// small files is bottlenecked on per-file stat and read latency, not on the
	// network, and reading several at once hides it. With restic's default, a few
	// thousand small files go at under 10 Mbit/s while the line is all but idle.
	ReadConcurrency int `json:"readConcurrency"`
	// Sessions is how many SSH sessions a long transfer to or from an
	// rclone repository spreads over. One stream over a long distance can carry a
	// fraction of what the line does: four have brought a restore more than twice
	// the speed of one. Zero means the default; one turns it off.
	Sessions int `json:"sessions,omitempty"`
	// UploadLimit is how much of the line to the internet backups may take, in Mbit/s,
	// which is what providers sell it by. Zero is no limit. Nothing that stays at home is
	// held to it: see storage.UploadLimit.
	UploadLimit int `json:"uploadLimit,omitempty"`
	// VerifyRestores re-reads restored files against the repository.
	VerifyRestores bool `json:"verifyRestores"`
	// ThrottleWhileGaming pauses bulk transfers while a game is running.
	ThrottleWhileGaming bool `json:"throttleWhileGaming"`
	// SchedulePaused stops scheduled runs without unsetting every schedule.
	//
	// Phrased as "paused" rather than "enabled" so that the zero value — an
	// existing config written before this field existed, or a hand-edited one
	// that omits it — means the scheduler runs. A flag whose absence silently
	// disables backups is the wrong default in this application.
	SchedulePaused bool `json:"schedulePaused,omitempty"`
	// HealthchecksURL receives the heartbeat: the state of every scheduled
	// source, every half hour and after each backup. Silence is the alert.
	HealthchecksURL string `json:"healthchecksUrl,omitempty"`
	// IgnoreNewVersions stops Spareshelf from asking GitHub once a day whether there is a
	// newer one. Phrased like SchedulePaused, so that leaving it out means that it asks.
	IgnoreNewVersions bool `json:"ignoreNewVersions,omitempty"`

	// CheckEveryDays is how often to verify repository integrity.
	//
	// A backup that cannot be restored is worse than no backup, because you
	// stop worrying about the thing that is broken. Nothing else in this
	// application would ever notice bit rot: a backup only writes, and a
	// restore is the one operation that reads everything back — which by then
	// is too late to find out.
	CheckEveryDays int `json:"checkEveryDays"`

	// PruneEveryDays is how often to apply retention and reclaim space.
	//
	// Zero means never, and that is a real choice: pruning is the only thing
	// this application does that destroys history on purpose, and it requires
	// briefly removing --append-only from the repository's key.
	PruneEveryDays int `json:"pruneEveryDays"`

	// MaintenanceKey is an unrestricted SSH key that may rewrite the storage
	// host's authorized_keys. A repository that is served by an append-only forced
	// command cannot be pruned without it. No other needs it.
	MaintenanceKey string `json:"maintenanceKey,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{
		Connections:     6,
		ReadConcurrency: 8,
		VerifyRestores:  true,
		// Weekly, reading an eighth of the data each time, so every byte is
		// verified over two months without ever downloading the repository in
		// one go.
		CheckEveryDays: 7,
		// Monthly, for storage that actually accumulates garbage. Game archives
		// keep one snapshot per game and need it far less often.
		PruneEveryDays: 30,
	}
}

// Resolve fills a source's inherited fields from its category.
func (c *Config) Resolve(s Source) Source {
	cat, ok := c.Category(s.Category)
	if ok {
		if s.Repo == "" {
			s.Repo, s.Also = cat.Repo, cat.Also
		}
		if s.Retention.IsZero() {
			s.Retention = cat.Keeps(s.Priority)
		}
		if s.Priority == "" {
			s.Priority = cat.Priority
		}
		if s.Schedule == "" {
			s.Schedule = cat.Schedule
		}
	}
	// Still nowhere: the first storage there is. Empty means there is none at
	// all, which BackupBlocker answers for.
	if s.Repo == "" {
		s.Repo = c.FirstBackupRepo()
	}
	s.Also = c.besides(s.Repo, s.Also)
	// Resolved after inheritance, so an explicit "manual" beats the category's
	// time rather than being overwritten by it.
	if s.Schedule == ScheduleManual {
		s.Schedule = ""
	}
	if !s.Priority.Valid() {
		s.Priority = PriorityNormal
	}
	if s.FollowLinks == nil {
		on := true
		s.FollowLinks = &on
	}
	if s.Retention.IsZero() {
		s.Retention = DefaultFor(s.Priority)
	}
	return s
}

func (c *Config) Category(id string) (Category, bool) {
	for _, cat := range c.Categories {
		if cat.ID == id {
			return cat, true
		}
	}
	return Category{}, false
}

func (c *Config) Repo(name string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return Repo{}, false
}

// FirstBackupRepo is the first repository a backup may write into, for the
// places that fall back to "whatever is configured" — which must never land on
// an external repository merely because of where it sits in the list. Empty is
// an install with nowhere to back up to, or not any more.
func (c *Config) FirstBackupRepo() string {
	for _, r := range c.Repos {
		if !r.External && r.TakenBack == nil {
			return r.Name
		}
	}
	return ""
}

// SheetsDue names the repositories whose recovery sheet is still to be kept
// somewhere.
func (c *Config) SheetsDue() []string {
	due := []string{}
	for _, r := range c.Repos {
		if r.SheetDue && r.TakenBack == nil {
			due = append(due, r.Name)
		}
	}
	return due
}

// AmissSheet is a repository whose recovery sheet was kept, and what is wrong with that one.
type AmissSheet struct {
	Name string `json:"name"`
	Why  string `json:"why"` // SheetHere or SheetOld
}

// SheetsAmiss is those that are to be kept once more.
func (c *Config) SheetsAmiss() []AmissSheet {
	amiss := []AmissSheet{}
	for _, r := range c.Repos {
		if r.SheetAmiss != "" && !r.SheetDue && r.TakenBack == nil {
			amiss = append(amiss, AmissSheet{r.Name, r.SheetAmiss})
		}
	}
	return amiss
}

// BackendOf is the kind of storage a restic address is for: "sftp", "s3",
// "local". restic's own settings for it go by that name.
func BackendOf(url string) string {
	// A single letter before the colon is a drive.
	if scheme, _, ok := strings.Cut(url, ":"); ok && len(scheme) > 1 {
		return scheme
	}
	return "local"
}

// ErrNoStorage is what stands in the way of everything on an install that has
// not been given anywhere to put its backups.
var ErrNoStorage = errors.New("no storage has been set up yet")

// These are said of something that was taken off its list while a page still showed it.
var (
	ErrNoFolder   = errors.New("That folder is not on the list any more.")
	ErrNoCategory = errors.New("That category is not there any more.")
)

// nameStorage writes down what adding storage by hand leaves out, reporting
// whether it had to.
//
// Where each category's folders go: a new install has nowhere, and uses the
// first storage added. By name from then on, since going by which is first
// would send every folder somewhere else, and leave its history behind, the day
// another one is put above it.
//
// What kind of storage it is, which its address says. And the name its password
// is kept under: without one, a password that opens it is accepted and then
// cannot be stored.
//
// Two slips are put right, because nothing else would notice them. Storage with
// no name reads everywhere as no storage at all. And one backslash in a Windows
// path is half of what JSON wants: most letters after it make the file
// unreadable, which is said, but "D:\backups" reads as D:, a backspace and
// "ackups", an address like any other until nothing is found there.
func (c *Config) nameStorage() bool {
	named := false
	for i := range c.Repos {
		r := &c.Repos[i]
		if url := asTyped(r.URL); url != r.URL {
			r.URL, named = url, true
		}
		if r.Name == "" {
			r.Name, named = Unused("storage", func(s string) bool { _, ok := c.Repo(s); return ok }), true
		}
		if r.Backend == "" {
			r.Backend, named = BackendOf(r.URL), true
		}
		if r.Secret == "" {
			r.Secret, named = c.FreeSecret(r.Name), true
		}
	}
	first := c.FirstBackupRepo()
	if first == "" {
		return named
	}
	for i := range c.Categories {
		if c.Categories[i].Repo == "" {
			c.Categories[i].Repo, named = first, true
		}
	}
	return named
}

// FreeSecret is a name to keep a repository's password under that no other
// one's is. "NAS 1" and "nas-1" make the same ID, and setting the password of
// one would then replace the other's.
func (c *Config) FreeSecret(name string) string {
	return Unused(NewID("repo", name), func(s string) bool {
		return slices.ContainsFunc(c.Repos, func(r Repo) bool { return r.Secret == s })
	})
}

// asTyped undoes what JSON makes of a Windows path whose backslashes were not
// doubled.
func asTyped(url string) string {
	url = backslashes.Replace(url)
	if strings.HasPrefix(url, `\`) && !strings.HasPrefix(url, `\\`) {
		url = `\` + url // another computer's folder, whose first two made one
	}
	return url
}

var backslashes = strings.NewReplacer("\b", `\b`, "\f", `\f`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// Unused is want, or the first of want-2, want-3 and so on that is not taken.
func Unused(want string, taken func(string) bool) string {
	name := want
	for n := 2; taken(name); n++ {
		name = fmt.Sprintf("%s-%d", want, n)
	}
	return name
}

func (c *Config) Source(id string) (Source, bool) {
	for _, s := range c.Sources {
		if s.ID == id {
			return c.Resolve(s), true
		}
	}
	return Source{}, false
}

// ThisPC is the computer's own name, which is also what restic stores with a
// backup when it is told no other.
func ThisPC() string {
	name, err := os.Hostname()
	if err != nil || name == "" {
		return os.Getenv("COMPUTERNAME")
	}
	return name
}

// BackupBlocker is Source.BackupBlocker plus the reasons only the rest of the
// configuration can supply: a source with no repository, or with an external
// one, has nowhere it may be backed up to.
//
// It says whether a backup can run, not whether one is missed. Something that
// tells people how they stand goes by the source's own Backupable: a folder
// with nowhere to go has no backup, which is what they need to hear.
//
// One that goes to several storages can be backed up while it can be to one of
// them. What is in the way of another is asked about that one; see Source.Each.
func (c *Config) BackupBlocker(s Source) string {
	rs := c.Resolve(s)
	if why := rs.BackupBlocker(); why != "" {
		return why
	}
	if rs.Repo == "" {
		return ErrNoStorage.Error() + ", so there is nowhere to back it up to"
	}
	why := ""
	for _, name := range rs.Storages() {
		closed := c.closed(name)
		if closed == "" {
			return ""
		}
		if why == "" {
			why = closed
		}
	}
	return why
}

// closed is why nothing can be backed up to a storage, whatever it is, or "".
func (c *Config) closed(repo string) string {
	r, ok := c.Repo(repo)
	switch {
	case ok && r.External:
		return fmt.Sprintf("“%s” is for another computer's backups, and Spareshelf only looks after them here, "+
			"so nothing is backed up to it", r.Name)
	case ok && r.TakenBack != nil:
		return fmt.Sprintf("%s has taken back “%s”, so there is nowhere to back it up to", r.LentBy, r.Name)
	case ok && r.NeedsSheet():
		return fmt.Sprintf("the recovery sheet for “%s” has not been saved yet", r.Name)
	}
	return ""
}

// NeedsSheet is whether nothing may be stored in a repository until its recovery
// sheet is saved. With storage of one's own that is a reminder on Home. What is
// in somebody else's is out of reach for good without it: its owner cannot help,
// since the password was made here and is known to nobody but this PC.
func (r Repo) NeedsSheet() bool { return r.LentBy != "" && r.SheetDue && r.TakenBack == nil }

// Given is what others have of one of the storages, by its name, in the order it
// was given. What was taken back, or is about to be, is theirs no more.
func (c *Config) Given(repo string) []Space {
	out := []Space{}
	for _, s := range c.Spaces {
		if s.Repo == repo && s.BackAt.IsZero() {
			out = append(out, s)
		}
	}
	return out
}

// Give writes down that somebody was given a part of a storage. A second
// invitation to the same place takes the place of the first.
func (c *Config) Give(s Space) {
	c.Spaces = append(slices.DeleteFunc(c.Spaces, func(had Space) bool { return had.URL == s.URL }), s)
}

// AwaitingSheet is the storage that folders with nowhere else to go would be
// backed up to if its recovery sheet were saved, by name.
func (c *Config) AwaitingSheet() []string {
	var out []string
	for _, r := range c.Repos {
		if r.NeedsSheet() && c.wanted(r) {
			out = append(out, r.Name)
		}
	}
	return out
}

// AwaitingOther is the storage that was taken back while there are folders that would
// still be backed up to it, and to nothing else. They wait for some other.
func (c *Config) AwaitingOther() []Repo {
	var out []Repo
	for _, r := range c.Repos {
		if r.TakenBack != nil && c.wanted(r) {
			out = append(out, r)
		}
	}
	return out
}

// wanted reports whether any folder is backed up nowhere, and would be to r if only
// that could be.
func (c *Config) wanted(r Repo) bool {
	return slices.ContainsFunc(c.Sources, func(s Source) bool {
		rs := c.Resolve(s)
		return rs.Backupable() && rs.GoesTo(r.Name) && !c.Backupable(rs)
	})
}

// Backupable is BackupBlocker as a yes or no.
func (c *Config) Backupable(s Source) bool { return c.BackupBlocker(s) == "" }

// AwaitingStorage is the sources only the want of somewhere to put them keeps
// from being backed up. SourcesInRunOrder leaves them out, and a list with
// nothing in it reads as nothing left to do.
func (c *Config) AwaitingStorage() []Source {
	var out []Source
	for _, s := range c.Sources {
		if r := c.Resolve(s); r.Backupable() && r.Repo == "" {
			out = append(out, r)
		}
	}
	return out
}

// SourcesInRunOrder returns enabled sources, critical first, so a long bulk
// upload can never delay something irreplaceable. Each is in it once, however
// many storages it goes to; see Source.Each.
func (c *Config) SourcesInRunOrder() []Source {
	var out []Source
	for _, s := range c.Sources {
		if r := c.Resolve(s); c.Backupable(r) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Priority.order() < out[j].Priority.order()
	})
	return out
}

// Tags returns every tag in use, sorted, for filter menus.
func (c *Config) Tags() []string {
	seen := map[string]bool{}
	for _, s := range c.Sources {
		for _, t := range s.Tags {
			seen[t] = true
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Upsert replaces a source by ID, or appends it.
func (c *Config) Upsert(s Source) {
	for i := range c.Sources {
		if c.Sources[i].ID == s.ID {
			c.Sources[i] = s
			return
		}
	}
	c.Sources = append(c.Sources, s)
}

// Remove deletes a source by ID.
func (c *Config) Remove(id string) bool {
	for i := range c.Sources {
		if c.Sources[i].ID == id {
			c.Sources = append(c.Sources[:i], c.Sources[i+1:]...)
			return true
		}
	}
	return false
}

// NewID makes a stable, readable identifier from a display name.
func NewID(prefix, name string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('-')
	prevDash := true
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		case !prevDash:
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == prefix || s == "" {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()%1e6)
	}
	return s
}

// Dir is where the settings are, %APPDATA%\Spareshelf.
func Dir() (string, error) {
	dir, err := home.Roaming()
	if err != nil {
		return "", fmt.Errorf("locate config dir: %w", err)
	}
	return dir, nil
}

func Path() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.json"), nil
}

// ErrNoConfig means the application has not been set up yet.
var ErrNoConfig = fmt.Errorf("no configuration yet")

// mu orders every read and write of the configuration file in this process.
//
// Each change is a load, an edit and a save of the whole file, and nothing
// used to stop two of them overlapping: an archive job finishing while the
// Keys screen switched a key to USB only could save its copy over the other,
// and the USB-only flag — the one thing keeping that key out of every online
// backup — was gone while the checkbox still showed it on. Update holds mu
// from the load to the save, so a change is made to the configuration as it
// is, and nothing saved in between is lost.
//
// Load takes it too, so a read never meets the rename of a save halfway: on
// Windows a file open for reading cannot be replaced.
//
// It is not re-entrant. Nothing run inside Update may call Load, Save or
// Update.
var mu sync.Mutex

// Update loads the configuration, lets fn change it, and saves it, all under
// one lock. An error from fn saves nothing and is returned as it is.
//
// Every load-change-save belongs here rather than in a Load and a Save of its
// own. fn should be quick — it holds up every other read and write — so
// anything slow, a backup or a dialog, is done before it, and fn applies only
// the result to the configuration as it is now.
func Update(fn func(*Config) error) error {
	mu.Lock()
	defer mu.Unlock()
	c, err := load()
	if err != nil {
		return err
	}
	if err := fn(c); err != nil {
		return err
	}
	return c.save()
}

func Load() (*Config, error) {
	mu.Lock()
	defer mu.Unlock()
	return load()
}

// LoadOrNew is Load, and where there are no settings yet it writes new ones. Done by a Load and
// a Save, that put the new ones over what somebody had saved in between.
func LoadOrNew() (*Config, error) {
	mu.Lock()
	defer mu.Unlock()
	c, err := load()
	if errors.Is(err, ErrNoConfig) {
		c = Default("")
		err = c.save()
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

func load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var c *Config
	migrated := false
	if err == nil {
		c, migrated, err = loadOrMigrate(data, "restic")
	}
	if newer, ok := errors.AsType[*NewerError](err); ok {
		return nil, newer // not a broken file, so the older copy is no help
	}
	if err == nil {
		mended(data)
		if migrated {
			keepOriginal(p, data)
		}
	} else {
		// The file is the only record of which stick holds which key. One
		// that cannot be read — a bad hand edit, a disk error — fell back on
		// nothing, and every screen failed. The copy save kept before its
		// last write is used instead, and the unreadable file is kept aside.
		//
		// One that is gone, or has nothing in it, is a new install only where
		// there is no such copy. It was always taken for one, and the defaults
		// written in its place then replaced the copy as well.
		rc, rerr := recoverFrom(p, err)
		newer, isNewer := errors.AsType[*NewerError](rerr)
		switch {
		case rerr == nil:
			c, migrated = rc, false
		case isNewer:
			return nil, newer
		case errors.Is(rerr, errNoCopy) && (os.IsNotExist(err) || errors.Is(err, errBlank)):
			return nil, ErrNoConfig
		default:
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	c.fillIn()
	// Written down the first time it is asked for, so that the backups already
	// stored — under the computer's name, as restic does by itself — stay this
	// PC's if the computer is renamed later.
	if c.PC == "" {
		c.PC = ThisPC()
		migrated = migrated || c.PC != ""
	}
	if c.nameStorage() {
		migrated = true
	}
	if migrated && !(unsaved.p == p && time.Since(unsaved.at) < time.Minute) {
		// Write the upgraded file immediately. Leaving it un-migrated means
		// every start pays the conversion and, worse, a later write in the new
		// format would look like corruption to an older build.
		//
		// Where it cannot be written — read-only, held open by something, a
		// full disk — what was read is still good, and backups go on by it. A
		// change is what has to be written, and that says why it was not.
		if err := c.save(); err != nil {
			unsaved.p, unsaved.at = p, time.Now()
			log.Printf("config: the updated settings could not be saved, so they are updated again whenever they are read: %v", err)
		}
	}
	return c, nil
}

// unsaved is which upgraded file last could not be written, and when. Every
// screen reads the settings, and each try waits for the file to be let go of,
// so there is one a minute. It is mu's.
var unsaved struct {
	p  string
	at time.Time
}

// fillIn gives settings written by an older Spareshelf what they lack.
func (c *Config) fillIn() {
	// A config written before settings existed has none, and gets them all.
	// One that has them keeps every other value even if connections reads 0;
	// replacing the whole block there reset the schedule pause, the
	// maintenance key and the monitor URL along with it.
	if c.Settings == (Settings{}) {
		c.Settings = DefaultSettings()
	} else if c.Settings.Connections == 0 {
		c.Settings.Connections = DefaultSettings().Connections
	}
	// Added after the first configs were written; 0 would mean "restic's
	// default of 2" rather than "unset", so fill it in explicitly.
	if c.Settings.ReadConcurrency == 0 {
		c.Settings.ReadConcurrency = DefaultSettings().ReadConcurrency
	}
	// Whose settings they are has been in them since version 3. Where it is
	// not, a Spareshelf from before that has saved them since: it drops what it
	// does not know, and whatever a folder's importance was set to there made
	// no difference to what was kept.
	if c.PC == "" {
		keepWhatWasKept(c)
	}
	if c.Keys != nil {
		c.Keys.tellApart()
		c.Keys.dropEmpty()
	}
}

// Save writes atomically. A half-written config that loses a repository URL is
// a confusing way to lose access to a backup.
//
// A Save of a configuration loaded earlier writes back everything in it,
// including what has changed in the file since; changing a configuration that
// already exists belongs in Update.
func (c *Config) Save() error {
	mu.Lock()
	defer mu.Unlock()
	return c.save()
}

func (c *Config) save() error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(p), ".config-*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := keepPrevious(p); err != nil {
		return err
	}
	if err := replaceFile(tmpName, p); err != nil {
		return err
	}
	recovered.Lock()
	recovered.wrote = data
	recovered.Unlock()
	return nil
}

// PreviousSuffix names the copy of the configuration as it was before its
// last write.
const PreviousSuffix = ".previous"

// keepOriginal keeps the file as it was before an update changed its format,
// under that format's version. The copy that save keeps is overwritten by the
// next change, and this is what someone needs who goes back to the Spareshelf
// they had, or wonders what the update did.
func keepOriginal(p string, data []byte) {
	var was struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &was) != nil || was.Version >= currentVersion {
		return
	}
	name := fmt.Sprintf("%s.version-%d", p, was.Version)
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return // the first one is there already, and is the one to keep
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err != nil || cerr != nil {
		_ = os.Remove(name)
	}
}

// keepPrevious copies the configuration about to be replaced beside it, if
// it can be read: an unreadable one is no use to fall back on, and would
// overwrite a copy that is. Its error is that a newer Spareshelf has saved
// there meanwhile, and that one stays.
func keepPrevious(p string) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	if _, _, err := loadOrMigrate(data, "restic"); err != nil {
		if newer, ok := errors.AsType[*NewerError](err); ok {
			return newer
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".config-prev-*")
	if err != nil {
		return nil
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil
	}
	if tmp.Close() != nil {
		return nil
	}
	_ = replaceFile(name, p+PreviousSuffix)
	return nil
}

// recovered is what to tell the user about a configuration that could not be
// read this run, or "", and what this program last put in the file itself.
var recovered struct {
	sync.Mutex
	note  string
	wrote []byte
}

// Recovered says that the configuration file could not be read and an older
// copy is in use, or "" when nothing like that happened this run.
func Recovered() string {
	recovered.Lock()
	defer recovered.Unlock()
	return recovered.note
}

// mended takes the note back once data, just read from the file, is not what
// this program put there: whoever wrote it corrected the slip, and what they
// wrote is in use again rather than the older copy.
func mended(data []byte) {
	recovered.Lock()
	defer recovered.Unlock()
	if recovered.note != "" && !bytes.Equal(data, recovered.wrote) {
		recovered.note = ""
	}
}

// errNoCopy is a configuration with no older copy to fall back on.
var errNoCopy = errors.New("there is no older copy of the settings")

// recoverFrom loads the copy kept before the last write, after p failed to
// load with why. What is at p is moved aside first, so the next save cannot
// destroy whatever is left in it.
func recoverFrom(p string, why error) (*Config, error) {
	data, err := os.ReadFile(p + PreviousSuffix)
	if os.IsNotExist(err) {
		return nil, errNoCopy
	}
	if err != nil {
		return nil, err
	}
	c, _, err := loadOrMigrate(data, "restic")
	if newer, ok := errors.AsType[*NewerError](err); ok {
		return nil, newer // it is there, and a new start would soon be saved over it
	}
	if err != nil {
		return nil, errNoCopy
	}
	at := "from before its last change"
	if info, err := os.Stat(p + PreviousSuffix); err == nil {
		at = "from " + info.ModTime().Format("2 Jan 15:04")
	}
	what := "could not be read (" + why.Error() + ")"
	var also string
	if os.IsNotExist(why) {
		// Deleting it is also how someone starts again on purpose.
		what = "was gone"
		also = "To start again from nothing instead, quit Spareshelf and delete " + p + PreviousSuffix + " as well."
		err = os.WriteFile(p, data, 0o600)
	} else {
		// Two slips within a second are two files to keep.
		aside := Unused(p+".unreadable-"+time.Now().Format("20060102-150405"), func(s string) bool {
			_, err := os.Lstat(s)
			return !os.IsNotExist(err)
		})
		also = "The unreadable file is kept as " + aside + "."
		if err := os.Rename(p, aside); err != nil {
			return nil, err
		}
		if err = os.WriteFile(p, data, 0o600); err != nil {
			_ = os.Rename(aside, p)
		}
	}
	if err != nil {
		return nil, err
	}
	recovered.Lock()
	recovered.note = fmt.Sprintf("Spareshelf’s settings file %s, so it is using the copy %s. "+
		"Check your folders, keys and settings for anything changed since. %s", what, at, also)
	recovered.wrote = data
	recovered.Unlock()
	return c, nil
}

// replaceFile renames tmp over p, trying again for a moment if that fails: on
// Windows another process reading the configuration — the command line, a
// virus scanner — makes the rename fail, as access denied or as a sharing
// violation, until it lets go. Any other failure only costs the wait.
func replaceFile(tmp, p string) error {
	var err error
	for i := 0; i < 20; i++ {
		if err = os.Rename(tmp, p); err == nil {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return err
}

// Backupable reports whether this source can be backed up right now, and
// BackupBlocker says why not.
//
// Archived is the case that matters and the one that was missing. Archiving
// deletes the local files on purpose, but the source keeps its paths — a
// restore needs to know where to put things back. The scheduler only skipped
// sources with no paths, so an archived source stayed due forever: every run
// failed with "all source directories/files do not exist", the failure set a
// retry, and the retry failed the same way. A backup tool reporting a
// permanent error about a folder the user deliberately moved off the disk is
// telling them something is broken when nothing is.
func (s Source) Backupable() bool {
	ok, _ := s.backupState()
	return ok
}

// BackupBlocker is the reason a backup cannot run, or "" when it can.
func (s Source) BackupBlocker() string {
	_, why := s.backupState()
	return why
}

func (s Source) backupState() (bool, string) {
	switch {
	case !s.Enabled:
		return false, "it is paused"
	case s.Archived:
		return false, "it is archived, so its files are not on this disk — " +
			"restore it first if you want to back it up again"
	case len(s.Paths) == 0:
		return false, "it has no folder set"
	}
	return true, ""
}

// Parse reads a configuration from data, as Load reads config.json: an older
// shape is upgraded, and missing settings get their defaults. It is how the
// copy of the settings on a key stick is read when a new PC is set up from it.
//
// PC stays as it was written, empty if it was not: the settings are another
// PC's, and this one's name in them would be a guess.
func Parse(data []byte) (*Config, error) {
	c, _, err := loadOrMigrate(data, "restic")
	if err != nil {
		return nil, err
	}
	c.fillIn()
	return c, nil
}
