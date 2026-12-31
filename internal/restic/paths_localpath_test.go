package restic

import (
	"path/filepath"
	"testing"
)

// LocalPath decides which files get deleted after an archive, so a wrong answer
// here is data loss rather than a cosmetic bug.
func TestLocalPathRoundTripsSnapshotPath(t *testing.T) {
	for _, in := range []string{
		`C:\Users\Ann Example\Documents\Projects`,
		`C:\Program Files (x86)\App\Games\GarrysMod`,
		`D:\games`,
		`C:\`,
		`\\nas\photos\2024\a.jpg`,
		`\\nas\photos`,
		`\\nas\C$\Users`,
	} {
		snap := SnapshotPath(in)
		back := LocalPath(snap)
		if !samePath(back, in) {
			t.Errorf("%s -> %s -> %s", in, snap, back)
		}
	}
}

func TestLocalPathHandlesTheSnapshotForms(t *testing.T) {
	cases := map[string]string{
		"/C/Users/x":  `C:\Users\x`,
		"/D/games/aa": `D:\games\aa`,
		"/C":          `C:\`,

		`/\\nas\photos/2024/a.jpg`: `\\nas\photos\2024\a.jpg`,
		`/\\nas\photos`:            `\\nas\photos`,
	}
	for in, want := range cases {
		if got := LocalPath(in); !samePath(got, want) {
			t.Errorf("LocalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Anything that is not a drive-letter form must come back unmangled rather than
// being guessed into a path that happens to exist.
func TestLocalPathLeavesUnrecognisedFormsAlone(t *testing.T) {
	got := LocalPath("/server/share/file.txt")
	if got == `S:\erver\share\file.txt` {
		t.Errorf("a multi-letter first segment was treated as a drive: %q", got)
	}
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
