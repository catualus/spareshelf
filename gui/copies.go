package main

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/vault"
)

// How many copies there are of every folder, and where.
//
// The rule that governments and backup companies agree on is three copies of whatever cannot
// be replaced, the one in use among them, on two devices, and one of them somewhere else. So
// Home counts them. One counts while it is there, with every path of the folder, and no older
// than the folder's schedule wants it, and two on one device are one: what happens to the
// first happens to the second. Files that a backup could not read are told of in Folders, and
// don't stop it from counting. Neither does its age while there is nothing newer to be had, as
// the folder is not on this PC, nor for report.Drawer that of one on a drive that is not
// plugged in, as long as another is good.

// CopiesRow is folders of which there are the same copies.
type CopiesRow struct {
	Folders []CopiedFolder `json:"folders"`
	// Archived folders are in storage and no longer on this PC. Bulk ones can be had again
	// some other way.
	Archived bool `json:"archived,omitempty"`
	Bulk     bool `json:"bulk,omitempty"`
	// Missing folders are not on this PC either, and nobody freed their space: the drive they
	// are on is somewhere else, or they were deleted. See report.Protection.
	Missing string `json:"missing,omitempty"`
	// Count is how many copies there are, the folder itself among them, and Away whether one
	// of them is somewhere else than this PC is. Once and OnceAway are the same for when the
	// folders are here and every backup that they are to have has been made.
	Count    int  `json:"count"`
	Away     bool `json:"away"`
	Once     int  `json:"once"`
	OnceAway bool `json:"onceAway"`
	// In is the storage with one of them in it, and Out whatever else the folders go to.
	In  []CopyIn  `json:"in"`
	Out []CopyOut `json:"out"`
	// More is storage that they don't go to, in which there would be one copy more of each.
	More []CopyIn `json:"more"`
}

// CopiedFolder is one of them. Bytes is how big it was when it was last backed up, 0 before
// that. Category is the name of the one that decides where it goes, along with everything else
// in it, and is empty where that was chosen for the folder alone.
type CopiedFolder struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Bytes    int64  `json:"bytes"`
	Category string `json:"category,omitempty"`
}

// CopyIn is storage that has a copy of something, or could have one.
type CopyIn struct {
	Repo   string `json:"repo"`
	LentBy string `json:"lentBy,omitempty"`
	Away   bool   `json:"away"`
}

// CopyOut is storage that something goes to without there being one copy more for it. Why is
// "here" where the folder itself is on the same disk or computer, and "with" where With is,
// which counts already: no backup changes that. "gone" is where backups of the folder were, or
// its archive, and none is any more. "damaged" is where damage was found, and nobody knows
// whose files that is. "none" is where no backup has been made yet, "unread" where nobody
// knows, see report.Copy, "late" where the last one is too old, and "part" where one of the
// folder's paths was not there for it.
type CopyOut struct {
	Repo string `json:"repo"`
	Why  string `json:"why"`
	With string `json:"with,omitempty"`
}

// copies counts them, and puts the folders together that have the same. A folder that is
// switched off is nobody's concern here.
func copies(cfg *config.Config, protection []report.Protection) []CopiesRow {
	on, rows := devicesOf(cfg), []CopiesRow{}
	follows := map[string]string{} // the category's name, by the ID of a folder that goes along with it
	for _, s := range cfg.Sources {
		if c, ok := cfg.Category(s.Category); ok && s.Repo == "" {
			follows[s.ID] = c.Name
		}
	}
	for _, p := range protection {
		src, ok := cfg.Source(p.SourceID)
		if !ok || !src.Enabled && !src.Archived {
			continue
		}
		row := copiesOf(cfg, on, src, p)
		if row.Archived && row.Count == 0 && len(row.Out) == 0 {
			continue // from before Spareshelf wrote down what a folder was archived to
		}
		row.Folders = []CopiedFolder{{ID: src.ID, Name: src.Name, Bytes: p.BytesTotal, Category: follows[src.ID]}}
		same := func(r CopiesRow) bool {
			return r.Archived == row.Archived && r.Bulk == row.Bulk && r.Missing == row.Missing && slices.Equal(r.In, row.In) &&
				slices.Equal(r.Out, row.Out) && slices.Equal(r.More, row.More)
		}
		if i := slices.IndexFunc(rows, same); i >= 0 {
			rows[i].Folders = append(rows[i].Folders, row.Folders...)
		} else {
			rows = append(rows, row)
		}
	}
	// What cannot be replaced comes first, and of that what has the fewest copies.
	slices.SortStableFunc(rows, func(a, b CopiesRow) int {
		return cmp.Or(btoi(a.Bulk)-btoi(b.Bulk), a.Count-b.Count, btoi(a.Away)-btoi(b.Away), len(b.Folders)-len(a.Folders))
	})
	return rows
}

// copiesOf is what there is of one folder.
func copiesOf(cfg *config.Config, on devices, src config.Source, p report.Protection) CopiesRow {
	row := CopiesRow{Archived: src.Archived, Bulk: src.Priority == config.PriorityBulk, Missing: p.Missing,
		In: []CopyIn{}, Out: []CopyOut{}, More: []CopyIn{}}
	in := func(name string) CopyIn {
		r, _ := cfg.Repo(name)
		return CopyIn{Repo: name, LentBy: r.LentBy, Away: on.away(r)}
	}
	beside := func(some []CopyIn, name string) int {
		return slices.IndexFunc(some, func(o CopyIn) bool { return on.same(o.Repo, name) })
	}
	isAway := func(c CopyIn) bool { return c.Away }
	late := func(c report.Copy) bool { return c.Overdue && p.Missing != report.AllMissing }
	counts := func(c report.Copy) bool {
		switch {
		case on.damaged[c.Repo], on.lost[history.Place{Source: src.ID, Repo: c.Repo}], on.torn[history.Place{Source: src.ID, Repo: c.Repo}]:
			return false
		case src.Archived: // it is on no disk of this PC, and its archive does not grow old
			return true
		}
		return !c.LastGood.IsZero() && !c.NeverRun && !late(c) && len(c.Good.Missing) == 0 && !on.holds(c.Repo, src.Paths)
	}

	var rest []report.Copy
	for _, c := range p.Copies {
		switch _, ok := cfg.Repo(c.Repo); {
		case !ok || c.Gone || src.Archived && src.ArchiveIn(c.Repo) == "":
			// There is nothing of it there, and nothing is to be expected.
		case beside(row.In, c.Repo) < 0 && counts(c):
			row.In = append(row.In, in(c.Repo))
		default:
			rest = append(rest, c)
		}
	}
	once := slices.Clone(row.In)
	for _, c := range rest {
		out := CopyOut{Repo: c.Repo, Why: "part"}
		if i := beside(row.In, c.Repo); on.lost[history.Place{Source: src.ID, Repo: c.Repo}] {
			out.Why = "gone"
		} else if src.Archived && !on.damaged[c.Repo] && on.torn[history.Place{Source: src.ID, Repo: c.Repo}] {
			out.Why = "part" // for good: nothing more is backed up of it
		} else if !src.Archived && on.holds(c.Repo, src.Paths) {
			out.Why = "here"
		} else if i >= 0 {
			out.Why, out.With = "with", row.In[i].Repo
		} else {
			switch {
			case on.damaged[c.Repo]:
				out.Why = "damaged"
			case c.Unread:
				out.Why = "unread"
			case c.Vanished && c.LastGood.IsZero():
				out.Why = "gone"
			case c.NeverRun || c.LastGood.IsZero():
				out.Why = "none"
			case late(c):
				out.Why = "late"
			}
			if beside(once, c.Repo) < 0 {
				once = append(once, in(c.Repo))
			}
		}
		row.Out = append(row.Out, out)
	}
	for _, r := range cfg.Repos {
		if !src.Archived && !r.External && r.TakenBack == nil && !r.Stopped && !on.damaged[r.Name] && !src.GoesTo(r.Name) &&
			beside(once, r.Name) < 0 && !on.holds(r.Name, src.Paths) {
			row.More = append(row.More, in(r.Name))
		}
	}

	row.Count, row.Away = len(row.In), slices.ContainsFunc(row.In, isAway)
	row.Once, row.OnceAway = len(once), slices.ContainsFunc(once, isAway)
	if !src.Archived {
		row.Count, row.Once = row.Count+btoi(p.Missing == ""), row.Once+1
	}
	return row
}

// Target is storage to back up to, for the questions about where folders go.
type Target struct {
	Repo   string `json:"repo"`
	Where  string `json:"where"`
	LentBy string `json:"lentBy,omitempty"`
	Away   bool   `json:"away"`
	// With is the others that are on the same device, so that a fault there takes them all.
	With []string `json:"with"`
	// Absent is the drive it is on, "the drive BACKUP", while that is not plugged in,
	// Damaged is storage that damage was found in, and Stopped that LentBy lets nothing
	// more into it.
	Absent  string `json:"absent,omitempty"`
	Damaged bool   `json:"damaged,omitempty"`
	Stopped bool   `json:"stopped,omitempty"`
}

// targets is every one of them, in the order they were added.
func targets(cfg *config.Config, on devices) []Target {
	out := []Target{}
	for _, r := range cfg.Repos {
		if r.External || r.TakenBack != nil {
			continue
		}
		t := Target{Repo: r.Name, Where: storage.Place(r), LentBy: r.LentBy, Away: on.away(r), With: []string{},
			Absent: on.absent[r.Name], Damaged: on.damaged[r.Name], Stopped: r.Stopped}
		for _, o := range cfg.Repos {
			if o.Name != r.Name && !o.External && o.TakenBack == nil && on.same(o.Name, r.Name) {
				t.With = append(t.With, o.Name)
			}
		}
		out = append(out, t)
	}
	return out
}

// devices is what each storage is on, worked out once for all of it.
type devices struct {
	on      map[string]string  // by the storage's name: see deviceOf
	letter  map[string]string  // the drive that it is on today, "E:", while that is plugged in
	absent  map[string]string  // the drive that is missing, "the drive BACKUP", while it is not
	damaged map[string]bool    // whether damage was found there: see unsound
	one     map[[2]string]bool // what sameDisk said about two drives
	leads   map[string]string  // what sharedAs said about a drive
	far     map[string]bool    // what away said about a storage

	lost map[history.Place]bool // the archives that are gone from it, with nothing in their place
	torn map[history.Place]bool // where the backup that counts has not all of the folder; see torn
}

// torn reports whether the backup that a folder would come back from in a storage is known to
// lack something: what could not be read there was taken out of it, or its archive was deleted
// and an older one is left.
func torn(cfg *config.Config, src config.Source, repoName string) bool {
	g := files.folder(repoName, src.ID)
	if g == nil {
		return false
	}
	if src.Archived {
		return src.ArchiveDropped(repoName) || copyIn(cfg, src.In(repoName), g).Partly
	}
	i := slices.IndexFunc(g.Snaps, func(s groupSnap) bool { return !s.Empty && !s.merged() })
	return i >= 0 && g.Snaps[i].Partly
}

// sameDisk is whether two drives are on one disk, sharedAs the folder on another computer that
// a letter stands for, and driveToday the drive that storage is on, or the one that is
// missing. Storage that is on none has neither. All are replaceable in tests, which run on one
// disk.
var (
	sameDisk   = vault.SameDisk
	sharedAs   = storage.SharedAs
	driveToday = func(r config.Repo) (letter, absent string) {
		at, err := storage.Find(r)
		if gone, ok := errors.AsType[*storage.AbsentError](err); ok {
			return "", gone.Drive
		}
		r.URL = at
		if drive := filepath.VolumeName(r.Folder()); len(drive) == 2 {
			return strings.ToUpper(drive), ""
		}
		return "", ""
	}
)

func devicesOf(cfg *config.Config) devices {
	d := devices{on: map[string]string{}, letter: map[string]string{}, absent: map[string]string{}, lost: map[history.Place]bool{}, torn: map[history.Place]bool{},
		damaged: unsound(cfg), one: map[[2]string]bool{}, leads: map[string]string{}, far: map[string]bool{}}
	for _, l := range lostArchives(cfg) {
		for _, f := range l.From {
			d.lost[history.Place{Source: l.ID, Repo: f.Repo}] = f.When == ""
		}
	}
	for _, s := range cfg.Sources {
		src := cfg.Resolve(s)
		for _, name := range src.Storages() {
			if torn(cfg, src, name) {
				d.torn[history.Place{Source: src.ID, Repo: name}] = true
			}
		}
	}
	for _, r := range cfg.Repos {
		d.on[r.Name] = deviceOf(r)
		d.letter[r.Name], d.absent[r.Name] = driveToday(r)
		if server := d.server(d.letter[r.Name]); server != "" {
			d.on[r.Name], d.letter[r.Name] = server, ""
		}
	}
	return d
}

// server is the computer that a path is on, or a drive that stands for a folder there, in
// small letters, and "" for one of this PC's own.
func (d devices) server(path string) string {
	drive := strings.ToUpper(filepath.VolumeName(filepath.FromSlash(path)))
	if len(drive) == 2 {
		to, asked := d.leads[drive]
		if !asked {
			to = sharedAs(drive)
			d.leads[drive] = to
		}
		drive = to
	}
	share, ok := strings.CutPrefix(drive, `\\`)
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(share, `\`)
	return strings.ToLower(name)
}

// placed is what a path is on, as far as that can break or be taken away in one go: the
// computer that shares the folder, "nas", or else the drive, "E:".
func placed(path string) string {
	return cmp.Or(devices{leads: map[string]string{}}.server(path), strings.ToUpper(filepath.VolumeName(filepath.FromSlash(path))))
}

// kindOf is what placed is, for a sentence.
func kindOf(path string) string {
	if at := placed(path); len(at) == 2 && at[1] == ':' {
		return "drive"
	}
	return "computer"
}

// same reports whether two storages are on one device.
func (d devices) same(a, b string) bool {
	return d.on[a] == d.on[b] || d.letter[a] != "" && d.letter[b] != "" && d.oneDisk(d.letter[a], d.letter[b])
}

// holds reports whether any of a folder's paths is on the device that a storage is on.
func (d devices) holds(repo string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		if server := d.server(p); server != "" {
			return server == d.on[repo]
		}
		drive := filepath.VolumeName(filepath.FromSlash(p))
		return drive != "" && d.letter[repo] != "" && d.oneDisk(strings.ToUpper(drive), d.letter[repo])
	})
}

func (d devices) oneDisk(a, b string) bool {
	pair := [2]string{min(a, b), max(a, b)}
	one, asked := d.one[pair]
	if !asked {
		one = sameDisk(a, b)
		d.one[pair] = one
	}
	return one
}

// away is what storage.Away says, asked once for all the folders: it can take a run of ssh to
// find out what a nickname stands for.
func (d devices) away(r config.Repo) bool {
	far, asked := d.far[r.Name]
	if !asked {
		far = storage.Away(r)
		d.far[r.Name] = far
	}
	return far
}

// SetStorageKept writes down whether storage is at home, with this PC, or somewhere else.
func (a *App) SetStorageKept(name, where string) string {
	err := a.updateCfg(func(cfg *config.Config) error {
		if where != config.KeptHome && where != config.KeptAway {
			return fmt.Errorf("%q is no place to keep storage", where)
		}
		i := slices.IndexFunc(cfg.Repos, func(r config.Repo) bool { return r.Name == name })
		if i < 0 {
			return storageGone(name)
		}
		cfg.Repos[i].Kept = where
		return nil
	})
	if err != nil {
		return err.Error()
	}
	a.reroute() // the limit for uploads counts for one that is away
	return ""
}
