package restore

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/restic"
)

// places is where on this PC belongs what a backup has. This one may have taken the place of
// another, which had its folders somewhere else; see restic.Repo.Here. None is where it was.
type places struct {
	repo   *restic.Repo
	chosen map[string]string
	dirs   map[string]string
}

func placesFor(repo *restic.Repo, items []string) *places {
	p := &places{repo: repo, chosen: map[string]string{}, dirs: map[string]string{}}
	for _, it := range items {
		p.chosen[it] = repo.Place(restic.LocalPath(it))
	}
	return p
}

// of is where the folder or file goes that is at path at in the backup. A file goes where its
// folder does: finding that out looks at the disk, which is too much to do for every file.
func (p *places) of(at string, folder bool) string {
	if p == nil {
		return restic.LocalPath(at)
	}
	if to, ok := p.chosen[at]; ok {
		return to
	}
	if !folder {
		return filepath.Join(p.of(path.Dir(at), true), path.Base(at))
	}
	to, ok := p.dirs[at]
	if !ok {
		if len(p.dirs) > 1000 {
			clear(p.dirs)
		}
		to = p.repo.Place(restic.LocalPath(at))
		p.dirs[at] = to
	}
	return to
}

// What is put back is first gone through beside what is here. To bring one film of a folder
// back, all the others were fetched as well, hours of them, and then left out because they
// were here already. On a drive without room for all of it, that one film was refused.

// part is what of a restore goes to one drive.
type part struct {
	top   string   // of that drive, see topOf
	first string   // one of the places on it that something goes to
	take  []string // what to fetch for it
	size  int64    // how large that is, as far as it is known
	sure  bool     // that the backup has all of it
}

// plan works out what has to be fetched so that items are here as opt has it, drive by drive.
// What is here already it counts in res as what it is. Something may change here until all of
// that has come, so that is looked at once more before anything is written; see placeOne.
func plan(ctx context.Context, repo *restic.Repo, snapshotID string, items []string, opt FileOptions, res *FilesResult) ([]part, error) {
	found, err := compareHere(ctx, repo, snapshotID, items, opt)
	switch {
	case ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case err != nil && restic.OutOfReach(err.Error()):
		return nil, err
	case err != nil:
		// The list of some folder is damaged, and restic tells of nothing after that. What
		// can be restored all the same it finds out when it is asked for all of it.
		found = map[string]*branch{}
		for _, it := range items {
			found[it] = &branch{take: []string{it}}
		}
	}
	names := 0
	for _, b := range found {
		names += len(b.take)
	}
	for names > byName {
		var most *branch
		for _, b := range found {
			if most == nil || len(b.take) > len(most.take) {
				most = b
			}
		}
		if len(most.take) < 2 {
			break // that many were chosen
		}
		names -= len(most.take) - 1
		most.whole()
	}

	var parts []part
	for _, it := range items {
		b := found[it]
		if b == nil {
			res.without(it, fs.ErrNotExist)
			continue
		}
		res.Same += b.same
		res.Skipped += b.skipped
		res.Kept += int(b.kept)
		res.Warnings = append(res.Warnings, b.warnings...)
		if len(b.take) == 0 {
			continue
		}
		local := opt.at.of(it, true)
		top := topOf(local)
		i := slices.IndexFunc(parts, func(p part) bool { return strings.EqualFold(p.top, top) })
		if i < 0 {
			i, parts = len(parts), append(parts, part{top: top, first: local, sure: err == nil})
		}
		parts[i].take = append(parts[i].take, b.take...)
		parts[i].size += b.size
	}
	return parts, nil
}

// branch is a chosen folder or file, or a folder in one, as it is in the backup, beside what is
// here of it.
type branch struct {
	path    string
	here    bool // there is such a folder here
	blocked bool // there is a file by that name

	take      []string // what has to be fetched of it
	size, all int64    // of that, and of everything in it
	// How many of the files in it stay as they are, and why; see FilesResult.
	same, skipped, kept int64
	warnings            []string
}

// compareHere goes through items in the backup, and says by the name of each what there is to it.
func compareHere(ctx context.Context, repo *restic.Repo, snapshotID string, items []string, opt FileOptions) (map[string]*branch, error) {
	found := map[string]*branch{}
	for _, it := range items {
		found[it] = nil
	}
	var open []*branch // the folders that the next entry may be in, from a chosen one down
	leave := func(next string) {
		for len(open) > 0 && !under(next, open[len(open)-1].path) {
			b := open[len(open)-1]
			open = open[:len(open)-1]
			b.close()
			if len(open) > 0 {
				open[len(open)-1].add(b)
			}
		}
	}
	// A folder comes right before what is in it.
	err := repo.WalkSnapshot(ctx, snapshotID, func(e restic.Entry) {
		leave(e.Path)
		var in *branch
		if len(open) > 0 {
			in = open[len(open)-1]
		} else if _, chosen := found[e.Path]; !chosen {
			return
		}
		b := &branch{path: e.Path, here: true}
		if e.Type == "dir" {
			b = folder(e.Path, in, opt.at)
			open = append(open, b)
		} else if in != nil {
			in.file(e, opt)
			return
		} else {
			b.file(e, opt)
		}
		if in == nil {
			found[e.Path] = b
		}
	}, listed(items)...)
	leave("")
	for it, b := range found {
		if b == nil {
			delete(found, it)
		}
	}
	return found, err
}

// folder is one of the backup, in is the one that it is in, if that was chosen as well.
func folder(p string, in *branch, at *places) *branch {
	b := &branch{path: p}
	if in != nil && !in.here {
		b.blocked = in.blocked
		return b
	}
	local := at.of(p, true)
	switch info, err := os.Stat(local); {
	case err == nil && info.IsDir():
		b.here = true
	case err == nil:
		b.blocked, b.warnings = true, []string{fileHere(local)}
	default:
		b.take = []string{p}
	}
	return b
}

// file counts one that is in b.
func (b *branch) file(e restic.Entry, opt FileOptions) {
	b.all += e.Size
	switch {
	case b.blocked:
		b.skipped++
		return
	case !b.here:
		b.size += e.Size // it comes with the folder
		return
	}
	// One that cannot be looked at is fetched too, and then comes out why it cannot be placed.
	local := opt.at.of(e.Path, false)
	if opt.except(local) {
		return
	}
	if have, err := os.Lstat(local); err == nil && e.Type == "file" {
		switch {
		case have.IsDir():
			b.warnings = append(b.warnings, folderHere(local))
			b.skipped++
			return
		case alike(e.Size, e.MTime, have):
			b.same++
			return
		case opt.Conflict == Skip:
			b.skipped++
			return
		case opt.Conflict == Newer && have.ModTime().After(e.MTime):
			b.kept++
			return
		case (opt.Conflict == KeepBoth || opt.Conflict == Replace && changedAfter(opt.Asked, local, have)) &&
			isBeside(local, opt.Suffix, e.Size, e.MTime):
			b.same++
			return
		}
	}
	b.take = append(b.take, e.Path)
	b.size += e.Size
}

// close is that nothing more comes that is in b. If none of it stays as it is, all of it is
// wanted, and so it is if there are too many names in it.
func (b *branch) close() {
	if b.here && len(b.take) > 0 && (b.same+b.skipped+b.kept == 0 || len(b.take) > byName) {
		b.whole()
	}
}

// whole has all of b fetched. What of it stays as it is comes out again when it is placed.
func (b *branch) whole() {
	*b = branch{path: b.path, take: []string{b.path}, size: b.all, all: b.all}
}

// add counts a folder that is in b.
func (b *branch) add(sub *branch) {
	b.all += sub.all
	b.size += sub.size
	b.take = append(b.take, sub.take...)
	b.same += sub.same
	b.skipped += sub.skipped
	b.kept += sub.kept
	b.warnings = append(b.warnings, sub.warnings...)
}
