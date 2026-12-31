package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// shortName is a path's 8.3 form, or "" when the volume makes none.
func shortName(t *testing.T, p string) string {
	t.Helper()
	long, _ := windows.UTF16PtrFromString(p)
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return ""
	}
	s := windows.UTF16ToString(buf[:n])
	if strings.EqualFold(s, p) {
		return ""
	}
	return s
}

// Another spelling of a key's folder — its 8.3 short name, a junction to it,
// a different case — resolves to the same final path, and Spellings names the
// key the way a backup of that spelling would.
func TestEverySpellingOfAKeyIsFound(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "Signing Keys Folder")
	key := filepath.Join(keys, "recovery.key")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("DUMMY"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := FinalPath(key)

	if got := FinalPath(strings.ToUpper(key)); got != want {
		t.Errorf("another case: %s, want %s", got, want)
	}
	// A key that is not there resolves through its folder.
	if got, w := FinalPath(strings.ToUpper(filepath.Join(keys, "gone.key"))), filepath.Join(filepath.Dir(want), "GONE.KEY"); got != w {
		t.Errorf("a missing key: %s, want %s", got, w)
	}

	var spellings []string
	if short := shortName(t, keys); short != "" {
		spellings = append(spellings, short)
	} else {
		t.Log("this volume makes no 8.3 names; only the junction is tried")
	}
	link := filepath.Join(dir, "Link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, keys).CombinedOutput(); err != nil {
		t.Logf("no junction: %v %s", err, out)
	} else {
		spellings = append(spellings, link)
	}
	if len(spellings) == 0 {
		t.Skip("no other spelling of a folder could be made here")
	}
	for _, sp := range spellings {
		if got := FinalPath(filepath.Join(sp, "recovery.key")); got != want {
			t.Errorf("%s: %s, want %s", sp, got, want)
		}
		got := Spellings([]string{key}, []string{sp})
		found := false
		for _, g := range got {
			if strings.EqualFold(g, filepath.Join(sp, "recovery.key")) {
				found = true
			}
		}
		if !found {
			t.Errorf("a backup of %s would name the key otherwise than %v", sp, got)
		}
	}
	// A folder that does not hold the key adds nothing.
	other := t.TempDir()
	if got := Spellings([]string{key}, []string{other}); len(got) != 1 {
		t.Errorf("an unrelated folder: %v", got)
	}
}
