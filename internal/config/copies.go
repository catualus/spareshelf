package config

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// A folder can go to several storages. Each of them gets a backup of its own then, made
// from the folder itself and opened with that storage's password. None is made from
// another: whatever goes wrong in one would be carried over, and all of them would have to
// be there at once. So one that cannot be reached holds up nothing but itself.

// Storages is every storage that a source goes to, once it is resolved, the first one
// first. On a PC without any there are none.
func (s Source) Storages() []string {
	if s.Repo == "" {
		return nil
	}
	return append([]string{s.Repo}, s.Also...)
}

// GoesTo reports whether a source goes to repo, once it is resolved.
func (s Source) GoesTo(repo string) bool { return slices.Contains(s.Storages(), repo) }

// ArchiveIn is the backup in repo that a resolved source was archived to, or "" where
// there is none.
func (s Source) ArchiveIn(repo string) string {
	if repo == s.Repo {
		return s.ArchiveSnapshot
	}
	return s.ArchivedAlso[repo]
}

// ArchivedIn is every storage that a resolved source can be brought back from.
func (s Source) ArchivedIn() []string {
	return slices.DeleteFunc(s.Storages(), func(repo string) bool { return s.ArchiveIn(repo) == "" })
}

// In is a resolved source as it is for one of the storages it goes to, and as it would be
// if it went to no other.
func (s Source) In(repo string) Source {
	s.ArchiveSnapshot = s.ArchiveIn(repo)
	s.Repo, s.Also, s.ArchivedAlso = repo, nil, nil
	return s
}

// besides is the storage in also that something can go to as well as to first, each once. A
// name that no storage has can only be a slip of whoever wrote it there by hand. Nothing can
// go to it, and every page says where a folder does go.
func (c *Config) besides(first string, also []string) []string {
	var out []string
	for _, name := range also {
		if r, ok := c.Repo(name); ok && !r.External && name != first && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// Each is a resolved source once for each storage that it goes to. Whatever is asked about
// a folder with one backup is asked about each of these: whether it is due, how it went,
// what is in its way. They have the folder's ID, all of them, and Repo tells one from
// another, as it does in the history. There is always one, without a Repo where there is
// no storage.
//
// It takes one that is resolved already, as all of these do. Resolved a second time, a
// folder that is backed up only when asked for goes by its category's schedule.
func (s Source) Each() []Source {
	out := []Source{s.In(s.Repo)}
	for _, repo := range s.Also {
		out = append(out, s.In(repo))
	}
	return out
}

// ArchivedOnlyIn is the sources that were archived to repo and nowhere else, so that what
// is there is all there is of them.
func (c *Config) ArchivedOnlyIn(repo string) []Source {
	var out []Source
	for _, s := range c.Sources {
		if rs := c.Resolve(s); rs.Archived && rs.GoesTo(repo) && len(but(repo, rs.ArchivedIn())) == 0 {
			out = append(out, rs)
		}
	}
	return out
}

// ArchivedTo is the backup in one storage that a source was archived to.
type ArchivedTo struct{ Repo, Snapshot string }

// SetArchived marks a source as archived to these, the first one first, and given none, as
// not archived any more.
//
// It is to be looked for in them and in nothing else. An archive can take hours, and what
// its folder was sent to meanwhile has nothing of it. So where it went is written down on
// the folder itself then, as SendCategory does it.
func (c *Config) SetArchived(id string, to ...ArchivedTo) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	s := &c.Sources[i]
	s.Archived, s.ArchivedAt, s.ArchiveSnapshot, s.ArchivedAlso, s.ArchiveGone, s.ArchiveGoing = false, time.Time{}, "", nil, nil, nil
	if len(to) == 0 {
		return nil
	}
	var names []string
	for _, in := range to {
		names = append(names, in.Repo)
	}
	if !slices.Equal(names, c.Resolve(*s).Storages()) {
		s.Repo, s.Also = written(names)
	}
	s.Archived, s.ArchivedAt, s.ArchiveSnapshot = true, time.Now(), to[0].Snapshot
	for _, in := range to[1:] {
		s.archivedAlso(in)
	}
	return nil
}

// RestBack is one backup of what was archived of a folder later, and put back on this disk.
type RestBack struct {
	ID    string `json:"id"`
	Files int64  `json:"files"`
	Bytes int64  `json:"bytes"`
	// From is when the folder had been archived, and To when it was brought back. What other
	// storage has of the same was stored in between. Without Files it says nothing about that.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// SetRestored marks a source as not archived any more, now that it was brought back, and rest
// with it that had been archived later.
func (c *Config) SetRestored(id string, rest []RestBack) error {
	if err := c.SetArchived(id); err != nil {
		return err
	}
	return c.SetRestBack(id, rest)
}

// SetRestBack notes that rest was put back, which had been archived of a source later.
func (c *Config) SetRestBack(id string, rest []RestBack) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	s := &c.Sources[i]
	for _, r := range rest {
		s.RestBack = append(slices.DeleteFunc(s.RestBack, func(o RestBack) bool { return o.ID == r.ID }), r)
	}
	return nil
}

// IsBack reports whether a backup of what was archived later has been put back on this disk: that
// one, one that something was taken out of since, or the same in other storage. That one is only
// known by when it was made and how much is in it.
func (s Source) IsBack(id, original string, at time.Time, files, bytes int64) bool {
	return slices.ContainsFunc(s.RestBack, func(r RestBack) bool {
		return r.ID == id || r.ID == original ||
			r.Files > 0 && r.Files == files && r.Bytes == bytes && at.After(r.From) && at.Before(r.To)
	})
}

// LoseArchive has an archived source looked for in repo no more, now that nothing of it is
// left there. One that is in no other storage either is not archived: it is nowhere.
//
// What was stored where the source does not go says nothing about its archive. Deleting old
// backups in the storage it was in before had taken the mark off a folder that was archived
// to another since, and with it the way to bring it back.
func (c *Config) LoseArchive(id, repo string) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return nil // taken off the list meanwhile
	}
	s := &c.Sources[i]
	rs := c.Resolve(*s)
	if !s.Archived || !rs.GoesTo(repo) {
		return nil
	}
	if len(but(repo, rs.ArchivedIn())) == 0 {
		return c.SetArchived(id)
	}
	if repo == rs.Repo {
		s.ArchiveSnapshot = ""
	}
	delete(s.ArchivedAlso, repo)
	s.ArchiveGone = but(repo, s.ArchiveGone)
	delete(s.ArchiveGoing, repo)
	return nil
}

// DropArchive writes down that the archive of a source was deleted from repo on purpose, where an
// older backup of it stayed. That storage stays on record also where another has the archive
// still: that one can lose it, or somebody can delete it there as well.
func (c *Config) DropArchive(id, repo string) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 || !c.Sources[i].Archived {
		return nil
	}
	delete(c.Sources[i].ArchiveGoing, repo)
	if !c.Sources[i].ArchiveDropped(repo) {
		c.Sources[i].ArchiveGone = append(c.Sources[i].ArchiveGone, repo)
	}
	return nil
}

// ArchiveGoes writes down that the archive of a source is about to be deleted from repo on purpose,
// and with false that it is still there after all.
func (c *Config) ArchiveGoes(id, repo string, going bool) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	s := &c.Sources[i]
	delete(s.ArchiveGoing, repo)
	if as := c.Resolve(*s).ArchiveIn(repo); going && s.Archived && as != "" {
		if s.ArchiveGoing == nil {
			s.ArchiveGoing = map[string]string{}
		}
		s.ArchiveGoing[repo] = as
	}
	return nil
}

// ArchiveLeaves reports whether somebody was having the archive deleted from repo that a resolved
// source has there by the settings, and nobody has looked since what is left. If it is not there
// any more, it is not lost.
func (s Source) ArchiveLeaves(repo string) bool {
	as := s.ArchiveGoing[repo]
	return as != "" && as == s.ArchiveIn(repo)
}

// ArchiveDropped reports whether that was done.
func (s Source) ArchiveDropped(repo string) bool { return slices.Contains(s.ArchiveGone, repo) }

// ArchiveKept is ArchivedIn without the storage that the archive was deleted from on purpose, or
// is being deleted from, as long as there is any other.
func (s Source) ArchiveKept() []string {
	all := s.ArchivedIn()
	kept := slices.DeleteFunc(slices.Clone(all), func(repo string) bool { return s.ArchiveDropped(repo) || s.ArchiveLeaves(repo) })
	if len(kept) == 0 {
		return all
	}
	return kept
}

// RenameArchive has an archived source brought back from now, where its archive in repo was
// called was. Taking something out of a backup makes another of it, which knows the name of the
// one before it and of none before that.
func (c *Config) RenameArchive(id, repo, was, now string) {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 || was == "" || now == "" {
		return
	}
	s := &c.Sources[i]
	switch rs := c.Resolve(*s); {
	case !s.Archived:
	case repo == rs.Repo && s.ArchiveSnapshot == was:
		s.ArchiveSnapshot = now
	case s.ArchivedAlso[repo] == was:
		s.ArchivedAlso[repo] = now
	}
}

// archivedAlso adds a storage besides the first that a source was archived to.
func (s *Source) archivedAlso(in ArchivedTo) {
	if s.ArchivedAlso == nil {
		s.ArchivedAlso = map[string]string{}
	}
	s.ArchivedAlso[in.Repo] = in.Snapshot
}

// but is names without repo, in a list of its own.
func but(repo string, names []string) []string {
	var out []string
	for _, name := range names {
		if name != repo {
			out = append(out, name)
		}
	}
	return out
}

// written is storage as it is written down: the first, and any others.
func written(names []string) (first string, also []string) {
	if len(names) > 1 {
		also = slices.Clone(names[1:])
	}
	return names[0], also
}

// ErrNoChoice is what is said to somebody who sends folders nowhere.
var ErrNoChoice = errors.New("Choose at least one storage.")

// SendCategory has a category's folders go to repos, from their next backup on. What is
// stored already stays where it is, and so does an archived folder: that is written down
// on the folder itself, since it is still to be looked for there.
func (c *Config) SendCategory(id string, repos []string) error {
	i := slices.IndexFunc(c.Categories, func(cat Category) bool { return cat.ID == id })
	switch {
	case i < 0:
		return ErrNoCategory
	case len(repos) == 0:
		return ErrNoChoice
	}
	for j := range c.Sources {
		if s := &c.Sources[j]; s.Category == id && s.Archived {
			s.Repo, s.Also = c.stays(*s)
		}
	}
	cat := &c.Categories[i]
	cat.Repo, cat.Also = written(firstOf(cat.Repo, repos))
	return nil
}

// SendSource has one folder go to repos whatever its category does, or, given none, go
// wherever its category goes. An archived one cannot be sent anywhere: there is nothing of
// it here.
func (c *Config) SendSource(id string, repos []string) error {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	s := &c.Sources[i]
	switch {
	case s.Archived:
		return fmt.Errorf("%s is archived, so there is nothing of it here to back up. Bring it back first.", s.Name)
	case len(repos) == 0:
		s.Repo, s.Also = "", nil
	default:
		s.Repo, s.Also = written(firstOf(c.Resolve(*s).Repo, repos))
	}
	return nil
}

// Usual reports whether repos is where a source would go by its category, so that it need
// not have any of its own. Storage that was taken back is in nobody's choice, and makes no
// difference.
func (c *Config) Usual(id string, repos []string) bool {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return false
	}
	s := c.Sources[i]
	if _, ok := c.Category(s.Category); !ok {
		return false
	}
	s.Repo, s.Also = "", nil
	usual := c.Usable(c.Resolve(s).Storages())
	slices.Sort(usual)
	return slices.Equal(usual, slices.Compact(slices.Sorted(slices.Values(repos))))
}

// Usable is names without the storage that its owner has taken back. It stays in the settings
// until somebody removes it, and nothing can go there any more.
func (c *Config) Usable(names []string) []string {
	var out []string
	for _, name := range names {
		if r, _ := c.Repo(name); r.TakenBack == nil {
			out = append(out, name)
		}
	}
	return out
}

// stays is where a source goes now, to be written down on the source itself.
func (c *Config) stays(s Source) (first string, also []string) {
	rs := c.Resolve(s)
	return rs.Repo, rs.Also
}

// firstOf is repos with the one that was the first before still in front. It is the one
// that a Spareshelf goes on with that knows of no more.
func firstOf(was string, repos []string) []string {
	if !slices.Contains(repos, was) {
		return repos
	}
	return append([]string{was}, but(was, repos)...)
}

// Leave has whatever goes to repo, and to other storage as well, go on to the others
// alone. What goes nowhere else stays as it is, for somebody to decide about, and so does
// an archived source that is in none of the others.
//
// Storage that was taken back is no other one. What went on to that alone was backed up
// nowhere from then on, and nobody had been told.
func (c *Config) Leave(repo string) {
	for i := range c.Sources {
		s := &c.Sources[i]
		rs := c.Resolve(*s)
		switch {
		case !rs.GoesTo(repo):
		case s.Archived:
			// Which of its archives is the first goes by where it goes, so that is written
			// down here before its category changes below.
			in := but(repo, rs.ArchivedIn())
			if len(in) == 0 {
				in = []string{repo}
			}
			s.Repo, s.Also = written(in)
			if !slices.Contains(in, repo) {
				s.ArchiveGone = but(repo, s.ArchiveGone)
				delete(s.ArchiveGoing, repo)
			}
			s.ArchiveSnapshot, s.ArchivedAlso = rs.ArchiveIn(s.Repo), nil
			for _, name := range s.Also {
				s.archivedAlso(ArchivedTo{name, rs.ArchiveIn(name)})
			}
		case s.Repo != "":
			if left := c.Usable(but(repo, rs.Storages())); len(left) > 0 {
				s.Repo, s.Also = written(left)
			}
		}
	}
	for i := range c.Categories {
		cat := &c.Categories[i]
		all := append([]string{cat.Repo}, c.besides(cat.Repo, cat.Also)...)
		if left := c.Usable(but(repo, all)); len(left) > 0 && slices.Contains(all, repo) {
			cat.Repo, cat.Also = written(left)
		}
	}
}
