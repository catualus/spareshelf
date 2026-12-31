package restic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ListFiles returns every file path in a snapshot under the given paths, in
// snapshot form.
//
// ListContents answers "how much"; this answers "which", which is what you need
// when the two totals disagree and you have to find the one file responsible.
//
// Without a lock, as ListContents and for the same reasons.
func (r *Repo) ListFiles(ctx context.Context, snapshotID string, paths ...string) (out []string, err error) {
	err = onceTheCacheIsMade(ctx, func() (err error) {
		out, err = r.listFiles(ctx, snapshotID, paths)
		return err
	})
	return out, err
}

func (r *Repo) listFiles(ctx context.Context, snapshotID string, paths []string) ([]string, error) {
	args := []string{"ls", "--no-lock", "--recursive", snapshotID}
	args = append(args, paths...)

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

	var out []string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var n struct {
			Type string `json:"type"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(sc.Bytes(), &n); err != nil {
			continue
		}
		if n.Type == "file" {
			out = append(out, n.Path)
		}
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
