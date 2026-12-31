package config

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// onWindows makes home the user's folder, with those of the others that Windows has
// somewhere else.
func onWindows(t *testing.T, home string, elsewhere map[string]string) {
	t.Helper()
	asked := knownFolder
	t.Cleanup(func() { knownFolder = asked })
	t.Setenv("USERPROFILE", home)
	knownFolder = func(id *windows.KNOWNFOLDERID) (string, error) {
		for name, of := range map[string]*windows.KNOWNFOLDERID{"home": windows.FOLDERID_Profile, "documents": windows.FOLDERID_Documents,
			"desktop": windows.FOLDERID_Desktop, "pictures": windows.FOLDERID_Pictures} {
			if of == id && (name == "home" || elsewhere[name] != "") {
				return cmp.Or(elsewhere[name], home), nil
			}
		}
		return "", errors.New("Windows has no such folder")
	}
}

func folder(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// Two people on one PC have a Spareshelf each, and each has a "Documents". Their backups are
// told apart by a name, so it cannot be the computer's for both.
func TestTheNameOfANewInstall(t *testing.T) {
	asked := accounts
	t.Cleanup(func() { accounts = asked })
	home := folder(t, filepath.Join(t.TempDir(), "ben"))
	onWindows(t, home, nil)
	for people, want := range map[int]string{0: ThisPC(), 1: ThisPC(), 2: ThisPC() + " (ben)", 5: ThisPC() + " (ben)"} {
		accounts = func() int { return people }
		if got := Default("").PC; got != want {
			t.Errorf("with %d accounts on the PC it stores its backups as %q, want %q", people, got, want)
		}
	}
	// In a home that is only this program's there is nobody else.
	t.Setenv("USERPROFILE", t.TempDir())
	if got := NewPC(); got != ThisPC() {
		t.Errorf("in a home of its own it is called %q", got)
	}
}

func TestANameThatNobodyElseHas(t *testing.T) {
	t.Setenv("USERPROFILE", filepath.Join(t.TempDir(), "ben"))
	pc := ThisPC()
	c := &Config{PC: pc, Repos: []Repo{{Name: "NAS"}, {Name: "Box", PC: "OLD-PC"}}}
	for _, x := range []struct {
		others []string
		want   string
	}{
		{nil, pc},
		{[]string{"LAPTOP"}, pc},
		{[]string{"LAPTOP", strings.ToLower(pc)}, pc + " (ben)"},
		{[]string{pc, pc + " (Ben)"}, pc + " (ben 2)"},
		{[]string{pc, pc + " (ben)", pc + " (ben 2)"}, pc + " (ben 3)"},
	} {
		if got := c.Apart(x.others); got != x.want {
			t.Errorf("beside %q it is called %q, want %q", x.others, got, x.want)
		}
	}
	// The name is one for each storage.
	for _, x := range []struct {
		repo, host string
		mine       bool
	}{{"NAS", strings.ToUpper(pc), true}, {"NAS", "OLD-PC", false}, {"Box", "old-pc", true}, {"Box", pc, false}, {"gone", pc, true}} {
		if got := c.Mine(x.repo, x.host); got != x.mine {
			t.Errorf("a backup by %s in %s is this PC's: %v, want %v", x.host, x.repo, got, x.mine)
		}
	}
}

// Whose folders those are that a stick or a storage has is seen by where they are. A PC that
// is gone had a user of a name that nobody has here.
func TestFoldersOfSomebodyElseOnThisPC(t *testing.T) {
	users := t.TempDir()
	ben := folder(t, filepath.Join(users, "ben"))
	folder(t, filepath.Join(users, "ann"))
	folder(t, filepath.Join(users, "Public"))
	t.Setenv("USERPROFILE", ben)
	for _, x := range []struct {
		paths []string
		want  bool
	}{
		{nil, false},
		{[]string{filepath.Join(users, "ann", "Documents")}, true},
		{[]string{`D:\Games`, filepath.Join(users, "ann", "Documents")}, true},
		{[]string{filepath.Join(users, "ann", "Documents"), filepath.Join(ben, "Documents")}, false},
		{[]string{filepath.Join(users, "carl", "Documents")}, false},
		{[]string{filepath.Join(users, "Public", "Documents")}, false},
		{[]string{`D:\Games`, users, filepath.Join(users, "ann")}, false},
	} {
		if got := OthersHere(x.paths); got != x.want {
			t.Errorf("%q are of somebody else here: %v, want %v", x.paths, got, x.want)
		}
	}
}

// A PC or an account that takes the place of another gets its settings with every path where
// that is here, and can say later on where something is that a backup has at its old place.
func TestTheSettingsOfAnotherPCFitHere(t *testing.T) {
	users := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{users}, parts...)...) }
	settings := func(user string, places map[string]string) *Config {
		docs := cmp.Or(places["documents"], at(user, "Documents"))
		return &Config{
			Places: places,
			Repos: []Repo{
				{Name: "Box", URL: "rclone:", Options: []string{"rclone.program=ssh -i " + filepath.ToSlash(at(user, ".ssh", "key")) + " u1@box"}},
				{Name: "Cloud", URL: at(user, "Dropbox", "backups"), Drive: &Volume{Serial: "1234-ABCD"}},
				{Name: "USB", URL: `E:\backups`, Drive: &Volume{Serial: "9999-0000"}},
			},
			Sources: []Source{
				{ID: "documents", Paths: []string{docs}, Excludes: []string{"**/node_modules", filepath.Join(docs, "Big")}},
				{ID: "pictures", Paths: []string{`D:\Photos`}}, // picked by hand
				{ID: "src-work", Paths: []string{at(user, "Work"), at("Public", "Shared")}},
				{ID: "src-attic", Archived: true, Paths: []string{filepath.Join(docs, "Attic")}},
				{ID: "src-theirs", Paths: []string{at("mum", "Letters"), at("mum", "Recipes"), at("mum", "Music"), at("mum", "Garden"), at("mum", "Taxes")}},
			},
			Keys:     &KeyVault{Items: []KeyItem{{ID: "ssh", Path: at(user, ".ssh")}, {ID: "sign", Path: filepath.Join(docs, "keys", "sign.key")}}},
			Settings: Settings{MaintenanceKey: at(user, ".ssh", "upkeep")},
		}
	}
	paths := func(c *Config) (out []string) {
		out = append(out, c.Repos[0].Options[0], c.Repos[1].URL, c.Repos[2].URL)
		for _, s := range c.Sources {
			out = append(out, s.Paths...)
			out = append(out, s.Excludes...)
		}
		for _, it := range c.Keys.Items {
			out = append(out, it.Path)
		}
		return append(out, c.Settings.MaintenanceKey)
	}

	ben, oneDrive := at("ben"), at("ben", "OneDrive", "Documents")
	want := func(docs string) []string {
		return []string{"rclone.program=ssh -i " + filepath.ToSlash(at("ben", ".ssh", "key")) + " u1@box", at("ben", "Dropbox", "backups"), `E:\backups`,
			docs, "**/node_modules", filepath.Join(docs, "Big"), `D:\Photos`, at("ben", "Work"), at("Public", "Shared"),
			filepath.Join(docs, "Attic"), at("mum", "Letters"), at("mum", "Recipes"), at("mum", "Music"), at("mum", "Garden"), at("mum", "Taxes"),
			at("ben", ".ssh"), filepath.Join(docs, "keys", "sign.key"), at("ben", ".ssh", "upkeep")}
	}
	theirs := func(user, docs string) map[string]string {
		return map[string]string{"home": at(user), "documents": docs, "desktop": at(user, "Desktop"), "pictures": at(user, "Pictures")}
	}
	for what, x := range map[string]struct {
		user      string
		places    map[string]string
		here      map[string]string // where Windows has them on this PC, if not in the user's folder
		neighbour bool              // the other one has an account on this PC too
		docs      string
	}{
		"both plain":                          {"ann", theirs("ann", at("ann", "Documents")), nil, false, at("ben", "Documents")},
		"OneDrive has them here":              {"ann", theirs("ann", at("ann", "Documents")), map[string]string{"documents": oneDrive}, false, oneDrive},
		"OneDrive had them there":             {"ann", theirs("ann", at("ann", "OneDrive - Work", "Dokumente")), nil, false, at("ben", "Documents")},
		"they were on another drive":          {"ann", theirs("ann", `D:\Papers`), nil, false, at("ben", "Documents")},
		"they are on another drive here":      {"ann", theirs("ann", at("ann", "Documents")), map[string]string{"documents": `D:\Papers`}, false, `D:\Papers`},
		"another account on this PC":          {"ann", theirs("ann", at("ann", "Documents")), nil, true, at("ben", "Documents")},
		"the same user name":                  {"ben", theirs("ben", at("ben", "Documents")), nil, false, at("ben", "Documents")},
		"the same name, and OneDrive":         {"ben", theirs("ben", at("ben", "Documents")), map[string]string{"documents": oneDrive}, false, oneDrive},
		"a copy from before it said where":    {"ann", nil, nil, false, at("ben", "Documents")},
		"such a copy, another account":        {"ann", nil, nil, true, at("ben", "Documents")},
		"such a copy, and OneDrive here":      {"ann", nil, map[string]string{"documents": oneDrive}, false, oneDrive},
		"such a copy, of the same user name":  {"ben", nil, map[string]string{"documents": oneDrive}, false, oneDrive},
		"such a copy, its things in OneDrive": {"ann", map[string]string{"documents": at("ann", "OneDrive", "Documents")}, nil, false, at("ben", "Documents")},
	} {
		if err := errors.Join(os.RemoveAll(at("ann")), os.RemoveAll(at("ben"))); err != nil {
			t.Fatal(err)
		}
		folder(t, ben)
		if x.neighbour {
			folder(t, at("ann"))
		}
		onWindows(t, ben, x.here)
		c := settings(x.user, x.places)
		was := paths(settings(x.user, x.places))
		if strings.HasPrefix(what, "such a copy") || strings.HasPrefix(what, "a copy") {
			c.Places = nil
		}
		c.Sources[0].RestBack = []RestBack{{ID: "r1"}}
		c.TakeOver()
		if c.Sources[0].RestBack != nil {
			t.Errorf("%s: what was put back on the disk of that PC counts as here", what)
		}
		if got := paths(c); !slices.Equal(got, want(x.docs)) {
			for i, p := range got {
				if p != want(x.docs)[i] {
					t.Errorf("%s: %s is %s here, want %s", what, was[i], p, want(x.docs)[i])
				}
			}
		}
		if c.Places != nil || c.Repos[1].Drive != nil && c.Repos[1].URL != was[1] || c.Repos[2].Drive == nil {
			t.Errorf("%s: %v, and the drives are %v and %v", what, c.Places, c.Repos[1].Drive, c.Repos[2].Drive)
		}
		// What was backed up there comes back to where it is here, and what is backed up here
		// from now on to where that was.
		for i, from := range was {
			if filepath.IsAbs(from) && i > 2 {
				if got := c.Here(filepath.Join(from, "x.txt")); got != filepath.Join(want(x.docs)[i], "x.txt") {
					t.Errorf("%s: x.txt of %s goes to %s", what, from, got)
				}
			}
			if to := want(x.docs)[i]; filepath.IsAbs(to) && c.Here(to) != to {
				t.Errorf("%s: %s, which is here, goes to %s", what, to, c.Here(to))
			}
		}
	}
}

// Somebody may have the settings backed up, in the folder that gets another name with the program.
func TestFoldersFollowSpareshelfsNewName(t *testing.T) {
	roaming, local := t.TempDir(), t.TempDir()
	t.Setenv("APPDATA", roaming)
	t.Setenv("LOCALAPPDATA", local)
	if did, err := FollowHome(); err != nil || len(did) != 0 {
		t.Errorf("on a new PC: %q, %v", did, err)
	}
	folder(t, filepath.Join(roaming, "Spareshelf"))
	logs := folder(t, filepath.Join(local, "FileSync", "logs")) // which could not be renamed yet
	if err := os.WriteFile(filepath.Join(logs, "filesync.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if did, err := FollowHome(); err != nil || len(did) != 0 {
		t.Errorf("before it was set up: %q, %v", did, err)
	}
	was := filepath.Join(roaming, "FileSync")
	passwords, beside := filepath.Join(local, "FileSync", "secrets"), was+" Projects"
	c := Default("")
	c.Sources = []Source{{ID: "own", Name: "Own", Category: "documents", Paths: []string{strings.ToLower(was), passwords, beside},
		Excludes: []string{filepath.Join(was, "history.jsonl"), "**/FileSync/**"}}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	check := func(when string, wantDid int, paths, excludes []string) {
		t.Helper()
		did, err := FollowHome()
		if err != nil || len(did) != wantDid {
			t.Errorf("%s: it changed %q, %v", when, did, err)
		}
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if s := c.Sources[0]; !slices.Equal(s.Paths, paths) || !slices.Equal(s.Excludes, excludes) {
			t.Errorf("%s: it is about %q without %q", when, s.Paths, s.Excludes)
		}
		if at := c.MovedTo(filepath.Join(was, "config.json")); at != filepath.Join(roaming, "Spareshelf", "config.json") {
			t.Errorf("%s: what an older backup has goes back to %s", when, at)
		}
	}
	is := filepath.Join(roaming, "Spareshelf")
	excludes := []string{filepath.Join(is, "history.jsonl"), "**/FileSync/**"}
	check("the one that was renamed", 2, []string{is, passwords, beside}, excludes)
	check("once more", 0, []string{is, passwords, beside}, excludes)
	if err := os.Rename(filepath.Join(local, "FileSync"), filepath.Join(local, "Spareshelf")); err != nil {
		t.Fatal(err)
	}
	check("the other one later", 1, []string{is, filepath.Join(local, "Spareshelf", "secrets"), beside}, excludes)
}

// The PC before had taken the place of one before that, and the storage has backups from the
// time of each of them.
func TestAPCThatWasReplacedTwice(t *testing.T) {
	users := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{users}, parts...)...) }
	c := &Config{Sources: []Source{{ID: "documents", Paths: []string{at("ann", "Documents")}}}}
	for _, pc := range []struct{ user, docs string }{
		{"bob", at("bob", "OneDrive", "Documents")}, {"carl", at("carl", "Documents")}, {"bob", `D:\Papers`},
	} {
		data, err := c.ForStick()
		if err != nil {
			t.Fatal(err)
		}
		if c, err = Parse(data); err != nil {
			t.Fatal(err)
		}
		if len(c.Moved) == 0 { // the first one, which is not this process's own
			c.Places = map[string]string{"home": at("ann"), "documents": at("ann", "Documents")}
		}
		onWindows(t, folder(t, at(pc.user)), map[string]string{"documents": pc.docs})
		c.TakeOver()
	}
	if got := c.Sources[0].Paths[0]; got != `D:\Papers` {
		t.Fatalf("Documents is %s in the end", got)
	}
	c.Sources = nil // so that nothing but what was written down says it
	for from, want := range map[string]string{
		at("ann", "Documents", "a.txt"): `D:\Papers\a.txt`, at("bob", "OneDrive", "Documents", "a.txt"): `D:\Papers\a.txt`,
		at("carl", "Documents", "a.txt"): `D:\Papers\a.txt`, `D:\Papers\a.txt`: `D:\Papers\a.txt`,
		at("ann", "Work", "b.txt"): at("bob", "Work", "b.txt"), at("carl", "Work", "b.txt"): at("bob", "Work", "b.txt"),
		at("bob", "Work", "b.txt"): at("bob", "Work", "b.txt"), `E:\c.txt`: `E:\c.txt`,
	} {
		if got := c.Here(from); got != want {
			t.Errorf("%s is %s here, want %s, by %v", from, got, want, c.Moved)
		}
	}
}

func TestHomeForMovesOnlyAMissingUsersFolder(t *testing.T) {
	users := t.TempDir()
	home := folder(t, filepath.Join(users, "me"))
	folder(t, filepath.Join(users, "present"))
	t.Setenv("USERPROFILE", home)
	for in, want := range map[string]string{
		filepath.Join(users, "gone", ".ssh", "id"):    filepath.Join(home, ".ssh", "id"),
		filepath.Join(users, "present", ".ssh", "id"): filepath.Join(users, "present", ".ssh", "id"),
		filepath.Join(home, ".ssh", "id"):             filepath.Join(home, ".ssh", "id"),
		filepath.Join(users, "Public", "id"):          filepath.Join(users, "Public", "id"),
		filepath.Join(users, "gone"):                  filepath.Join(users, "gone"),
		`D:\keys\id`:                                  `D:\keys\id`,
	} {
		if got := HomeFor(in); got != want {
			t.Errorf("HomeFor(%s) = %s, want %s", in, got, want)
		}
	}
}

// The key that storage is reached with is put back into this user's folder, so
// the command that names it has to follow. A user's name can have a space in it.
func TestTheCommandStorageIsReachedWithFollowsItsKey(t *testing.T) {
	users := t.TempDir()
	home := filepath.Join(users, "Jane Doe")
	t.Setenv("USERPROFILE", home)
	folder(t, filepath.Join(users, "someone")) // whose folder is on this PC
	at := func(user string) string { return filepath.ToSlash(filepath.Join(users, user)) }
	for _, c := range []struct{ was, want string }{ // want is "" where nothing is to change
		{"rclone.program=ssh -p23 -i " + at("sam") + "/.ssh/key -o BatchMode=yes u1@box",
			`rclone.program=ssh -p23 -i "` + at("Jane Doe") + `/.ssh/key" -o BatchMode=yes u1@box`},
		{`rclone.program=ssh -i "` + filepath.Join(users, "sam", "my keys", "key") + `" u1@box`,
			`rclone.program=ssh -i "` + filepath.Join(home, "my keys", "key") + `" u1@box`},
		{"rclone.program=ssh -i " + at("someone") + "/.ssh/key u1@box", ""},
		{"rclone.program=ssh -i D:/keys/key u1@box", ""},
		{"rclone.program=ssh -i ~/.ssh/key u1@box", ""},
		{"rest.connections=5", ""},
	} {
		if got, want := InOption(c.was, HomeFor), cmp.Or(c.want, c.was); got != want {
			t.Errorf("%s\nbecomes %s\nwant    %s", c.was, got, want)
		}
	}
}
