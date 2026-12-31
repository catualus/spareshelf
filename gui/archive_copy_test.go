package main

import (
	"bytes"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// The archive is deleted from one storage on purpose, where an older backup stays, and gets lost
// from the other after that. The older one is what there is then, and nobody may give that up.
func TestAnArchiveThatWasDroppedHereAndLostThere(t *testing.T) {
	a, work, _, _ := inBoth(t)
	onAnotherDrive(t)
	id := backUp(t, a, "Work")
	putFile(t, work, "later.txt", 40)
	moveAway(t, a, id)
	as := func(name string) []string { return []string{sourceIn(t, a, id).ArchiveIn(name)} }
	forget := func(name string) {
		t.Helper()
		if err := opened(t, a, name).ForgetIDs(t.Context(), as(name), false, ""); err != nil {
			t.Fatal(err)
		}
	}
	after := func(done bool) {
		t.Helper()
		if _, err := a.afterDelete(settings(t, a), opened(t, a, "Here"), "Here", id, as("Here"), done); err != nil {
			t.Fatal(err)
		}
	}
	if after(true); sourceIn(t, a, id).ArchiveDropped("Here") {
		t.Error("it is there still, and counts as deleted")
	}
	// The delete was cut off while it made room, with the archive gone already.
	forget("Here")
	if after(false); !sourceIn(t, a, id).ArchiveDropped("Here") {
		t.Fatal("nobody noted that it was deleted")
	}
	listNow(t)
	only := func(name string) bool {
		cfg := settings(t, a)
		return len(onlyThere(cfg, lostArchives(cfg), name)) == 1
	}
	if lost := lostArchives(settings(t, a)); len(lost) > 0 || !only("USB") || only("Here") {
		t.Errorf("lost are %+v, only in USB %v, only in Here %v", lost, only("USB"), only("Here"))
	}
	if v := sourceView(t, a, id); v.Lost != nil || !slices.Equal(v.ArchivedIn, []string{"USB"}) {
		t.Errorf("Folders shows it in %q, lost %+v", v.ArchivedIn, v.Lost)
	}

	usb := opened(t, a, "USB")
	all, err := usb.Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	if err := usb.ForgetIDs(t.Context(), ids, false, ""); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	lost := lostArchives(settings(t, a))
	if len(lost) != 1 || len(lost[0].In) > 0 || !slices.ContainsFunc(lost[0].From, func(f LostFrom) bool { return f.Repo == "Here" && f.When != "" }) {
		t.Fatalf("lost are %+v", lost)
	}
	if !only("Here") || only("USB") {
		t.Errorf("only in Here %v, only in USB %v", only("Here"), only("USB"))
	}
	broughtBack(t, a, id, filepath.Join(work, "Work.txt"))
}

// The archive is being deleted from one storage of three when the connection goes, or the PC. It is
// the next look into the storage that says what came of it.
func TestAnArchiveThatWasBeingDeleted(t *testing.T) {
	a, work, _, _ := inBoth(t)
	onAnotherDrive(t)
	given(t, a, "Shed", filepath.Join(t.TempDir(), "shed"))
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Also = []string{"USB", "Shed"}; return nil }); err != nil {
		t.Fatal(err)
	}
	id := backUp(t, a, "Work")
	putFile(t, work, "later.txt", 40)
	moveAway(t, a, id)
	listNow(t)
	goes := func(repo string) string {
		t.Helper()
		as := sourceIn(t, a, id).ArchiveIn(repo)
		if err := a.updateCfg(func(c *config.Config) error { return c.ArchiveGoes(id, repo, true) }); err != nil {
			t.Fatal(err)
		}
		return as
	}
	goes("Here")
	if listNow(t); len(sourceIn(t, a, id).ArchiveGoing) > 0 || sourceIn(t, a, id).ArchiveDropped("Here") {
		t.Fatalf("it is there still, and the settings have %+v", sourceIn(t, a, id))
	}

	// Cut off with the archive gone and the older backup there.
	as := goes("Here")
	if err := opened(t, a, "Here").ForgetIDs(t.Context(), []string{as}, false, ""); err != nil {
		t.Fatal(err)
	}
	if listNow(t); len(sourceIn(t, a, id).ArchiveGoing) > 0 || !sourceIn(t, a, id).ArchiveDropped("Here") {
		t.Errorf("nobody noted that it was deleted: %+v", sourceIn(t, a, id))
	}
	if lost := lostArchives(settings(t, a)); len(lost) > 0 {
		t.Errorf("lost are %+v", lost)
	}
	// It doesn't stay archived where that was.
	if u := a.StorageUse("USB"); u.Blocker != "" || !strings.Contains(u.Text, "is archived in “Shed” as well") {
		t.Errorf("before the USB drive goes: %+v", u)
	}

	// With the older one gone as well, that storage has nothing of the folder. Until somebody has
	// looked, it doesn't count as one that has the archive.
	goes("USB")
	if u := a.StorageUse("Shed"); !strings.Contains(u.Blocker, "nowhere else for sure: a deletion in “USB” was cut off") {
		t.Errorf("before the shed goes: %+v", u)
	}
	stale := []LostArchive{{ID: id, From: []LostFrom{{Repo: "Here"}}, In: []string{"USB", "Shed"}}} // by a list from before that
	if in := onlyThere(settings(t, a), stale, "Shed"); len(in) != 1 {
		t.Errorf("with the first one lost, only in the shed are %+v", in)
	}
	all, err := opened(t, a, "USB").Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	if err := opened(t, a, "USB").ForgetIDs(t.Context(), ids, false, ""); err != nil {
		t.Fatal(err)
	}
	if listNow(t); sourceIn(t, a, id).ArchiveIn("USB") != "" || !sourceIn(t, a, id).Archived {
		t.Errorf("with nothing left there: %+v", sourceIn(t, a, id))
	}

	// While it is being deleted, a look into the storage finds nothing of it, and that is no loss.
	then := settings(t, a)
	if err := then.SetArchived(id, config.ArchivedTo{Repo: "USB", Snapshot: "0123456789"}); err != nil {
		t.Fatal(err)
	}
	then.Sources[0].ArchivedAt = time.Now().Add(-time.Hour)
	if lost := lostArchives(then); len(lost) != 1 {
		t.Fatalf("gone without anybody deleting it: %+v", lost)
	}
	if err := then.ArchiveGoes(id, "USB", true); err != nil {
		t.Fatal(err)
	}
	if lost := lostArchives(then); len(lost) > 0 {
		t.Errorf("lost while it is being deleted: %+v", lost)
	}

	// A delete writes it down by itself, before it begins.
	p := asksOf(t, a, id, "Shed")
	as = sourceIn(t, a, id).ArchiveIn("Shed")
	if msg := a.StartDeleteRemote("source", id, "Shed", []string{as}, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	noted := false
	for end := time.Now().Add(time.Minute); time.Now().Before(end) && !sourceIn(t, a, id).ArchiveDropped("Shed"); time.Sleep(5 * time.Millisecond) {
		noted = noted || sourceIn(t, a, id).ArchiveLeaves("Shed")
	}
	idle(t, runner)
	if s := sourceIn(t, a, id); !noted || len(s.ArchiveGoing) > 0 || !s.ArchiveDropped("Shed") {
		t.Errorf("written down before: %v; afterwards %+v, %+v", noted, s, runner.snapshot())
	}
}

// The last archive of a folder went, and the delete was cut off after that. The look that finds
// it out has the history say as well that nothing is left, or the folder counted as backed up.
func TestTheLastArchiveWasBeingDeleted(t *testing.T) {
	onAnotherDrive(t)
	a, _ := freshPC(t, "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	id := backUp(t, a, "Work")
	moveAway(t, a, id)
	listNow(t)
	if err := a.updateCfg(func(c *config.Config) error { return c.ArchiveGoes(id, "Here", true) }); err != nil {
		t.Fatal(err)
	}
	someoneDeletes(t, a, "Here")
	if listNow(t); sourceIn(t, a, id).Archived {
		t.Fatalf("it is archived still: %+v", sourceIn(t, a, id))
	}
	if r := lastOf(t, history.ActionDelete); r.SourceID != id || r.Repo != "Here" {
		t.Errorf("the history has %+v", r)
	}
}

// The snapshot a folder was archived to can be gone from storage, while the backup
// made minutes before archiving and a near empty one made after it (when only a
// second folder was left) remain.
func TestAnArchivedFolderComesBackFromTheBackupBeforeItWhenItsArchiveIsGone(t *testing.T) {
	at := time.Date(2026, 9, 1, 12, 3, 0, 0, time.Local)
	pm := `C:\Users\u\Documents\Recipes`
	cache := `C:\Users\u\AppData\Local\Recipes\Pictures`
	src := config.Source{ID: "src-pm", Name: "Recipes", Repo: "personal", Paths: []string{pm},
		Archived: true, ArchivedAt: at, ArchiveSnapshot: "1111aaaaaaaaaaaa"}
	cfg := &config.Config{Sources: []config.Source{src}}
	before := groupSnap{ID: "2222bbbbbbbbbbbb", Time: at.Add(-3 * time.Minute), Paths: []string{cache, pm}, Files: 4100}
	after := groupSnap{ID: "3333cccccccccccc", Time: at.Add(35 * time.Minute), Paths: []string{cache, pm}, Files: 200}
	older := groupSnap{ID: "0000aaaadddddddd", Time: at.Add(-48 * time.Hour), Paths: []string{pm}, Files: 4000}
	read := at.Add(time.Hour)
	seed := func(snaps ...groupSnap) {
		files.mu.Lock()
		files.groups = []*filesGroup{{Key: "personal/source:src-pm", Kind: "source", Repo: "personal", Read: read, Snaps: snaps}}
		files.mu.Unlock()
	}
	t.Cleanup(func() {
		files.mu.Lock()
		files.groups = nil
		files.mu.Unlock()
	})

	// Made in between with every file open, so it holds none of them.
	hollow := groupSnap{ID: "5555eeeeeeeeeeee", Time: at.Add(-time.Minute), Paths: []string{cache, pm}, Empty: true}
	seed(after, hollow, before, older)
	got := archiveCopy(cfg, src)
	if got.Snapshot != before.ID || !got.Fallback || got.Gone || got.Key != "personal/source:src-pm" || got.When != "1 Sep 2026, 12:00" {
		t.Fatalf("came back from %+v, want the backup just before archiving", got)
	}
	if len(got.Rels) != 1 || got.Rels[0] != "Recipes" {
		t.Errorf("the question covers %q, want only the archived folder", got.Rels)
	}

	// The archive itself still there: it, as always.
	arch := groupSnap{ID: src.ArchiveSnapshot, Time: at.Add(-10 * time.Second), Paths: []string{pm}}
	seed(after, arch, before)
	if got := archiveCopy(cfg, src); got.Snapshot != arch.ID || got.Fallback || len(got.Rels) != 1 || got.Rels[0] != "" {
		t.Errorf("with the archive there: %+v", got)
	}

	// Made by the PC whose place this one took, where the user's folder had another name.
	moved := &config.Config{Sources: cfg.Sources, Moved: config.Moves{{From: `C:\Users\old`, To: `C:\Users\u`}}}
	was := strings.Replace(pm, `\u\`, `\old\`, 1)
	arch.Paths = []string{cache, was}
	seed(arch)
	if got := archiveCopy(moved, src); !slices.Equal(got.Rels, []string{"Recipes"}) ||
		!slices.Equal(got.roots, []string{restic.SnapshotPath(was)}) {
		t.Errorf("from before this PC took the other's place: %q, of %q", got.Rels, got.roots)
	}

	// There the documents were in the user's own folder, and here OneDrive has them. All of that
	// folder is on the list as well, so where they were counted as a place on this PC, and the
	// archive as one of something else.
	attic := config.Source{ID: "attic", Name: "Attic", Paths: []string{`C:\Users\u\OneDrive\Documents\Attic`}}
	all := &config.Config{Sources: []config.Source{{ID: "all", Paths: []string{`C:\Users\u`}}, attic},
		Moved: config.Moves{{From: `C:\Users\u\Documents`, To: `C:\Users\u\OneDrive\Documents`}}}
	if got := rootsOf(all, []string{`C:\Users\u\Documents\Attic`}, attic.Paths); !slices.Equal(got, []string{"/C/Users/u/Documents/Attic"}) {
		t.Errorf("the archive from there is looked for as %q", got)
	}
	for from, want := range map[string]string{
		`C:\Users\u\Documents\Attic\a.txt`:          attic.Paths[0] + `\a.txt`,
		`C:\Users\u\OneDrive\Documents\Attic\a.txt`: attic.Paths[0] + `\a.txt`,
		`C:\Users\u\Documents\b.txt`:                `C:\Users\u\Documents\b.txt`,
	} {
		if got := backTo(all, attic)(from); got != want {
			t.Errorf("%s goes back to %s, want %s", from, got, want)
		}
	}
	if got := rootsOf(all, []string{`d:\Games`}, []string{`D:\Games`}); !slices.Equal(got, []string{"/d/Games"}) {
		t.Errorf("a drive with a small letter is looked for as %q", got)
	}

	// Only backups from after it, or with nothing in them: nothing to come back
	// from.
	seed(after, hollow)
	if got := archiveCopy(cfg, src); !got.Gone {
		t.Errorf("a backup made after archiving, or an empty one, was offered: %+v", got)
	}

	// Storage not listed yet: the recorded snapshot, unchecked.
	recorded := func(when string) {
		t.Helper()
		if got := archiveCopy(cfg, src); got.Snapshot != src.ArchiveSnapshot || got.Fallback || got.Gone || got.Key != "" || got.When != "" {
			t.Errorf("%s: %+v", when, got)
		}
	}
	files.mu.Lock()
	files.groups = nil
	files.mu.Unlock()
	recorded("before listing")

	// Listed before it was archived: the list has the backup from before, and says nothing
	// about the archive. Nor does one that was saved by a version that did not note when.
	for _, read = range []time.Time{at.Add(-time.Minute), {}} {
		seed(before, older)
		recorded("with a list from " + read.String())
	}
}

// The folder an archive came from may be one that cannot be made on this PC,
// such as that of a user by another name. Nothing was brought back then, the job
// said "restored", and the folder no longer counted as archived.
func TestAnArchiveThatCannotGoBackStaysArchived(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)
	anna := filepath.Join(home, "Anna's quota")
	docs := filepath.Join(anna, "Documents")
	letter := putFile(t, docs, "letter.txt", 10)
	backUpAt(t, repo, config.ThisPC(), "2026-12-01 10:00:00", docs, restic.ArchiveTag)
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("%d backups, %v", len(snaps), err)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources = []config.Source{{ID: "docs", Name: "Documents", Kind: config.KindFolder, Category: c.Categories[0].ID,
			Paths: []string{docs}, Repo: "personal", Enabled: true,
			Archived: true, ArchivedAt: snaps[0].Time, ArchiveSnapshot: snaps[0].ID}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	archived := func() bool {
		t.Helper()
		src, ok := settings(t, a).Source("docs")
		if !ok {
			t.Fatal("the folder is gone from the settings")
		}
		return src.Archived && src.ArchiveSnapshot != ""
	}
	bring := func() JobState {
		t.Helper()
		if msg := a.StartRestoreSource("docs", "", "newer", 0); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return runner.snapshot()
	}

	if err := os.RemoveAll(anna); err != nil {
		t.Fatal(err)
	}
	putFile(t, home, filepath.Base(anna), 1) // no folder can be made where a file has its name
	s := bring()
	if !s.Failed || !strings.HasPrefix(s.Message, "could not make "+docs) {
		t.Errorf("failed %v, and it says %q", s.Failed, s.Message)
	}
	if !archived() {
		t.Error("it counts as back on the PC")
	}
	if run := lastRun(t); run.Outcome != history.OutcomeFailed {
		t.Errorf("the history has it as %s", run.Outcome)
	}

	if err := os.Remove(anna); err != nil {
		t.Fatal(err)
	}
	if s := bring(); s.Failed || archived() {
		t.Errorf("with nothing in the way: failed %v, still archived %v, %q", s.Failed, archived(), s.Message)
	}
	if _, err := os.Stat(letter); err != nil {
		t.Error(err)
	}
}

// Files puts things back too. All of an archived folder could be here again that way, and it
// went on counting as archived: what was changed in it from then on was in no backup.
func TestAnArchivedFolderPutBackFromFiles(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos")
	here := filepath.Join(t.TempDir(), "here")
	given(t, a, "Here", here)
	dir := filepath.Join(home, "Photos")
	putFile(t, dir, "2025/sea.jpg", 20)
	id := backUp(t, a, "Photos")
	added := putNoise(t, dir, "2026/hill.jpg", 200<<10)
	moveAway(t, a, id)
	listNow(t)
	key := sourceKey("Here", id)
	g := files.group(key)
	if g == nil || len(g.Snaps) != 2 {
		t.Fatalf("stored of it is %+v", g)
	}
	archive, before := g.Snaps[0].ID, g.Snaps[1].ID
	for _, s := range g.Snaps { // what is in each, to compare the disk with
		if files.index(s.ID) == nil {
			files.request(g, s, false)
			for files.index(s.ID) == nil {
				files.run(files.next())
			}
		}
	}
	const stays = "Photos stays archived, so nothing in it is backed up until you bring it back in Folders"

	put := func(snap, rel string, back bool) string {
		t.Helper()
		if c := a.FilesRestoreCheck(key, snap, []string{rel}); c.Error != "" || c.Archived != "Photos" || c.Back != back {
			t.Errorf("before %q of %s is put back: %+v", rel, short(snap), c)
		}
		if msg := a.FilesPutBack(key, snap, []string{rel}, "skip", 0); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		s := runner.snapshot()
		if s.Failed || sourceView(t, a, id).Archived == back {
			t.Errorf("with %q of %s put back: failed %v, back %v, %q", rel, short(snap), s.Failed, !back, s.Message)
		}
		return s.Message
	}
	if said := put(archive, "2025", false); !strings.HasSuffix(said, stays+".") {
		t.Errorf("of a part of it: %q", said)
	}
	// What was added after that one is only in the archive.
	if said := put(before, "", false); !strings.HasSuffix(said, stays+".") || fileThere(added) {
		t.Errorf("of an older backup: %q, and the later file is here: %v", said, fileThere(added))
	}
	// Into a folder of its own, it is not on its way back.
	if msg := a.filesRestore(key, archive, []string{""}, t.TempDir(), restore.Skip, time.Now()); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || strings.Contains(s.Message, "archived") || !sourceView(t, a, id).Archived {
		t.Errorf("of a copy saved elsewhere: failed %v, %q", s.Failed, s.Message)
	}
	// Chosen in the list, without being opened, a saved folder is its newest backup, and the page
	// sends no ID with it. All of it came back that way, and went on counting as archived.
	const newest = ""
	mend := goBad(t, films(here)[0])
	if msg := a.FilesPutBack(key, newest, []string{""}, "skip", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.HasSuffix(s.Message, stays+".") || !sourceView(t, a, id).Archived || fileThere(added) {
		t.Errorf("of all but what is damaged: failed %v, %q, and the later file is here: %v", s.Failed, s.Message, fileThere(added))
	}
	mend()
	if said := put(newest, "", true); !strings.HasSuffix(said, "Photos is no longer archived, and is backed up as before.") || !fileThere(added) {
		t.Errorf("of all of it: %q, and the later file is here: %v", said, fileThere(added))
	}
	if msg := a.FilesPutBack(key, archive, []string{""}, "skip", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); strings.Contains(s.Message, "archived") {
		t.Errorf("of one that is not archived: %q", s.Message)
	}
	if c := a.FilesRestoreCheck(key, archive, []string{""}); c.Archived != "" || c.Back {
		t.Errorf("before it: %+v", c)
	}
}

// Which backups do, for a folder that counts as archived.
func TestWhatBringsAnArchivedFolderBack(t *testing.T) {
	set := func(groups []*filesGroup) {
		files.mu.Lock()
		defer files.mu.Unlock()
		files.groups = groups
	}
	t.Cleanup(func() { set(nil) })
	at := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	photos, raw := `C:\Users\ann\Photos`, `D:\Raw`
	cfg := &config.Config{PC: "ANNS-PC", Repos: []config.Repo{{Name: "Here"}, {Name: "NAS"}, {Name: "Old"}},
		Sources: []config.Source{{ID: "src-photos", Name: "Photos", Paths: []string{photos, raw}, Repo: "Here", Also: []string{"NAS"},
			Archived: true, ArchivedAt: at, ArchiveSnapshot: "aa110000", ArchivedAlso: map[string]string{"NAS": "bb110000"}}}}
	of := func(repo string, snaps ...groupSnap) *filesGroup {
		return &filesGroup{Key: sourceKey(repo, "src-photos"), Kind: "source", Repo: repo, Read: at.Add(time.Hour), Snaps: snaps}
	}
	snap := func(id string, days int) groupSnap {
		return groupSnap{ID: id + "00000000", Time: at.AddDate(0, 0, days), Paths: []string{photos, raw}}
	}
	all := []string{"/C/Users/ann/Photos", "/D/Raw"}
	for _, x := range []struct {
		what  string
		here  *filesGroup
		nas   *filesGroup
		from  string // where it is put back from
		snap  string
		items []string
		back  bool
	}{
		{"its archive", of("Here", snap("aa11", 0), snap("aa00", -1)), of("NAS", snap("bb11", 0)), "Here", "aa1100000000", all, true},
		{"its other archive", of("Here", snap("aa11", 0)), of("NAS", snap("bb11", 0)), "NAS", "bb1100000000", all, true},
		{"the drives of it", of("Here", snap("aa11", 0)), of("NAS", snap("bb11", 0)), "Here", "aa1100000000", []string{"/C", "/D"}, true},
		{"one of its folders", of("Here", snap("aa11", 0)), of("NAS", snap("bb11", 0)), "Here", "aa1100000000", all[:1], false},
		{"something in it", of("Here", snap("aa11", 0)), of("NAS", snap("bb11", 0)), "Here", "aa1100000000", []string{all[0] + "/2025", all[1]}, false},
		{"an older backup", of("Here", snap("aa11", 0), snap("aa00", -1)), of("NAS", snap("bb11", 0)), "Here", "aa0000000000", all, false},
		{"an older one, and the archive is only in the other", of("Here", snap("aa00", -1)), of("NAS", snap("bb11", 0)), "Here", "aa0000000000", all, false},
		{"an older one, and the other was not looked into", of("Here", snap("aa00", -1)), nil, "Here", "aa0000000000", all, false},
		{"the last one before it, with no archive anywhere", of("Here", snap("aa00", -1), snap("aa01", -2)), of("NAS", snap("bb00", -3)), "Here", "aa0000000000", all, true},
		{"one before that", of("Here", snap("aa00", -1), snap("aa01", -2)), of("NAS", snap("bb00", -3)), "Here", "aa0100000000", all, false},
		{"what the other one has left", of("Here", snap("aa00", -1)), of("NAS", snap("bb00", -3)), "NAS", "bb0000000000", all, true},
		{"one from after it, where there is no other", of("Here", snap("aa22", 1)), of("NAS", snap("bb22", 1)), "Here", "aa2200000000", all, true},
	} {
		var there []*filesGroup
		for _, g := range []*filesGroup{x.here, x.nas} {
			if g != nil {
				there = append(there, g)
			}
		}
		set(there)
		src, back, ok := whetherBack(cfg, files.group(sourceKey(x.from, "src-photos")), x.snap, x.items)
		if !ok || back != x.back || src.Name != "Photos" {
			t.Errorf("%s: back %v, want %v (%v, %q)", x.what, back, x.back, ok, src.Name)
		}
	}

	// More of it can have been archived after that, in any of its storages. Then the archive is not
	// all of it, and neither is what came later.
	main := of("Here", snap("aa11", 0))
	rest := func(repo string, days int) *filesGroup {
		return &filesGroup{Key: repo + "/rest:src-photos", Kind: "rest", Repo: repo, Snaps: []groupSnap{snap("cc11", days)}}
	}
	for what, x := range map[string]struct {
		there []*filesGroup
		from  *filesGroup
		snap  string
		back  bool
	}{
		"the archive, with more archived later":           {[]*filesGroup{main, rest("Here", 1)}, main, "aa1100000000", false},
		"the archive, with more of it in the other":       {[]*filesGroup{main, rest("NAS", 1)}, main, "aa1100000000", false},
		"the archive, with more from an archive before":   {[]*filesGroup{main, rest("Here", -9)}, main, "aa1100000000", true},
		"what was archived later, with no archive at all": {[]*filesGroup{rest("Here", 1), of("Here"), of("NAS")}, rest("Here", 1), "cc1100000000", false},
	} {
		set(x.there)
		if _, back, ok := whetherBack(cfg, x.from, x.snap, all); !ok || back != x.back {
			t.Errorf("%s: back %v, want %v (%v)", what, back, x.back, ok)
		}
	}

	// A folder of that name on another PC is another folder, and so is what is on no list.
	for what, g := range map[string]*filesGroup{
		"another PC's": {Key: sourceKey("Here", "src-photos") + "@OTHER", Kind: "source", Repo: "Here", PC: "OTHER"},
		"an unknown":   {Key: sourceKey("Here", "src-none"), Kind: "source", Repo: "Here"},
	} {
		if _, back, ok := whetherBack(cfg, g, "aa1100000000", all); back || ok {
			t.Errorf("%s folder: back %v, %v", what, back, ok)
		}
	}
	cfg.Sources[0].Archived = false
	if _, back, ok := whetherBack(cfg, of("Here", snap("aa11", 0)), "aa1100000000", all); back || ok {
		t.Errorf("one that is not archived: back %v, %v", back, ok)
	}
}

// Its files may be here again without Spareshelf having brought them, and nothing in storage to
// bring back. It could not be told that, and refused every backup of the folder.
func TestAnArchivedFolderThatIsBackSomeOtherWay(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	id := configIDFor(t, a, "Photos")
	if msg := a.StartBackingUpAgain(id); msg != "Photos is not archived, so it is backed up as it is" {
		t.Errorf("before it is archived: %q", msg)
	}
	moveAway(t, a, id)
	const nothing = "Photos has nothing in it here that could be backed up, so it stays archived"
	if msg := a.StartBackingUpAgain(id); msg != nothing {
		t.Errorf("with nothing here: %q", msg)
	}
	dir := filepath.Join(home, "Photos")
	putFile(t, dir, "Thumbs.db", 5)
	if msg := a.StartBackingUpAgain(id); msg != nothing || !sourceView(t, a, id).Archived {
		t.Errorf("with a file of Windows here: %q", msg)
	}
	back := putFile(t, dir, "2026/hill.jpg", 30)

	let := heldUp(t)
	if msg := a.StartRestoreSource(id, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.StartBackingUpAgain(id); msg != "Photos is on its way back already" {
		t.Errorf("while it waits to come back: %q", msg)
	}
	if msg := a.CancelQueued("restore", id); msg != "" {
		t.Fatal(msg)
	}
	let()
	idle(t, runner)

	if msg := a.StartBackingUpAgain(id); msg != "" || sourceView(t, a, id).Archived {
		t.Fatalf("with a file of its own here: %q", msg)
	}
	backUp(t, a, "Photos")
	if got := storedFiles(t, opened(t, a, "Here"), id, dir); !slices.Contains(got, "2026/hill.jpg") || !fileThere(back) {
		t.Errorf("its next backup has %q", got)
	}
	if msg := a.StartBackingUpAgain("src-never"); msg != "That folder is not on the list any more." {
		t.Errorf("a folder that nobody knows: %q", msg)
	}
}

// Storage that has lost something is no place to move the only copy to. The folder
// stays, and the storage counts as one that failed its check, wherever that shows.
// What is moved by itself is tried once, and not after every backup.
func TestStorageThatLostSomethingGetsNoOnlyCopy(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films", "Clips")
	folder := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", folder)
	var made [2]string
	old := time.Now().AddDate(0, 0, -30)
	for i, name := range []string{"Films", "Clips"} {
		made[i] = putNoise(t, filepath.Join(home, name), "one.mkv", 3<<20)
		if err := os.Chtimes(made[i], old, old); err != nil {
			t.Fatal(err)
		}
		backUp(t, a, name)
	}
	films, clips := configIDFor(t, a, "Films"), configIDFor(t, a, "Clips")
	if err := filepath.WalkDir(filepath.Join(folder, "data"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err != nil || info.Size() < 1<<20 {
			return err // the list of the files, say
		}
		return os.Remove(p)
	}); err != nil {
		t.Fatal(err)
	}

	runs := func(action history.Action, of string) (n int, last history.Run) {
		t.Helper()
		log, err := history.Default()
		if err != nil {
			t.Fatal(err)
		}
		all, err := log.Recent(0)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			if r.Action == action && r.SourceID == of {
				if n++; n == 1 {
					last = r
				}
			}
		}
		return n, last
	}
	const stays = "Nothing was deleted here. The storage has lost some of what it should have"
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if msg := a.StartArchiveSource(films, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, stays) {
		t.Errorf("archiving it: %+v", s)
	}
	if s, _ := settings(t, a).Source(films); s.Archived {
		t.Error("it counts as archived")
	}
	if n, run := runs(history.ActionCheck, "repo:Drive"); n != 1 || run.Outcome != history.OutcomeFailed ||
		!strings.HasPrefix(run.ErrorMessage, "Some of what is stored there is damaged") || !strings.Contains(logged.String(), "pack ") {
		t.Errorf("the storage's last check: %d, %+v; the log:\n%s", n, run, logged.String())
	}
	// Both of its folders were backed up a moment ago, so all else says that they
	// are safe.
	if d := a.buildDashboard(true).Damaged; len(d) != 1 || d[0].Name != "Drive" || time.Since(d[0].Found) > time.Minute {
		t.Errorf("what Home says of it: %+v", d)
	}
	cfg := settings(t, a)
	res, _, failing := (&heartbeat{app: a, started: time.Now()}).assessNow(cfg)
	if well, says := trayVerdict(cfg, res, failing); well || !strings.HasPrefix(says, "Some of what is stored in Drive is damaged") {
		t.Errorf("the tray says %v, %q", well, says)
	}

	// The other one's are moved when they are old, after each of its backups.
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[1].AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	moved := func() (tries int, last history.Run) {
		t.Helper()
		if msg := a.StartBackup(clips); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return runs(history.ActionOffload, clips)
	}
	if n, run := moved(); n != 0 {
		t.Errorf("knowing that it is damaged: %d tries to move old files there, the last %+v", n, run)
	}
	for range 2 {
		mended("Drive") // as a check says that did not look at all of it
		if n, run := moved(); n != 1 || run.Outcome != history.OutcomeFailed || !strings.HasPrefix(run.ErrorMessage, stays) {
			t.Errorf("moving old files: %d tries, the last %+v", n, run)
		}
	}
	if ageOutWaits(clips, time.Now().Add(ageOutAgain+time.Minute)) {
		t.Error("it is not tried again a day later")
	}
	for _, film := range made {
		if _, err := os.Stat(film); err != nil {
			t.Errorf("the storage does not have it, and it is gone here too: %v", err)
		}
	}
}

// An archive waits for the storage in silence once everything is stored, which is
// no sign that it has stopped. Nor does it say how far along it is with deleting.
func TestHowLongAJobMayBeSilent(t *testing.T) {
	one := archiving{to: []archive.Storage{{Name: "Here"}}}
	two := archiving{to: []archive.Storage{{Name: "Here"}, {Name: "USB"}}, at: 1}
	for want, got := range map[string]string{
		"storing before deleting anything":                       one.storing(),
		"making sure that the storage has all of it":             one.confirming(),
		"storing in “USB” (2 of 2) before deleting anything":     two.storing(),
		"making sure that “USB” has all of it":                   two.confirming(),
		"storing 3 files in “USB” (2 of 2) before deleting them": (&archiving{to: two.to, at: 1, files: 3}).storing(),
		"storing 1 file before deleting it":                      (&archiving{to: one.to, files: 1}).storing(),
	} {
		if got != want {
			t.Errorf("it says %q, want %q", got, want)
		}
	}
	for want, states := range map[time.Duration][]JobState{
		stallAfter: {{Kind: "backup"}, {Kind: "archive", Phase: one.storing()}, {Kind: "archive", Phase: two.storing()}, {Kind: "restore"}},
		quietStallAfter: {{Kind: "archive", Phase: one.confirming()}, {Kind: "archive", Phase: two.confirming()},
			{Kind: "archive", Phase: deletingHere}, {Kind: "restore", Phase: comparing}, {Kind: "prune"}, {Kind: "check"}, {Kind: "delete"},
			{Kind: "backup", Phase: lookingForLinks}, {Kind: "archive", Phase: lookingForLinks}, {Kind: "archive", Phase: lookingThrough}},
	} {
		for _, s := range states {
			if got := stallLimit(s); got != want {
				t.Errorf("%s, %s: %s, want %s", s.Kind, s.Phase, got, want)
			}
		}
	}
}

// The scheduled check names an archived folder whose archive is gone, and
// says nothing about one whose archive is there.
func TestTheCheckReportsAnArchiveThatIsGone(t *testing.T) {
	cfg := &config.Config{Repos: []config.Repo{{Name: "personal"}}, Sources: []config.Source{
		{ID: "a", Name: "Recipes", Repo: "personal", Archived: true, ArchiveSnapshot: "1111aaaaffff"},
		{ID: "b", Name: "Website", Repo: "personal", Archived: true, ArchiveSnapshot: "4444ddddffff"},
		{ID: "c", Name: "Elsewhere", Repo: "other", Archived: true, ArchiveSnapshot: "00000000ffff"},
	}}
	got := missingArchives(cfg, "personal", saying(cfg, "personal", restic.Snapshot{ID: "4444ddddffff"}))
	if len(got) != 1 || !strings.Contains(got[0], "Recipes") {
		t.Errorf("got %q", got)
	}

	// What there is instead is told by what the check has just read. The list that Files goes by
	// may be from before somebody deleted the archive.
	at := time.Date(2026, 9, 1, 12, 3, 0, 0, time.Local)
	cfg.Sources = cfg.Sources[:1]
	cfg.Sources[0].Paths, cfg.Sources[0].ArchivedAt = []string{`C:\Recipes`}, at
	files.mu.Lock()
	files.groups = []*filesGroup{{Key: sourceKey("personal", "a"), Kind: "source", Repo: "personal", Read: at.Add(time.Hour),
		Snaps: []groupSnap{{ID: "1111aaaaffff", Time: at, Paths: cfg.Sources[0].Paths, Files: 1}}}}
	files.mu.Unlock()
	t.Cleanup(func() {
		files.mu.Lock()
		files.groups = nil
		files.mu.Unlock()
	})
	const nothing = ", and no backup of it from before it was archived is either"
	for after, want := range map[time.Duration]string{
		-3 * time.Minute: "; Restore brings it back from the backup of 1 Sep 2026, 12:00",
		time.Hour:        nothing,
	} {
		left := restic.Snapshot{ID: "2222bbbbbbbb", Tags: []string{"source=a"}, Paths: cfg.Sources[0].Paths, Time: at.Add(after)}
		got := missingArchives(cfg, "personal", saying(cfg, "personal", left))
		if len(got) != 1 || got[0] != "the archive of Recipes (backup 1111aaaa) is no longer in it"+want {
			t.Errorf("with a backup made %s after it: %q", after, got)
		}
	}
	if got := missingArchives(cfg, "personal", saying(cfg, "personal")); len(got) != 1 || !strings.HasSuffix(got[0], nothing) {
		t.Errorf("with nothing left: %q", got)
	}
}

// saying is what a storage has that says it has these backups.
func saying(cfg *config.Config, repoName string, snaps ...restic.Snapshot) contents {
	return newContents(time.Now(), groupSnapshots(cfg, repoName, snaps))
}
