package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/online/onlinetest"
	"github.com/catualus/spareshelf/internal/restic"
)

// A folder in OneDrive that leaves out what is only online, the whole way: with files that are
// taken off the PC once they have been backed up. Reading one that isn't here fails in this
// test, so a backup that tries to is not a good one.
func TestAFolderInOneDriveThatLeavesOutWhatIsOnlyOnline(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Cloud")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	dir := filepath.Join(home, "Cloud")
	at := func(rel string) string { return filepath.Join(dir, rel) }
	onlinetest.Folder(t, dir)
	onlinetest.FolderIn(t, at("Films"))
	onlinetest.File(t, at(`Films\a.mkv`), 5000)
	onlinetest.File(t, at("b.mkv"), 6000)
	for _, f := range []string{"letter.txt", "old.txt"} {
		if err := os.WriteFile(at(f), []byte("this is "+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	id := configIDFor(t, a, "Cloud")

	online := func(v SkipsView) SkipItem {
		i := slices.IndexFunc(v.Items, func(it SkipItem) bool { return it.Online })
		if i < 0 {
			return SkipItem{}
		}
		return v.Items[i]
	}
	it := online(a.SourceSkips(t.Context(), id))
	if it.Skipped || it.Files != 2 || it.Bytes != 11000 {
		t.Fatalf("before anything is left out: %+v", it)
	}
	if p := a.PreviewArchive(id); p.OnlineFiles != 2 || p.OnlineStays || p.StoredFiles < 4 {
		t.Errorf("freeing its space would be asked about with %+v", p)
	}
	if msg := a.ChangeSkips(id, it.Patterns, nil); msg != "" {
		t.Fatal(msg)
	}
	src, _ := settings(t, a).Source(id)
	if !src.SkipOnline || slices.Contains(src.Excludes, config.OnlyOnline) || !online(a.SourceSkips(t.Context(), id)).Skipped {
		t.Fatalf("it is kept as %+v", src)
	}

	repo, err := openRepo(settings(t, a), "Here")
	if err != nil {
		t.Fatal(err)
	}
	has := func() (names []string) {
		t.Helper()
		files.relist()
		files.reading.Wait()
		g := files.group(sourceKey("Here", id))
		for files.index(g.Snaps[0].ID) == nil {
			files.request(g, g.Snaps[0], false)
			files.run(files.next())
		}
		if err := repo.WalkSnapshot(t.Context(), g.Snaps[0].ID, func(e restic.Entry) {
			if e.Type == "file" && e.Name != "Cloud.txt" {
				names = append(names, e.Name)
			}
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		return names
	}
	same := func(when string) {
		t.Helper()
		if snap, why := a.unchanged(settings(t, a).Resolve(src).In("Here"), time.Now()); snap == "" {
			t.Errorf("%s, the next backup would run again: %s", when, why)
		}
	}
	backUp(t, a, "Cloud")
	if s := runner.snapshot(); !strings.Contains(s.Message, "; 2 files that are only online (") {
		t.Errorf("the backup ends with %q", s.Message)
	}
	if got, want := has(), []string{"letter.txt", "old.txt"}; !slices.Equal(got, want) {
		t.Errorf("the first backup has %q, want %q", got, want)
	}
	same("after the first backup")

	// One is taken off this PC. It stays in the backups, and is not read for that.
	onlinetest.TakeOff(t, at("old.txt"))
	same("with one taken off this PC")
	if err := os.WriteFile(at("letter.txt"), []byte("another letter"), 0o644); err != nil {
		t.Fatal(err)
	}
	backUp(t, a, "Cloud")
	if got, want := has(), []string{"letter.txt", "old.txt"}; !slices.Equal(got, want) {
		t.Errorf("the next backup has %q, want %q", got, want)
	}
	same("after the next backup")
	onlinetest.File(t, at(`Films\c.mkv`), 7000)
	same("with one more that is only online")

	// Its space is freed. There is none to be had from what is only online, which stays.
	p := a.PreviewArchive(id)
	if p.OnlineFiles != 4 || !p.OnlineStays || p.Error+p.Blocker != "" {
		t.Errorf("then it is asked about with %+v", p)
	}
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed || !strings.Contains(s.Message, "4 files that are only online") || strings.Contains(s.Message, "still here") {
		t.Errorf("archiving it ends with %+v", s)
	}
	for f, here := range map[string]bool{"letter.txt": false, "old.txt": true, "b.mkv": true, `Films\a.mkv`: true} {
		if fileThere(at(f)) != here {
			t.Errorf("%s is here: %v", f, !here)
		}
	}
	if msg := a.StartBackingUpAgain(id); !strings.Contains(msg, "nothing in it here that could be backed up") {
		t.Errorf("there would be something to back up again: %q", msg)
	}
	if err := a.setArchived(id); err != nil {
		t.Fatal(err)
	}
	if p := a.PreviewArchive(id); !strings.Contains(p.Blocker, "only online") {
		t.Errorf("with nothing here but that: %+v", p)
	}

	// The archive has nothing of what was only online by then. The backups go on having it.
	if err := os.WriteFile(at("letter.txt"), []byte("a letter after that"), 0o644); err != nil {
		t.Fatal(err)
	}
	backUp(t, a, "Cloud")
	if got, want := has(), []string{"letter.txt", "old.txt"}; !slices.Equal(got, want) {
		t.Errorf("the first backup after the archive has %q, want %q", got, want)
	}
	if r := lastOf(t, history.ActionBackup); len(r.Warnings) > 0 {
		t.Errorf("nothing went, and the history has %q", r.Warnings)
	}

	// Somebody changes the one that was taken off on another PC. It would have to be downloaded.
	if err := os.Remove(at("old.txt")); err != nil {
		t.Fatal(err)
	}
	onlinetest.File(t, at("old.txt"), 4000)
	if err := os.WriteFile(at("letter.txt"), []byte("one more letter"), 0o644); err != nil {
		t.Fatal(err)
	}
	backUp(t, a, "Cloud")
	if got, want := has(), []string{"letter.txt"}; !slices.Equal(got, want) {
		t.Errorf("without the changed one it has %q, want %q", got, want)
	}
	const gone = "This backup is without 1 file that earlier ones have. It is only online, and would have to be downloaded for it"
	if r := lastOf(t, history.ActionBackup); r.Outcome != history.OutcomeSuccess || !slices.Equal(r.Warnings, []string{gone}) {
		t.Errorf("the history has %+v", r)
	}
	if s := runner.snapshot(); !strings.HasSuffix(s.Message, "left out, 1 of which earlier backups have") {
		t.Errorf("that backup ends with %q", s.Message)
	}
	same("after that")
}

// The storage has lost the list of one of the folders. That is for a check and a repair, and the
// backups go on without it.
func TestABackupOfWhatIsOnlineWithAListLost(t *testing.T) {
	a, home := freshPC(t, "Cloud")
	here := filepath.Join(t.TempDir(), "here")
	given(t, a, "Here", here)
	dir := filepath.Join(home, "Cloud")
	at := func(rel string) string { return filepath.Join(dir, rel) }
	onlinetest.Folder(t, dir)
	onlinetest.FolderIn(t, at("deep"))
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].SkipOnline = true; return nil }); err != nil {
		t.Fatal(err)
	}
	putNoise(t, dir, `deep\scan.bin`, 1<<20)
	was := packsOf(t, here)
	backUp(t, a, "Cloud")
	lists := newPacks(t, here, was)
	putFile(t, dir, "old.txt", 50)
	backUp(t, a, "Cloud")
	onlinetest.TakeOff(t, at(`deep\scan.bin`))
	onlinetest.TakeOff(t, at("old.txt"))
	if err := os.Chmod(lists[len(lists)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lists[len(lists)-1]); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir()) // or restic takes it from what it has kept on this PC
	putFile(t, dir, "letter.txt", 60)
	backUp(t, a, "Cloud")
	r := lastOf(t, history.ActionBackup)
	var names []string
	if err := opened(t, a, "Here").WalkSnapshot(t.Context(), r.SnapshotID, func(e restic.Entry) {
		if e.Type == "file" {
			names = append(names, e.Name)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, "old.txt") || !slices.Contains(names, "letter.txt") || slices.Contains(names, "scan.bin") {
		t.Errorf("it has %q, as %+v", names, r)
	}
}

// A new folder can leave them out from the beginning.
func TestAFolderIsAddedWithoutWhatIsOnlyOnline(t *testing.T) {
	src := newFolder(`C:\Cloud`, FolderChoices{Skip: []string{config.OnlyOnline, "**/build/**"}, Keep: []string{"**/node_modules/**"}})
	if !src.SkipOnline || slices.Contains(src.Excludes, config.OnlyOnline) || !slices.Contains(src.Excludes, "**/build/**") ||
		slices.Contains(src.Excludes, "**/node_modules/**") {
		t.Errorf("it is %+v", src)
	}
	src.LeaveOut(nil, []string{config.OnlyOnline})
	if src.SkipOnline {
		t.Error("it leaves them out for ever")
	}
}
