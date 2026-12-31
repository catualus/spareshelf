package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// What a repair looks for copies of, and where it finds them: this PC first, and then the other
// storage. See repair.go for the rest of it.

// lack is one file that backups have in name, and not or not wholly in fact.
type lack struct {
	path string // as the backups call it
	size int64
	at   int64 // when it was changed, in nanoseconds
}

func (l lack) changed() time.Time { return time.Unix(0, l.at) }

// alike reports whether what a backup in other storage has at that path is the same file, as far
// as its size and date can tell.
func (l lack) alike(e restic.Entry) bool {
	return e.Type == "file" && e.Path == l.path && e.Size == l.size && l.changed().Sub(e.MTime).Abs() < 2*time.Second
}

// lostFolder is one that nobody knows any more what was in it.
type lostFolder struct {
	from []restic.Snapshot // the backups that restic named it with, which can be some of many
	at   time.Time         // when something in it last got another name, or zero
}

// lacking is what is missing from the backups in a storage.
type lacking struct {
	files map[lack][]restic.Snapshot // each with the backups that it is missing from
	// unknown are the files that nothing more is known of than their names.
	unknown map[string]bool
	folders map[string]*lostFolder
	nothing []restic.Snapshot // of which nothing can be read
	in      []restic.Snapshot // all backups that something is missing from
	others  []string          // the other PCs that some of those are of
}

func (l *lacking) none() bool { return len(l.in) == 0 }

// names is everything that is missing, each by a name of its own, to tell later whether it has
// become more.
func (l *lacking) names() []string {
	var out []string
	for f := range l.files {
		out = append(out, fmt.Sprintf("file|%s|%d|%d", f.path, f.size, f.at))
	}
	for p := range l.unknown {
		out = append(out, "name|"+p)
	}
	for p := range l.folders {
		out = append(out, "folder|"+p)
	}
	for _, s := range l.nothing {
		out = append(out, "nothing|"+s.ID)
	}
	for _, s := range l.in {
		out = append(out, "backup|"+s.ID)
	}
	slices.Sort(out)
	return out
}

// missing is what is said of it. tooLarge are those of the files that there is a copy of which
// this PC has no room for, and refused those of which it could not read or write the copy.
func (l *lacking) missing(tooLarge map[lack]bool, refused map[lack]string) *history.Missing {
	if l.none() {
		return nil
	}
	m := &history.Missing{Folders: len(l.folders), Backups: len(l.nothing), Others: l.others}
	names := maps.Clone(l.unknown)
	m.Files = len(names)
	first, noRoom, shut := "", map[string]bool{}, map[string]bool{}
	for f := range l.files {
		if tooLarge[f] {
			m.NoRoomHere++
			noRoom[f.path] = true
			continue
		}
		if why := refused[f]; why != "" {
			if m.Refused++; first == "" || f.path < first {
				first, m.RefusedWhy = f.path, why
			}
			shut[f.path] = true
			continue
		}
		m.Files++
		names[f.path] = true
	}
	m.Names, m.NoRoomNames, m.RefusedNames = firstPaths(maps.Keys(names)), firstPaths(maps.Keys(noRoom)), firstPaths(maps.Keys(shut))
	m.FolderNames = firstPaths(maps.Keys(l.folders))
	return m
}

// firstPaths is the first few of what backups have, by its place on this PC.
func firstPaths(paths func(func(string) bool)) []string {
	const most = 20
	var out []string
	for _, p := range slices.Sorted(paths) {
		if len(out) == most {
			break
		}
		out = append(out, restic.LocalPath(p))
	}
	return out
}

// longArgs is how many characters of paths one restic is asked about at once.
const longArgs = 20_000

// entriesNamed has restic say what a backup has at these paths, or with too many of them list all
// that is in it. A folder that is lost ends any listing, so it searches for the rest from then on,
// and only what is in the lost ones is left out. hurt is what went wrong with it like that. err is
// for storage that does not answer, or has no list of what is where.
func entriesNamed(ctx context.Context, repo *restic.Repo, snapshot string, paths []string, fn func(restic.Entry)) (hurt []restore.Lost, err error) {
	want, size := map[string]bool{}, 0
	for _, p := range paths {
		want[p] = true
		size += len(p) + len(` ""`)
	}
	each := func(e restic.Entry) {
		if want[e.Path] {
			delete(want, e.Path)
			fn(e)
		}
	}
	// failed is nil where only a part of the backup can't be read.
	failed := func(dir string, err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		msg := err.Error()
		if !restic.Damaged(msg) && !restic.Unsound(msg) {
			return err
		}
		if !slices.ContainsFunc(hurt, func(l restore.Lost) bool { return l.Why == msg }) {
			hurt = append(hurt, restore.Lost{Path: dir, Folder: true, Unsound: true, Why: msg})
		}
		if strings.Contains(msg, "<index/") {
			return err
		}
		return nil
	}

	var lots [][]string
	if size > 5*longArgs {
		lots = [][]string{nil}
	} else {
		long := longArgs
		for _, p := range slices.Sorted(maps.Keys(want)) {
			if long += len(p) + len(` ""`); long > longArgs {
				lots, long = append(lots, nil), len(p)
			}
			lots[len(lots)-1] = append(lots[len(lots)-1], p)
		}
	}
	for _, lot := range lots {
		if err = repo.WalkSnapshot(ctx, snapshot, each, lot...); err != nil {
			break
		}
	}
	if err == nil {
		return hurt, nil
	}
	if msg := err.Error(); ctx.Err() != nil || !restic.Damaged(msg) && !restic.Unsound(msg) {
		return hurt, failed("/", err)
	}

	if _, err := repo.FindIn(ctx, snapshot, slices.Collect(maps.Keys(want)), each); err != nil {
		if err := failed("/", err); err != nil {
			return hurt, err
		}
	}
	// The search does not say which folder is lost. That is asked for some of what it did not find.
	dirs := map[string]bool{}
	for p := range want {
		dirs[path.Dir(p)] = true
	}
	some := slices.Sorted(maps.Keys(dirs))
	for _, dir := range some[:min(len(some), mostLookedInto)] {
		if _, err := repo.ListFolder(ctx, snapshot, dir); err != nil {
			if err := failed(dir, err); err != nil {
				return hurt, err
			}
		}
	}
	return hurt, nil
}

// mostLookedInto is how many folders of a backup are looked into to say which ones are lost.
const mostLookedInto = 20

// whatLacks looks up what is missing from the backups in a storage by now.
func whatLacks(ctx context.Context, job repoJob) (*lacking, error) {
	runner.progress(ctx, func(s *JobState) { s.Phase = "looking for what is missing from the backups" })
	gaps, err := job.repo.Gaps(ctx)
	if err != nil {
		return nil, err
	}
	out := &lacking{files: map[lack][]restic.Snapshot{}, unknown: map[string]bool{}, folders: map[string]*lostFolder{}}
	if len(gaps) == 0 {
		return out, nil
	}
	snaps, err := job.repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range gaps {
		i := slices.IndexFunc(snaps, func(s restic.Snapshot) bool { return strings.HasPrefix(s.ID, g.Snapshot) })
		if i < 0 || snaps[i].Mending() {
			continue // it was deleted meanwhile, or is a part of others
		}
		snap := snaps[i]
		out.in = append(out.in, snap)
		if pc := madeBy(job.cfg, job.r.Name, snap); pc != "" && !slices.Contains(out.others, pc) {
			out.others = append(out.others, pc)
		}
		if g.Nothing {
			out.nothing = append(out.nothing, snap)
			continue
		}
		for _, f := range g.Folders {
			if out.folders[f] == nil {
				out.folders[f] = &lostFolder{}
			}
			out.folders[f].from = append(out.folders[f].from, snap)
		}
		if len(g.Files)+len(g.Folders) == 0 {
			continue
		}
		seen := map[string]bool{}
		hurt, err := entriesNamed(ctx, job.repo, snap.ID, slices.Concat(g.Files, g.Folders), func(e restic.Entry) {
			seen[e.Path] = true
			if f := out.folders[e.Path]; f != nil && e.Type == "dir" {
				if e.MTime.After(f.at) {
					f.at = e.MTime
				}
				return
			}
			if e.Type == "file" {
				l := lack{e.Path, e.Size, e.MTime.UnixNano()}
				out.files[l] = append(out.files[l], snap)
			}
		})
		if err != nil {
			return nil, err
		}
		for _, l := range hurt {
			log.Printf("repair: what is missing from backup %s: %s", snap.ShortID, l.Why)
		}
		for _, f := range g.Files {
			if !seen[f] {
				out.unknown[f] = true
			}
		}
	}
	slices.Sort(out.others)
	return out, nil
}

// mender stores what a storage lacks once more.
type mender struct {
	job  repoJob
	dir  string // on this PC, for copies on their way from one storage to the other
	left *lacking
	// unasked is the storage that could not be asked for copies, and folderIn that which has a
	// lost folder in its own backups.
	unasked, folderIn []string
	// tooLarge are the files that there is a copy of, and no room for on this PC on their way from
	// one storage to the other.
	tooLarge map[lack]bool
	// refused are those of which this PC could not read or write a copy, with why.
	refused map[lack]string
	// failed is what went wrong with the storage that is being repaired, and not with one that
	// was asked for copies.
	failed error
}

// missing is what is still missing at the end of it.
func (m *mender) missing() *history.Missing {
	out := m.left.missing(m.tooLarge, m.refused)
	if out != nil {
		out.Unasked = m.unasked
		if out.Folders > 0 {
			out.FolderIn = m.folderIn
		}
	}
	return out
}

// done reports whether there is nothing left to look for in other storage.
func (m *mender) done() bool { return len(m.left.files)+len(m.left.folders) == 0 }

// again looks up what is still missing after something has been stored.
func (m *mender) again(ctx context.Context) error {
	left, err := whatLacks(ctx, m.job)
	if err != nil {
		m.failed = err
		return err
	}
	m.left = left
	return nil
}

// store puts these files into the storage, in a backup of their own. What is in them is then
// there for every backup that wants it. at is what each is of, by where it is on this PC.
func (m *mender) store(ctx context.Context, at map[string][]lack) error {
	list := filepath.Join(m.dir, "list.txt")
	if err := os.WriteFile(list, []byte(strings.Join(slices.Sorted(maps.Keys(at)), "\n")+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(list)
	return m.put(ctx, nil, restic.BackupOptions{FilesFrom: list}, func(e restic.ErrorEvent) {
		for p, of := range at {
			if e.Item == "" || !strings.EqualFold(filepath.Clean(e.Item), p) {
				continue
			}
			for _, l := range of {
				m.refused[l] = restore.Lost{Why: e.Message}.Reason()
			}
		}
	})
}

// put has restic store something. unread is told of what it could not read.
func (m *mender) put(ctx context.Context, paths []string, how restic.BackupOptions, unread func(restic.ErrorEvent)) error {
	how.Tags, how.Force, how.NotOnline = []string{restic.MendingTag}, true, true
	how.ReadConcurrency = m.job.cfg.Settings.ReadConcurrency
	_, err := m.job.repo.Backup(ctx, paths, how, func(ev restic.Event) {
		if e, ok := ev.(restic.ErrorEvent); ok {
			log.Printf("repair: %s: %s", m.job.r.Name, e.Message)
			if unread != nil {
				unread(e)
			}
		}
	})
	if err != nil {
		m.failed = err
	}
	return err
}

// mine reports whether a backup is of this PC.
func (m *mender) mine(s restic.Snapshot) bool { return madeBy(m.job.cfg, m.job.r.Name, s) == "" }

// foldersFromHere has restic make the lists of what is in the lost folders once more, from the
// folders here. That needs a folder to be as it was: a list has every name, size and date of what
// is in it, and is another one if any of them is.
//
// Other storage can't help with that. It has divided the same files into other pieces, and its
// lists are of those.
func (m *mender) foldersFromHere(ctx context.Context) error {
	folders := map[string][]string{} // by the source that they are of
	add := func(s restic.Snapshot, paths []string) {
		_, id, _ := classifySnapshot(s.Tags)
		folders[id] = append(folders[id], paths...)
	}
	all := func(s restic.Snapshot) {
		paths := placesOf(m.job.cfg, s.Paths)
		if !slices.ContainsFunc(paths, func(p string) bool { return !isThere(p) }) {
			add(s, paths)
		}
	}
	for p, f := range m.left.folders {
		for _, s := range f.from {
			if !m.mine(s) {
				continue
			}
			// The folders above those that a backup is of are in it as well, with nothing in them
			// but the way there.
			if slices.ContainsFunc(s.Paths, func(of string) bool { return strings.HasPrefix(restic.TreePath(of), p+"/") }) {
				all(s)
				continue
			}
			here := m.job.cfg.Here(restic.LocalPath(p))
			// Where something has got another name since, or is gone, there is no need to read it all.
			if info, err := os.Lstat(here); err == nil && info.IsDir() && (f.at.IsZero() || info.ModTime().Sub(f.at).Abs() < 2*time.Second) {
				add(s, []string{here})
			}
		}
	}
	for _, s := range m.left.nothing {
		if m.mine(s) {
			all(s)
		}
	}
	if len(folders) == 0 {
		return nil
	}
	runner.progress(ctx, func(s *JobState) { s.Phase = "looking at the folders on this PC again" })
	for _, id := range slices.Sorted(maps.Keys(folders)) {
		how := restic.BackupOptions{}
		if src, ok := m.job.cfg.Source(id); ok {
			how.Excludes = m.job.cfg.Resolve(src).Excludes
		}
		if err := m.put(ctx, outermost(folders[id]), how, nil); err != nil {
			return err
		}
	}
	return m.again(ctx)
}

func isThere(p string) bool { _, err := os.Lstat(p); return err == nil }

// outermost is these folders without those that are in others of them.
func outermost(paths []string) []string {
	var out []string
	for i, p := range paths {
		if !slices.ContainsFunc(paths[:i], func(o string) bool { return strings.EqualFold(o, p) }) &&
			!slices.ContainsFunc(paths, func(o string) bool { return !strings.EqualFold(o, p) && config.Covers(o, p) }) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// fromHere stores what is still on this PC as the backups have it. That goes by size and date,
// and what has changed without either is still missing afterwards.
func (m *mender) fromHere(ctx context.Context) error {
	if err := m.foldersFromHere(ctx); err != nil {
		return err
	}
	here := map[string][]lack{}
	for l, snaps := range m.left.files {
		if !slices.ContainsFunc(snaps, m.mine) {
			continue
		}
		p := m.job.cfg.Here(restic.LocalPath(l.path))
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() && !online.Only(info) && restore.Alike(l.size, l.changed(), info) {
			here[p] = append(here[p], l)
		}
	}
	if len(here) == 0 {
		return nil
	}
	runner.progress(ctx, func(s *JobState) {
		s.Phase = "storing " + count(len(here), "file", "files") + " again from this PC"
	})
	if err := m.store(ctx, here); err != nil {
		return err
	}
	return m.again(ctx)
}

// sameThing reports whether two backups are of the same folder of the same PC.
func sameThing(x, y restic.Snapshot) bool {
	if !strings.EqualFold(x.Hostname, y.Hostname) {
		return false
	}
	of := func(s restic.Snapshot) string {
		if _, id, _ := classifySnapshot(s.Tags); id != "" {
			return id
		}
		return "paths:" + pathsKey(s.Paths)
	}
	return of(x) == of(y)
}

// mostRounds is how often other storage is looked through. A file can have been changed without
// that showing in its size or date, and then the first copy that comes is of another version.
const mostRounds = 3

// fromStorage stores what other storage has in its backups of the same folders.
func (m *mender) fromStorage(ctx context.Context, name string) (err error) {
	runner.progress(ctx, func(s *JobState) { s.Phase = "looking for copies in “" + name + "”" })
	other, err := openRepo(m.job.cfg, name)
	if err != nil {
		return err
	}
	snaps, err := other.Snapshots(ctx)
	if err != nil {
		return err
	}
	var hurt []restore.Lost
	defer func() { noteUnsound(name, "what “"+m.job.r.Name+"” lacks", hurt) }()

	want := maps.Clone(m.left.files)
	was := map[lack]map[string]bool{} // the backups that each has been fetched from, by what is in them
	for range mostRounds {
		got, lost, err := m.lookThrough(ctx, other, name, snaps, want, was)
		hurt = append(hurt, lost...)
		if err != nil {
			return err
		}
		if len(got) == 0 {
			return nil
		}
		if err := m.again(ctx); err != nil {
			return err
		}
		want = map[lack][]restic.Snapshot{}
		for l := range got {
			if in, still := m.left.files[l]; still {
				want[l] = in
			}
		}
		if len(want) == 0 {
			return nil
		}
	}
	return nil
}

// lookThrough goes through what other storage has of the folders that something is missing from,
// until each file that is wanted was found once, and says which of them were stored.
func (m *mender) lookThrough(ctx context.Context, other *restic.Repo, name string, snaps []restic.Snapshot,
	want map[lack][]restic.Snapshot, was map[lack]map[string]bool,
) (got map[lack]bool, hurt []restore.Lost, err error) {
	got = map[lack]bool{}
	// The newest backup that something is missing from first, and what was made about when that
	// was: the same file is most likely in there.
	near := time.Time{}
	var of []restic.Snapshot
	from := func(in []restic.Snapshot) {
		for _, s := range in {
			if of = append(of, s); s.Time.After(near) {
				near = s.Time
			}
		}
	}
	left := map[string][]lack{}
	for l, in := range want {
		left[l.path] = append(left[l.path], l)
		from(in)
	}
	folders := map[string]bool{}
	if !slices.Contains(m.folderIn, name) {
		for p, f := range m.left.folders {
			folders[p] = true
			from(f.from)
		}
	}
	same := func(s restic.Snapshot) bool {
		return slices.ContainsFunc(of, func(o restic.Snapshot) bool { return sameThing(o, s) })
	}
	covers := func(s restic.Snapshot, p string) bool {
		return slices.ContainsFunc(s.Paths, func(root string) bool { return within(restic.TreePath(root), p) })
	}
	// One folder on the list can be inside another, and then the same file is in the backups of
	// both. The other storage may have those of only one of them.
	around := func(s restic.Snapshot) bool {
		return slices.ContainsFunc(of, func(o restic.Snapshot) bool { return strings.EqualFold(o.Hostname, s.Hostname) }) &&
			slices.ContainsFunc(slices.Concat(slices.Collect(maps.Keys(left)), slices.Collect(maps.Keys(folders))),
				func(p string) bool { return covers(s, p) })
	}
	var first, then []restic.Snapshot
	for _, s := range snaps {
		switch {
		case s.Mending():
		case same(s):
			first = append(first, s)
		case around(s):
			then = append(then, s)
		}
	}
	for _, some := range [][]restic.Snapshot{first, then} {
		slices.SortStableFunc(some, func(x, y restic.Snapshot) int {
			return cmp.Compare(near.Sub(x.Time).Abs(), near.Sub(y.Time).Abs())
		})
	}
	snaps = append(first, then...)

	looked := map[string]bool{}
	for _, s := range snaps {
		if len(left)+len(folders) == 0 {
			break
		}
		if looked[s.Tree] {
			continue
		}
		looked[s.Tree] = true
		var has []lack
		lost, err := entriesNamed(ctx, other, s.ID, slices.Concat(slices.Collect(maps.Keys(left)), slices.Collect(maps.Keys(folders))), func(e restic.Entry) {
			// Of a folder above its own, a backup has nothing but the way to it.
			if e.Type == "dir" && folders[e.Path] && covers(s, e.Path) {
				delete(folders, e.Path)
				if !slices.Contains(m.folderIn, name) {
					m.folderIn = append(m.folderIn, name)
				}
			}
			for _, l := range left[e.Path] {
				if l.alike(e) && !was[l][s.Tree] {
					has = append(has, l)
				}
			}
		})
		hurt = append(hurt, lost...)
		if err != nil {
			return got, hurt, err
		}
		if len(has) == 0 {
			continue
		}
		for _, l := range has {
			if left[l.path] = slices.DeleteFunc(left[l.path], func(o lack) bool { return o == l }); len(left[l.path]) == 0 {
				delete(left, l.path)
			}
			if was[l] == nil {
				was[l] = map[string]bool{}
			}
			was[l][s.Tree] = true
		}
		lost, err = m.fetch(ctx, other, name, s.ID, has, got)
		hurt = append(hurt, lost...)
		if err != nil {
			return got, hurt, err
		}
	}
	return got, hurt, nil
}

// stillThere is those of the files that a backup has whole, by the lists of its storage.
func stillThere(ctx context.Context, repo *restic.Repo, snapshot string, files []lack) ([]lack, error) {
	gaps, err := repo.Gaps(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(files), func(l lack) bool {
		return slices.ContainsFunc(gaps, func(g restic.Gap) bool {
			return g.Nothing || slices.Contains(g.Files, l.path) ||
				slices.ContainsFunc(g.Folders, func(f string) bool { return strings.HasPrefix(l.path, f+"/") })
		})
	}), nil
}

// perTrip is how much is brought over at a time, unless a single file is larger.
const perTrip = 20 << 30

// fetch brings files from one backup of other storage here, and stores them, so much at a time
// as there is room for. It puts those into got, and says what of them turned out to be damaged
// there as well.
func (m *mender) fetch(ctx context.Context, other *restic.Repo, name, snapshot string, files []lack, got map[lack]bool) (hurt []restore.Lost, err error) {
	for len(files) > 0 {
		room := int64(math.MaxInt64)
		if free := restore.FreeAt(m.dir); free > 0 {
			room = free / 2 // for the PC has to go on working
		}
		var some []lack
		var size int64
		files = slices.DeleteFunc(files, func(l lack) bool {
			if l.size > room {
				m.tooLarge[l] = true
				return true // and it is still missing in the end
			}
			if len(some) > 0 && size+l.size > min(room, perTrip) {
				return false
			}
			size += l.size
			some = append(some, l)
			return true
		})
		if len(some) == 0 {
			break
		}
		runner.progress(ctx, func(s *JobState) {
			s.Phase = "getting " + count(len(some), "file", "files") + " from “" + name + "”"
		})
		at, err := os.MkdirTemp(m.dir, "from-")
		if err != nil {
			return hurt, err
		}
		var paths []string
		for _, l := range some {
			paths = append(paths, l.path)
		}
		res, err := restore.ToFolder(ctx, other, snapshot, at, restore.Options{Include: paths}, func(restic.Event) {})
		var lost []restore.Lost
		if res != nil {
			hurt, lost = append(hurt, res.Unsound...), res.Lost
		}
		none, nothing := errors.AsType[*restore.LostError](err)
		if err != nil && !nothing {
			return hurt, err
		}
		if nothing {
			lost = append(lost, none.Lost...)
		}
		// Where its lists don't have a part of one file any more, restic fetches none of them.
		if len(some) > 1 && slices.ContainsFunc(lost, func(o restore.Lost) bool { return o.Path == "/" && o.Unsound }) {
			rest, err := stillThere(ctx, other, snapshot, some)
			if err != nil {
				return hurt, err
			}
			if len(rest) > 0 && len(rest) < len(some) {
				if err := restore.RemoveStaging(at); err != nil {
					return hurt, err
				}
				files = append(rest, files...)
				continue
			}
		}
		came := map[string][]lack{}
		for _, l := range some {
			if err == nil {
				to := filepath.Join(res.Target, filepath.FromSlash(l.path))
				if info, err := os.Lstat(to); err == nil && info.Mode().IsRegular() {
					came[to] = append(came[to], l)
					got[l] = true
					continue
				}
			}
			// The storage has it all the same, unless it is damaged there as well.
			i := slices.IndexFunc(lost, func(o restore.Lost) bool {
				return o.Path == l.path || o.Path == "/" || o.Folder && strings.HasPrefix(l.path, o.Path+"/")
			})
			switch {
			case i < 0:
				m.refused[l] = "it was gone from the folder that it was put into"
			case !lost[i].Unsound:
				m.refused[l] = lost[i].Reason()
			case lost[i].Moving:
				m.refused[l] = "“" + name + "” did not find it just now, which can be another PC that cleans up there"
			}
			if why := m.refused[l]; why != "" {
				log.Printf("repair: %s has a copy of %s that did not get here: %s", name, l.path, why)
			}
		}
		if len(came) > 0 {
			runner.progress(ctx, func(s *JobState) { s.Phase = "storing " + count(len(came), "file", "files") + " again" })
			if err := m.store(ctx, came); err != nil {
				return hurt, err
			}
		}
		if err := restore.RemoveStaging(at); err != nil {
			return hurt, err // or the next lot has no room
		}
	}
	return hurt, nil
}
