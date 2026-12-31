package coverage

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/restic"
)

// Online is what is only online of a folder that leaves such files out of its backups.
type Online struct {
	// Files and Bytes are what a backup leaves out.
	Files int
	Bytes int64
	// Kept is how many an earlier backup has as they are. The next one has them again, without
	// any of them being fetched for that.
	Kept int
	// Dropped is how many of Files an earlier backup has under that name. This one is without them,
	// because restic would have to fetch them.
	Dropped int

	parent string // that backup, where Kept is not 0
	first  bool   // there is no backup yet
	left   []string
}

// Apply puts it into how a backup is made.
func (o Online) Apply(opt *restic.BackupOptions) {
	opt.NotOnline, opt.Without, opt.Parent = o.first && o.Files > 0, o.left, o.parent
}

// Warnings is what the record of a backup says of those that it is without, unlike earlier ones.
func (o Online) Warnings() []string {
	switch o.Dropped {
	case 0:
		return nil
	case 1:
		return []string{"This backup is without 1 file that earlier ones have. It is only online, and would have to be downloaded for it"}
	}
	return []string{fmt.Sprintf("This backup is without %d files that earlier ones have. They are only online, and would have to be downloaded for it", o.Dropped)}
}

// OnlineFile is one that is only online, by its path as a backup has it.
type OnlineFile struct {
	Path    string
	Size    int64
	Changed time.Time
	// Loosely is that a backup has something by that name, perhaps written another way, and that
	// nothing else is said of it.
	Loosely bool
}

// Stored calls do with what a backup has of some files, by its own record of them. It may leave
// out any that it has otherwise, and add some that nobody asked about.
type Stored func(ctx context.Context, snapshot string, of []OnlineFile, do func(OnlineFile)) error

// StoredIn is that by asking the storage.
func StoredIn(repo *restic.Repo) Stored {
	return func(ctx context.Context, snapshot string, of []OnlineFile, do func(OnlineFile)) error {
		each := func(e restic.Entry) {
			if e.Type == "file" {
				do(OnlineFile{Path: e.Path, Size: e.Size, Changed: e.MTime})
			}
		}
		// Only so many paths fit into a command. With more than a few of those it is quicker to
		// have all of it listed once.
		const longest, most = 20_000, 5
		var all []string
		trips, long := [][]string{}, longest
		for _, f := range of {
			all = append(all, f.Path)
			if long += len(f.Path) + 3; long > longest {
				trips, long = append(trips, nil), len(f.Path)
			}
			trips[len(trips)-1] = append(trips[len(trips)-1], f.Path)
		}
		if len(trips) > most {
			trips = [][]string{nil}
		}
		for _, paths := range trips {
			err := repo.WalkSnapshot(ctx, snapshot, each, paths...)
			if damaged(ctx, err) {
				// The list of some folder is lost, which ends any listing. A search goes on, and what
				// it doesn't find is not known to be there.
				if _, err = repo.FindIn(ctx, snapshot, all, each); damaged(ctx, err) {
					err = nil // the backup says what is the matter with the storage
				}
				return err
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func damaged(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && (restic.Damaged(err.Error()) || restic.Unsound(err.Error()))
}

// references is the backups that can have what the next one is to go on having: the last one, and
// the last one that is whole where that is another. An archive leaves out what is only online, one
// that was made while a drive was unplugged has nothing of that, and one that was cut in a repair
// lacks some. Going by the last one alone, all of that would be in no backup from then on. Going
// by the whole one alone, so would whatever was backed up since.
func references(all []restic.Snapshot, paths []string) []restic.Snapshot {
	newest := func(good func(restic.Snapshot) bool) (last restic.Snapshot) {
		for _, s := range all {
			if good(s) && (last.ID == "" || cmp.Or(s.Time.Compare(last.Time), cmp.Compare(s.ID, last.ID)) > 0) {
				last = s
			}
		}
		return last
	}
	ordinary := func(s restic.Snapshot) bool { return !s.Empty() && !slices.Contains(s.Tags, restic.ArchiveTag) }
	whole := func(s restic.Snapshot) bool {
		return ordinary(s) && !s.Partly() && !slices.ContainsFunc(paths, func(p string) bool { return !restic.OfFolder(s.Paths, []string{p}) })
	}
	var out []restic.Snapshot
	for _, good := range []func(restic.Snapshot) bool{ordinary, whole} {
		if s := newest(good); s.ID != "" && (len(out) == 0 || out[0].ID != s.ID) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []restic.Snapshot{newest(func(restic.Snapshot) bool { return true })}
	}
	return out
}

// OnlyOnline is what a backup of paths, which are src's, is to leave out because it is only
// online. backups are the ones src has in the storage that this one goes to.
//
// OneDrive takes files off a PC that have not been used for a while. Leaving out every file that
// is only online would drop those from the backups again, one after the other, and in some
// months no backup would have them. So what an earlier backup has stays in the next one: restic
// takes it from there, as it does with any file that is as it was, and fetches nothing. It can do
// so from one backup only, which is the one that has the most. With no backup yet there is nothing
// of the kind, and restic leaves them out by itself.
//
// As it was is to the last digit of the time and to the capitals in the name, for restic. A
// OneDrive that is set up again makes its files with full seconds, and by the second alone all of
// those would be downloaded.
func OnlyOnline(ctx context.Context, src config.Source, paths []string, backups func() ([]restic.Snapshot, error), stored Stored) (Online, error) {
	var out Online
	if !src.SkipOnline {
		return out, nil
	}
	type folder struct {
		online []string // the files right in it that are
		others bool     // and whether there is anything else
	}
	type file struct {
		OnlineFile
		kept, had bool // as it is, and in any of the backups at all
	}
	folders, files := map[string]*folder{}, map[string]*file{}
	name := func(p string) string { return strings.ToLower(restic.SnapshotPath(p)) }
	full, names := excludes.Split(src.Excludes)
	m := excludes.NewExact(names)
	for _, root := range paths {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			at := func(dir string) *folder {
				if folders[dir] == nil {
					folders[dir] = &folder{}
				}
				return folders[dir]
			}
			if err != nil {
				at(p).others = true // what can't be read is for the backup to say
				return nil
			}
			if p == root && d.IsDir() {
				return nil
			}
			in := at(filepath.Dir(p))
			// Of what is beside a path of the folder's own nothing is known here.
			in.others = in.others || p == root
			rel, rerr := filepath.Rel(root, p)
			if d.IsDir() {
				in.others = true
				if rerr == nil && m.Match(filepath.Join(rel, "|")) || excludes.Under(p, full) {
					return fs.SkipDir
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil || !online.Only(info) || rerr == nil && m.Match(rel) || excludes.Under(p, full) {
				in.others = true
				return nil
			}
			in.online = append(in.online, p)
			files[name(p)] = &file{OnlineFile: OnlineFile{Path: restic.TreePath(p), Size: info.Size(), Changed: info.ModTime()}}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	if len(files) == 0 {
		return out, nil
	}

	all, err := backups()
	if err != nil {
		return out, err
	}
	if out.first = len(all) == 0; !out.first {
		of := make([]OnlineFile, 0, len(files))
		for _, key := range slices.Sorted(maps.Keys(files)) {
			of = append(of, files[key].OnlineFile)
		}
		var most map[*file]bool
		for _, s := range references(all, paths) {
			same := map[*file]bool{}
			if err := stored(ctx, s.ID, of, func(has OnlineFile) {
				f := files[strings.ToLower(has.Path)]
				if f == nil {
					return
				}
				f.had = true
				if !has.Loosely && f.Path == has.Path && f.Size == has.Size && f.Changed.Equal(has.Changed) {
					same[f] = true
				}
			}); err != nil {
				return out, err
			}
			if len(same) > len(most) { // the newer one, where they have as many
				most, out.parent = same, s.ID
			}
		}
		for f := range most {
			f.kept = true
		}
		out.Kept = len(most)
	}
	for _, f := range files {
		if !f.kept {
			out.Files++
			out.Bytes += f.Size
			if f.had {
				out.Dropped++
			}
		}
	}
	if out.first {
		return out, nil
	}
	// restic compares every file with every pattern, so a folder that has nothing else in it is
	// one pattern and not thousands.
	for dir, in := range folders {
		gone := slices.DeleteFunc(slices.Clone(in.online), func(p string) bool { return files[name(p)].kept })
		if len(gone) > 0 && len(gone) == len(in.online) && !in.others {
			out.left = append(out.left, filepath.Join(restic.LiteralPattern(dir), "*"))
			continue
		}
		for _, p := range gone {
			out.left = append(out.left, restic.LiteralPattern(p))
		}
	}
	slices.Sort(out.left)
	return out, nil
}
