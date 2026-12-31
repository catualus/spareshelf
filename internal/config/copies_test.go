package config

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// twoStorages is a PC with a drive and a server, whose documents go to both, and whose
// games go to the server.
func twoStorages() *Config {
	return &Config{
		Repos: []Repo{{Name: "server"}, {Name: "drive"}, {Name: "theirs", External: true}},
		Categories: []Category{
			{ID: "docs", Repo: "server", Also: []string{"drive"}, Priority: PriorityNormal},
			{ID: "games", Repo: "server", Priority: PriorityBulk},
		},
		Sources: []Source{
			{ID: "games", Name: "Games", Category: "games", Paths: []string{`D:\Games`}, Enabled: true},
			{ID: "letters", Name: "Letters", Category: "docs", Paths: []string{`D:\Letters`}, Enabled: true},
		},
	}
}

// goes is where each folder is backed up to, as in "letters: server drive".
func goes(c *Config) string {
	var out []string
	for _, s := range c.Sources {
		out = append(out, s.ID+": "+strings.Join(c.Resolve(s).Storages(), " "))
	}
	return strings.Join(out, ", ")
}

func TestAFolderGoesWhereItsCategoryDoes(t *testing.T) {
	c := twoStorages()
	if got := goes(c); got != "games: server, letters: server drive" {
		t.Errorf("they go to %q", got)
	}

	// Storage of its own takes the place of all that the category has, and not of the first.
	c.Sources[1].Repo = "drive"
	if got := goes(c); got != "games: server, letters: drive" {
		t.Errorf("with a drive of its own, they go to %q", got)
	}
	c.Sources[1].Repo, c.Sources[1].Also = "", []string{"server"}
	if got := goes(c); got != "games: server, letters: server drive" {
		t.Errorf("without any of its own, they go to %q", got)
	}

	// What cannot be is not there: twice the same, one that is gone, another machine's.
	c.Sources[1].Repo, c.Sources[1].Also = "drive", []string{"drive", "gone", "theirs", "server", "server"}
	if got := goes(c); got != "games: server, letters: drive server" {
		t.Errorf("with some that cannot be, they go to %q", got)
	}
	if again := c.Resolve(c.Resolve(c.Sources[1])); strings.Join(again.Storages(), " ") != "drive server" {
		t.Errorf("asked twice it goes to %v", again.Storages())
	}
}

// Settings from before there could be more than one storage mean what they did, and what
// is not used is not in the file.
func TestOneStorageIsWrittenAsItWas(t *testing.T) {
	c := twoStorages()
	c.Categories[0].Also = nil
	data, err := json.Marshal(c)
	if err != nil || strings.Contains(strings.ToLower(string(data)), "also") {
		t.Errorf("the file has %s, %v", data, err)
	}
	for _, s := range c.Sources {
		if in := c.Resolve(s).Each(); len(in) != 1 || in[0].Repo != "server" || in[0].ID != s.ID {
			t.Errorf("%s has the copies %+v", s.ID, in)
		}
	}
	// Nor is there anything to go to without storage, and there is still one to ask about.
	c.Repos, c.Categories = nil, nil
	if in := c.Resolve(c.Sources[0]).Each(); len(in) != 1 || in[0].Repo != "" || in[0].Storages() != nil {
		t.Errorf("without storage it has the copies %+v", in)
	}
}

func TestEachCopyIsAskedAboutByItself(t *testing.T) {
	c := twoStorages()
	order := func() string {
		var out []string
		for _, s := range c.SourcesInRunOrder() {
			for _, in := range s.Each() {
				if len(in.Also) > 0 {
					t.Errorf("one of the copies of %s goes to %v as well", in.ID, in.Also)
				}
				if c.Backupable(in) {
					out = append(out, in.ID+" in "+in.Repo)
				}
			}
		}
		return strings.Join(out, ", ")
	}
	if got := order(); got != "letters in server, letters in drive, games in server" {
		t.Errorf("they are backed up in the order %q", got)
	}
	if n := len(c.SourcesInRunOrder()); n != 2 {
		t.Errorf("%d folders are backed up, want each once", n)
	}
	// One that is backed up only when asked for is so in both, whatever its category does.
	c.Categories[0].Schedule, c.Sources[1].Schedule = "04:00", ScheduleManual
	for _, in := range c.SourcesInRunOrder()[0].Each() {
		if in.ID != "letters" || in.Schedule != "" {
			t.Errorf("%s in %s goes by the schedule %q", in.ID, in.Repo, in.Schedule)
		}
	}

	// Storage that nothing can be put in is in the way of its own copy, and not of the other.
	letters := c.Resolve(c.Sources[1]).Each()
	c.Repos[0].LentBy, c.Repos[0].SheetDue = "Ann", true
	if got := order(); got != "letters in drive" {
		t.Errorf("while the server waits for its sheet: %q", got)
	}
	if why := c.BackupBlocker(c.Sources[1]); why != "" {
		t.Errorf("a folder with a drive to go to is not backed up: %s", why)
	}
	if why := c.BackupBlocker(letters[0]); !strings.Contains(why, "recovery sheet for “server”") {
		t.Errorf("its copy on the server is held up by %q", why)
	}
	// So the folder that has nothing but the server is what waits for the sheet.
	if got := c.AwaitingSheet(); !slices.Equal(got, []string{"server"}) {
		t.Errorf("the sheets of %v are waited for", got)
	}
	c.Sources[0].Enabled = false
	if got := c.AwaitingSheet(); len(got) != 0 {
		t.Errorf("with every folder backed up somewhere, the sheets of %v are waited for", got)
	}

	// Nothing takes it: then it is held up, and says by what.
	c.Repos[1].LentBy, c.Repos[1].TakenBack = "Bob", &TakenBack{}
	if why := c.BackupBlocker(c.Sources[1]); !strings.Contains(why, "recovery sheet for “server”") || order() != "" {
		t.Errorf("with nowhere to go: %q, and %q are backed up", why, order())
	}
	if got := c.AwaitingOther(); len(got) != 1 || got[0].Name != "drive" {
		t.Errorf("they wait for something else than %+v", got)
	}
	c.Sources[1].Enabled = false
	if why := c.BackupBlocker(letters[1]); !strings.Contains(why, "Bob has taken back “drive”") {
		t.Errorf("its copy on the drive is held up by %q", why)
	}
}

// Sending a category somewhere is about what is backed up from then on. An archived folder
// stays where it can be brought back from.
func TestSendingFoldersSomewhereElse(t *testing.T) {
	c := twoStorages()
	c.Sources = append(c.Sources, Source{ID: "old", Name: "Old", Category: "docs", Paths: []string{`D:\Old`}, Enabled: true,
		Archived: true, ArchiveSnapshot: "a1", ArchivedAlso: map[string]string{"drive": "b2"}})

	if err := c.SendCategory("docs", []string{"drive"}); err != nil {
		t.Fatal(err)
	}
	if got := goes(c); got != "games: server, letters: drive, old: server drive" {
		t.Errorf("they go to %q", got)
	}
	old := c.Resolve(c.Sources[2]).Each()
	if old[0].ArchiveSnapshot != "a1" || old[1].ArchiveSnapshot != "b2" {
		t.Errorf("the archives of one are looked for as %q and %q", old[0].ArchiveSnapshot, old[1].ArchiveSnapshot)
	}

	// The one that was there first is still the first: an older Spareshelf knows of no other.
	if err := c.SendCategory("docs", []string{"server", "drive"}); err != nil {
		t.Fatal(err)
	}
	if cat := c.Categories[0]; cat.Repo != "drive" || !slices.Equal(cat.Also, []string{"server"}) {
		t.Errorf("it is written down as %q and %v", cat.Repo, cat.Also)
	}

	if err := c.SendSource("letters", []string{"server"}); err != nil || goes(c) != "games: server, letters: server, old: server drive" {
		t.Errorf("with one folder sent to the server they go to %q, %v", goes(c), err)
	}
	if err := c.SendSource("letters", nil); err != nil || c.Sources[1].Repo != "" || goes(c) != "games: server, letters: drive server, old: server drive" {
		t.Errorf("with it back to its category they go to %q, %v", goes(c), err)
	}

	for name, err := range map[string]error{
		"nowhere":            c.SendCategory("docs", nil),
		"no such category":   c.SendCategory("no", []string{"drive"}),
		"no such folder":     c.SendSource("no", []string{"drive"}),
		"an archived folder": c.SendSource("old", []string{"drive"}),
	} {
		if err == nil {
			t.Errorf("%s: it was taken", name)
		}
	}
}

// A folder that is sent where its category goes need not be written down as an exception,
// which it would be from the next change to that category on.
func TestWhereAFolderWouldGoAnyway(t *testing.T) {
	taken := &TakenBack{}
	for _, x := range []struct {
		what   string
		names  []string
		change func(*Config)
		usual  bool
	}{
		{"the same", []string{"server", "drive"}, func(*Config) {}, true},
		{"the same the other way round", []string{"drive", "server"}, func(*Config) {}, true},
		{"whatever it has of its own", []string{"server", "drive"}, func(c *Config) { c.Sources[1].Repo = "drive" }, true},
		{"its own, which its category has not", []string{"drive"}, func(c *Config) { c.Sources[1].Repo = "drive" }, false},
		{"one of the two", []string{"server"}, func(*Config) {}, false},
		{"one of the two, twice", []string{"server", "server"}, func(*Config) {}, false},
		{"none", nil, func(*Config) {}, false},
		{"all that is left of them", []string{"server"}, func(c *Config) { c.Repos[1].TakenBack = taken }, true},
		{"one instead of what was taken back", []string{"drive"}, func(c *Config) {
			c.Repos[0].TakenBack, c.Categories[0].Also = taken, nil
		}, false},
		{"without a category", []string{"server"}, func(c *Config) { c.Sources[1].Category = "gone" }, false},
	} {
		c := twoStorages()
		x.change(c)
		if got := c.Usual("letters", x.names); got != x.usual {
			t.Errorf("%s: %v", x.what, got)
		}
	}
	if twoStorages().Usual("no such folder", []string{"server"}) {
		t.Error("a folder that there is none of goes along with its category")
	}
}

// Storing a folder in two storages can take a night, and by the end of it the folder may
// have been sent somewhere else. Its archive is where it was made, and not there.
func TestAnArchiveIsLookedForWhereItWasMade(t *testing.T) {
	to := []ArchivedTo{{"server", "a1"}, {"drive", "b2"}}
	for name, x := range map[string]struct {
		sent   []string // where its category is sent meanwhile
		own    []string // or the folder itself
		pinned bool
	}{
		"nothing changed":            {nil, nil, false},
		"its category went on":       {[]string{"drive"}, nil, true},
		"it went on by itself":       {nil, []string{"drive"}, true},
		"the same by itself already": {nil, []string{"server", "drive"}, true},
	} {
		c := twoStorages()
		if x.sent != nil {
			if err := c.SendCategory("docs", x.sent); err != nil {
				t.Fatal(err)
			}
		}
		if x.own != nil {
			if err := c.SendSource("letters", x.own); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.SetArchived("letters", to...); err != nil {
			t.Fatal(err)
		}
		s := c.Resolve(c.Sources[1])
		if !s.Archived || time.Since(s.ArchivedAt) > time.Minute || !slices.Equal(s.ArchivedIn(), []string{"server", "drive"}) ||
			s.ArchiveIn("server") != "a1" || s.ArchiveIn("drive") != "b2" {
			t.Errorf("%s: archived %v at %v, in %v: %q and %q", name, s.Archived, s.ArchivedAt, s.ArchivedIn(), s.ArchiveSnapshot, s.ArchivedAlso)
		}
		if own := c.Sources[1].Repo != ""; own != x.pinned {
			t.Errorf("%s: where it goes is written down on the folder itself: %v", name, own)
		}

		if err := c.SetArchived("letters"); err != nil {
			t.Fatal(err)
		}
		if s := c.Sources[1]; s.Archived || !s.ArchivedAt.IsZero() || s.ArchiveSnapshot != "" || s.ArchivedAlso != nil {
			t.Errorf("%s: brought back, it is still archived: %+v", name, s)
		}
	}
	if err := twoStorages().SetArchived("no", to...); err == nil {
		t.Error("a folder that is not there was archived")
	}

	// With the one storage nothing is written down but the backup.
	c := twoStorages()
	c.Categories[0].Also = nil
	if err := c.SetArchived("letters", ArchivedTo{"server", "a1"}); err != nil {
		t.Fatal(err)
	}
	if s := c.Sources[1]; !s.Archived || s.ArchiveSnapshot != "a1" || s.ArchivedAlso != nil || s.Repo != "" {
		t.Errorf("with one storage: %+v", s)
	}
}

// Deleting what one storage has of an archived folder leaves it archived while another has
// it, and so does deleting older backups from storage that it was never archived to.
func TestAnArchiveThatIsDeleted(t *testing.T) {
	for _, x := range []struct {
		name  string
		to    []ArchivedTo
		loses []string
		in    string // where it can be brought back from after each
	}{
		{"the first, then the other", []ArchivedTo{{"server", "a1"}, {"drive", "b2"}}, []string{"server", "drive"}, "drive b2, nowhere"},
		{"the other, then the first", []ArchivedTo{{"server", "a1"}, {"drive", "b2"}}, []string{"drive", "server"}, "server a1, nowhere"},
		{"where it has nothing", []ArchivedTo{{"drive", "b2"}}, []string{"server", "drive"}, "drive b2, nowhere"},
		{"without the backup written down", []ArchivedTo{{"server", ""}}, []string{"drive", "server"}, "?, nowhere"},
	} {
		c := twoStorages()
		if len(x.to) == 1 {
			if err := c.SendCategory("docs", []string{x.to[0].Repo}); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.SetArchived("letters", x.to...); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, repo := range x.loses {
			if err := c.LoseArchive("letters", repo); err != nil {
				t.Fatal(err)
			}
			s, at := c.Resolve(c.Sources[1]), "?"
			for _, name := range s.ArchivedIn() {
				at = name + " " + s.ArchiveIn(name)
			}
			if !s.Archived {
				at = "nowhere"
			}
			got = append(got, at)
		}
		if strings.Join(got, ", ") != x.in {
			t.Errorf("%s: it is in %q, want %q", x.name, strings.Join(got, ", "), x.in)
		}
	}
	c := twoStorages()
	if err := c.LoseArchive("letters", "server"); err != nil || c.Sources[1].Archived {
		t.Errorf("a folder that is not archived: %v, %+v", err, c.Sources[1])
	}
	if err := c.LoseArchive("taken off the list", "server"); err != nil {
		t.Error(err)
	}
}

// The archive is deleted on purpose while an older backup stays, which the folder comes back from
// then. That is not one that got lost.
func TestAnArchiveThatWasDroppedForAnOlderBackup(t *testing.T) {
	c := twoStorages()
	if err := c.SetArchived("letters", ArchivedTo{"server", "a1"}, ArchivedTo{"drive", "b2"}); err != nil {
		t.Fatal(err)
	}
	how := func() Source { return c.Resolve(c.Sources[1]) }
	for _, x := range []struct {
		what, repo string
		kept       []string
		gone       []string
	}{
		{"while the other has it", "server", []string{"drive"}, []string{"server"}},
		{"in the other as well", "drive", []string{"server", "drive"}, []string{"server", "drive"}},
		{"once more", "drive", []string{"server", "drive"}, []string{"server", "drive"}},
	} {
		if err := c.DropArchive("letters", x.repo); err != nil {
			t.Fatal(err)
		}
		if s := how(); !s.Archived || !slices.Equal(s.ArchivedIn(), []string{"server", "drive"}) || !slices.Equal(s.ArchiveKept(), x.kept) || !slices.Equal(s.ArchiveGone, x.gone) {
			t.Errorf("%s: %+v", x.what, s)
		}
	}
	// The older one goes as well, or it is archived anew.
	if err := c.LoseArchive("letters", "server"); err != nil || !how().Archived || !slices.Equal(how().ArchiveGone, []string{"drive"}) {
		t.Errorf("with nothing left in one: %v, %+v", err, how())
	}
	if err := c.LoseArchive("letters", "drive"); err != nil || how().Archived || how().ArchiveGone != nil {
		t.Errorf("with nothing left: %v, %+v", err, how())
	}
	if err := c.DropArchive("letters", "drive"); err != nil || how().ArchiveGone != nil {
		t.Errorf("a folder that is not archived: %v, %+v", err, how())
	}
	if err := c.SetArchived("letters", ArchivedTo{"drive", "c3"}); err != nil {
		t.Fatal(err)
	}
	if err := c.DropArchive("letters", "drive"); err != nil || !how().ArchiveDropped("drive") {
		t.Errorf("the next one: %v, %+v", err, how())
	}
	if err := c.SetArchived("letters", ArchivedTo{"drive", "d4"}); err != nil || how().ArchiveDropped("drive") {
		t.Errorf("archived anew: %v, %+v", err, how())
	}
	if err := c.DropArchive("taken off the list", "drive"); err != nil {
		t.Error(err)
	}

	// Storage that leaves takes its note with it.
	if err := c.SetArchived("letters", ArchivedTo{"server", "a1"}, ArchivedTo{"drive", "b2"}); err != nil {
		t.Fatal(err)
	}
	if err := c.DropArchive("letters", "server"); err != nil {
		t.Fatal(err)
	}
	if c.Leave("server"); !how().Archived || !slices.Equal(how().ArchivedIn(), []string{"drive"}) || how().ArchiveGone != nil {
		t.Errorf("without that storage: %+v", how())
	}
}

// What was archived later is on this disk again once a restore has put that very backup back, and
// stays known as that. Of the same in other storage nothing is known but when it was made and how
// much is in it.
func TestWhatWasArchivedLaterIsBack(t *testing.T) {
	c := twoStorages()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return t0.Add(time.Duration(hours) * time.Hour) }
	for _, do := range []func() error{
		func() error { return c.SetArchived("letters", ArchivedTo{"drive", "b2"}) },
		func() error {
			return c.SetRestored("letters", []RestBack{{ID: "r1", Files: 3, Bytes: 70, From: at(0), To: at(10)}, {ID: "r2", From: at(0), To: at(10)}})
		},
		func() error { return c.SetArchived("letters", ArchivedTo{"drive", "b3"}) },
		func() error { return c.SetRestored("letters", []RestBack{{ID: "r2", From: at(20), To: at(30)}}) },
	} {
		if err := do(); err != nil {
			t.Fatal(err)
		}
	}
	s := c.Sources[1]
	if s.Archived || len(s.RestBack) != 2 {
		t.Fatalf("it is on record as %+v", s)
	}
	for _, x := range []struct {
		what, id, original string
		at                 int
		files, bytes       int64
		want               bool
	}{
		{"that one", "r1", "", 5, 3, 70, true},
		{"what is left of it after something was taken out", "x", "r1", 5, 2, 60, true},
		{"the same in other storage", "u1", "", 6, 3, 70, true},
		{"as much, from before it was archived that time", "u1", "", -5, 3, 70, false},
		{"as much, from after it was brought back", "u1", "", 15, 3, 70, false},
		{"as many files, and others", "u1", "", 6, 3, 71, false},
		{"one that nobody knows the size of", "u2", "", 25, 0, 0, false},
	} {
		if got := s.IsBack(x.id, x.original, at(x.at), x.files, x.bytes); got != x.want {
			t.Errorf("%s: %v", x.what, got)
		}
	}
	if err := c.SetRestored("taken off the list", nil); err == nil {
		t.Error("a folder that is not on the list was restored")
	}
}

// An archive that is being deleted is on record as that until somebody has looked what is left.
func TestAnArchiveOnItsWayOut(t *testing.T) {
	c := twoStorages()
	how := func() Source { return c.Resolve(c.Sources[1]) }
	both := []ArchivedTo{{"server", "a1"}, {"drive", "b2"}}
	for _, x := range []struct {
		what string
		do   func() error
	}{
		{"it is there after all", func() error { return c.ArchiveGoes("letters", "server", false) }},
		{"an older one is left", func() error { return c.DropArchive("letters", "server") }},
		{"nothing is left", func() error { return c.LoseArchive("letters", "server") }},
		{"archived once more", func() error { return c.SetArchived("letters", both...) }},
		{"the storage is taken off the list", func() error { c.Leave("server"); return nil }},
	} {
		if err := c.SetArchived("letters", both...); err != nil {
			t.Fatal(err)
		}
		if err := c.ArchiveGoes("letters", "server", true); err != nil {
			t.Fatal(err)
		}
		if s := how(); !s.ArchiveLeaves("server") || s.ArchiveLeaves("drive") {
			t.Fatalf("before %s: %+v", x.what, s)
		}
		if err := x.do(); err != nil {
			t.Fatal(err)
		}
		if s := how(); s.ArchiveLeaves("server") || len(s.ArchiveGoing) > 0 {
			t.Errorf("%s: %+v", x.what, s)
		}
	}
}

// Taking something out of an archive makes another of it, in one storage, which is then what the
// folder comes back from there. What it was called before then says whether it is still that.
func TestAnArchiveThatWasMadeAnew(t *testing.T) {
	for _, x := range []struct{ repo, was, now, want string }{
		{"server", "a1", "a2", "a2 b2"},
		{"drive", "b2", "b3", "a1 b3"},
		{"server", "b2", "b3", "a1 b2"},
		{"drive", "a1", "a2", "a1 b2"},
		{"server", "", "a2", "a1 b2"},
		{"server", "a1", "", "a1 b2"},
	} {
		c := twoStorages()
		if err := c.SetArchived("letters", ArchivedTo{"server", "a1"}, ArchivedTo{"drive", "b2"}); err != nil {
			t.Fatal(err)
		}
		c.RenameArchive("letters", x.repo, x.was, x.now)
		c.RenameArchive("taken off the list", x.repo, x.was, x.now)
		s := c.Resolve(c.Sources[1])
		if got := s.ArchiveIn("server") + " " + s.ArchiveIn("drive"); got != x.want {
			t.Errorf("%s in %s is %s now: the archives are %s, want %s", x.was, x.repo, x.now, got, x.want)
		}
	}
	c := twoStorages()
	if c.RenameArchive("letters", "server", "a1", "a2"); c.Sources[1].ArchiveSnapshot != "" {
		t.Errorf("a folder that is not archived has %q", c.Sources[1].ArchiveSnapshot)
	}
}

// Storage that goes away takes with it only what was nowhere else.
func TestLeavingAStorage(t *testing.T) {
	archived := func(first string, also map[string]string) Source {
		return Source{ID: "old", Category: "docs", Paths: []string{`D:\Old`}, Enabled: true, Archived: true,
			ArchivedAt: time.Now(), ArchiveSnapshot: first, ArchivedAlso: also}
	}
	for _, x := range []struct {
		name, leave string
		old         Source
		own         []string // where the letters go by themselves
		want, in    string
	}{
		{"the first one", "server", archived("a1", map[string]string{"drive": "b2"}), nil,
			"games: server, letters: drive, old: drive", "drive: b2"},
		{"the second", "drive", archived("a1", map[string]string{"drive": "b2"}), nil,
			"games: server, letters: server, old: server", "server: a1"},
		{"a folder with its own", "drive", archived("a1", nil), []string{"drive", "server"},
			"games: server, letters: server, old: server", "server: a1"},
		{"a folder with nothing but that", "drive", archived("a1", nil), []string{"drive"},
			"games: server, letters: drive, old: server", "server: a1"},
		// Its archive never went to the drive, however much the folder would go there now.
		{"the only archive", "server", archived("a1", nil), nil,
			"games: server, letters: drive, old: server", "server: a1"},
	} {
		c := twoStorages()
		c.Sources = append(c.Sources, x.old)
		if x.own != nil {
			if err := c.SendSource("letters", x.own); err != nil {
				t.Fatal(err)
			}
		}
		before, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		// What asks what would become of it does so on a copy that has the same lists in it.
		asked := *c
		asked.Sources, asked.Categories = slices.Clone(c.Sources), slices.Clone(c.Categories)
		only := asked.ArchivedOnlyIn(x.leave)
		asked.Leave(x.leave)
		if after, _ := json.Marshal(c); string(after) != string(before) {
			t.Errorf("%s: asking changed the settings", x.name)
		}

		if got := goes(&asked); got != x.want {
			t.Errorf("%s: they go to %q, want %q", x.name, got, x.want)
		}
		old := asked.Resolve(asked.Sources[2])
		if got := fmt.Sprintf("%s: %s", old.Repo, old.ArchiveSnapshot); got != x.in || len(old.ArchivedAlso) != 0 {
			t.Errorf("%s: the archive is looked for in %q, %v, want %q", x.name, got, old.ArchivedAlso, x.in)
		}
		if lost := x.name == "the only archive"; lost != (len(only) == 1) {
			t.Errorf("%s: %d folders are archived there and nowhere else", x.name, len(only))
		}
	}

	// With three, the others keep each its own.
	c := twoStorages()
	c.Repos = append(c.Repos, Repo{Name: "nas"})
	c.Categories[0].Also = []string{"drive", "nas"}
	c.Sources = append(c.Sources, archived("a1", map[string]string{"drive": "b2", "nas": "c3"}))
	c.Leave("server")
	old := c.Resolve(c.Sources[2]).Each()
	if goes(c) != "games: server, letters: drive nas, old: drive nas" || old[0].ArchiveSnapshot != "b2" || old[1].ArchiveSnapshot != "c3" {
		t.Errorf("they go to %q, and the archives are %+v", goes(c), old)
	}
}

// Storage that its owner took back is still on the list, and nothing can go there. Folders
// were sent on to that alone, and were backed up nowhere from then on.
func TestLeavingAStorageForOneThatWasTakenBack(t *testing.T) {
	for _, x := range []struct {
		name     string
		category []string
		own      []string // where the letters go by themselves
		want     string
	}{
		{"nothing else is left", []string{"server", "cat"}, nil, "games: server, letters: server cat"},
		{"and theirs is the first", []string{"cat", "server"}, nil, "games: server, letters: cat server"},
		{"there is a third", []string{"server", "cat", "drive"}, nil, "games: server, letters: drive"},
		{"and theirs is the first of the three", []string{"cat", "server", "drive"}, nil, "games: server, letters: drive"},
		{"a folder's own, with nothing else", []string{"drive"}, []string{"cat", "server"}, "games: server, letters: cat server"},
		{"a folder's own, with a third", []string{"drive"}, []string{"cat", "drive", "server"}, "games: server, letters: drive"},
		{"it has nothing to do with it", []string{"cat", "drive"}, nil, "games: server, letters: cat drive"},
	} {
		c := twoStorages()
		c.Repos = append(c.Repos, Repo{Name: "cat", LentBy: "Cat", TakenBack: &TakenBack{}})
		c.Categories[0].Repo, c.Categories[0].Also = written(x.category)
		if x.own != nil {
			c.Sources[1].Repo, c.Sources[1].Also = written(x.own)
		}
		c.Leave("server")
		if got := goes(c); got != x.want {
			t.Errorf("%s: they go to %q, want %q", x.name, got, x.want)
		}
	}
}
