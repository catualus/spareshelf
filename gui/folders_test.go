package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// What there is to know of a folder is said before anything is asked about it.
func TestAFolderThatWasPicked(t *testing.T) {
	a, home := freshPC(t, "Documents", "Attic")
	docs := configIDFor(t, a, "Documents")
	if err := a.updateCfg(func(c *config.Config) error {
		// Two of its own, one of them inside the other. There is nothing of Attic here any more.
		c.Sources = append(c.Sources, config.Source{ID: "src-taxes", Name: "Taxes", Kind: config.KindFolder, Category: c.Categories[0].ID,
			Paths: []string{filepath.Join(home, "Documents", "Money", "Taxes")}, Enabled: true})
		c.Sources[1].Archived = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	putFile(t, home, `Documents\Money\Taxes\2025.pdf`, 300)
	putFile(t, home, `Attic\Box\old.txt`, 10)
	putFile(t, home, `Site\node_modules\x.js`, 500)
	putFile(t, home, `Site\index.html`, 100)

	for _, c := range []struct {
		dir           string
		within, holds []string
	}{
		{`Site`, nil, nil},
		{`Documents\Money`, []string{"Documents"}, []string{"Taxes"}},
		{`Documents\Money\Taxes\2025`, []string{"Documents", "Taxes"}, nil},
		{``, nil, []string{"Documents", "Taxes"}},
		// Its name begins like the other's, and that is all they share.
		{`Documents 2`, nil, nil},
		{`Attic\Box`, nil, nil},
	} {
		p := a.pickedFolder(filepath.Join(home, c.dir))
		if p.Listed != "" || p.Refused != "" || p.Error != "" || !slices.Equal(p.Within, c.within) || !slices.Equal(p.Holds, c.holds) {
			t.Errorf("having picked %q: %+v", c.dir, p)
		}
	}
	site := a.pickedFolder(filepath.Join(home, "Site"))
	if site.Name != "Site" || site.Files != 2 || site.Bytes != 600 || !item(t, site.Skips, "node_modules").Skipped || site.Category == "" {
		t.Errorf("of what is in it: %+v", site)
	}
	if p := a.pickedFolder(strings.ToUpper(filepath.Join(home, "Documents")) + `\`); p.Listed != docs || p.Name != "Documents" {
		t.Errorf("one that is on the list: %+v", p)
	}
	if n := len(settings(t, a).Sources); n != 3 {
		t.Errorf("picking folders put %d on the list", n-3)
	}
}

// The category that is chosen to begin with is one that most people can leave as it is.
func TestTheCategoryAFolderIsProbablyMeantFor(t *testing.T) {
	cfg := config.Default("restic")
	cfg.Sources = nil
	add := func(dir, category string) {
		cfg.Sources = append(cfg.Sources, config.Source{ID: config.NewID("src", dir), Category: category, Paths: []string{dir}})
	}
	want := func(dir string, code bool, category string) {
		t.Helper()
		if got := likely(cfg, dir, code); got != category {
			t.Errorf("%s, code %v, is probably meant for %s, not %s", dir, code, category, got)
		}
	}
	want(`C:\Users\ann\Letters`, false, "documents")
	want(`C:\Users\ann\Site`, true, "projects")

	add(`C:\Users\ann\Documents`, "irreplaceable")
	want(`C:\Users\ann\Letters`, false, "irreplaceable") // like the one beside it
	want(`C:\Users\ann\Documents\Taxes`, false, "irreplaceable")
	want(`C:\Users\ann\Documents\Site`, true, "irreplaceable") // which is what holds it
	add(`C:/Users/ann/Documents/Code/`, "projects")
	want(`C:\Users\ann\Documents\Taxes`, false, "projects")
	add(`c:\users\ANN\documents\Letters`, "documents")
	want(`C:\Users\ann\Documents\Taxes`, false, "documents") // one of each, so the first there is
	add(`C:\Users\ann\Documents\Work`, "projects")
	want(`C:\Users\ann\Documents\Taxes`, false, "projects")
	want(`C:\Users\ann\Documents\Code\one`, false, "projects")
	want(`D:\Films`, false, "documents")

	// Nothing on the list counts that is in none, nor a category that is gone.
	cfg.Sources = nil
	add(`D:\Music`, "gone")
	want(`D:\Films`, false, "documents")
	cfg.Categories = cfg.Categories[:1]
	want(`D:\Films`, true, "irreplaceable")
	cfg.Categories = nil
	want(`D:\Films`, true, "")
}

// Every answer that is given on the way counts for the first backup already.
func TestAFolderIsAddedTheWayItWasChosen(t *testing.T) {
	a, home := freshPC(t)
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	dir := filepath.Join(home, "Site")
	putFile(t, dir, `node_modules\x.js`, 500)
	putFile(t, dir, `Drafts\a.txt`, 5)
	putFile(t, dir, `index.html`, 100)
	category := settings(t, a).Categories[0].ID

	p := a.pickedFolder(dir)
	msg := a.AddFolder(dir, FolderChoices{Name: " The  site ", Category: category, Schedule: "manual", Priority: "critical",
		Storage: []string{"USB"}, Skip: []string{config.FolderPattern("Drafts")}, Keep: item(t, p.Skips, "node_modules").Patterns})
	if msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	id := configIDFor(t, a, "The site")
	src := settings(t, a).Sources[0]
	if id != "src-site" || src.Schedule != config.ScheduleManual || src.Priority != config.PriorityCritical || !slices.Equal(src.Storages(), []string{"USB"}) {
		t.Errorf("it is on the list as %+v", src)
	}
	if got := storedFiles(t, opened(t, a, "USB"), id, dir); !slices.Equal(got, []string{"index.html", "node_modules/x.js"}) {
		t.Errorf("its first backup holds %q", got)
	}
	if snaps, err := opened(t, a, "Here").Snapshots(t.Context()); err != nil || len(snaps) != 0 {
		t.Errorf("%d backups are where it was not to go: %v", len(snaps), err)
	}

	// Both, which is more than its category has; and the same as that, which follows it.
	other, third := filepath.Join(home, "Other"), filepath.Join(home, "Third")
	putFile(t, other, "a.txt", 5)
	putFile(t, third, "a.txt", 5)
	if msg := a.AddFolder(other, FolderChoices{Category: category, Storage: []string{"Here", "USB"}}); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.AddFolder(third, FolderChoices{Category: category, Storage: []string{"Here"}}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	cfg := settings(t, a)
	for _, s := range cfg.Sources {
		switch {
		case s.Name == "Other" && !slices.Equal(cfg.Resolve(s).Storages(), []string{"Here", "USB"}):
			t.Errorf("%s goes to %q", s.Name, cfg.Resolve(s).Storages())
		case s.Name == "Third" && s.Repo != "":
			t.Errorf("%s has %q of its own, where its category goes there anyway", s.Name, s.Repo)
		}
	}

	// What cannot be is said, and nothing is added.
	for _, c := range []struct {
		as   FolderChoices
		says string
	}{
		{FolderChoices{}, config.ErrNoCategory.Error()},
		{FolderChoices{Category: "gone"}, config.ErrNoCategory.Error()},
		{FolderChoices{Category: category, Storage: []string{"Gone"}}, "no storage called"},
		{FolderChoices{Category: category, Schedule: "now and then"}, "is not a schedule"},
		{FolderChoices{Category: category, Name: strings.Repeat("a", 81)}, "too long"},
	} {
		if msg := a.AddFolder(filepath.Join(home, "Fourth"), c.as); !strings.Contains(msg, c.says) {
			t.Errorf("with %+v, it says %q", c.as, msg)
		}
	}
	if n := len(settings(t, a).Sources); n != 3 {
		t.Errorf("there are %d folders on the list, not 3", n)
	}
}

// A new name is only a name: the backups there are stay the folder's.
func TestARenamedFolderKeepsItsBackups(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	id := backUp(t, a, "Letters")
	if msg := a.RenameFolder(id, "Ann's letters"); msg != "" {
		t.Fatal(msg)
	}
	if again := backUp(t, a, "Ann's letters"); again != id {
		t.Errorf("it is backed up as %s from now on, and was as %s", again, id)
	}
	if r := lastRun(t); r.SourceName != "Ann's letters" {
		t.Errorf("the last backup is said to be of %q", r.SourceName)
	}
	files.relist()
	for _, g := range files.snapshotGroups() {
		if g.Name != "Ann's letters" || len(g.Snaps) != 2 || g.Gone {
			t.Errorf("in storage there is %q, with %d backups", g.Name, len(g.Snaps))
		}
	}
	for name, says := range map[string]string{" ": "Type a name.", strings.Repeat("a", 81): "too long"} {
		if msg := a.RenameFolder(id, name); !strings.Contains(msg, says) {
			t.Errorf("called %q: %q", name, msg)
		}
	}
}

// Another category can keep less, and go elsewhere. What that costs is said before.
func TestMovingAFolderSaysWhatItGivesUp(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	folder := func(id, name string) config.Source {
		return config.Source{ID: id, Name: name, Kind: config.KindFolder, Category: "documents", Paths: []string{`C:\` + name}, Enabled: true}
	}
	cfg := setSources(t, a, folder("src-docs", "Docs"), folder("src-code", "Code"))
	docs := daily(cfg.PC, []string{"source=src-docs"}, []string{`C:\Docs`}, 0, 60)
	code := daily(cfg.PC, []string{"source=src-code"}, []string{`C:\Code`}, 0, 60)
	madeAll(t, append(slices.Clone(docs), code...))
	ownFiles(t, a)
	listStored(t, a, cfg, append(slices.Clone(docs), code...))

	brief := a.AddCategory("Brief")
	if brief.Error != "" {
		t.Fatal(brief.Error)
	}
	if err := a.updateCfg(ofCategory(brief.ID, config.PriorityBulk, config.Retention{Daily: 3})); err != nil {
		t.Fatal(err)
	}
	p := a.PreviewMoveFolder("src-docs", brief.ID)
	if !p.Known || p.Removes == 0 || !slices.Equal(p.Fewer, []string{"Docs"}) || !slices.Equal(p.From, []string{"personal"}) {
		t.Errorf("moving it to one that keeps three days: %+v", p)
	}
	if p := a.PreviewMoveFolder("src-docs", "irreplaceable"); p.Removes != 0 || len(p.Fewer) > 0 {
		t.Errorf("moving it to one that keeps more: %+v", p)
	}
	if s, _ := settings(t, a).Source("src-docs"); s.Category != "documents" {
		t.Errorf("asking moved it to %s", s.Category)
	}
	if msg := a.MoveFolder("src-docs", brief.ID); msg != "" {
		t.Fatal(msg)
	}
	if s, _ := settings(t, a).Source("src-docs"); s.Category != brief.ID || s.Retention.Daily != 3 {
		t.Errorf("it is in %s, and keeps %s", s.Category, s.Retention)
	}
	if msg := a.MoveFolder("src-docs", "gone"); msg == "" {
		t.Error("it was moved to a category that is not there")
	}

	// The same for all that is in one that goes.
	if p := a.PreviewRemoveCategory("documents", brief.ID); !p.Known || p.Removes == 0 || !slices.Equal(p.Fewer, []string{"Code"}) {
		t.Errorf("removing the category Code is in: %+v", p)
	}
	if msg := a.RemoveCategory("documents", ""); !strings.HasPrefix(msg, "Code is still in it.") {
		t.Errorf("with nowhere for Code to go: %q", msg)
	}
	if msg := a.RemoveCategory("documents", brief.ID); msg != "" {
		t.Fatal(msg)
	}
	now := settings(t, a)
	if _, ok := now.Category("documents"); ok {
		t.Error("it is still there")
	}
	if s, _ := now.Source("src-code"); s.Category != brief.ID {
		t.Errorf("Code is in %s", s.Category)
	}
	if msg := a.RenameCategory(brief.ID, "Projects"); !strings.Contains(msg, "called Projects already") {
		t.Errorf("called like another one: %q", msg)
	}
	if msg := a.RenameCategory(brief.ID, "Short term"); msg != "" {
		t.Error(msg)
	}
	if c := a.AddCategory("short TERM"); c.ID != "" || !strings.Contains(c.Error, "called Short term already") {
		t.Errorf("a second one of that name: %+v", c)
	}
}

// Where a folder goes is written down on it once its archive is over. See
// TestAFolderIsSentNowhereWhileItIsArchived.
func TestAFolderStaysInItsCategoryWhileItIsArchived(t *testing.T) {
	a, _ := freshPC(t, "Letters", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	letters, work := configIDFor(t, a, "Letters"), configIDFor(t, a, "Work")
	cfg := settings(t, a)
	first, same, elsewhere := cfg.Categories[0].ID, cfg.Categories[1].ID, cfg.Categories[2].ID
	if msg := a.SetCategoryStorage(elsewhere, []string{"USB"}); msg != "" {
		t.Fatal(msg)
	}
	release := make(chan struct{})
	if msg := runner.enqueue("archive", "Letters", letters, func(ctx context.Context) {
		<-release
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	const why = "Letters is being archived. Change where it goes once that has finished."
	if msg := a.MoveFolder(letters, elsewhere); msg != why {
		t.Errorf("to one that goes elsewhere: %q", msg)
	}
	if msg := a.RemoveCategory(first, elsewhere); msg != why {
		t.Errorf("the same, with its category gone: %q", msg)
	}
	if msg := a.MoveFolder(work, elsewhere); msg != "" {
		t.Errorf("another folder: %q", msg)
	}
	if msg := a.MoveFolder(letters, same); msg != "" {
		t.Errorf("to one that goes where it went: %q", msg)
	}
	close(release)
	idle(t, runner)
	if msg := a.MoveFolder(letters, elsewhere); msg != "" {
		t.Errorf("once that is over: %q", msg)
	}
}
