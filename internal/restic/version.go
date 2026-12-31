package restic

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// The restic releases Spareshelf has been measured against, as major.minor.
// Its safety logic rests on what restic prints and where: which stream an
// error goes to, how a locked file or a missing folder is worded, what exit 3
// means. Those are not a stable interface, and 0.20 changed some of them
// (see the "Measured against" notes). A release outside this range may have
// moved them again, so it is pointed out rather than trusted silently.
var testedMinors = [][2]int{{0, 19}, {0, 20}}

// BinaryVersion asks a restic which one it is, as "0.20.0": the one that runs
// when the settings say bin.
func BinaryVersion(ctx context.Context, bin string) (string, error) {
	bin = Program(bin)
	c := exec.CommandContext(ctx, bin, "version", "--json")
	hideConsole(c)
	out, err := c.Output()
	if err == nil {
		var v struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(out, &v) == nil && v.Version != "" {
			return v.Version, nil
		}
	}
	// Before --json was understood: "restic 0.16.4 compiled with go…".
	c = exec.CommandContext(ctx, bin, "version")
	hideConsole(c)
	out, err = c.Output()
	if err != nil {
		return "", fmt.Errorf("run %s version: %w", bin, err)
	}
	if f := strings.Fields(string(out)); len(f) >= 2 && f[0] == "restic" {
		return f[1], nil
	}
	return "", fmt.Errorf("%s version printed %q, which is not restic's", bin, strings.TrimSpace(string(out)))
}

// VersionNote says what to do about a restic outside the tested range, or ""
// for one inside it.
func VersionNote(v string) string {
	major, minor, ok := majorMinor(v)
	if !ok {
		return fmt.Sprintf("Spareshelf could not read which version of restic this is (%q), so it cannot tell "+
			"whether failures and locked files are reported the way it expects. Check that backups "+
			"and restores work.", v)
	}
	lo, hi := testedMinors[0], testedMinors[len(testedMinors)-1]
	for _, t := range testedMinors {
		if t == [2]int{major, minor} {
			return ""
		}
	}
	tested := fmt.Sprintf("%d.%d to %d.%d", lo[0], lo[1], hi[0], hi[1])
	if major > hi[0] || (major == hi[0] && minor > hi[1]) {
		return fmt.Sprintf("restic %s is newer than Spareshelf has been tested with (%s). A new restic can "+
			"report errors differently, so a failed or partial backup might show as a success. "+
			"Check the next backup’s Activity entry, and look for a Spareshelf update.", v, tested)
	}
	return fmt.Sprintf("restic %s is older than Spareshelf has been tested with (%s). Update restic "+
		"(winget upgrade restic.restic).", v, tested)
}

func majorMinor(v string) (int, int, bool) {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return major, minor, err1 == nil && err2 == nil
}
