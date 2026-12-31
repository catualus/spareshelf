package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// Each night's archive of old recordings joins one group of its own, kept out
// of the source's backups, with a made-up first entry holding all of them.
func TestAgedArchivesGroupTogether(t *testing.T) {
	cfg := &config.Config{
		Categories: []config.Category{{ID: "documents", Repo: "personal"}},
		Sources:    []config.Source{{ID: "src-clips", Name: "Clips", Category: "documents", Paths: []string{`C:\V\Clips`}}},
	}
	snaps := []restic.Snapshot{
		snapAt("b1", 4, []string{"source=src-clips"}, `C:\V\Clips`),
		snapAt("n1", 5, []string{"archive", "aged=src-clips"}, `C:\V\Clips\Game A\a.mp4`),
		snapAt("n2", 6, []string{"archive", "aged=src-clips"}, `C:\V\Clips\Game B\b.mp4`, `C:\V\Clips\Game B\c.mp4`),
	}
	gs := groupSnapshots(cfg, "personal", snaps)
	sortGroups(gs)
	if len(gs) != 2 || gs[0].Kind != "source" || len(gs[0].Snaps) != 1 {
		t.Fatalf("the archives leaked into the source's backups: %+v", gs)
	}
	g := gs[1]
	if g.Key != "personal/aged:src-clips" || g.Name != "Clips — archived recordings" || !g.Archived || g.Tag != "archive,aged=src-clips" {
		t.Errorf("group %+v", g)
	}
	if len(g.Snaps) != 3 || !g.latest().merged() || g.latest().Parts[0] != "n2" || g.latest().Parts[1] != "n1" {
		t.Fatalf("snaps %+v", g.Snaps)
	}
	for _, s := range g.Snaps {
		if len(s.Paths) != 1 || s.Paths[0] != `C:\V\Clips` {
			t.Errorf("%s has roots %v, want the source's folder", s.ID, s.Paths)
		}
	}
	if got := snapshotLabel(cfg, "personal", restic.Snapshot{Tags: []string{"archive", "aged=src-clips"}}); got != "Clips (archived recordings)" {
		t.Errorf("label %q", got)
	}
	if why, unsure := notHere(t.Context(), cfg, g); why == "" || unsure {
		t.Errorf("archived recordings are said to be here: %q, unsure: %v", why, unsure)
	}

	// A source removed since: its folder is worked out from the files.
	gs = groupSnapshots(&config.Config{}, "personal", snaps[1:])
	if p := gs[0].latest().Paths; len(p) != 1 || p[0] != `C:\V\Clips` {
		t.Errorf("roots without the source: %v", p)
	}
}

// On a PC that took another's place, what that one had archived is where its folder was. Looked
// for where the folder is now, none of it was found, and nothing else has these recordings.
func TestOldRecordingsOfThePCBeforeThisOne(t *testing.T) {
	cfg := &config.Config{
		Categories: []config.Category{{ID: "documents", Repo: "personal"}},
		Sources:    []config.Source{{ID: "src-v", Name: "Videos", Category: "documents", Paths: []string{`C:\Users\new\Videos`}}},
		Moved:      config.Moves{{From: `C:\Users\old`, To: `C:\Users\new`}},
	}
	a := &App{}
	m := ownFiles(t, a)
	m.groups = groupSnapshots(cfg, "personal", []restic.Snapshot{
		snapAt("n1", 5, []string{"archive", "aged=src-v"}, `C:\Users\old\Videos\Game\a.mkv`, `C:\Users\old\Videos\b.mkv`),
		snapAt("n2", 6, []string{"archive", "aged=src-v"}, `C:\Users\new\Videos\Game\c.mkv`),
	})
	g := m.groups[0]
	for id, user := range map[string]string{"n1": "old", "n2": "new"} {
		s, ok := g.snap(id)
		if !ok || !slices.Equal(s.Paths, []string{`C:\Users\` + user + `\Videos`}) {
			t.Fatalf("%s is of %q", id, s.Paths)
		}
		b, top := catalog.NewBuilder(id, s.Paths), "/C/Users/"+user+"/Videos"
		b.Add(restic.Entry{Path: top, Name: "Videos", Type: "dir"})
		b.Add(restic.Entry{Path: top + "/Game", Name: "Game", Type: "dir"})
		for _, name := range map[string][]string{"n1": {"Game/a.mkv", "b.mkv"}, "n2": {"Game/c.mkv"}}[id] {
			b.Add(restic.Entry{Path: top + "/" + name, Name: filepath.Base(name), Type: "file", Size: 1})
		}
		m.mem[id] = &memIndex{x: b.Finish(), used: time.Now()}
	}
	if v := a.FilesList(g.Key, "", "Game"); len(v.Rows) != 2 {
		t.Errorf("in Game there are %+v", v.Rows)
	}
	want := map[string][]string{"n1": {"/C/Users/old/Videos/b.mkv", "/C/Users/old/Videos/Game"}, "n2": {"/C/Users/new/Videos/Game"}}
	parts, err := splitByOrigin(g, g.latest(), []string{"b.mkv", "Game"})
	if err != nil || len(parts) != 2 {
		t.Fatalf("they come from %+v, %v", parts, err)
	}
	for _, p := range parts {
		if !slices.Equal(p.items, want[p.snap.ID]) {
			t.Errorf("out of %s comes %q", p.snap.ID, p.items)
		}
	}
	if _, s, sp, err := a.resolvePath(g.Key, "", "b.mkv"); err != nil || s.ID != "n1" || sp != "/C/Users/old/Videos/b.mkv" {
		t.Errorf("one of them is %s in %s, %v", sp, s.ID, err)
	}
}

// Two real nightly archives, browsed as one folder: every recording is found,
// each traced to its own night, and a folder spanning both nights is saved as
// one folder.
func TestAgedArchivesBrowseAndRestore(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "Clips")
	old := time.Now().AddDate(0, 0, -30)
	put := func(rel, data string) {
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}
	night := func() {
		sel, err := archive.SelectAged([]string{root}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.RunFiles(ctx, []archive.Storage{{Repo: repo}}, sel,
			archive.Options{Tags: []string{restic.ArchiveTag, "aged=src-clips"}}, func(restic.Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	put(`Game A\a.mp4`, "aaa")
	night()
	put(`Game A\b.mp4`, "bbbb")
	put(`Game B\c.mp4`, "cc")
	night()

	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{PC: config.ThisPC(), Sources: []config.Source{{ID: "src-clips", Name: "Clips", Paths: []string{root}}}}
	gs := groupSnapshots(cfg, "personal", snaps)
	if len(gs) != 1 {
		t.Fatalf("%d groups", len(gs))
	}
	g := gs[0]

	a := &App{}
	m := ownFiles(t, a)
	m.groups = gs
	for _, s := range g.Snaps[1:] {
		b := catalog.NewBuilder(s.ID, s.Paths)
		if err := repo.WalkSnapshot(ctx, s.ID, b.Add); err != nil {
			t.Fatal(err)
		}
		m.mem[s.ID] = &memIndex{x: b.Finish(), used: time.Now()}
	}

	v := a.FilesList(g.Key, "", "Game A")
	if v.Mode != "index" || len(v.Rows) != 2 {
		t.Fatalf("Game A: mode %s, %d rows (%s)", v.Mode, len(v.Rows), v.Error)
	}
	if !m.has(g.latest().ID) {
		t.Error("the merged view does not report itself ready")
	}

	_, s, sp, err := a.resolvePath(g.Key, "", "Game A/a.mp4")
	if err != nil || s.ID != g.Snaps[2].ID || sp != restic.SnapshotPath(filepath.Join(root, `Game A\a.mp4`)) {
		t.Errorf("a.mp4 resolved to %s %s: %v (first night is %s)", short(s.ID), sp, err, short(g.Snaps[2].ID))
	}

	parts, err := splitByOrigin(g, g.latest(), []string{"Game A", "Game B/c.mp4"})
	if err != nil || len(parts) != 2 {
		t.Fatalf("split: %v %+v", err, parts)
	}
	dest := filepath.Join(tmp, "out")
	into := map[string]string{}
	for _, p := range parts {
		if _, err := restore.SaveTo(ctx, repo, p.snap.ID, p.items, dest, restore.FileOptions{Into: into}, func(restic.Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	for rel, want := range map[string]string{`Game A\a.mp4`: "aaa", `Game A\b.mp4`: "bbbb", `c.mp4`: "cc"} {
		got, err := os.ReadFile(filepath.Join(dest, rel))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "Game A (2)")); err == nil {
		t.Error("the folder was saved twice instead of once")
	}
}
