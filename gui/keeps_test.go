package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// listStored gives the Files screen's list what it would hold after reading
// these snapshots from storage.
func listStored(t *testing.T, a *App, cfg *config.Config, snaps []restic.Snapshot) {
	t.Helper()
	m := ownFiles(t, a)
	m.groups, m.listedAt = groupSnapshots(cfg, "personal", snaps), time.Now()
	m.listed["personal"] = true
}

// madeAll writes these into the run log as backups this PC made, all well.
func madeAll(t *testing.T, snaps []restic.Snapshot) {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if err := log.Append(history.Run{Started: s.Time, Action: history.ActionBackup, SourceID: restic.SourceOf(s.Tags),
			Repo: "personal", SnapshotID: s.ID, Outcome: history.OutcomeSuccess}); err != nil {
			t.Fatal(err)
		}
	}
}

// daily is one backup of paths a day, the newest at the given number of days
// before Christmas 2026.
func daily(host string, tags, paths []string, from, days int) []restic.Snapshot {
	var out []restic.Snapshot
	for i := range days {
		out = append(out, restic.Snapshot{
			ID:   fmt.Sprintf("%s-%v-%v-%d", host, tags, paths, from+i),
			Time: time.Date(2026, 12, 25, 4, 0, 0, 0, time.Local).AddDate(0, 0, -from-i),
			Tags: tags, Paths: paths, Hostname: host,
		})
	}
	return out
}

func setSources(t *testing.T, a *App, srcs ...config.Source) *config.Config {
	t.Helper()
	if err := a.updateCfg(func(c *config.Config) error { c.Sources = srcs; return nil }); err != nil {
		t.Fatal(err)
	}
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The number a question gives has to be the number the next prune removes. It
// is worked out from the Files screen's list, and checked here against the
// prune's own plan for the same backups, among every kind a prune leaves alone.
func TestThePreviewIsWhatAPruneRemoves(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	folder := func(id, name, cat string) config.Source {
		return config.Source{ID: id, Name: name, Kind: config.KindFolder, Category: cat, Paths: []string{`C:\` + name}, Enabled: true}
	}
	attic := folder("src-attic", "Attic", "documents")
	attic.Archived = true
	cfg := setSources(t, a, folder("src-docs", "Docs", "documents"), folder("src-code", "Code", "projects"),
		folder("src-photos", "Photos", "irreplaceable"), attic)

	here := cfg.PC
	var stored []restic.Snapshot
	for _, s := range [][]restic.Snapshot{
		daily(here, []string{"source=src-docs"}, []string{`C:\Docs`}, 0, 60),
		daily(here, []string{"source=src-docs"}, []string{`C:\Docs`, `D:\Docs`}, 60, 20), // before a path was dropped
		daily(here, []string{"source=src-docs", restic.ArchiveTag}, []string{`C:\Docs`}, 35, 3),
		daily(here, []string{"source=src-code"}, []string{`C:\Code`}, 0, 45),
		daily(here, []string{"source=src-photos"}, []string{`C:\Photos`}, 0, 90),
		daily(here, []string{"source=src-attic"}, []string{`C:\Attic`}, 0, 30),
		daily(here, []string{"source=src-gone"}, []string{`C:\Gone`}, 0, 30),
		daily(here, []string{restic.ArchiveTag, "aged=src-docs"}, []string{`C:\Docs\a.mp4`}, 0, 30),
		daily(here, nil, []string{`C:\By hand`}, 0, 30),
		daily("LAPTOP", []string{"source=src-docs"}, []string{`C:\Docs`}, 0, 30),
	} {
		stored = append(stored, s...)
	}
	// Later on three of those days Docs was backed up with nothing in it, which
	// used to go down in the run log as a success.
	for _, s := range daily(here, []string{"source=src-docs", "later"}, []string{`C:\Docs`}, 2, 3) {
		s.Time, s.Summary = s.Time.Add(time.Hour), &restic.SnapshotSummary{}
		stored = append(stored, s)
	}
	// This PC made its own, but for the last month of Code: that was the PC it
	// replaced, and it keeps more of those however little Code is to keep.
	var own []restic.Snapshot
	for _, s := range stored {
		if s.Hostname == here && (restic.SourceOf(s.Tags) != "src-code" || s.Time.Month() == time.December) {
			own = append(own, s)
		}
	}
	madeAll(t, own)
	made, err := madeHere()
	if err != nil || len(made) != len(own) {
		t.Fatalf("the run log has %d of this PC's %d backups: %v", len(made), len(own), err)
	}
	// What a prune removes now, by the settings as they are saved.
	pruned := func() (int, []FolderPruned) {
		t.Helper()
		cfg, err := a.cfg()
		if err != nil {
			t.Fatal(err)
		}
		policy, err := maintenance.PolicyFor(cfg, "personal", made)
		if err != nil {
			t.Fatal(err)
		}
		plan := policy.Plan(stored)
		var by []FolderPruned
		for _, s := range cfg.Sources {
			if n := plan.Folders[s.ID].Remove; n > 0 {
				by = append(by, FolderPruned{s.Name, n})
			}
		}
		return len(plan.Remove), by
	}

	// The list kept from last time says nothing about what is stored now.
	ownFiles(t, a).groups = groupSnapshots(cfg, "personal", stored)
	if p := a.PreviewPrune("personal"); p.Known {
		t.Errorf("counted %d before anything was read from storage", p.Removes)
	}
	// That a folder would keep less is known without it.
	if p := a.PreviewSourcePriority("src-docs", "bulk"); p.Known || !slices.Equal(p.Fewer, []string{"Docs"}) {
		t.Errorf("before anything was read from storage, making Docs bulk is said to do this: %+v", p)
	}
	listStored(t, a, cfg, stored)

	n, by := pruned()
	p := a.PreviewPrune("personal")
	if !p.Known || p.Removes != n || len(p.Folders) != len(by) {
		t.Fatalf("the preview says %+v, and the prune would remove %d: %v", p, n, by)
	}
	for _, f := range by {
		if !slices.Contains(p.Folders, f) {
			t.Errorf("the preview has %v; the prune would remove %d of %s", p.Folders, f.Count, f.Name)
		}
	}
	if len(by) != 3 {
		t.Errorf("a prune was to thin Docs, Code and Photos: %v", by)
	}

	// Every change says how many more go, and nothing is changed by asking.
	for _, c := range []struct {
		what    string
		preview func() PrunePreview
		do      func() string
		folder  string
	}{
		{"Docs made bulk", func() PrunePreview { return a.PreviewSourcePriority("src-docs", "bulk") },
			func() string { return a.SetSourcePriority("src-docs", "bulk") }, "Docs"},
		{"Docs made irreplaceable", func() PrunePreview { return a.PreviewSourcePriority("src-docs", "critical") },
			func() string { return a.SetSourcePriority("src-docs", "critical") }, ""},
		{"Docs back to its category's", func() PrunePreview { return a.PreviewSourcePriority("src-docs", "") },
			func() string { return a.SetSourcePriority("src-docs", "") }, "Docs"},
		{"projects keeping 2 daily", func() PrunePreview { return a.PreviewCategory("projects", "normal", config.Retention{Daily: 2}) },
			func() string { return a.SetCategory("projects", "1h", "normal", config.Retention{Daily: 2}) }, "Code"},
		// Attic is one of them, and archived: all that is stored of it stays.
		{"documents keeping 2 daily", func() PrunePreview { return a.PreviewCategory("documents", "normal", config.Retention{Daily: 2}) },
			func() string { return a.SetCategory("documents", "1h", "normal", config.Retention{Daily: 2}) }, "Docs"},
	} {
		before, _ := pruned()
		p := c.preview()
		if now, _ := pruned(); now != before {
			t.Fatalf("%s: asking changed the settings", c.what)
		}
		if msg := c.do(); msg != "" {
			t.Fatalf("%s: %s", c.what, msg)
		}
		after, _ := pruned()
		if !p.Known || p.Removes != max(after-before, 0) {
			t.Errorf("%s: the preview says %d more go, and the prune went from %d to %d", c.what, p.Removes, before, after)
		}
		switch {
		case c.folder == "" && len(p.Folders)+len(p.Fewer) > 0:
			t.Errorf("%s: nothing more goes, and it names %v and %v", c.what, p.Folders, p.Fewer)
		case c.folder != "" && (len(p.Folders) != 1 || p.Folders[0] != FolderPruned{c.folder, p.Removes} || !slices.Equal(p.Fewer, []string{c.folder})):
			t.Errorf("%s: it names %v and %v", c.what, p.Folders, p.Fewer)
		}
	}

	// Without the run log there is no count, and no prune either. Which folder
	// would keep less is known all the same, and is what has to be agreed to.
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(log.Path), os.Mkdir(log.Path, 0o700)); err != nil {
		t.Fatal(err)
	}
	p = a.PreviewSourcePriority("src-photos", "bulk")
	if p.Known || p.Removes != 0 || !slices.Equal(p.Fewer, []string{"Photos"}) {
		t.Errorf("without the run log, making Photos bulk is said to do this: %+v", p)
	}
	if job := a.pruneJob("personal"); !strings.Contains(job.why, "run history could not be read") {
		t.Errorf("without the run log a prune goes ahead, or says %q", job.why)
	}
}

// What a folder is said to keep at each importance, before one is chosen, is
// what it keeps once it is; and choosing one replaces a history written on the
// folder itself, which would otherwise go before it.
func TestAFoldersImportanceDecidesWhatItKeeps(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Paths: []string{`C:\Docs`}, Retention: config.Retention{Daily: 3}, Enabled: true})
	row := func() (SourceView, SourceCategory) {
		t.Helper()
		v := a.Sources()
		for _, c := range v.Categories {
			if c.ID == "documents" && len(v.Sources) == 1 {
				return v.Sources[0], c
			}
		}
		t.Fatalf("no such category or folder: %+v", v)
		return SourceView{}, SourceCategory{}
	}

	if s, _ := row(); !s.OwnKeep || s.Keep != (config.Retention{Daily: 3}) || s.OwnPriority != "" {
		t.Fatalf("a folder with 3 daily of its own is shown as %+v", s)
	}
	for _, p := range []config.Priority{"critical", "normal", "bulk"} {
		if msg := a.SetSourcePriority("src-docs", string(p)); msg != "" {
			t.Fatal(msg)
		}
		s, c := row()
		if s.OwnKeep || s.OwnPriority != string(p) || s.Priority != string(p) || s.Keep != c.Keeps[p] || s.Keep.IsZero() {
			t.Errorf("made %s, it keeps %s (its own: %v), and its category said %s", p, s.Keep, s.OwnKeep, c.Keeps[p])
		}
	}
	if msg := a.SetSourcePriority("src-docs", ""); msg != "" {
		t.Fatal(msg)
	}
	if s, c := row(); s.OwnPriority != "" || s.Priority != c.Priority || s.Keep != c.Keeps[config.Priority(c.Priority)] {
		t.Errorf("as important as the rest of its category, it is %q and keeps %s", s.Priority, s.Keep)
	}

	if a.SetSourcePriority("src-docs", "urgent") == "" {
		t.Error("an importance nothing knows was saved")
	}
	if a.SetSourcePriority("src-nobody", "bulk") == "" {
		t.Error("a folder that is not here was changed")
	}
	if s, _ := row(); s.OwnPriority != "" {
		t.Errorf("a refused change left it %q", s.OwnPriority)
	}
}

// A folder taken off the list keeps its backups, filed under its ID. A new
// folder of the same name took that ID with them: its history then thinned the
// old folder's backups, and deleting its own deleted those too.
func TestANewFolderDoesNotTakeOverAnotherOnesBackups(t *testing.T) {
	a, _, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	old, other := filepath.Join(home, "Old", "Projects"), filepath.Join(home, "New", "Projects")
	music := filepath.Join(home, "Music")
	clips, movies := filepath.Join(home, "Clips"), filepath.Join(home, "New", "Clips")
	notes := filepath.Join(home, "Notes")
	for _, dir := range []string{old, other, music, clips, movies, notes} {
		putFile(t, dir, "a.txt", 10)
	}
	var stored []restic.Snapshot
	stored = append(stored, daily(cfg.PC, []string{"source=src-projects"}, []string{old}, 0, 2)...)
	stored = append(stored, daily("LAPTOP", []string{"source=src-music"}, []string{`C:\Elsewhere\Music`}, 0, 2)...)
	stored = append(stored, daily(cfg.PC, []string{restic.ArchiveTag, "aged=src-clips"}, []string{filepath.Join(clips, "2025", "a.mp4")}, 0, 2)...)
	stored = append(stored, daily(cfg.PC, []string{"source=src-notes"}, []string{notes}, 0, 2)...)
	stored = append(stored, daily(cfg.PC, []string{"source=src-notes"}, []string{`D:\Notes`}, 9, 2)...)
	listStored(t, a, cfg, stored)

	for _, c := range []struct{ dir, id, why string }{
		{other, "src-projects-2", "the backups under src-projects are of another folder"},
		{old, "src-projects", "its backups go on where they left off"},
		{music, "src-music", "another PC's backups are kept apart by the PC"},
		{movies, "src-clips-2", "the recordings under src-clips came out of another folder"},
		{clips, "src-clips", "its recordings are still its own"},
		{notes, "src-notes-2", "the older backups under src-notes are of another folder"},
	} {
		id, msg := a.addFolder(c.dir, FolderChoices{Category: "documents", Schedule: "manual"})
		if msg != "" {
			t.Fatalf("adding %s: %s", c.dir, msg)
		}
		if id != c.id {
			t.Errorf("%s was added as %s, not %s: %s", c.dir, id, c.id, c.why)
		}
	}
	// One that is on the list by now is not added again, however it is written.
	again := strings.ToUpper(other) + `\`
	if id, msg := a.addFolder(again, FolderChoices{Category: "documents", Schedule: "manual"}); !strings.Contains(msg, `already on the list, as "Projects"`) {
		t.Errorf("%s was added as %q beside %s: %s", again, id, other, msg)
	}
	if p := a.pickedFolder(again); p.Listed != "src-projects-2" || p.Name != "Projects" {
		t.Errorf("having picked %s: %+v", again, p)
	}
	idle(t, runner)
}

// The same on a PC that has not read what is stored yet, which may be anything.
func TestAFolderAddedBeforeStorageIsReadGetsAnIDOfItsOwn(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	old, other := filepath.Join(home, "Old", "Projects"), filepath.Join(home, "New", "Projects")
	putFile(t, old, "thesis.docx", 10)
	putFile(t, other, "a.txt", 10)
	for d := range 5 {
		backUpAt(t, repo, cfg.PC, fmt.Sprintf("2026-12-%02d 09:00:00", 1+d), old, "source=src-projects")
	}
	// Even if that history were written down as made here.
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 5 {
		t.Fatalf("%d backups: %v", len(snaps), err)
	}
	madeAll(t, snaps)

	id, msg := a.addFolder(other, FolderChoices{Category: "documents", Schedule: "manual", Priority: "bulk"})
	if msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if id == "src-projects" {
		t.Error("the new folder has the ID that the old one's backups are filed under")
	}
	if p := a.PreviewRemoteDelete(t.Context(), "source", id, "personal"); p.Error != "" || p.Count != 1 {
		t.Errorf("deleting the new folder's backups would delete %d: %+v", p.Count, p)
	}
	cleanUp(t, a)
	if n := holding(t, repo, "src-projects", "thesis.docx"); n != 5 {
		t.Errorf("%d of the 5 backups of the folder that is no longer on the list are left", n)
	}
}

// And so may the second of two that it is to go to.
func TestAFolderIsNamedByAllThatIsStored(t *testing.T) {
	newProfile(t)
	m := ownFiles(t, &App{})
	cfg := &config.Config{Repos: []config.Repo{{Name: "Here"}, {Name: "NAS"}},
		Categories: []config.Category{{ID: "docs", Repo: "Here", Also: []string{"NAS"}}}}
	src := config.Source{Name: "Projects", Category: "docs", Paths: []string{`C:\Projects`}}
	m.listed["Here"] = true
	if id := m.freeID(cfg, src); id == "src-projects" {
		t.Error("nobody knows yet what the NAS has under that name")
	}
	m.listed["NAS"] = true
	if id := m.freeID(cfg, src); id != "src-projects" {
		t.Errorf("with both read, it is %s", id)
	}
	m.groups = []*filesGroup{{Key: "NAS/source:src-projects", Kind: "source", Repo: "NAS", Tag: "source=src-projects",
		Snaps: []groupSnap{{ID: "a", Paths: []string{`D:\Projects`}}}}}
	if id := m.freeID(cfg, src); id != "src-projects-2" {
		t.Errorf("with another folder of that name on the NAS, it is %s", id)
	}

	// What it was called when it was on the list before makes no difference: its own backups
	// are its own. The newest say which they are, if it was there twice.
	stored := func(id, dir string, day int) *filesGroup {
		return &filesGroup{Key: "Here/source:" + id, Kind: "source", Repo: "Here", Tag: "source=" + id,
			Snaps: []groupSnap{{ID: id, Time: time.Date(2026, 12, day, 4, 0, 0, 0, time.Local), Paths: []string{dir}}}}
	}
	m.groups = append(m.groups, stored("src-code", `C:\Code`, 9), stored("src-old-work", `c:\projects\`, 3), stored("src-work", `C:\Projects`, 5))
	if id := m.freeID(cfg, src); id != "src-work" {
		t.Errorf("having been on the list as Work, it is %s", id)
	}
	cfg.Sources = []config.Source{{ID: "src-work", Paths: []string{`E:\Work`}}}
	if id := m.freeID(cfg, src); id != "src-old-work" {
		t.Errorf("with that one taken by now, it is %s", id)
	}
	m.groups[2].Snaps = append(m.groups[2].Snaps, groupSnap{ID: "b", Paths: []string{`C:\Older\Work`}})
	if id := m.freeID(cfg, src); id != "src-projects-2" {
		t.Errorf("with another folder's among them, it is %s", id)
	}

	// Nor does where it was on the PC whose place this one has taken.
	cfg.Moved, src.Paths = config.Moves{{From: `C:\Users\ann`, To: `C:\Users\ben`}}, []string{`C:\Users\ben\Projects`}
	for _, was := range []string{"src-projects", "src-code"} {
		m.groups = []*filesGroup{stored(was, `C:\Users\ann\Projects`, 9)}
		if id := m.freeID(cfg, src); id != was {
			t.Errorf("having been %s on the old PC, it is %s", was, id)
		}
		if had := m.had(cfg, was); !slices.Equal(had, src.Paths) {
			t.Errorf("its backups had %q", had)
		}
	}
}

// Taking a folder off the list and adding it again was once the only way there
// was to put it in another category. Its backups stayed all the while, and one
// that keeps less thinned them a month later, which nothing had said.
func TestAddingAFolderAgainSaysWhatItGivesUp(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Projects")
	putFile(t, dir, "thesis.docx", 10)
	for d := range 9 {
		backUpAt(t, repo, cfg.PC, fmt.Sprintf("2026-12-%02d 09:00:00", 1+d), dir, "source=src-projects")
	}
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 9 {
		t.Fatalf("%d backups: %v", len(snaps), err)
	}
	madeAll(t, snaps)

	// Storage not read yet, so nothing is known of it, and it gets an ID of its
	// own that takes nothing away.
	if p := a.PreviewAddFolder(dir, FolderChoices{Category: "documents", Priority: "bulk"}); len(p.Fewer) > 0 {
		t.Errorf("before anything was read: %+v", p)
	}
	files.relist()

	for _, c := range []struct {
		dir, name, priority string
		fewer               []string
		removes             int
	}{
		{dir, "", "critical", []string{"Projects"}, 0}, // no longer kept for good, though none goes yet
		{dir, "", "bulk", []string{"Projects"}, 9},
		{filepath.Join(home, "Other", "Projects"), "", "bulk", []string{}, 0},
		// Its history is its own under another name as well.
		{dir, "My projects", "bulk", []string{"My projects"}, 9},
	} {
		p := a.PreviewAddFolder(c.dir, FolderChoices{Name: c.name, Category: "documents", Priority: c.priority})
		if !p.Known || p.Removes != c.removes || !slices.Equal(p.Fewer, c.fewer) {
			t.Errorf("adding %s as %q, %s, is said to do this: %+v", c.dir, c.name, c.priority, p)
		}
	}
	if cfg, err = a.cfg(); err != nil || len(cfg.Sources) != 0 {
		t.Fatalf("asking added %d folder(s): %v", len(cfg.Sources), err)
	}

	// And that is what happens. The backup made on adding it takes the last
	// place there is.
	as := FolderChoices{Category: "documents", Schedule: "manual", Priority: "bulk"}
	p := a.PreviewAddFolder(dir, as)
	id, msg := a.addFolder(dir, as)
	if msg != "" || id != "src-projects" {
		t.Fatalf("added as %q: %s", id, msg)
	}
	idle(t, runner)
	if removed := cleanUp(t, a); removed != p.Removes || removed != 9 {
		t.Errorf("the question said %d backups go, and %d of 9 went", p.Removes, removed)
	}
	if !slices.Equal(p.Folders, []FolderPruned{{"Projects", 9}}) {
		t.Errorf("the question would say they are of %v", p.Folders)
	}
}

// What a change removes is counted from the list of what is stored. With one of
// two storages out of reach when that was read, it said nothing would go there.
func TestNothingIsCountedInStorageThatWasNotRead(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos, config.Repo{Name: "nas", URL: filepath.Join(t.TempDir(), "gone"), Backend: "local", Secret: "test-repo"})
		for i := range c.Categories {
			if c.Categories[i].ID == "projects" {
				c.Categories[i].Repo = "nas"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := setSources(t, a,
		config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents", Paths: []string{`C:\Docs`}, Enabled: true},
		config.Source{ID: "src-code", Name: "Code", Kind: config.KindFolder, Category: "projects", Paths: []string{`C:\Code`}, Enabled: true})

	// What was known of both last time.
	m := ownFiles(t, a)
	docs := daily(cfg.PC, []string{"source=src-docs"}, []string{`C:\Docs`}, 0, 30)
	code := daily(cfg.PC, []string{"source=src-code"}, []string{`C:\Code`}, 0, 30)
	madeAll(t, append(slices.Clone(docs), code...))
	m.groups = append(groupSnapshots(cfg, "personal", docs), groupSnapshots(cfg, "nas", code)...)
	m.fromDisk = true
	m.relist()
	if !m.listed["personal"] || m.listed["nas"] || m.failed["nas"] == "" || len(m.failed) != 1 {
		t.Fatalf("one of the two was to be out of reach: read %v, and not %q", m.listed, m.failed)
	}

	one := config.Retention{Daily: 1}
	if p := a.PreviewCategory("projects", "normal", one); p.Known || p.Removes != 0 || !slices.Equal(p.Fewer, []string{"Code"}) {
		t.Errorf("for the storage that was not read: %+v", p)
	}
	if p := a.PreviewPrune("nas"); p.Known {
		t.Errorf("a prune of it is said to remove %d", p.Removes)
	}
	if p := a.PreviewCategory("documents", "normal", one); !p.Known || !slices.Equal(p.Fewer, []string{"Docs"}) {
		t.Errorf("for the one that was: %+v", p)
	}

	// A folder that goes to both is counted in both, or not at all.
	asked := func(names ...string) PrunePreview {
		t.Helper()
		if err := a.updateCfg(func(c *config.Config) error { return c.SendCategory("documents", names) }); err != nil {
			t.Fatal(err)
		}
		p := a.PreviewCategory("documents", "normal", one)
		if !slices.Equal(p.Fewer, []string{"Docs"}) {
			t.Errorf("sent to %q: %+v", names, p)
		}
		return p
	}
	also := daily(cfg.PC, []string{"source=src-docs"}, []string{`C:\Docs`}, 100, 30)
	madeAll(t, also)
	m.groups = append(groupSnapshots(cfg, "personal", docs), groupSnapshots(cfg, "nas", also)...)
	if p := asked("personal", "nas"); p.Known || p.Removes != 0 {
		t.Errorf("for both, with one of them not read: %+v", p)
	}
	m.listed["nas"] = true
	each := []PrunePreview{asked("personal"), asked("nas")}
	if p := asked("personal", "nas"); !p.Known || each[0].Removes == 0 || each[1].Removes == 0 || p.Removes != each[0].Removes+each[1].Removes {
		t.Errorf("for both: %+v, and for each %+v", p, each)
	}
	// Taken off the list and added again, its backups are in both all the same.
	if err := a.updateCfg(func(c *config.Config) error { c.Remove("src-docs"); return nil }); err != nil {
		t.Fatal(err)
	}
	if p := a.PreviewAddFolder(`C:\Docs`, FolderChoices{Category: "documents", Priority: "bulk"}); !p.Known || p.Removes != 60 || !slices.Equal(p.Folders, []FolderPruned{{"Docs", 60}}) {
		t.Errorf("adding it again: %+v", p)
	}
}

// What a folder left in storage that it does not go to any more stays there for good, until
// it is sent there again. From then on its history counts for those as well, and all that
// was asked before was where it should go.
func TestSendingFoldersBackSaysWhatTheyGiveUp(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	folder := func(name, category string, p config.Priority) config.Source {
		return config.Source{ID: "src-" + strings.ToLower(name), Name: name, Kind: config.KindFolder, Category: category, Priority: p,
			Paths: []string{`C:\` + name}, Enabled: true}
	}
	asked, off, own, attic, all := folder("Asked", "projects", "bulk"), folder("Off", "projects", "bulk"),
		folder("Own", "documents", "bulk"), folder("Attic", "documents", "bulk"), folder("All", "projects", "bulk")
	asked.Schedule, off.Enabled, own.Repo, all.Retention = config.ScheduleManual, false, "personal", config.Retention{Daily: -1}
	attic.Archived, attic.ArchiveSnapshot = true, "an archive"
	if err := a.updateCfg(func(c *config.Config) error {
		for _, name := range []string{"nas", "usb", "far"} {
			c.Repos = append(c.Repos, config.Repo{Name: name, URL: filepath.Join(t.TempDir(), name), Backend: "local", Secret: "test-repo"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := setSources(t, a, folder("Docs", "documents", "bulk"), own, attic, folder("Code", "projects", "normal"), asked, off, all,
		folder("Fresh", "irreplaceable", ""))

	// A month of each in personal, where all of them go, and one from before in the others.
	m := ownFiles(t, a)
	stored := func(repo string, from int, names ...string) (out []*filesGroup) {
		for _, name := range names {
			of := daily(cfg.PC, []string{"source=src-" + strings.ToLower(name)}, []string{`C:\` + name}, from, 30)
			madeAll(t, of)
			out = append(out, groupSnapshots(cfg, repo, of)...)
		}
		return out
	}
	every := []string{"Docs", "Own", "Attic", "Code", "Asked", "Off", "All"}
	m.groups = slices.Concat(stored("personal", 0, append(every, "Fresh")...), stored("nas", 100, every...), stored("usb", 200, "Docs"))
	// Another PC's, which are never this one's to thin.
	for _, repo := range []string{"nas", "far"} {
		m.groups = append(m.groups, groupSnapshots(cfg, repo, daily("LAPTOP", []string{"source=src-docs"}, []string{`C:\Docs`}, 100, 30))...)
	}
	m.listedAt, m.listed = time.Now(), map[string]bool{"personal": true, "nas": true, "far": true}

	source := func(name string, to ...string) func() PrunePreview {
		return func() PrunePreview { return a.PreviewSourceStorage("src-"+name, to) }
	}
	for _, c := range []struct {
		what    string
		preview func() PrunePreview
		want    string
	}{
		{"where it goes now", source("docs", "personal"), "nothing goes"},
		{"to the NAS as well", source("docs", "personal", "nas"), "30 go: [{Docs 30}], fewer of [Docs], from [nas]"},
		{"to the NAS alone", source("docs", "nas"), "30 go: [{Docs 30}], fewer of [Docs], from [nas]"},
		{"to storage that has none of it", source("docs", "personal", "far"), "nothing goes"},
		{"to storage not read yet", source("docs", "personal", "usb"), "not known: fewer of [Docs], from [usb]"},
		{"to that and to the NAS", source("docs", "usb", "nas"), "not known: fewer of [Docs], from [nas usb]"},
		{"nowhere", source("docs"), "not known: fewer of [], from []"},
		// Nothing new is stored there by the next prune, so the newest of the old ones stays.
		{"one that is backed up when asked for", source("asked", "personal", "nas"), "29 go: [{Asked 29}], fewer of [Asked], from [nas]"},
		{"one that is switched off", source("off", "personal", "nas"), "29 go: [{Off 29}], fewer of [Off], from [nas]"},
		{"one that keeps everything", source("all", "personal", "nas"), "nothing goes"},
		{"an archived one", source("attic", "personal", "nas"), "not known: fewer of [], from []"},
		// The one with storage of its own, and the archived one, do not go along.
		{"a category", func() PrunePreview {
			return a.PreviewCategoryStorage(map[string][]string{"documents": {"personal", "nas"}})
		},
			"30 go: [{Docs 30}], fewer of [Docs], from [nas]"},
		{"two categories", func() PrunePreview {
			return a.PreviewCategoryStorage(map[string][]string{"documents": {"personal", "nas"}, "irreplaceable": {"nas"}})
		}, "30 go: [{Docs 30}], fewer of [Docs], from [nas]"},
		{"one that has gone meanwhile", func() PrunePreview { return a.PreviewCategoryStorage(map[string][]string{"none": {"nas"}}) },
			"not known: fewer of [], from []"},
	} {
		p, got := c.preview(), ""
		switch {
		case !p.Known:
			got = fmt.Sprintf("not known: fewer of %v, from %v", p.Fewer, p.From)
		case p.Removes == 0 && len(p.Folders)+len(p.Fewer)+len(p.From) == 0:
			got = "nothing goes"
		default:
			got = fmt.Sprintf("%d go: %v, fewer of %v, from %v", p.Removes, p.Folders, p.Fewer, p.From)
		}
		if got != c.want {
			t.Errorf("sent %s: %s, want %s", c.what, got, c.want)
		}
	}
	// Code keeps more than one, and not all of it.
	if p := a.PreviewSourceStorage("src-code", []string{"personal", "nas"}); !p.Known || p.Removes == 0 || p.Removes >= 30 ||
		!slices.Equal(p.Fewer, []string{"Code"}) || !slices.Equal(p.From, []string{"nas"}) {
		t.Errorf("one of normal importance: %+v", p)
	}
	if got := settings(t, a); got.Resolve(got.Sources[0]).GoesTo("nas") {
		t.Error("asking sent it there")
	}

	// Taking storage out of the settings sends folders to what is left, which nobody chooses.
	if err := a.updateCfg(func(c *config.Config) error { c.Remove(attic.ID); return nil }); err != nil {
		t.Fatal(err)
	}
	const of = " “nas” has backups of “Docs”, “Own”, “Code” and 2 more from before, and the next cleanup then deletes "
	code := a.PreviewSourceStorage("src-code", []string{"nas"}).Removes
	if u, want := a.StorageUse("personal"), fmt.Sprintf("%s%d of them that it would have left.", of, 30+30+29+29+code); !strings.Contains(u.Text, want) {
		t.Errorf("before removing the storage they go to: %+v\nwant%s", u, want)
	}
	delete(m.listed, "nas")
	if u, want := a.StorageUse("personal"), of+"those past the history that each of them keeps."; !strings.Contains(u.Text, want) {
		t.Errorf("with the other not read: %+v\nwant%s", u, want)
	}
	if u := a.StorageUse("far"); u.Blocker != "" || strings.Contains(u.Text, "prune") {
		t.Errorf("before removing one that nothing goes to: %+v", u)
	}
}

// And the number is what then goes, once the folder has been there again.
func TestAFolderSentBackKeepsWhatWasSaid(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)
	dir := filepath.Join(home, "Docs")
	putFile(t, dir, "thesis.docx", 10)
	given(t, a, "NAS", filepath.Join(t.TempDir(), "nas"))
	cfg := setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Priority: config.PriorityBulk, Paths: []string{dir}, Enabled: true, Repo: "NAS"})
	for d := range 4 {
		backUpAt(t, repo, cfg.PC, fmt.Sprintf("2026-12-%02d 09:00:00", 1+d), dir, "source=src-docs")
	}
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 4 {
		t.Fatalf("%d backups: %v", len(snaps), err)
	}
	madeAll(t, snaps)
	files.relist()

	p := a.PreviewSourceStorage("src-docs", []string{"NAS", "personal"})
	if !p.Known || p.Removes != 4 {
		t.Errorf("before it is sent there again: %+v", p)
	}
	if msg := a.SetSourceStorage("src-docs", []string{"NAS", "personal"}); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, a, "Docs")
	// Whoever asks for the prune right away has it counted with that backup.
	if now := a.PreviewPrune("personal"); !now.Known || now.Removes != p.Removes {
		t.Errorf("asked about right after the backup, a prune would remove %+v", now)
	}
	if removed := cleanUp(t, a); removed != p.Removes {
		t.Errorf("the question said that %d backups go, and %d did", p.Removes, removed)
	}
}

// Storage that has just been added is being read while the page that added it asks what
// should go there. Asked before that is done, nothing was known to be in it.
func TestAQuestionWaitsForStorageThatIsBeingRead(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos, config.Repo{Name: "nas", URL: filepath.Join(t.TempDir(), "nas"), Backend: "local", Secret: "test-repo"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Priority: config.PriorityBulk, Paths: []string{`C:\Docs`}, Enabled: true})
	old := daily(cfg.PC, []string{"source=src-docs"}, []string{`C:\Docs`}, 100, 30)
	madeAll(t, old)

	m := ownFiles(t, a)
	m.listed["personal"] = true
	set := func(change func()) {
		m.mu.Lock()
		defer m.mu.Unlock()
		change()
	}
	for what, ask := range map[string]func(names ...string) PrunePreview{
		"a folder": func(names ...string) PrunePreview { return a.PreviewSourceStorage("src-docs", names) },
		"a category": func(names ...string) PrunePreview {
			return a.PreviewCategoryStorage(map[string][]string{"documents": names})
		},
	} {
		// Nothing to wait for: it has been read.
		set(func() { m.listing = true })
		at := time.Now()
		if ask("personal"); time.Since(at) > readWait/2 {
			t.Errorf("sending %s to storage that has been read, the question took %s", what, time.Since(at))
		}
		go func() {
			// It was being read already when the other was added, so it goes round once more.
			time.Sleep(200 * time.Millisecond)
			set(func() { m.listing, m.again = false, true })
			time.Sleep(200 * time.Millisecond)
			set(func() { m.listing, m.again = true, false })
			time.Sleep(200 * time.Millisecond)
			set(func() { m.listing, m.listed["nas"], m.groups = false, true, groupSnapshots(cfg, "nas", old) })
		}()
		if p := ask("personal", "nas"); !p.Known || p.Removes != 30 {
			t.Errorf("sending %s to storage that is being read: %+v", what, p)
		}
		// One that cannot be read is not waited for.
		set(func() { delete(m.listed, "nas"); m.groups = nil })
		if p := ask("personal", "nas"); p.Removes != 0 || len(p.Fewer) != 0 {
			t.Errorf("sending %s, with nothing known of it: %+v", what, p)
		}
	}

	// A prune is for good, so what it removes is counted once all of it has been read, but
	// it is not waited for any longer than somebody would who has pressed a button.
	set(func() { m.listing = true })
	go func() {
		time.Sleep(200 * time.Millisecond)
		set(func() { m.listing, m.groups = false, groupSnapshots(cfg, "personal", old) })
	}()
	if p := a.PreviewPrune("personal"); !p.Known || p.Removes != 29 {
		t.Errorf("a prune of storage that is being read: %+v", p)
	}
	was := countWait
	t.Cleanup(func() { countWait = was })
	countWait = 300 * time.Millisecond
	set(func() { m.listing = true })
	if p := a.PreviewPrune("personal"); p.Removes != 29 {
		t.Errorf("a prune of storage that gives no answer: %+v", p)
	}
	set(func() { m.listing = false })
}
