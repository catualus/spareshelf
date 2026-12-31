package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/storage"
)

// drivesHere has storage be on these drives today, by its name, and those drives that are
// named together be one disk: "E: F:". Any other drive that the settings know is not here.
func drivesHere(t *testing.T, on map[string]string, disks ...string) {
	t.Helper()
	oldDrive, oldDisk, oldShare := driveToday, sameDisk, sharedAs
	t.Cleanup(func() { driveToday, sameDisk, sharedAs = oldDrive, oldDisk, oldShare })
	sharedAs = func(string) string { return "" }
	driveToday = func(r config.Repo) (letter, absent string) {
		if on[r.Name] == "" && r.Drive != nil {
			return "", "the drive " + r.Drive.Label
		}
		return on[r.Name], ""
	}
	sameDisk = func(a, b string) bool {
		return a == b || slices.ContainsFunc(disks, func(d string) bool { return strings.Contains(d, a) && strings.Contains(d, b) })
	}
}

// inWords is a row of Home's copies as short as it can be put, with a star at what is away
// from home: "Letters, Work: 3 [box* USB] NAS none".
func (r CopiesRow) inWords() string {
	var names []string
	for _, f := range r.Folders {
		names = append(names, f.Name)
	}
	s := strings.Join(names, ", ")
	if r.Archived {
		s += " (archived)"
	}
	if r.Bulk {
		s += " (bulk)"
	}
	if r.Missing != "" {
		s += " (" + r.Missing + " missing)"
	}
	s += fmt.Sprintf(": %d [", r.Count)
	for i, in := range r.In {
		if i > 0 {
			s += " "
		}
		if s += in.Repo; in.Away {
			s += "*"
		}
	}
	s += "]"
	for _, out := range r.Out {
		s += strings.TrimRight(" "+out.Repo+" "+out.Why+" "+out.With, " ")
	}
	return s
}

// Three copies, on two devices, one of them somewhere else: whoever relies on that has to
// be told of no copy that is not there, and of no two that are lost together.
func TestCopiesAreCounted(t *testing.T) {
	network(t, nil)
	drivesHere(t, map[string]string{"USB": "E:", "Second": "F:", "on Z:": "Z:"}, "E: F:")
	// Z: and Y: are folders on the NAS, which Windows was given letters for.
	sharedAs = func(letter string) string {
		return map[string]string{"Z:": `\\LocalHost\more`, "Y:": `\\localhost\films`}[letter]
	}
	cfg := &config.Config{
		Repos: []config.Repo{
			{Name: "box", URL: "sftp:me@box.example.com:/backups"},
			{Name: "on Z:", URL: `Z:\Backups`},
			{Name: "USB", URL: `E:\Backups`, Drive: &config.Volume{Serial: "1"}},
			{Name: "Second", URL: `F:\Backups`, Drive: &config.Volume{Serial: "2"}},
			{Name: "Drawer", URL: `G:\Backups`, Drive: &config.Volume{Serial: "3"}},
			{Name: "NAS", URL: `\\localhost\backups`},
			{Name: "NAS too", URL: `\\LOCALHOST\more`},
			{Name: "Cat's", URL: "sftp:me@cat.example.com:/mine", LentBy: "Cat"},
			{Name: "gone", URL: "sftp:me@ann.example.com:/mine", LentBy: "Ann", TakenBack: &config.TakenBack{}},
		},
		Categories: []config.Category{{ID: "docs", Repo: "box", Priority: config.PriorityNormal}},
	}
	folder := func(name, path string) config.Source {
		return config.Source{ID: name, Name: name, Category: "docs", Paths: []string{path}, Enabled: true}
	}
	good := func(names ...string) (out []report.Copy) {
		for _, name := range names {
			out = append(out, report.Copy{Repo: name, LastOK: true, LastGood: time.Now(), Gone: name == "gone"})
		}
		return out
	}
	but := func(c report.Copy, change func(*report.Copy)) report.Copy { change(&c); return c }
	never := func(name string) report.Copy { return report.Copy{Repo: name, NeverRun: true, Overdue: true} }

	for _, x := range []struct {
		what   string
		src    config.Source
		copies []report.Copy
		want   string
	}{
		{"one away from home", folder("Letters", `D:\Letters`), good("box"), "Letters: 2 [box*]"},
		{"the rule", folder("Letters", `D:\Letters`), good("box", "USB"), "Letters: 3 [box* USB]"},
		{"no storage at all", folder("Letters", `D:\Letters`), good(""), "Letters: 1 []"},
		{"somebody else's", folder("Letters", `D:\Letters`), good("Cat's"), "Letters: 2 [Cat's*]"},
		{"taken back", folder("Letters", `D:\Letters`), good("gone", "USB"), "Letters: 2 [USB]"},

		{"none made yet", folder("Letters", `D:\Letters`), append(good("box"), never("USB")), "Letters: 2 [box*] USB none"},
		{"none that worked", folder("Letters", `D:\Letters`),
			append(good("box"), report.Copy{Repo: "USB", LastRun: time.Now()}), "Letters: 2 [box*] USB none"},
		{"too old", folder("Letters", `D:\Letters`),
			append(good("USB"), but(good("box")[0], func(c *report.Copy) { c.Overdue = true })), "Letters: 2 [USB] box late"},
		// It failed today, and there is one of yesterday.
		{"new enough all the same", folder("Letters", `D:\Letters`),
			append(good("USB"), but(good("box")[0], func(c *report.Copy) { c.LastOK = false })), "Letters: 3 [USB box*]"},
		{"in a drawer", folder("Letters", `D:\Letters`),
			append(good("box"), but(good("Drawer")[0], func(c *report.Copy) { c.Absent = "the drive BACKUP" })), "Letters: 3 [box* Drawer]"},

		{"two on one disk", folder("Letters", `D:\Letters`), good("USB", "Second"), "Letters: 2 [USB] Second with USB"},
		{"two on one NAS", folder("Letters", `D:\Letters`), good("NAS", "NAS too"), "Letters: 2 [NAS] NAS too with NAS"},
		// The first of the two is too old, and it is the other that counts.
		{"the good one of two on a disk", folder("Letters", `D:\Letters`),
			append([]report.Copy{but(good("USB")[0], func(c *report.Copy) { c.Overdue = true })}, good("Second")...), "Letters: 2 [Second] USB with Second"},
		{"on the disk that the folder is on", folder("Photos", `F:\Photos`), good("USB", "box"), "Photos: 2 [box*] USB here"},
		// No backup changes that, so it is said before there is one.
		{"on the disk that the folder is on, one day", folder("Photos", `F:\Photos`), append(good("box"), never("USB")), "Photos: 2 [box*] USB here"},
		{"on the NAS that the folder is on", folder("Films", `\\Localhost\films`), good("NAS", "box"), "Films: 2 [box*] NAS here"},
		{"and the folder has a letter", folder("Films", `y:\Films`), good("NAS", "box"), "Films: 2 [box*] NAS here"},
		{"and both have one", folder("Films", `Y:\Films`), good("on Z:", "USB"), "Films: 2 [USB] on Z: here"},
		{"and the storage has one", folder("Films", `\\localhost\films`), good("on Z:"), "Films: 1 [] on Z: here"},
		{"two on one NAS, one of them with a letter", folder("Letters", `D:\Letters`), good("NAS", "on Z:"), "Letters: 2 [NAS] on Z: with NAS"},
		{"on a NAS, with a letter", folder("Letters", `D:\Letters`), good("on Z:", "USB"), "Letters: 3 [on Z: USB]"},
		{"one of its folders is there too", config.Source{ID: "Both", Name: "Both", Category: "docs", Enabled: true,
			Paths: []string{`D:\One`, `e:/Two`}}, good("USB"), "Both: 1 [] USB here"},

		{"switched off", config.Source{ID: "Off", Name: "Off", Category: "docs", Paths: []string{`D:\Off`}}, good("box"), ""},
		{"nobody's", config.Source{ID: "Off", Name: "Off"}, nil, ""},
		{"archived", config.Source{ID: "Old", Name: "Old", Category: "docs", Paths: []string{`D:\Old`}, Enabled: true, Archived: true,
			ArchiveSnapshot: "a1"}, good("box", "USB"), "Old (archived): 1 [box*]"},
		{"archived twice", config.Source{ID: "Old", Name: "Old", Category: "docs", Paths: []string{`E:\Old`}, Archived: true,
			ArchiveSnapshot: "a1", ArchivedAlso: map[string]string{"USB": "b2"}}, good("box", "USB"), "Old (archived): 2 [box* USB]"},
		{"archived to one disk twice", config.Source{ID: "Old", Name: "Old", Repo: "USB", Paths: []string{`D:\Old`}, Archived: true,
			ArchiveSnapshot: "a1", ArchivedAlso: map[string]string{"Second": "b2"}}, good("USB", "Second"), "Old (archived): 1 [USB] Second with USB"},
		// Its backups may have been all deleted since, but not that one: see LoseArchive.
		{"archived, and the history knows of none", config.Source{ID: "Old", Name: "Old", Category: "docs", Paths: []string{`D:\Old`},
			Archived: true, ArchiveSnapshot: "a1"}, []report.Copy{never("box")}, "Old (archived): 1 [box*]"},
		{"archived long ago", config.Source{ID: "Old", Name: "Old", Category: "docs", Paths: []string{`D:\Old`}, Archived: true}, good("box"), ""},
		{"bulk", config.Source{ID: "Games", Name: "Games", Category: "docs", Paths: []string{`D:\Games`}, Enabled: true,
			Priority: config.PriorityBulk}, good("box"), "Games (bulk): 2 [box*]"},
	} {
		cfg.Sources = []config.Source{x.src}
		var got []string
		for _, r := range copies(cfg, []report.Protection{{SourceID: x.src.ID, Copies: x.copies}}) {
			got = append(got, r.inWords())
		}
		if s := strings.Join(got, "; "); s != x.want {
			t.Errorf("%s: %q, want %q", x.what, s, x.want)
		}
	}
}

// What Home advises has to help: no second storage for folders that go to two already and
// were only not backed up there yet, and none that would be one copy more by name alone.
func TestWhatOneCopyMoreTakes(t *testing.T) {
	network(t, nil)
	drivesHere(t, map[string]string{"USB": "E:", "Second": "F:"}, "E: F:")
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp:me@box.example.com:/backups"},
		{Name: "USB", URL: `E:\Backups`},
		{Name: "Second", URL: `F:\Backups`},
		{Name: "NAS", URL: `\\localhost\backups`},
		{Name: "Cat's", URL: "sftp:me@cat.example.com:/mine", LentBy: "Cat"},
		{Name: "the server's", URL: "sftp:me@server.example.com:/db", External: true},
		{Name: "gone", URL: "sftp:me@ann.example.com:/mine", LentBy: "Ann", TakenBack: &config.TakenBack{}},
	}}
	good := func(name string) report.Copy { return report.Copy{Repo: name, LastOK: true, LastGood: time.Now()} }
	never := func(name string) report.Copy { return report.Copy{Repo: name, NeverRun: true} }
	late := func(name string) report.Copy { c := good(name); c.Overdue = true; return c }

	for _, x := range []struct {
		what   string
		path   string
		copies []report.Copy
		want   string // how many there are and will be, a star at each that counts one away from home, and what could have one more
	}{
		{"one storage", `D:\Letters`, []report.Copy{good("box")}, "2* 2* USB Second NAS Cat's"},
		{"one at home", `D:\Letters`, []report.Copy{good("NAS")}, "2 2 box USB Second Cat's"},
		{"the second is still to come", `D:\Letters`, []report.Copy{good("USB"), never("box")}, "2 3* NAS Cat's"},
		{"the second is too old", `D:\Letters`, []report.Copy{good("box"), late("NAS")}, "2* 3* USB Second Cat's"},
		{"two to come that are one", `D:\Letters`, []report.Copy{never("USB"), never("Second")}, "1 2 box NAS Cat's"},
		{"where the folder is itself", `E:\Letters`, []report.Copy{never("USB"), good("box")}, "2* 2* NAS Cat's"},
		{"what was taken back", `D:\Letters`, []report.Copy{{Repo: "gone", Gone: true}}, "1 1 box USB Second NAS Cat's"},
		{"everywhere", `D:\Letters`, []report.Copy{good("box"), good("USB"), good("NAS"), good("Cat's")}, "5* 5*"},
	} {
		src := config.Source{ID: "s", Name: "Letters", Paths: []string{x.path}, Enabled: true, Repo: x.copies[0].Repo}
		for _, c := range x.copies[1:] {
			src.Also = append(src.Also, c.Repo)
		}
		row := copiesOf(cfg, devicesOf(cfg), src, report.Protection{Copies: x.copies})
		star := map[bool]string{true: "*"}
		got := fmt.Sprintf("%d%s %d%s", row.Count, star[row.Away], row.Once, star[row.OnceAway])
		for _, m := range row.More {
			got += " " + m.Repo
		}
		if got != x.want {
			t.Errorf("%s: %q, want %q", x.what, got, x.want)
		}
	}
	// There is nothing of it here to back up anywhere else.
	old := config.Source{ID: "s", Name: "Old", Repo: "box", Archived: true, ArchiveSnapshot: "a1"}
	row := copiesOf(cfg, devicesOf(cfg), old, report.Protection{Copies: []report.Copy{good("box")}})
	if row.Once != 1 || !row.OnceAway || row.More == nil || len(row.More) != 0 {
		t.Errorf("of an archived folder: %+v", row)
	}
}

// What might not come back is no copy: a backup in storage that a check found damaged, one
// that was made while a part of the folder was somewhere else, and the folder itself on a
// drive that is not plugged in. It is one again once that is put right, and Home says so.
func TestWhatIsNoCopy(t *testing.T) {
	newProfile(t)
	network(t, nil)
	drivesHere(t, map[string]string{"USB": "E:", "Second": "F:"}, "E: F:")
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp:me@box.example.com:/backups"},
		{Name: "bad", URL: "sftp:me@bad.example.com:/backups"},
		{Name: "USB", URL: `E:\Backups`},
		{Name: "Second", URL: `F:\Backups`},
		{Name: "worse", URL: "sftp:me@worse.example.com:/backups"},
	}}
	spoiled("bad", "Second", "worse")
	spoiled("box")
	mended("box")

	good := func(name string) report.Copy { return report.Copy{Repo: name, LastOK: true, LastGood: time.Now()} }
	but := func(c report.Copy, change func(*report.Copy)) report.Copy { change(&c); return c }
	part := func(c *report.Copy) { c.Good.Missing = []string{`D:\Letters\Old`} }
	late := func(c *report.Copy) { c.Overdue = true }
	gone := func(c *report.Copy) { c.Vanished = true }
	for _, x := range []struct {
		what     string
		archived string // the storages that it is archived in, if it is
		missing  string
		copies   []report.Copy
		want     string // with how many there will be, and what could have one more
	}{
		{"a check found damage", "", "", []report.Copy{good("box"), good("bad")}, "Letters: 2 [box*] bad damaged; 3*; USB"},
		{"and that is all there is", "", "", []report.Copy{good("bad")}, "Letters: 1 [] bad damaged; 2*; box USB"},
		{"damaged, and nothing there yet", "", "", []report.Copy{good("box"), {Repo: "bad", NeverRun: true}}, "Letters: 2 [box*] bad damaged; 3*; USB"},
		// The one that is sound counts, whichever of them the folder goes to first.
		{"beside a sound one", "", "", []report.Copy{good("Second"), good("USB")}, "Letters: 2 [USB] Second with USB; 2; box"},
		{"without a part of it", "", "", []report.Copy{good("box"), but(good("USB"), part)}, "Letters: 2 [box*] USB part; 3*; "},
		{"without a part of it, and too old", "", "", []report.Copy{good("box"), but(but(good("USB"), part), late)}, "Letters: 2 [box*] USB late; 3*; "},
		// Some files that it left out are told of in Folders. Here they are most of it.
		{"without some of its files", "", "", []report.Copy{good("box"), but(good("USB"), func(c *report.Copy) { c.Partial = true })},
			"Letters: 3 [box* USB]; 3*; "},

		// Another PC can delete them, or a NAS be set back to what it was. An older one is one.
		{"all of them are gone from there", "", "", []report.Copy{good("box"), {Repo: "USB", NeverRun: true, Vanished: true}}, "Letters: 2 [box*] USB gone; 3*; "},
		{"the newest are gone from there", "", "", []report.Copy{good("box"), but(good("USB"), gone)}, "Letters: 3 [box* USB]; 3*; "},
		{"the newest are, and the last one left is old", "", "", []report.Copy{good("box"), but(but(good("USB"), gone), late)},
			"Letters: 2 [box*] USB late; 3*; "},

		{"it is not here itself", "", report.AllMissing, []report.Copy{good("box")}, "Letters (all missing): 1 [box*]; 2*; USB"},
		{"not all of it is here", "", report.SomeMissing, []report.Copy{good("box")}, "Letters (some missing): 1 [box*]; 2*; USB"},
		{"nor is there a backup", "", report.AllMissing, []report.Copy{{Repo: "box", NeverRun: true}}, "Letters (all missing): 0 [] box none; 2*; USB"},
		// There is nothing here to make a newer one of, and the old one is all there is.
		{"it is not here, and its backup is old", "", report.AllMissing, []report.Copy{but(good("box"), late)}, "Letters (all missing): 1 [box*]; 2*; USB"},
		{"not all of it is here, and its backup is old", "", report.SomeMissing, []report.Copy{but(good("box"), late)}, "Letters (some missing): 0 [] box late; 2*; USB"},
		// A PC that was set up in the place of another has not looked into that yet.
		{"nobody has looked", "", report.AllMissing, []report.Copy{{Repo: "box", NeverRun: true, Unread: true}, good("USB")},
			"Letters (all missing): 1 [USB] box unread; 3*; "},

		{"archived, and one is damaged", "box bad", "", []report.Copy{good("box"), good("bad")}, "Letters (archived): 1 [box*] bad damaged; 2*; "},
		{"archived, and the only one is damaged", "bad", "", []report.Copy{good("bad")}, "Letters (archived): 0 [] bad damaged; 1*; "},
	} {
		src := config.Source{ID: "s", Name: "Letters", Paths: []string{`D:\Letters`, `D:\More`}, Enabled: true, Repo: x.copies[0].Repo}
		for _, c := range x.copies[1:] {
			src.Also = append(src.Also, c.Repo)
		}
		for i, name := range strings.Fields(x.archived) {
			src.Archived = true
			if i == 0 {
				src.ArchiveSnapshot = "a1"
				continue
			}
			src.ArchivedAlso = map[string]string{name: "b2"}
		}
		cfg.Sources = []config.Source{src}
		rows := copies(cfg, []report.Protection{{SourceID: "s", Missing: x.missing, Copies: x.copies}})
		if len(rows) != 1 {
			t.Errorf("%s: %+v", x.what, rows)
			continue
		}
		var more []string
		for _, m := range rows[0].More {
			more = append(more, m.Repo)
		}
		star := map[bool]string{true: "*"}
		if got := fmt.Sprintf("%s; %d%s; %s", rows[0].inWords(), rows[0].Once, star[rows[0].OnceAway], strings.Join(more, " ")); got != x.want {
			t.Errorf("%s: %q, want %q", x.what, got, x.want)
		}
	}
}

// A folder on a drive that is not plugged in is not here, and neither is all of one that has
// a part of it there. A NAS that is off takes most of a minute to be missed, and Home does
// not wait for that every time a backup has ended.
func TestFoldersThatAreNotHere(t *testing.T) {
	network(t, nil)
	a, home := freshPC(t, "Attic", "Letters", "Work", "Old")
	if err := os.RemoveAll(filepath.Join(home, "Attic")); err != nil {
		t.Fatal(err)
	}
	far := filepath.Join(home, "far")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{{Name: "Here", URL: filepath.Join(home, "here")}}
		c.Categories[0].Repo = "Here"
		for i := range c.Sources {
			switch s := &c.Sources[i]; s.Name {
			case "Letters":
				s.Paths = append(s.Paths, filepath.Join(home, "Attic"))
			case "Old":
				s.Enabled, s.Paths = false, []string{filepath.Join(home, "no such folder")}
			case "Work":
				s.Paths = []string{far}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	missing := func() string {
		t.Helper()
		var got []string
		for _, p := range a.buildDashboard(true).Protection {
			got = append(got, strings.TrimSpace(p.Name+" "+p.Missing))
		}
		slices.Sort(got)
		return strings.Join(got, ", ")
	}

	stat, within := askFolder, hereWithin
	t.Cleanup(func() { askFolder, hereWithin = stat, within })
	hereWithin = 20 * time.Millisecond
	answers, asked := make(chan error), 0
	askFolder = func(dir string) error {
		if dir != far {
			return stat(dir)
		}
		asked++
		return <-answers
	}
	const others = "Attic all, Letters some, Old, "
	if got := missing(); got != others+"Work" {
		t.Errorf("before there is an answer: %s", got)
	}
	if got := missing(); got != others+"Work" || asked != 1 {
		t.Errorf("asked again: %s, and Windows was asked %d times", got, asked)
	}
	// Folders and Free up space ask for the same, and each of them asked on its own, one folder
	// after the other.
	begun := time.Now()
	if v := sourceView(t, a, configIDFor(t, a, "Work")); v.Missing || asked != 1 {
		t.Errorf("Folders says that it is missing: %v, and Windows was asked %d times", v.Missing, asked)
	}
	if took := time.Since(begun); took > 5*time.Second {
		t.Errorf("Folders came after %s", took)
	}
	if v := sourceView(t, a, configIDFor(t, a, "Letters")); v.Missing || !slices.Equal(v.MissingPaths, []string{filepath.Join(home, "Attic")}) {
		t.Errorf("Folders says that %q of it are missing, and that all is: %v", v.MissingPaths, v.Missing)
	}
	if v := sourceView(t, a, configIDFor(t, a, "Attic")); !v.Missing || v.MissingPaths != nil {
		t.Errorf("Folders says that it is missing: %v, and lists %q", v.Missing, v.MissingPaths)
	}
	// comes is what Windows says at last, and whether Home is told that it was wrong until then.
	comes := func(err error, gone, news bool) {
		t.Helper()
		of := func() uint64 {
			dashboardCache.mu.Lock()
			defer dashboardCache.mu.Unlock()
			return dashboardCache.gen
		}
		was := of()
		answers <- err
		waitFor(t, func() bool {
			whereabouts.Lock()
			defer whereabouts.Unlock()
			return whereabouts.open[far] == nil && whereabouts.yes[far] == gone
		})
		if news {
			waitFor(t, func() bool { return of() > was })
		} else if time.Sleep(20 * time.Millisecond); of() != was {
			t.Error("Home was told to read again what it says already")
		}
	}
	// again has it be asked for another time. An answer is good for as long as it took.
	again := func() {
		whereabouts.Lock()
		defer whereabouts.Unlock()
		clear(whereabouts.until)
	}
	comes(os.ErrNotExist, true, true)
	if got := missing(); got != others+"Work all" || asked != 1 {
		t.Errorf("with the answer that came late: %s, and Windows was asked %d times", got, asked)
	}
	if v := sourceView(t, a, configIDFor(t, a, "Work")); !v.Missing {
		t.Error("Folders doesn't say that it is missing")
	}
	again()
	if got := missing(); got != others+"Work all" || asked != 2 {
		t.Errorf("while it is asked for again: %s, and Windows was asked %d times", got, asked)
	}
	comes(os.ErrNotExist, true, false)
	again()
	missing()
	// One that may not be looked at is there.
	comes(os.ErrPermission, false, true)
	if got := missing(); got != others+"Work" {
		t.Errorf("once it is there again: %s", got)
	}
}

// How big a folder is stays what it was, also on nights when nothing in it has changed and on
// one when its backup fails. Such a run says nothing of a size, and Home, Folders and Free up
// space took that for a folder with nothing in it.
func TestAFolderInWhichNothingChanges(t *testing.T) {
	network(t, nil)
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	id := configIDFor(t, a, "Films")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{{Name: "Here", URL: filepath.Join(home, "here")}, {Name: "USB", URL: filepath.Join(home, "usb")}}
		c.Categories[0].Repo, c.Categories[0].Also = "Here", []string{"USB"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const size = 900 << 30
	at := time.Now().Add(-72 * time.Hour)
	run := func(r history.Run) {
		at = at.Add(24 * time.Hour)
		r.Started, r.Action, r.SourceID, r.Repo = at, history.ActionBackup, id, "Here"
		recordRun(r)
	}
	for _, night := range []struct {
		what string
		run  history.Run
	}{
		{"the first", history.Run{Outcome: history.OutcomeSuccess, SnapshotID: "a1", Files: 3, BytesTotal: size}},
		{"nothing has changed", history.Run{Outcome: history.OutcomeSuccess, SnapshotID: "a1", Unchanged: true}},
		{"the storage is off", history.Run{Outcome: history.OutcomeFailed, ErrorMessage: "gave no answer"}},
	} {
		run(night.run)
		v := a.buildDashboard(true)
		if len(v.Copies) != 1 || v.Copies[0].Folders[0].Bytes != size || v.Protection[0].BytesTotal != size || v.ReclaimableByes != size {
			t.Errorf("%s: Home has %+v, and would free %d", night.what, v.Copies, v.ReclaimableByes)
		}
		if v := sourceView(t, a, id); v.Bytes != size || v.Files != 3 {
			t.Errorf("%s: Folders has %d bytes in %d files", night.what, v.Bytes, v.Files)
		}
	}
}

// Folders with the same copies are one line, and the first line is of what would be lost
// first: what cannot be replaced, with the fewest copies, and none of them away from home.
func TestFoldersWithTheSameCopiesAreOneLine(t *testing.T) {
	network(t, nil)
	drivesHere(t, map[string]string{"USB": "E:"})
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp:me@box.example.com:/backups"},
		{Name: "USB", URL: `E:\Backups`},
	}, Categories: []config.Category{{ID: "docs", Name: "Documents", Repo: "box"}}}
	var stand []report.Protection
	for _, f := range []struct {
		name string
		p    config.Priority
		in   string
	}{
		{"Games", config.PriorityBulk, ""},
		{"Letters", config.PriorityNormal, "box USB"},
		{"Web", config.PriorityNormal, "box"},
		{"Photos", config.PriorityCritical, "box USB"},
		{"Films", config.PriorityNormal, "USB"},
		{"Music", config.PriorityNormal, "USB"},
		{"Work", config.PriorityNormal, "box"},
		{"Attic", config.PriorityNormal, "box"},
		{"New", config.PriorityNormal, ""},
		{"Away", config.PriorityNormal, "box"}, // the drive it is on is somewhere else
	} {
		src := config.Source{ID: "id of " + f.name, Name: f.name, Category: "docs", Priority: f.p, Paths: []string{`D:\` + f.name}, Enabled: true}
		if f.in != "box" {
			src.Repo = "USB"
		}
		cfg.Sources = append(cfg.Sources, src)
		p := report.Protection{SourceID: src.ID, BytesTotal: int64(len(stand))}
		for name := range strings.FieldsSeq(f.in) {
			p.Copies = append(p.Copies, report.Copy{Repo: name, LastOK: true, LastGood: time.Now()})
		}
		if f.name == "Away" {
			p.Missing = report.AllMissing
		}
		stand = append(stand, p)
	}
	rows := copies(cfg, stand)
	var got []string
	for _, r := range rows {
		got = append(got, r.inWords())
	}
	want := []string{"New: 1 []", "Away (all missing): 1 [box*]", "Films, Music: 2 [USB]", "Web, Work, Attic: 2 [box*]", "Letters, Photos: 3 [box* USB]", "Games (bulk): 1 []"}
	if !slices.Equal(got, want) {
		t.Fatalf("Home has\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Home advises storage for one more copy only as far as they fit there, and says what
	// decides where they go: their category, or a choice of their own.
	if f := rows[3].Folders; !slices.Equal(f, []CopiedFolder{{"id of Web", "Web", 2, "Documents"}, {"id of Work", "Work", 6, "Documents"}, {"id of Attic", "Attic", 7, "Documents"}}) {
		t.Errorf("of those that go along with their category: %+v", f)
	}
	if f := rows[2].Folders; !slices.Equal(f, []CopiedFolder{{"id of Films", "Films", 4, ""}, {"id of Music", "Music", 5, ""}}) {
		t.Errorf("of those with a choice of their own: %+v", f)
	}
	if rows := copies(&config.Config{}, nil); rows == nil || len(rows) != 0 {
		t.Errorf("without folders there are %#v, and the page reads a list", rows)
	}
}

// Home knows of a backup as soon as it has ended, and of a change as soon as it is made,
// however long the storage takes to say how full it is.
func TestHomeCountsAtOnce(t *testing.T) {
	network(t, nil)
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	drivesHere(t, map[string]string{"Here": "X:", "USB": "X:"}) // not the one that the folder is on

	was, asked := dashboardCache, make(chan struct{})
	dashboardCache = &cache[DashboardView]{ttl: time.Hour, quick: a.standing, load: func() DashboardView {
		v := a.buildDashboard(true)
		<-asked
		return v
	}}
	t.Cleanup(func() {
		close(asked)
		waitFor(t, func() bool { _, loading, _ := dashboardCache.get(); return !loading })
		dashboardCache.turn.Lock() // the last look at the history, which goes away with this PC
		defer dashboardCache.turn.Unlock()
		dashboardCache = was
	})
	dashboardCache.seed(a.buildDashboard(true))
	says := func(want ...string) {
		t.Helper()
		var got []string
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			got = nil
			for _, r := range a.Dashboard().Copies {
				got = append(got, r.inWords())
			}
			if slices.Equal(got, want) {
				return
			}
		}
		t.Fatalf("Home has %q, want %q", got, want)
	}

	says("Letters: 1 [] Here none")
	backUp(t, a, "Letters")
	says("Letters: 2 [Here]")
	if msg := a.SetSourceStorage(configIDFor(t, a, "Letters"), []string{"Here", "USB"}); msg != "" {
		t.Fatal(msg)
	}
	says("Letters: 2 [Here] USB with Here")
	if msg := a.SetStorageKept("Here", "away"); msg != "" {
		t.Fatal(msg)
	}
	says("Letters: 2 [Here*] USB with Here")
	if msg := a.SetSourceEnabled(configIDFor(t, a, "Letters"), false); msg != "" {
		t.Fatal(msg)
	}
	says()
}

// A folder with a backup in one storage has its first one still to come in the other, and
// Home is not to call that a copy that is missing. Nothing comes by itself for a folder that
// has no schedule, or that is not on this PC.
func TestTheCopiesThatAreStillToCome(t *testing.T) {
	network(t, nil)
	a, home := freshPC(t, "Attic", "Letters", "New", "Work")
	if err := os.RemoveAll(filepath.Join(home, "Attic")); err != nil {
		t.Fatal(err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{{Name: "Here", URL: filepath.Join(home, "here")}, {Name: "USB", URL: filepath.Join(home, "usb")}}
		c.Categories[0].Repo, c.Categories[0].Also = "Here", []string{"USB"}
		for i := range c.Sources {
			if c.Sources[i].Name != "Work" {
				c.Sources[i].Schedule = "04:00"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Attic", "Letters", "Work"} {
		recordRun(history.Run{Started: time.Now(), Action: history.ActionBackup, SourceID: configIDFor(t, a, name), Repo: "Here",
			Outcome: history.OutcomeSuccess})
	}

	var got []string
	for _, p := range a.buildDashboard(true).Protection {
		s := p.Name
		if p.Waiting {
			s += " waits"
		}
		for _, c := range p.Copies {
			if c.Waiting {
				s += " " + c.Repo
			}
		}
		got = append(got, s)
	}
	slices.Sort(got)
	if want := []string{"Attic", "Letters USB", "New waits Here USB", "Work"}; !slices.Equal(got, want) {
		t.Errorf("a first backup is still to come for %q, want %q", got, want)
	}
}

// What a nickname of ssh's stands for takes a run of ssh to find out. Home asked for every
// folder that goes there, which with a hundred of them was seconds after every backup.
func TestANicknameIsAskedForOnce(t *testing.T) {
	network(t, map[string]string{"hetzner": "u1.example.com"})
	drivesHere(t, nil)
	stands, asked := storage.SSHHost, 0
	storage.SSHHost = func(host string) string { asked++; return stands(host) }
	cfg := &config.Config{Repos: []config.Repo{{Name: "box", URL: "sftp:hetzner:backups"}, {Name: "far", URL: "sftp:me@far.example.com:/backups"}}}
	var stand []report.Protection
	for i := range 100 {
		id := fmt.Sprint("folder ", i)
		cfg.Sources = append(cfg.Sources, config.Source{ID: id, Name: id, Repo: "far", Paths: []string{`D:\` + id}, Enabled: true})
		stand = append(stand, report.Protection{SourceID: id, Copies: []report.Copy{{Repo: "far", LastOK: true, LastGood: time.Now()}}})
	}
	rows := copies(cfg, stand)
	if len(rows) != 1 || len(rows[0].Folders) != 100 || !slices.Equal(rows[0].More, []CopyIn{{Repo: "box", Away: true}}) {
		t.Errorf("a hundred folders are on Home as %+v", rows)
	}
	if asked != 1 {
		t.Errorf("ssh was asked %d times what one nickname stands for", asked)
	}
}

// Something comes back in minutes from a drive in this PC, a little later from the server
// next to it, and perhaps in a night from the internet. Of two servers, the one at home was
// not taken for the nearer one.
func TestWhatIsNear(t *testing.T) {
	network(t, map[string]string{"hetzner": "u1.example.com", "pi": "192.168.1.20"})
	stands, asked := storage.SSHHost, 0
	storage.SSHHost = func(host string) string { asked++; return stands(host) }
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp:hetzner:backups"},
		{Name: "a friend's", URL: `\\192.168.1.30\backups`, Kept: config.KeptAway},
		{Name: "bucket", URL: "b2:bucket:backups"},
		{Name: "pi", URL: "sftp:pi:backups"},
		{Name: "NAS", URL: `\\192.168.1.40\backups`},
		{Name: "drive", URL: `E:\Backups`, Kept: config.KeptAway},
	}}
	var names []string
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	far := farAway(cfg)
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(far(a), far(b)) })
	if got := strings.Join(names, ", "); got != "drive, pi, NAS, box, a friend's, bucket" {
		t.Errorf("the nearest first: %s", got)
	}
	if asked != 2 {
		t.Errorf("ssh was asked %d times what two nicknames stand for", asked)
	}
}

// Where folders can be sent, with what somebody has to know who sends them to two places:
// that two are really one, and which of them are away from home.
func TestWhereFoldersCanGo(t *testing.T) {
	network(t, nil)
	drivesHere(t, map[string]string{"USB": "E:", "Second": "F:"}, "E: F:")
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp:me@box.example.com:/backups"},
		{Name: "USB", URL: `E:\Backups`},
		{Name: "Second", URL: `F:\Backups`},
		{Name: "Drawer", URL: `G:\Backups`, Drive: &config.Volume{Label: "BACKUP"}},
		{Name: "NAS", URL: `\\localhost\backups`},
		{Name: "NAS too", URL: `\\LOCALHOST\more`},
		{Name: "Cat's", URL: "sftp:me@box.example.com:/cat", LentBy: "Cat"},
		{Name: "the server's", URL: `E:\Theirs`, External: true},
		{Name: "gone", URL: `E:\Gone`, LentBy: "Ann", TakenBack: &config.TakenBack{}},
	}}
	newProfile(t)
	spoiled("NAS")
	var got []string
	on := devicesOf(cfg)
	for _, to := range targets(cfg, on) {
		s := to.Repo
		if to.Away {
			s += "*"
		}
		if to.Damaged {
			s += " damaged"
		}
		if to.With == nil {
			t.Errorf("%s has no list of what is on the same device", to.Repo)
		}
		got = append(got, s+" "+to.LentBy+"["+strings.Join(to.With, ", ")+"]"+to.Absent)
	}
	want := []string{"box* [Cat's]", "USB [Second]", "Second [USB]", "Drawer []the drive BACKUP", "NAS damaged [NAS too]", "NAS too [NAS]",
		"Cat's* Cat[box]"}
	if !slices.Equal(got, want) {
		t.Errorf("there are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if to := targets(&config.Config{}, on); to == nil || len(to) != 0 {
		t.Errorf("without storage there are %#v, and the page reads a list", to)
	}

	// Before a folder's space is freed, which leaves only those, and which needs all of them
	// there. What was taken back is no copy, and nothing to compare another with.
	folder := config.Source{Repo: "gone", Also: []string{"USB", "NAS", "Second", "NAS too", "Cat's", "Drawer"}}
	got = nil
	for _, to := range goesTo(cfg, on, folder) {
		got = append(got, fmt.Sprintf("%s %s %v %s%s", to.Repo, to.LentBy, to.TakenBack, to.With, to.Absent))
	}
	want = []string{"gone Ann true ", "USB  false ", "NAS  false ", "Second  false USB", "NAS too  false NAS", "Cat's Cat false ",
		"Drawer  false the drive BACKUP"}
	if !slices.Equal(got, want) {
		t.Errorf("a folder goes to\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if to := goesTo(cfg, on, config.Source{}); to == nil || len(to) != 0 {
		t.Errorf("a folder without any goes to %#v, and the page reads a list", to)
	}
}

// Somebody who keeps a drive at the office, or a server in the cellar, says so once.
func TestSayingWhereStorageIsKept(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	away := func() bool {
		t.Helper()
		v := a.Settings()
		if v.Storage[0].Away != v.Targets[0].Away || a.Sources().Targets[0].Away != v.Targets[0].Away {
			t.Errorf("the pages say different things: %+v, %+v", v.Storage[0], v.Targets[0])
		}
		return v.Targets[0].Away
	}
	if away() {
		t.Error("a folder on a drive is away from home")
	}
	for _, x := range []struct {
		name, where, says string
		away              bool
	}{
		{"personal", "away", "", true},
		{"personal", "moon", `"moon" is no place to keep storage`, true},
		{"nothing", "home", "There is no storage called “nothing” any more.", true},
		{"personal", "home", "", false},
	} {
		if msg := a.SetStorageKept(x.name, x.where); msg != x.says || away() != x.away {
			t.Errorf("%s kept at %s: %q, and away from home: %v", x.name, x.where, msg, away())
		}
	}
}
