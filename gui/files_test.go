package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

func snapAt(id string, hour int, tags []string, paths ...string) restic.Snapshot {
	return restic.Snapshot{ID: id, Time: time.Date(2026, 9, 20, hour, 0, 0, 0, time.UTC), Tags: tags, Paths: paths}
}

func TestSnapshotsGroupIntoWhatTheyAreBackupsOf(t *testing.T) {
	cfg := &config.Config{
		Categories: []config.Category{{ID: "documents", Repo: "personal"}},
		Sources: []config.Source{
			{ID: "src-a", Name: "Alpha", Category: "documents", Paths: []string{`C:\a`}},
			{ID: "src-arch", Name: "Old project", Category: "documents", Archived: true, Paths: []string{`C:\old`}},
		},
	}
	snaps := []restic.Snapshot{
		snapAt("a1", 1, []string{"source=src-a"}, `C:\a`),
		snapAt("a2", 5, []string{"source=src-a"}, `C:\a`),
		snapAt("arch", 2, []string{"archive", "source=src-arch"}, `C:\old`),
		snapAt("gone", 3, []string{"source=src-removed"}, `C:\Users\x\Removed Thing`),
		// Tags Spareshelf no longer files anything under: still listed, by path.
		snapAt("old", 4, []string{"tier-a", "appid=1"}, `C:\Games\SomeGame`),
		snapAt("misc", 6, nil, `D:\Misc\Stuff`),
	}
	gs := groupSnapshots(cfg, "personal", snaps)
	sortGroups(gs)

	by := map[string]*filesGroup{}
	var order []string
	for _, g := range gs {
		by[g.Key] = g
		order = append(order, g.Name)
	}
	want := []string{"Alpha", "Old project", "Removed Thing", "SomeGame", "Stuff"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Errorf("order %v, want %v (sources, removed last among them, then other)", order, want)
	}

	a := by["personal/source:src-a"]
	if a == nil || len(a.Snaps) != 2 || a.Snaps[0].ID != "a2" {
		t.Fatalf("source group wrong or not newest first: %+v", a)
	}
	if a.Tag != "source=src-a" {
		t.Errorf("tag %q", a.Tag)
	}
	if !by["personal/source:src-arch"].Archived {
		t.Error("an archived source was not marked as the only copy")
	}
	if g := by["personal/source:src-removed"]; g == nil || !g.Gone {
		t.Error("a source no longer configured was not marked as removed")
	}
	if g := by["personal/other:"+pathsKey([]string{`C:\Games\SomeGame`})]; g == nil || g.Archived {
		t.Errorf("a snapshot under old game tags was not listed as an ordinary backup: %+v", g)
	}
	if g := by["personal/other:"+pathsKey([]string{`D:\Misc\Stuff`})]; g == nil || g.Tag != "" {
		t.Error("an untagged backup was not grouped by its paths")
	}
}

// A folder that was sent to other storage is in both. Under one name, which of
// the two was opened, or deleted, was anyone's guess.
func TestAFolderInTwoStoragesIsToldApart(t *testing.T) {
	cfg := &config.Config{
		Categories: []config.Category{{ID: "documents", Repo: "New"}},
		Sources: []config.Source{
			{ID: "src-a", Name: "Alpha", Category: "documents", Paths: []string{`C:\a`}},
			{ID: "src-b", Name: "Beta", Category: "documents", Paths: []string{`C:\b`}},
		},
	}
	old := groupSnapshots(cfg, "Old", []restic.Snapshot{
		snapAt("a1", 1, []string{"source=src-a"}, `C:\a`),
		snapAt("b1", 1, []string{"source=src-b"}, `C:\b`),
	})
	now := groupSnapshots(cfg, "New", []restic.Snapshot{snapAt("a2", 2, []string{"source=src-a"}, `C:\a`)})
	for _, c := range []struct {
		name string
		gs   []*filesGroup
		want []string
	}{
		{"in both", slices.Concat(old, now), []string{"Alpha (New)", "Alpha (Old)", "Beta"}},
		{"listed the other way round", slices.Concat(now, old), []string{"Alpha (New)", "Alpha (Old)", "Beta"}},
		{"in one of them again", old, []string{"Alpha", "Beta"}},
	} {
		tellApart(c.gs)
		sortGroups(c.gs)
		var got []string
		for _, g := range c.gs {
			got = append(got, g.title())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Two PCs that share a repository file their backups under the same tags. Each
// one's own are listed as they always were, and the other's under its name,
// whatever this PC's settings say about a folder with the same ID.
func TestAnotherPCsBackupsAreListedUnderItsName(t *testing.T) {
	cfg := &config.Config{
		PC:         "DESK",
		Categories: []config.Category{{ID: "documents", Repo: "personal"}},
		Sources: []config.Source{
			{ID: "documents", Name: "My documents", Category: "documents", Paths: []string{`C:\Users\me\Documents`}},
			{ID: "attic", Name: "Attic", Category: "documents", Archived: true, Paths: []string{`C:\Attic`}},
		},
	}
	from := func(pc, id string, hour int, tags []string, paths ...string) restic.Snapshot {
		s := snapAt(id, hour, tags, paths...)
		s.Hostname = pc
		return s
	}
	snaps := []restic.Snapshot{
		from("DESK", "d1", 1, []string{"source=documents"}, `C:\Users\me\Documents`),
		from("desk", "d2", 3, []string{"source=documents"}, `C:\Users\me\Documents`), // capitals do not make a PC
		from("LAPTOP", "l1", 5, []string{"source=documents"}, `C:\Users\you\Documents`),
		from("LAPTOP", "l2", 6, []string{"source=attic"}, `C:\Thesis`),
		from("LAPTOP", "l3", 2, []string{"source=photos"}, `D:\Photos`),
		from("LAPTOP", "l4", 7, []string{"archive", "source=photos"}, `D:\Photos`),
		from("LAPTOP", "l5", 8, []string{"archive", "aged=documents"}, `D:\Clips\a.mp4`, `D:\Clips\b.mp4`),
	}
	gs := groupSnapshots(cfg, "personal", snaps)
	sortGroups(gs)

	type listed struct {
		key, name, pc  string
		backups        int
		archived, gone bool
	}
	var got []listed
	for _, g := range gs {
		n := 0
		for _, s := range g.Snaps {
			if !s.merged() {
				n++
			}
		}
		got = append(got, listed{g.Key, g.Name, g.PC, n, g.Archived, g.Gone})
	}
	want := []listed{
		{"personal/source:documents", "My documents", "", 2, false, false},
		{"personal/source:documents@LAPTOP", "Documents on LAPTOP", "LAPTOP", 1, false, false},
		{"personal/source:photos@LAPTOP", "Photos on LAPTOP", "LAPTOP", 2, true, false},
		{"personal/source:attic@LAPTOP", "Thesis on LAPTOP", "LAPTOP", 1, false, false},
		{"personal/aged:documents@LAPTOP", "Clips on LAPTOP — archived recordings", "LAPTOP", 1, true, false},
	}
	if len(got) != len(want) {
		t.Fatalf("%d groups: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("group %d is %+v, want %+v", i, got[i], want[i])
		}
	}

	for _, g := range gs[1:] {
		if s, ok := sourceOf(cfg, g); ok {
			t.Errorf("%s was taken for this PC's %s", g.Name, s.Name)
		}
		if why, unsure := notHere(t.Context(), cfg, g); !unsure || !strings.Contains(why, "LAPTOP") {
			t.Errorf("deleting %s would be asked about as though this PC knew its files: %v %q", g.Name, unsure, why)
		}
	}
	if got := snapshotLabel(cfg, "personal", snaps[2]); got != "Documents on LAPTOP" {
		t.Errorf("Snapshots calls it %q", got)
	}
	if got := snapshotLabel(cfg, "personal", snaps[0]); got != "My documents" {
		t.Errorf("Snapshots calls this PC's own %q", got)
	}
}

func TestSearchRanksTheNameYouTypedFirst(t *testing.T) {
	names := []string{"my-config.json.bak", "old config", "config.json", "Config", "reconfigure.sh"}
	best := map[string]int{}
	for _, n := range names {
		best[n] = rankName(n, "config")
	}
	if !(best["Config"] == 0 && best["config.json"] == 0 && best["old config"] == 2 &&
		best["my-config.json.bak"] == 2 && best["reconfigure.sh"] == 3) {
		t.Errorf("ranks %v", best)
	}
	if rankName("configuration.md", "config") != 1 {
		t.Error("a name starting with the query should rank above one containing it")
	}
}

func TestDecodeTextTellsTextFromBinary(t *testing.T) {
	if s, ok := decodeText([]byte("hello\r\nworld\n"), false); !ok || s != "hello\r\nworld\n" {
		t.Error("plain text rejected")
	}
	if _, ok := decodeText([]byte("MZ\x90\x00\x03\x00\x00\x00"), false); ok {
		t.Error("an executable header was taken for text")
	}
	// UTF-16 LE with a byte-order mark, as regedit exports.
	u16 := []byte{0xFF, 0xFE, 'R', 0, 'e', 0, 'g', 0}
	if s, ok := decodeText(u16, false); !ok || s != "Reg" {
		t.Errorf("UTF-16 decoded as %q, %v", s, ok)
	}
	// A preview cut inside a multi-byte character is still text.
	cut := []byte("Überblick über")[:len("Überblick ü")-1]
	if s, ok := decodeText(cut, true); !ok || !strings.HasPrefix(s, "Überblick") {
		t.Errorf("truncated UTF-8 rejected: %q", s)
	}
	if s, ok := decodeText([]byte("\xEF\xBB\xBFwith bom"), false); !ok || s != "with bom" {
		t.Errorf("BOM not stripped: %q", s)
	}
	// Mostly text in a legacy code page: shown, with the odd byte replaced.
	if _, ok := decodeText([]byte("caf\xe9 au lait, plain enough to read"), false); !ok {
		t.Error("a Latin-1 accent made a readable file unpreviewable")
	}
}

func TestPathsInTheScreenAreCleanedAndClimbable(t *testing.T) {
	if got := cleanRel(`/a\b/../c/./d/`); got != "a/b/c/d" {
		t.Errorf("cleanRel = %q", got) // ".." is dropped, never followed
	}
	if parentRel("a/b/c") != "a/b" || parentRel("a") != "" {
		t.Error("parentRel")
	}
	c := crumbsFor("Website", "src/lib")
	if len(c) != 3 || c[0].Label != "Website" || c[0].Rel != "" || c[2].Rel != "src/lib" {
		t.Errorf("crumbs %+v", c)
	}
}

func TestRestoreSummaryReadsNaturally(t *testing.T) {
	got := cameBack("Website", "", &restore.FilesResult{Created: 3, Renamed: 1, Same: 10})
	want := "Website restored — 3 brought back, 1 kept alongside the current version, 10 already matched"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// The whole screen against the storage in your own settings: list what is stored, index
// the smallest source, browse it, search it, preview a file, list its
// versions and check what restoring it in place would do.
func TestFilesLive(t *testing.T) {
	if os.Getenv("SPARESHELF_PROBE") == "" {
		t.Skip("set SPARESHELF_PROBE=1 to browse the storage in your own settings")
	}
	a := &App{}
	m := ownFiles(t, a)

	start := time.Now()
	m.relist()
	if len(m.failed) > 0 {
		t.Logf("partial listing: %v", m.failed)
	}
	t.Logf("listed %d saved things in %s", len(m.groups), time.Since(start).Round(time.Millisecond))
	if len(m.groups) == 0 {
		t.Fatal("nothing listed")
	}

	// The smallest source with a summary, so the test is quick.
	var g *filesGroup
	for _, c := range m.groups {
		t.Logf("  %-9s %-28s %3d backups, newest %s, %d files", c.Kind, c.Name, len(c.Snaps), c.latest().Time.Local().Format("02 Jan 15:04"), c.latest().Files)
		if c.Kind == "source" && c.latest().Files > 20 && (g == nil || c.latest().Files < g.latest().Files) {
			g = c
		}
	}
	if g == nil {
		t.Fatal("no source to browse")
	}
	s := g.latest()
	t.Logf("browsing %s (%s)", g.Name, short(s.ID))

	// Before indexing, the top folder lists live.
	catalogDirHas := m.has(s.ID)
	v := a.FilesList(g.Key, "", "")
	t.Logf("first listing: mode %s, %d rows (index already on disk: %v)", v.Mode, len(v.Rows), catalogDirHas)
	if v.Mode != "index" && v.Mode != "live" {
		t.Fatalf("mode %s: %s", v.Mode, v.Error)
	}

	// Index it the way the worker does.
	b := &indexBuild{snapshotID: s.ID, key: g.Key, repo: g.Repo, roots: s.Paths, total: s.Files}
	start = time.Now()
	x, err := m.build(b)
	if err != nil {
		t.Fatal(err)
	}
	m.mem[s.ID] = &memIndex{x: x, used: time.Now()}
	t.Logf("indexed %d entries (%d files, summary said %d) in %s", x.Len(), x.Files(), s.Files, time.Since(start).Round(time.Millisecond))
	if s.Files > 0 && x.Files() != s.Files {
		t.Errorf("index holds %d files, restic's summary says %d", x.Files(), s.Files)
	}

	v = a.FilesList(g.Key, "", "")
	if v.Mode != "index" || len(v.Rows) == 0 {
		t.Fatalf("indexed listing: %+v", v)
	}
	t.Logf("top folder of %s (%s): %d rows", g.Name, v.Local, len(v.Rows))

	// Find a small text file to preview and look up.
	var rel string
	var walk func(r string, depth int)
	walk = func(r string, depth int) {
		if rel != "" || depth > 4 {
			return
		}
		l := a.FilesList(g.Key, "", r)
		for _, row := range l.Rows {
			p := row.Name
			if r != "" {
				p = r + "/" + row.Name
			}
			ext := strings.ToLower(path.Ext(row.Name))
			if row.Kind == "file" && row.Size > 0 && row.Size < 20000 && (ext == ".md" || ext == ".json" || ext == ".txt" || ext == ".js" || ext == ".ts" || ext == ".go" || ext == ".lua") {
				rel = p
				return
			}
		}
		for _, row := range l.Rows {
			if row.Kind == "dir" {
				p := row.Name
				if r != "" {
					p = r + "/" + row.Name
				}
				walk(p, depth+1)
			}
		}
	}
	walk("", 0)
	if rel == "" {
		t.Skip("no small text file found to preview")
	}
	t.Logf("file: %s", rel)

	// Listing a file lists its folder with it selected.
	if l := a.FilesList(g.Key, "", rel); l.Select != path.Base(rel) || l.Rel != parentRel(rel) {
		t.Errorf("listing a file: select %q rel %q", l.Select, l.Rel)
	}

	sr := a.FilesSearch(path.Base(rel), "", "")
	found := false
	for _, h := range sr.Hits {
		if h.Key == g.Key && h.Rel == rel {
			found = true
		}
	}
	t.Logf("search %q: %d total, %d shown, pending %v, took %s", path.Base(rel), sr.Total, len(sr.Hits), sr.Pending, sr.Took)
	if !found {
		t.Error("search did not find the file")
	}

	start = time.Now()
	p := a.FilePreview(context.Background(), g.Key, s.ID, rel)
	t.Logf("preview: kind %s, %d chars, truncated %v, error %q, in %s", p.Kind, len(p.Text), p.Truncated, p.Error, time.Since(start).Round(time.Millisecond))
	if p.Kind != "text" || p.Text == "" {
		t.Errorf("preview of a small text file: %+v", p.Reason)
	}

	start = time.Now()
	fv := a.FileVersions(context.Background(), g.Key, s.ID, rel)
	t.Logf("versions: %d distinct, on disk %s, error %q, in %s", len(fv.Versions), fv.OnDisk, fv.Error, time.Since(start).Round(time.Millisecond))
	for _, ver := range fv.Versions {
		t.Logf("  %s … %s  %d backups  %d B  onDisk=%v viewing=%v", ver.FirstWhen, ver.When, ver.Backups, ver.Size, ver.OnDisk, ver.Viewing)
	}
	if fv.Error != "" || len(fv.Versions) == 0 {
		t.Error("no versions found for a file in the newest backup")
	}

	rc := a.FilesRestoreCheck(g.Key, s.ID, []string{""})
	t.Logf("restore check of all of %s: %d files, %d missing, %d same, %d differ %v, known %v partial %v", g.Name, rc.Files, rc.Missing, rc.Same, rc.Differ, rc.Examples, rc.Known, rc.Partial)
	if !rc.Known || rc.Files != x.Files() && !rc.Partial {
		t.Errorf("restore check did not cover the backup: %+v", rc)
	}
}

func TestFilesLiveSaveTo(t *testing.T) {
	if os.Getenv("SPARESHELF_PROBE") == "" {
		t.Skip("set SPARESHELF_PROBE=1 to restore from the storage in your own settings")
	}
	a := &App{}
	m := ownFiles(t, a)
	m.relist()

	var g *filesGroup
	for _, c := range m.groups {
		if c.Kind == "source" && c.latest().Files > 5 && (g == nil || c.latest().Files < g.latest().Files) {
			g = c
		}
	}
	if g == nil {
		t.Fatal("no source")
	}
	s := g.latest()
	x, err := m.build(&indexBuild{snapshotID: s.ID, key: g.Key, repo: g.Repo, roots: s.Paths})
	if err != nil {
		t.Fatal(err)
	}
	m.mem[s.ID] = &memIndex{x: x, used: time.Now()}

	// The first file at the top, restored flat into a temp folder.
	var rel string
	for _, c := range x.Children(0) {
		if x.Kind[c] != 0 { // not a folder
			rel = x.Name[c]
			break
		}
	}
	if rel == "" {
		t.Skip("no file at the top of the smallest source")
	}
	_, s2, items, label, err := a.resolveItems(g.Key, s.ID, []string{rel})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := a.cfg()
	repo, _ := openRepo(cfg, g.Repo)
	dest := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := restore.SaveTo(ctx, repo, s2.ID, items, dest, restore.FileOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatalf("save %s: %v", label, err)
	}
	got, err := os.Stat(dest + `\` + rel)
	if err != nil {
		t.Fatalf("%s did not land directly in the folder: %v (placed %v)", rel, err, res.Placed)
	}
	i, _ := x.Lookup(rel)
	if got.Size() != x.Size[i] {
		t.Errorf("restored %d bytes, the index says %d", got.Size(), x.Size[i])
	}
	t.Logf("%s", cameBack(label, dest, res))
}

func TestDeletingByKeyNamesTheRightThing(t *testing.T) {
	g := &filesGroup{Key: "personal/source:src-notes", Kind: "source"}
	if groupID(g) != "src-notes" {
		t.Errorf("groupID = %q", groupID(g))
	}
	aged := &filesGroup{Key: "personal/aged:src-clips", Kind: "aged"}
	if groupID(aged) != "src-clips" {
		t.Errorf("groupID = %q", groupID(aged))
	}
	if !isSnapshotID(strings.Repeat("ab", 32)) || isSnapshotID("af5b48fc") || isSnapshotID(strings.Repeat("AB", 32)) {
		t.Error("isSnapshotID accepts something other than a full lower-case snapshot ID")
	}
}

// Deleting the backups of something whose folder is gone destroys the only
// copy, whatever the configuration says, and must get the typed confirmation.
// So does what is left of a folder on a disk that Windows was put on afresh,
// and one of two folders that has gone while the other is still there.
func TestOnlyCopyIncludesAFolderThatIsGone(t *testing.T) {
	root := t.TempDir()
	here, fresh, bare := filepath.Join(root, "Letters"), filepath.Join(root, "Desktop"), filepath.Join(root, "Bare")
	gone := filepath.Join(root, "Gone")
	file := putFile(t, here, `2019\a.txt`, 10)
	putFile(t, fresh, "desktop.ini", 10)
	if err := os.MkdirAll(filepath.Join(bare, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Windows lets no one but itself into this one.
	shut := filepath.Join(os.Getenv("SystemDrive")+`\`, "System Volume Information")
	// This PC took the place of one that had its letters there.
	was := filepath.Join(root, "Post")
	cfg := &config.Config{Moved: config.Moves{{From: was, To: here}}}

	for _, c := range []struct {
		what   string
		paths  []string
		unsure bool
		why    string // among others, and "" when the files are here
	}{
		{"a folder still on disk", []string{here}, false, ""},
		{"a file still on disk", []string{file}, false, ""},
		{"as restic writes a path", []string{restic.SnapshotPath(here)}, false, ""},
		{"one that was somewhere else on the PC before this one", []string{was}, false, ""},
		{"a folder no longer on disk", []string{gone}, false, "not on this disk any more"},
		{"one with nothing but what Windows puts there", []string{fresh}, false, "nothing in it any more"},
		{"one with only a folder in it", []string{bare}, false, "nothing in it any more"},
		{"two, of which one has gone", []string{here, gone}, false, gone},
		{"two, of which one is empty", []string{fresh, here}, false, fresh},
		{"two that have both gone", []string{gone, gone + " too"}, false, "not on this disk any more"},
		{"one that cannot be read", []string{shut}, true, shut},
		{"one of two that cannot be read", []string{here, shut}, true, "cannot tell"},
	} {
		if _, err := os.ReadDir(shut); c.unsure && err == nil {
			t.Logf("%s: this account can read %s", c.what, shut)
			continue
		}
		why, unsure := notHere(t.Context(), cfg, &filesGroup{Kind: "source", Gone: true, Snaps: []groupSnap{{Paths: c.paths}}})
		if unsure != c.unsure || !strings.Contains(why, c.why) || (why == "") != (c.why == "") {
			t.Errorf("%s: %q, unsure %v", c.what, why, unsure)
		}
	}
	if why, unsure := notHere(t.Context(), cfg, &filesGroup{Kind: "source", Archived: true, Snaps: []groupSnap{{Paths: []string{here}}}}); why == "" || unsure {
		t.Errorf("an archived source is said to be here: %q, unsure %v", why, unsure)
	}

	// One file that was left behind does not answer for all the others. What counts is the
	// backup that has the most, since a later one has only what was left as well.
	made := time.Date(2026, 3, 3, 14, 5, 0, 0, time.Local)
	for i := range 4 {
		putFile(t, here, fmt.Sprintf(`2020\%d.txt`, i), 10)
	}
	for had, want := range map[int64]string{
		0:  "", // one that is too old to say
		5:  "",
		10: "",
		11: "At least 6 of the 11 files in its backup of 3 Mar 2026, 14:05 are not on this disk any more",
	} {
		g := &filesGroup{Kind: "source", Snaps: []groupSnap{{Files: 5, Paths: []string{was}}, {Files: had, Time: made, Paths: []string{gone}}}}
		if why, unsure := notHere(t.Context(), cfg, g); why != want || unsure {
			t.Errorf("with 5 of the %d files of an older backup here: %q, unsure %v, want %q", had, why, unsure, want)
		}
	}
}

// What the Files screen would offer to delete for the removed sources, read
// from the storage in your own settings. Nothing is deleted.
func TestPreviewDeleteStoredLive(t *testing.T) {
	if os.Getenv("SPARESHELF_PROBE") == "" {
		t.Skip("set SPARESHELF_PROBE=1 to read the storage in your own settings")
	}
	a := &App{}
	m := ownFiles(t, a)
	m.relist()
	for _, g := range m.groups {
		if !g.Gone {
			continue
		}
		p := a.PreviewDeleteStored(context.Background(), g.Key)
		t.Logf("%-12s %-32s %d backup(s), %d bytes, only copy %v (%s) err %q blocker %q",
			g.Name, g.Key, p.Count, p.Bytes, p.LastCopy, p.Why, p.Error, p.Blocker)
		if p.Error != "" || p.Count != len(g.Snaps) || len(p.SnapshotIDs) != p.Count {
			t.Errorf("%s: preview does not match what is listed", g.Name)
		}
		for _, id := range p.SnapshotIDs {
			if !isSnapshotID(id) {
				t.Errorf("%s: %q would be refused by StartDeleteStored", g.Name, id)
			}
		}
	}
}
