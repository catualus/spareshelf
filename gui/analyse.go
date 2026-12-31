package main

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Reviewing what a source actually backs up used to mean asking someone to go
// and look.
//
// The default excludes catch the well-known names, and a source can still be
// almost entirely noise despite having all of them: a folder of git clones kept
// for reference, a vendored SDK, an engine checkout. None of those have a
// recognisable directory name, and no fixed list will ever cover them — so
// instead of guessing harder, this reports the largest things that are being
// backed up and lets the person say which of them should not be.

// FolderStat is one directory that is currently being backed up.
type FolderStat struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Pattern string `json:"pattern"`
	Files   int64  `json:"files"`
	Bytes   int64  `json:"bytes"`
	// Share is this folder's fraction of the source's files or of its size, whichever is
	// more, which is what makes "83%" sayable rather than just a big number.
	Share float64 `json:"share"`
	// Hint says why this one is worth a second look, when there is a reason
	// beyond its size.
	Hint string `json:"hint,omitempty"`
}

// SourceAnalysis is the review of one source.
type SourceAnalysis struct {
	SourceID string `json:"sourceId"`
	Name     string `json:"name"`
	// Basis is "backup" when the figures come from what is actually stored, and
	// "disk" when the source has never run and the folder had to be walked
	// instead. Worth showing: only the first is authoritative.
	Basis    string       `json:"basis"`
	Files    int64        `json:"files"`
	Bytes    int64        `json:"bytes"`
	Excludes int          `json:"excludes"`
	Folders  []FolderStat `json:"folders"`
	// Partial says the disk walk stopped early, at its time limit or because
	// the dialog closed, so the totals are a floor.
	Partial bool   `json:"partial,omitempty"`
	Error   string `json:"error,omitempty"`
}

// analyseWalkLimit bounds the disk walk for a source never backed up. A
// drive-sized source used to hold the dialog on "Analysing…" for as long as
// the walk took, with no way out but closing the app.
const analyseWalkLimit = 2 * time.Minute

// analyseMinShare is the floor for reporting a folder. Below a twentieth of the
// source there is nothing to decide — listing every small folder would bury the
// one that matters.
const analyseMinShare = 0.05

// AnalyseSource reports the largest folders a source is backing up.
// ctx is the call's own: Wails cancels it when the page cancels the promise,
// which the page does when the dialog waiting on it closes. Before, a closed
// dialog left restic running out its timeout on the connection budget.
func (a *App) AnalyseSource(ctx context.Context, sourceID string) SourceAnalysis {
	out := SourceAnalysis{SourceID: sourceID}
	cfg, err := a.cfg()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		out.Error = config.ErrNoFolder.Error()
		return out
	}
	rs := cfg.Resolve(src)
	out.Name, out.Excludes = rs.Name, len(rs.Excludes)

	// What restic stored is the answer, where there is one. Walking the disk and
	// applying the exclude patterns by hand would only be a second, worse
	// implementation of restic's matching. Any of its storages will do, so the nearest is
	// asked first.
	each, far := rs.Each(), farAway(cfg)
	slices.SortStableFunc(each, func(a, b config.Source) int { return cmp.Compare(far(a.Repo), far(b.Repo)) })
	for _, in := range each {
		if counts, files, bytes, root, err := storedCounts(ctx, cfg, in); err == nil && files > 0 {
			out.Basis, out.Files, out.Bytes = "backup", files, bytes
			out.Folders = rank(counts, files, bytes, root, rs)
			return out
		}
	}

	// Never backed up. Walk the folder, honouring the exclude patterns this
	// code generates; anything hand-written that it cannot interpret is
	// reported as included, which over-reports rather than hiding something.
	wctx, cancel := context.WithTimeout(ctx, analyseWalkLimit)
	defer cancel()
	counts, files, bytes, partial := diskCounts(wctx, rs)
	out.Basis, out.Files, out.Bytes, out.Partial = "disk", files, bytes, partial
	if len(rs.Paths) > 0 {
		out.Folders = rank(counts, files, bytes, rs.Paths[0], rs)
	}
	return out
}

type folderAcc struct {
	files, bytes int64
	path         string
}

// storedCounts tallies the newest snapshot's contents by top-level folder.
func storedCounts(ctx context.Context, cfg *config.Config, rs config.Source) (map[string]*folderAcc, int64, int64, string, error) {
	repo, err := openRepo(cfg, rs.Repo)
	if err != nil {
		return nil, 0, 0, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	snaps, err := ownSnapshots(ctx, cfg, repo, rs.Repo, rs.ID)
	if err != nil || len(snaps) == 0 {
		if err == nil {
			err = os.ErrNotExist
		}
		return nil, 0, 0, "", err
	}
	newest := snaps[0]
	for _, s := range snaps[1:] {
		if s.Time.After(newest.Time) {
			newest = s
		}
	}

	// A snapshot has as many roots as the source has paths — and more when its
	// symlinks were expanded, since each target is added as a path in its own
	// right. Stripping only the first one left every file under the others
	// still carrying its full path, so their first segment came out as the
	// drive letter and the review reported one folder called "C" at 100%.
	roots := make([]string, 0, len(newest.Paths))
	for _, p := range newest.Paths {
		roots = append(roots, strings.TrimRight(restic.TreePath(p), "/"))
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })

	entries, err := repo.BrowseAll(ctx, newest.ID)
	if err != nil {
		return nil, 0, 0, "", err
	}
	counts := map[string]*folderAcc{}
	var files, bytes int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		files++
		bytes += e.Size

		rel, root, ok := stripRoot(e.Path, roots)
		if !ok {
			continue
		}
		seg := strings.SplitN(rel, "/", 2)
		if len(seg) < 2 {
			continue // a file in the root belongs to no folder
		}
		acc := counts[seg[0]]
		if acc == nil {
			acc = &folderAcc{path: placeOf(cfg, root+"/"+seg[0])}
			counts[seg[0]] = acc
		}
		acc.files++
		acc.bytes += e.Size
	}
	return counts, files, bytes, roots[len(roots)-1], nil
}

// stripRoot removes whichever of the snapshot's roots this path sits under.
// Longest first, so a root nested inside another wins.
func stripRoot(p string, roots []string) (rel, root string, ok bool) {
	for _, r := range roots {
		if p == r {
			return "", r, true
		}
		if strings.HasPrefix(p, r+"/") {
			return strings.TrimPrefix(p, r+"/"), r, true
		}
	}
	return "", "", false
}

// diskCounts is the fallback for a source that has never run.
func diskCounts(ctx context.Context, rs config.Source) (map[string]*folderAcc, int64, int64, bool) {
	counts := map[string]*folderAcc{}
	var files, bytes int64
	skip := excludedNames(rs.Excludes)

	for _, root := range rs.Paths {
		if ctx.Err() != nil {
			break
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if name := strings.ToLower(d.Name()); p != root && (skip[name] || strings.HasPrefix(name, restic.StagingName)) {
					return filepath.SkipDir
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			files++
			bytes += info.Size()

			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			seg := strings.SplitN(filepath.ToSlash(rel), "/", 2)
			if len(seg) < 2 {
				return nil
			}
			acc := counts[seg[0]]
			if acc == nil {
				acc = &folderAcc{path: filepath.Join(root, seg[0])}
				counts[seg[0]] = acc
			}
			acc.files++
			acc.bytes += info.Size()
			return nil
		})
	}
	return counts, files, bytes, ctx.Err() != nil
}

// excludedNames reads directory names out of the patterns this application
// writes. Anything in another shape is not interpreted, so it is treated as
// not excluding anything — over-reporting a folder is recoverable, hiding one
// is the failure this whole feature exists to prevent.
func excludedNames(patterns []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range patterns {
		if name, ok := config.OneFolder(p); ok {
			out[strings.ToLower(name)] = true
		}
	}
	return out
}

func rank(counts map[string]*folderAcc, files, bytes int64, root string, rs config.Source) []FolderStat {
	if files == 0 {
		return nil
	}
	var out []FolderStat
	for name, acc := range counts {
		// Ten recordings of 50 GB are nothing among thousands of small files, and they are
		// what fills the storage. A hundred thousand small files are what takes the time.
		share := float64(acc.files) / float64(files)
		if bytes > 0 {
			share = max(share, float64(acc.bytes)/float64(bytes))
		}
		if share < analyseMinShare {
			continue
		}
		f := FolderStat{
			Name: name, Path: acc.path, Pattern: "**/" + restic.LiteralPattern(name) + "/**",
			Files: acc.files, Bytes: acc.bytes, Share: share,
		}
		f.Hint = hintFor(rs, name, acc.path)
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b FolderStat) int {
		return cmp.Or(cmp.Compare(b.Share, a.Share), cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	})
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// hintFor says why a folder is worth a second look.
//
// A nested git repository is the signal worth having, because it is the one
// thing no list of directory names will ever catch: a folder of reference
// checkouts is called "references" or "vendor" or whatever its owner felt like
// that day.
//
// The wording stops at what is observable. An early version said "this can be
// cloned again", which is true of a checkout of someone else's engine and
// flatly wrong about the person's own projects — and it said it about both,
// because nothing here can tell them apart. Stating the fact and leaving the
// judgement alone is the only honest option.
func hintFor(rs config.Source, name, localPath string) string {
	candidate := localPath
	if !filepath.IsAbs(candidate) && len(rs.Paths) > 0 {
		candidate = filepath.Join(rs.Paths[0], name)
	}
	if n := nestedRepoCount(candidate); n > 0 {
		if n == 1 {
			return "a git checkout"
		}
		return fmt.Sprintf("%d git checkouts inside", n)
	}
	switch strings.ToLower(name) {
	case "references", "reference", "third_party", "thirdparty", "external", "extern", "vendor":
		return "named like other people's code"
	}
	return ""
}

// nestedRepoCount counts git checkouts at this directory or one level inside
// it. One level is deliberate: "references/some-engine/.git" is the shape this
// is looking for, and recursing further would be slow on exactly the large
// trees it gets called on.
func nestedRepoCount(dir string) int {
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() {
		return 1
	}
	kids, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	found, looked := 0, 0
	for _, k := range kids {
		if !k.IsDir() {
			continue
		}
		if looked++; looked > 40 {
			break // a wide directory is not what this is looking for
		}
		if fi, err := os.Stat(filepath.Join(dir, k.Name(), ".git")); err == nil && fi.IsDir() {
			found++
		}
	}
	return found
}
