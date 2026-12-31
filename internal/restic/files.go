package restic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// These are the repository operations the file browser is built on. They are
// separate from Browse, which lists one directory, because the browser's needs
// are different in kind: the whole tree once, cheaply enough to cache; every
// version of one file; and the bytes of one file, capped.
//
// All of them pass --no-lock. They only read snapshots, which never change,
// and the browser runs them whenever someone is looking around — including
// while a deletion is waiting for the exclusive lock it needs. A shared lock
// held by a two-minute listing would make that deletion fail with "repository
// is already locked", for the sake of protecting a read that cannot be harmed.
// If a prune does remove data out from under one, the read fails and is simply
// asked again.

// ListFolder is what a snapshot has in one folder, named as WalkSnapshot does, or nothing where it
// does not have that folder. It opens no other than those on the way there. A listing also opens
// the ones beside them, and ends at the first of which the list is lost.
func (r *Repo) ListFolder(ctx context.Context, snapshotID, dir string) ([]Entry, error) {
	out, err := r.output(ctx, "cat", "tree", snapshotID+":"+dir, "--no-lock")
	if err != nil {
		if msg := strings.TrimSpace(err.Error()); noFolder.MatchString(msg) && !Unsound(msg) {
			return nil, nil
		}
		return nil, err
	}
	var tree struct {
		Nodes []struct {
			Name  string    `json:"name"`
			Type  string    `json:"type"`
			Size  int64     `json:"size"`
			MTime time.Time `json:"mtime"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(out, &tree); err != nil {
		return nil, fmt.Errorf("the list of %s: %w", dir, err)
	}
	all := make([]Entry, len(tree.Nodes))
	for i, n := range tree.Nodes {
		name, err := strconv.Unquote(`"` + n.Name + `"`) // it is written down as Go writes a text
		if err != nil {
			name = n.Name
		}
		all[i] = Entry{Name: name, Path: path.Join("/", dir, name), Type: n.Type, Size: n.Size, MTime: n.MTime}
	}
	return all, nil
}

var noFolder = regexp.MustCompile(`path .*: (not found|not a directory)`)

// WalkSnapshot streams every entry in a snapshot to fn as restic lists it, or
// only those at and below some paths in it.
//
// Streaming rather than collecting: a snapshot can hold half a million
// entries, and the caller both builds its own compact index from them and
// reports progress while doing so. Holding restic's full-fat records for all
// of them at once would cost several times what the index itself does.
func (r *Repo) WalkSnapshot(ctx context.Context, snapshotID string, fn func(Entry), paths ...string) error {
	return onceTheCacheIsMade(ctx, func() error { return r.walk(ctx, snapshotID, fn, paths) })
}

func (r *Repo) walk(ctx context.Context, snapshotID string, fn func(Entry), paths []string) error {
	c, err := r.cmd(ctx, append(append([]string{"ls", "--no-lock", "--recursive", snapshotID}, paths...), "--json")...)
	if err != nil {
		return err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return fmt.Errorf("start restic ls: %w", err)
	}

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
		if json.Unmarshal(sc.Bytes(), &n) != nil || n.Path == "" {
			continue // the snapshot header line
		}
		switch n.Type {
		case "file", "dir", "symlink":
			fn(Entry{Name: n.Name, Path: n.Path, Type: n.Type, Size: n.Size, MTime: n.MT})
		}
	}
	scanErr := sc.Err()
	if err := c.Wait(); err != nil {
		if why := stopped(ctx); why != nil {
			return why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return fmt.Errorf("restic ls: %s: %w", msg, err)
		}
		return fmt.Errorf("restic ls: %w", err)
	}
	return scanErr
}

// Version is one snapshot's copy of a file.
type Version struct {
	SnapshotID string    `json:"snapshotId"`
	Size       int64     `json:"size"`
	MTime      time.Time `json:"mtime"`
}

// FindVersions lists every snapshot, among those carrying tag, that holds the
// file at path (in snapshot form), with that snapshot's size and modification
// time for it.
//
// One restic process for the lot, rather than listing the file's directory in
// each snapshot in turn: each separate listing pays two to three seconds of
// connection and index loading before it starts, and a source with sixteen
// snapshots would take most of a minute to answer "what versions exist".
func (r *Repo) FindVersions(ctx context.Context, path, tag string) ([]Version, error) {
	path = SnapshotPath(path)
	args := []string{"find", "--json", "--no-lock"}
	if tag != "" {
		args = append(args, "--tag", tag)
	}
	args = append(args, LiteralPattern(path))

	var raw []struct {
		Snapshot string `json:"snapshot"`
		Matches  []struct {
			Path  string    `json:"path"`
			Type  string    `json:"type"`
			Size  int64     `json:"size"`
			MTime time.Time `json:"mtime"`
		} `json:"matches"`
	}
	if err := r.runJSON(ctx, &raw, args...); err != nil {
		return nil, err
	}
	var out []Version
	for _, s := range raw {
		for _, m := range s.Matches {
			// find matches the pattern; keep only the exact file.
			if m.Path != path || m.Type != "file" {
				continue
			}
			out = append(out, Version{SnapshotID: s.Snapshot, Size: m.Size, MTime: m.MTime})
		}
	}
	return out, nil
}

// ErrTooLarge reports a file larger than the caller was prepared to read.
var ErrTooLarge = errors.New("file is larger than the preview limit")

// ReadFile returns the contents of one file in a snapshot, reading at most max
// bytes. If the file is longer, the first max bytes are returned together with
// truncated=true, so a preview can show the start of a long log rather than
// nothing at all.
func (r *Repo) ReadFile(ctx context.Context, snapshotID, path string, max int64) (b []byte, truncated bool, err error) {
	err = onceTheCacheIsMade(ctx, func() (err error) {
		b, truncated, err = r.readFile(ctx, snapshotID, path, max)
		return err
	})
	return b, truncated, err
}

func (r *Repo) readFile(ctx context.Context, snapshotID, path string, max int64) ([]byte, bool, error) {
	c, err := r.cmd(ctx, "dump", "--no-lock", snapshotID, SnapshotPath(path))
	if err != nil {
		return nil, false, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr strings.Builder
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return nil, false, fmt.Errorf("start restic dump: %w", err)
	}

	var buf bytes.Buffer
	n, _ := io.Copy(&buf, io.LimitReader(stdout, max+1))
	truncated := n > max
	if truncated {
		// Enough has been read; stop restic rather than stream the rest of a
		// large file through a pipe nobody is reading.
		_ = c.Process.Kill()
		_ = c.Wait()
		return buf.Bytes()[:max], true, nil
	}
	if err := c.Wait(); err != nil {
		if why := stopped(ctx); why != nil {
			return nil, false, why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return nil, false, fmt.Errorf("restic dump: %s: %w", msg, err)
		}
		return nil, false, fmt.Errorf("restic dump: %w", err)
	}
	return buf.Bytes(), false, nil
}
