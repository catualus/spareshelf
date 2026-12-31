package maintenance

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// ForRepo builds a maintenance window from a repository's own settings.
//
// Everything but the maintenance key is derived from the rclone.program option
// the repository already uses, rather than duplicated into new configuration.
// A second copy of the host, port and key path would be one more thing to keep
// in step, and the failure when it drifted would be a maintenance window opened
// against the wrong repository.
//
// One without that option has no window: nothing stands between this PC and a
// USB drive, a NAS or a bucket. That was an error, so what those kept could
// neither be thinned out nor deleted, and only ever grew.
func ForRepo(r config.Repo, maintenanceKey string) (Window, error) {
	program, ok := option(r.Options, "rclone.program")
	if !ok {
		return Window{Direct: true}, nil
	}

	fields, err := restic.Words(program)
	if err != nil {
		return Window{}, fmt.Errorf("“%s”: rclone.program: %w", r.Name, err)
	}
	if len(fields) == 0 || fields[0] != "ssh" {
		return Window{}, fmt.Errorf("“%s” does not reach its host over ssh", r.Name)
	}

	w := Window{Port: 22, KeyFile: maintenanceKey}
	var restrictedKey string
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		switch {
		case strings.HasPrefix(f, "-p") && len(f) > 2:
			p, err := strconv.Atoi(f[2:])
			if err != nil {
				return Window{}, fmt.Errorf("“%s” has an unreadable port %q", r.Name, f)
			}
			w.Port = p
		case f == "-p" && i+1 < len(fields):
			i++
			p, err := strconv.Atoi(fields[i])
			if err != nil {
				return Window{}, fmt.Errorf("“%s” has an unreadable port %q", r.Name, fields[i])
			}
			w.Port = p
		case f == "-i" && i+1 < len(fields):
			i++
			restrictedKey = fields[i]
		case f == "-o" && i+1 < len(fields):
			i++ // skip the option's value
		case !strings.HasPrefix(f, "-") && strings.Contains(f, "@"):
			w.Host = f
		}
	}
	if w.Host == "" {
		return Window{}, fmt.Errorf("“%s” names no ssh host", r.Name)
	}
	if restrictedKey == "" {
		return Window{}, fmt.Errorf("“%s” names no ssh key", r.Name)
	}

	// The comment on the restricted key is what identifies its line on the far
	// end. Reading it from the key itself means the two cannot disagree.
	comment, err := KeyComment(restrictedKey)
	if err != nil {
		return Window{}, fmt.Errorf("“%s”: %w", r.Name, err)
	}
	w.Comment = comment
	// Without a place for it the window keeps no lease, and CloseAbandoned
	// declines to judge it.
	w.LeaseDir, _ = DefaultLeaseDir()
	return w, nil
}

// NeedsKey reports whether any of these repositories takes the maintenance key
// to delete from. Everyone else has no use for one, and need not be asked.
func NeedsKey(repos []config.Repo) bool {
	return slices.ContainsFunc(repos, func(r config.Repo) bool {
		_, ok := option(r.Options, "rclone.program")
		return ok && !r.External
	})
}

func option(opts []string, name string) (string, bool) {
	for _, o := range opts {
		if v, ok := strings.CutPrefix(o, name+"="); ok {
			return v, true
		}
	}
	return "", false
}
