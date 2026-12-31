package archive

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/restic"
)

// Aged is one file old enough to be moved off the disk.
type Aged struct {
	Path  string
	Size  int64
	MTime time.Time
	look
}

// Online reports whether it is only online, so that nothing is freed by moving it.
func (a Aged) Online() bool { return a.online }

// SelectAged finds the files under roots with one of exts that were last
// written more than olderThan before now.
//
// A file the source excludes is never chosen: it is in none of the source's
// backups, so it was declared not worth keeping, and an archive is the
// opposite declaration. A pattern that cannot be interpreted makes the
// selection refuse rather than guess, since a guess here ends in a deletion.
func SelectAged(roots, excl, exts []string, olderThan time.Duration, now time.Time) ([]Aged, error) {
	if olderThan <= 0 {
		return nil, fmt.Errorf("an age of %s would archive files still being written", olderThan)
	}
	want := map[string]bool{}
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if e != "" {
			want[e] = true
		}
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("no file types given to archive")
	}
	m := excludes.New(excl)
	if !m.Interpreted() {
		return nil, fmt.Errorf("cannot tell what these exclude patterns match, so nothing is archived: %s",
			strings.Join(m.Unknown, ", "))
	}
	cutoff := now.Add(-olderThan)

	var out []Aged
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				// A folder that cannot be read holds nothing that can be
				// chosen; the rest of the tree still can be.
				if d != nil && d.IsDir() && p != root {
					return fs.SkipDir
				}
				return err
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			if d.IsDir() {
				if p != root && m.Match(rel) {
					return fs.SkipDir
				}
				return nil
			}
			// Links and the like are not recordings, and following one would
			// delete something outside the folder.
			if !d.Type().IsRegular() || !want[strings.ToLower(filepath.Ext(p))] || m.Match(rel) {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			if info.ModTime().Before(cutoff) {
				out = append(out, Aged{Path: p, Size: info.Size(), MTime: info.ModTime(), look: lookAt(p)})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan %s: %w", root, err)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// RunFiles stores exactly the given files in one snapshot in each storage,
// checks that each is in it at the size it has on disk, then deletes them. Of
// the options it goes by Tags and At.
//
// Every file is accounted for before any is deleted: one that is missing from
// a snapshot, or stored at a different size, stops the run with nothing
// removed. A file that changed after it was chosen is left on disk, since what
// was stored is no longer what is there, and so is one that some program has
// open. When it is so with every one of them, that is an error.
func RunFiles(ctx context.Context, to []Storage, files []Aged, opt Options, emit func(restic.Event)) (*Result, error) {
	if len(files) == 0 || len(to) == 0 {
		return nil, fmt.Errorf("nothing to archive")
	}

	list, err := os.CreateTemp("", "spareshelf-archive-*.txt")
	if err != nil {
		return nil, err
	}
	defer os.Remove(list.Name())
	for _, f := range files {
		if strings.ContainsAny(f.Path, "\r\n") {
			list.Close()
			return nil, fmt.Errorf("cannot archive %q: its name contains a line break", f.Path)
		}
		fmt.Fprintln(list, f.Path)
	}
	if err := list.Close(); err != nil {
		return nil, err
	}

	res := &Result{}
	for i, s := range to {
		opt.at(i)
		in, err := storeFiles(ctx, s, list.Name(), files, opt.Tags, emit)
		if in.SnapshotID != "" {
			res.In = append(res.In, in)
		}
		if err != nil {
			return res, err
		}
	}
	if err := confirm(ctx, to, opt, emit); err != nil {
		return res, err
	}

	stored := make([]localFile, 0, len(files))
	for _, f := range files {
		stored = append(stored, localFile{path: f.Path, size: f.Size, mtime: f.MTime, look: f.look})
	}
	d := newDeleting(res, stored)
	for _, f := range stored {
		if err := d.stored(ctx, f); err != nil {
			return res, err
		}
		if why, stays := d.why[strings.ToLower(f.path)]; stays {
			res.keep(f.path, why)
		}
	}
	res.warn()
	if res.Deleted == 0 && res.KeptFiles > 0 {
		return res, &NoneError{Kept: res.Kept, Files: res.KeptFiles}
	}
	return res, nil
}

// storeFiles backs the files in list up to one storage, and makes sure that each of them
// is there. Once there is a snapshot it says which, whatever goes wrong after.
func storeFiles(ctx context.Context, s Storage, list string, files []Aged, tags []string, emit func(restic.Event)) (Stored, error) {
	in := Stored{Storage: s.Name}
	// Read afresh, not taken for what an earlier backup has: they are deleted next.
	sum, err := s.Repo.Backup(ctx, nil, restic.BackupOptions{Tags: tags, FilesFrom: list, Force: true}, emit)
	if err != nil {
		return in, fmt.Errorf("archive: %w", err)
	}
	if sum == nil || sum.SnapshotID == "" {
		return in, fmt.Errorf("storing them ended without a backup")
	}
	in.SnapshotID = sum.SnapshotID

	// Read back what the snapshot holds. A summary that says success is not
	// the same as each of these files being in it, and only the latter makes
	// deleting them safe.
	stored := map[string]int64{}
	if err := s.Repo.WalkSnapshot(ctx, sum.SnapshotID, func(e restic.Entry) {
		if e.Type == "file" {
			stored[strings.ToLower(restic.LocalPath(e.Path))] = e.Size
		}
	}); err != nil {
		return in, StillHere(fmt.Errorf("list backup %s: %w", short(sum.SnapshotID), err))
	}
	for _, f := range files {
		size, ok := stored[strings.ToLower(f.Path)]
		if !ok {
			return in, StillHere(fmt.Errorf("%s could not be stored", f.Path))
		}
		if size != f.Size {
			return in, StillHere(fmt.Errorf("%s changed while it was stored", f.Path))
		}
		in.Files++
		in.Bytes += size
	}
	return in, nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
