package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// settingsFile is where the settings are kept for one test, in a folder of its
// own.
func settingsFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	p, err := Path()
	if err != nil || !strings.HasPrefix(p, dir) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func put(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// versionTwoJSON is the settings of a PC that has folders and storage, as they
// were before the last change of format.
const versionTwoJSON = `{"version":2,
 "repos":[{"name":"nas","url":"sftp:nas:backups","backend":"sftp","secret":"repo-nas"}],
 "categories":[
  {"id":"irreplaceable","name":"Irreplaceable","repo":"nas","priority":"critical","retention":{"daily":14,"weekly":8,"monthly":24}},
  {"id":"documents","name":"Documents","repo":"nas","priority":"normal","retention":{"daily":7,"weekly":4,"monthly":12}}],
 "sources":[
  {"id":"src-tax","name":"Tax","category":"irreplaceable","paths":["C:\\Tax"],"enabled":true},
  {"id":"src-letters","name":"Letters","category":"documents","paths":["C:\\Letters"],"enabled":true}],
 "settings":{"connections":6,"readConcurrency":8,"pruneEveryDays":30}}`

// A settings file that is gone, or that holds nothing, was taken for a new
// install: every folder was forgotten, and the next change saved the defaults
// over the one good copy as well.
func TestSettingsThatAreLostComeBackFromTheCopy(t *testing.T) {
	for _, c := range []struct {
		name string
		body string // "-" is no file at all
		none error  // what there is to say without a copy to fall back on
	}{
		{"gone", "-", ErrNoConfig},
		{"an empty object", "{}", ErrNoConfig},
		{"null", "null", ErrNoConfig},
		{"a version and nothing else", `{"version":3}`, ErrNoConfig},
		{"a list of no folders", `{"sources":[]}`, ErrNoConfig},
		{"nothing at all", "", nil},
		{"what a power cut leaves", "\x00\x00\x00\x00", nil},
		{"cut short", versionTwoJSON[:200], nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := settingsFile(t)
			if c.body != "-" {
				put(t, p, c.body)
			}
			if _, err := Load(); err == nil || c.none != nil && !errors.Is(err, c.none) || c.none == nil && errors.Is(err, ErrNoConfig) {
				t.Errorf("with no copy to fall back on: %v", err)
			}

			put(t, p+PreviousSuffix, versionTwoJSON)
			got, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := got.Source("src-letters"); !ok || len(got.Repos) != 1 {
				t.Errorf("the folders and the storage did not come back: %+v", got)
			}
			if note := Recovered(); !strings.Contains(note, "using the copy") ||
				strings.Contains(note, "start again") != (c.body == "-") {
				t.Errorf("it says %q", note)
			}
			if aside, _ := filepath.Glob(p + ".unreadable-*"); c.body == "-" && len(aside) != 0 ||
				c.body != "-" && (len(aside) != 1 || read(t, aside[0]) != c.body) {
				t.Errorf("set aside: %v", aside)
			}

			// The next change is made to what came back, and what is kept beside
			// it is no worse.
			if err := Update(func(c *Config) error { c.Settings.SchedulePaused = true; return nil }); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{p, p + PreviousSuffix} {
				if !strings.Contains(read(t, f), "src-letters") {
					t.Errorf("after a change, %s has lost the folders", filepath.Base(f))
				}
			}
		})
	}
}

// Each file that is set aside is somebody's work, and the second slip in a
// second took the name of the first.
func TestEverySlipIsSetAside(t *testing.T) {
	p := settingsFile(t)
	put(t, p+PreviousSuffix, versionTwoJSON)
	var slips []string
	for i := range 5 {
		slips = append(slips, fmt.Sprintf(`{"version":3, slip number %d`, i))
		put(t, p, slips[i])
		if _, err := Load(); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(p + ".unreadable-*")
	var all string
	for _, f := range files {
		all += read(t, f)
	}
	for _, s := range slips {
		if !strings.Contains(all, s) {
			t.Errorf("%q is nowhere in the %d files set aside", s, len(files))
		}
	}
}

// The update could not be written back to a file that is read-only or held
// open, and that alone made every screen fail and no backup run.
func TestSettingsThatCannotBeWrittenAreStillUsed(t *testing.T) {
	p := settingsFile(t)
	put(t, p, versionTwoJSON)
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o600) })

	var tried string
	for range 2 {
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := c.Source("src-letters"); !ok || c.Version != currentVersion || c.PC != ThisPC() ||
			s.Retention != (Retention{14, 8, 24}) {
			t.Errorf("version %d, PC %q, letters %+v", c.Version, c.PC, s)
		}
		// One try a minute, since each waits for the file and every screen asks.
		if at := unsaved.at.String(); tried != "" && at != tried {
			t.Error("it was tried again at once")
		} else {
			tried = at
		}
	}
	if read(t, p) != versionTwoJSON {
		t.Error("a read-only file was changed")
	}
	// A change is what has to be written, and it says so.
	if err := Update(func(*Config) error { return nil }); err == nil {
		t.Error("a change that was not saved says nothing")
	}

	// It is written as soon as it can be.
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	unsaved.at = unsaved.at.Add(-2 * time.Minute)
	if _, err := Load(); err != nil || !strings.Contains(read(t, p), fmt.Sprintf(`"version": %d`, currentVersion)) {
		t.Errorf("it is still the old version: %v", err)
	}
}

// The copy from before the last change is soon one of the new format. The file
// an update started from is kept as it was, for whoever goes back.
func TestTheFileFromBeforeAnUpdateIsKept(t *testing.T) {
	p := settingsFile(t)
	put(t, p, versionTwoJSON)
	for range 3 {
		if err := Update(func(c *Config) error { c.Settings.Connections++; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(t, p+".version-2"); got != versionTwoJSON {
		t.Errorf("what was kept is %s", got)
	}
	// Going back and updating again does not replace it.
	put(t, p, strings.Replace(versionTwoJSON, "Letters", "Post", 1))
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p+".version-2"); got != versionTwoJSON {
		t.Errorf("a second update replaced it with %s", got)
	}
	if kept, _ := filepath.Glob(p + ".version-*"); len(kept) != 1 {
		t.Errorf("kept: %v", kept)
	}
}

// A file that a newer Spareshelf had saved was read without what this one does not
// know of, and written back like that at the next change. The newer one, once it
// was installed again, went on with what was left and said nothing.
func TestSettingsOfANewerSpareshelfAreLeftAlone(t *testing.T) {
	newer := strings.Replace(versionTwoJSON, `"version":2,`,
		fmt.Sprintf(`"version":%d,"places":{"src-tax":["nas","attic"]},`, currentVersion+1), 1)
	for name, is := range map[string]struct{ file, copy string }{
		"the file":                            {newer, versionTwoJSON},
		"the file, and there is no copy":      {newer, ""},
		"the file, with something reshaped":   {strings.Replace(newer, `"backend":"sftp"`, `"backend":{"kind":"sftp"}`, 1), versionTwoJSON},
		"the copy, and the file is gone":      {"", newer},
		"the copy, and the file is cut short": {newer[:200], newer},
	} {
		t.Run(name, func(t *testing.T) {
			p := settingsFile(t)
			for at, body := range map[string]string{p: is.file, p + PreviousSuffix: is.copy} {
				if body != "" {
					put(t, at, body)
				}
			}
			before := filesBeside(t, p)

			refused := func(what string, err error) {
				t.Helper()
				if e, ok := errors.AsType[*NewerError](err); !ok || e.Version != currentVersion+1 {
					t.Errorf("%s: %v", what, err)
				}
			}
			_, err := Load()
			refused("reading them", err)
			refused("a change", Update(func(*Config) error { t.Error("there was something to change"); return nil }))
			if is.file == newer {
				// Read before the newer one saved, and saved after.
				old, err := Parse([]byte(versionTwoJSON))
				if err != nil {
					t.Fatal(err)
				}
				refused("saving what was read before", old.Save())
			}
			if after := filesBeside(t, p); !maps.Equal(after, before) {
				t.Errorf("there was %q, and now there is %q", before, after)
			}
		})
	}

	// What a key stick has of another PC is read the same way.
	if _, err := Parse([]byte(newer)); err == nil || !strings.Contains(err.Error(), "newer Spareshelf") {
		t.Errorf("those on a stick: %v", err)
	}
}

// filesBeside is what is in every file there is in the folder of p, by name.
func filesBeside(t *testing.T, p string) map[string]string {
	t.Helper()
	there, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{}
	for _, f := range there {
		all[f.Name()] = read(t, filepath.Join(filepath.Dir(p), f.Name()))
	}
	return all
}

// The Spareshelf that a folder's further storages came with still wrote them into
// a file of the version before. They come along, and the file has a number then
// that keeps older ones off.
func TestFurtherStoragesComeAlong(t *testing.T) {
	was := strings.NewReplacer(`"version":2,`, `"version":3,"pc":"DESK",`,
		`"repos":[`, `"repos":[{"name":"attic","url":"E:\\Backups","backend":"local","secret":"repo-attic"},`,
		`"repo":"nas","priority":"normal"`, `"repo":"nas","also":["attic"],"priority":"normal"`).Replace(versionTwoJSON)
	p := settingsFile(t)
	put(t, p, was)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Source("src-letters"); !slices.Equal(s.Storages(), []string{"nas", "attic"}) {
		t.Errorf("the letters go to %q", s.Storages())
	}
	now := read(t, p)
	if !strings.Contains(now, `"version": 4`) || !strings.Contains(now, `"also"`) || !strings.Contains(now, `"pc": "DESK"`) {
		t.Errorf("the file says %s", now)
	}
	if read(t, p+".version-3") != was {
		t.Error("the file as it was is not kept")
	}
}

// Notepad and PowerShell can begin a file with a mark that is not JSON, and the
// first thing a new install asks for is a line written into this file.
func TestAByteOrderMarkIsNoSlip(t *testing.T) {
	p := settingsFile(t)
	put(t, p, "\ufeff"+versionTwoJSON)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Source("src-letters"); !ok || len(c.Repos) != 1 {
		t.Errorf("it was read as %+v", c)
	}
	if aside, _ := filepath.Glob(p + ".unreadable-*"); len(aside) != 0 {
		t.Errorf("it was set aside: %v", aside)
	}
}

// A file with no version was written by hand. It is brought up to date whether or
// not it has categories, and nothing is added to the storage and folders in it.
func TestAFileWithNoVersionIsSomeonesOwn(t *testing.T) {
	withCategories := strings.Replace(versionTwoJSON, `"version":2,`, "", 1)
	from, to := strings.Index(withCategories, `"categories"`), strings.Index(withCategories, `"sources"`)
	for name, body := range map[string]string{
		"with categories":    withCategories,
		"without categories": withCategories[:from] + withCategories[to:],
	} {
		c, err := Parse([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.Version != currentVersion {
			t.Errorf("%s: it is still version %d", name, c.Version)
		}
		if len(c.Repos) != 1 || len(c.Sources) != 2 {
			t.Errorf("%s: repositories %+v, folders %+v", name, c.Repos, c.Sources)
		}
	}
}
