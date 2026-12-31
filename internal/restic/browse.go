package restic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Entry is one node in a snapshot, as a file browser needs it.
type Entry struct {
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Type  string    `json:"type"` // file | dir | symlink
	Size  int64     `json:"size"`
	Mode  string    `json:"mode"`
	MTime time.Time `json:"mtime"`
}

// IsDir is what decides whether a row can be opened.
func (e Entry) IsDir() bool { return e.Type == "dir" }

// Browse lists one directory inside a snapshot, without descending.
//
// This is the difference between a browser and a dump. `restic ls` with no
// --recursive lists only the immediate children of each path it is given, which
// is exactly one level — so a folder of many thousand files costs one round trip to
// open rather than a download of the whole index. ListContents deliberately
// passes --recursive for the opposite reason; the two must not be merged.
//
// dir may be given in either form; it is normalised to snapshot form, because
// a snapshot's own Paths field comes back as `C:\Users\...` on Windows while
// restic's filters must be `/C/Users/...`. Passing one straight to the other is
// a hard error, which is at least loud — the same mistake against --include is
// silent and restores nothing.
func (r *Repo) Browse(ctx context.Context, snapshotID, dir string) (out []Entry, err error) {
	err = onceTheCacheIsMade(ctx, func() (err error) {
		out, err = r.browse(ctx, snapshotID, dir)
		return err
	})
	return out, err
}

func (r *Repo) browse(ctx context.Context, snapshotID, dir string) ([]Entry, error) {
	dir = SnapshotPath(dir)

	args := []string{"ls", "--no-lock", snapshotID}
	if dir != "" {
		args = append(args, dir)
	}

	c, err := r.cmd(ctx, append(args, "--json")...)
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	c.Stderr = &stderr

	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("start restic ls: %w", err)
	}

	// Depth of the directory being listed, so anything deeper can be dropped.
	// Belt and braces: restic's non-recursive listing already stops at one
	// level, but a browser that silently rendered a whole subtree as though it
	// were one folder would be wrong in a way nobody would notice until the
	// folder was large.
	want := depth(dir) + 1

	var out []Entry
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var n struct {
			MessageType string    `json:"message_type"`
			StructType  string    `json:"struct_type"`
			Type        string    `json:"type"`
			Name        string    `json:"name"`
			Path        string    `json:"path"`
			Size        int64     `json:"size"`
			Permissions string    `json:"permissions"`
			MTime       time.Time `json:"mtime"`
		}
		if err := json.Unmarshal(sc.Bytes(), &n); err != nil {
			continue
		}
		if n.Path == "" || (n.Type != "file" && n.Type != "dir" && n.Type != "symlink") {
			continue // the snapshot header line
		}
		if dir != "" && depth(n.Path) != want {
			continue
		}
		out = append(out, Entry{
			Name: n.Name, Path: n.Path, Type: n.Type,
			Size: n.Size, Mode: n.Permissions, MTime: n.MTime,
		})
	}
	if err := c.Wait(); err != nil {
		if why := stopped(ctx); why != nil {
			return out, why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return out, fmt.Errorf("restic ls: %s: %w", msg, err)
		}
		return out, fmt.Errorf("restic ls: %w", err)
	}
	if err := sc.Err(); err != nil {
		return out, err
	}

	// Folders first, then by name — the ordering every file browser uses,
	// because "where is that folder" is answered by position, not by reading.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir() != out[j].IsDir() {
			return out[i].IsDir()
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// BrowseAll returns every entry in a snapshot, with sizes.
//
// Separate from Browse because the cost is entirely different: this is the
// whole index, which is the right thing for "what is this snapshot made of"
// and exactly the wrong thing for opening one folder in a browser.
//
// Without a lock, for the reason given in files.go: reviewing a source can
// list for minutes, and a shared lock held all that time made a delete or
// prune started meanwhile fail at once with "already locked".
func (r *Repo) BrowseAll(ctx context.Context, snapshotID string) (out []Entry, err error) {
	err = onceTheCacheIsMade(ctx, func() (err error) {
		out, err = r.browseAll(ctx, snapshotID)
		return err
	})
	return out, err
}

func (r *Repo) browseAll(ctx context.Context, snapshotID string) ([]Entry, error) {
	c, err := r.cmd(ctx, "ls", "--no-lock", "--recursive", snapshotID, "--json")
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	c.Stderr = &stderr

	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("start restic ls: %w", err)
	}

	var out []Entry
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var n struct {
			Type string    `json:"type"`
			Name string    `json:"name"`
			Path string    `json:"path"`
			Size int64     `json:"size"`
			MT   time.Time `json:"mtime"`
		}
		if err := json.Unmarshal(sc.Bytes(), &n); err != nil {
			continue
		}
		if n.Path == "" || (n.Type != "file" && n.Type != "dir" && n.Type != "symlink") {
			continue
		}
		out = append(out, Entry{Name: n.Name, Path: n.Path, Type: n.Type, Size: n.Size, MTime: n.MT})
	}
	if err := c.Wait(); err != nil {
		if why := stopped(ctx); why != nil {
			return out, why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return out, fmt.Errorf("restic ls: %s: %w", msg, err)
		}
		return out, fmt.Errorf("restic ls: %w", err)
	}
	return out, sc.Err()
}

// depth counts path segments in snapshot form, which always uses forward
// slashes regardless of the platform the backup came from.
func depth(p string) int {
	p = strings.Trim(p, "/")
	if p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}
