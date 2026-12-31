package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// asksOf is what the question before a delete says, asked from the folder's row and from
// Files, which have to agree.
func asksOf(t *testing.T, a *App, id, repoName string) DeletePreview {
	t.Helper()
	files.relist()
	row, stored := a.PreviewRemoteDelete(t.Context(), "source", id, repoName), a.PreviewDeleteStored(t.Context(), sourceKey(repoName, id))
	for from, p := range map[string]DeletePreview{"its row": row, "Files": stored} {
		if p.Error+p.Blocker != "" || p.Count == 0 || p.Repo != repoName {
			t.Fatalf("deleting it from %s, %s says %+v", repoName, from, p)
		}
	}
	if row.LastCopy != stored.LastCopy || row.Unsure != stored.Unsure || row.Why != stored.Why || !slices.Equal(row.Elsewhere, stored.Elsewhere) ||
		row.ArchivedAs != stored.ArchivedAs {
		t.Errorf("deleting it from %s, its row says %+v\nand Files %+v", repoName, row, stored)
	}
	return row
}

// What is asked for another copy is where the folder goes, and where the list has some of it.
// Storage that its owner has taken back answers nobody, and what is only looked into is not for
// keeping anything.
func TestWhereElseItMayBe(t *testing.T) {
	saved := func(repo, id string) *filesGroup {
		return &filesGroup{Key: sourceKey(repo, id), Kind: "source", Repo: repo}
	}
	cfg := &config.Config{
		Repos: []config.Repo{{Name: "NAS"}, {Name: "Box"}, {Name: "USB"}, {Name: "Empty"},
			{Name: "Old PC", External: true}, {Name: "Ann", TakenBack: &config.TakenBack{}}, {Name: "Bea", TakenBack: &config.TakenBack{}}},
		Sources: []config.Source{{ID: "letters", Repo: "NAS", Also: []string{"Box", "Ann"}}},
	}
	files.mu.Lock()
	was := files.groups
	files.groups = []*filesGroup{saved("NAS", "letters"), saved("USB", "letters"), saved("Empty", "photos"), saved("Old PC", "letters"), saved("Bea", "letters")}
	files.mu.Unlock()
	t.Cleanup(func() {
		files.mu.Lock()
		files.groups = was
		files.mu.Unlock()
	})
	if got := othersOf(cfg, saved("NAS", "letters")); !slices.Equal(got, []string{"Box", "USB"}) {
		t.Errorf("asked are %q", got)
	}
}

// deleted deletes all that a storage has of a folder.
func deleted(t *testing.T, a *App, id, repoName string) {
	t.Helper()
	p := asksOf(t, a, id, repoName)
	if msg := a.StartDeleteRemote("source", id, repoName, p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
}

// An archived folder that is in two storages can go from one of them without a loss, as long
// as the other has it, and that is asked before it is said. It is still archived then, and
// comes back from the other. The last one is the last one.
func TestDeletingAnArchiveFromOneOfItsStorages(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	for _, name := range []string{"Here", "USB"} {
		given(t, a, name, filepath.Join(t.TempDir(), "backups"))
	}
	goTo(t, a, "Here", "USB")
	letters, file := configIDFor(t, a, "Letters"), filepath.Join(home, "Letters", "Letters.txt")
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)

	if p := asksOf(t, a, letters, "Here"); p.LastCopy || p.Unsure || p.Why != "" || !slices.Equal(p.Elsewhere, []string{"USB"}) || p.Again != "" {
		t.Errorf("with the other there: %+v", p)
	}
	// What is on the list of storage that lost something may be what it lost.
	spoiled("USB")
	if p := asksOf(t, a, letters, "Here"); !p.LastCopy || !p.Unsure || p.Elsewhere != nil ||
		p.Why != "This folder is archived, and its files are not on this disk. “USB” has the same, but some of what is stored there is damaged" {
		t.Errorf("with damage in the other: %+v", p)
	}
	if p := asksOf(t, a, letters, "USB"); p.LastCopy || !slices.Equal(p.Elsewhere, []string{"Here"}) {
		t.Errorf("deleting it from the one that is damaged: %+v", p)
	}
	mended("USB")
	plugIn := unplug(t, a, "USB")
	if p := asksOf(t, a, letters, "Here"); !p.LastCopy || !p.Unsure || p.Elsewhere != nil ||
		p.Why != "This folder is archived, and its files are not on this disk. Spareshelf cannot ask “USB” now whether it is still in there" {
		t.Errorf("with the other away: %+v", p)
	}
	plugIn()

	// Both are to go, and the first has not gone yet when the second is asked about.
	let := heldUp(t)
	first := asksOf(t, a, letters, "Here")
	if msg := a.StartDeleteRemote("source", letters, "Here", first.SnapshotIDs, first.ArchivedAs, first.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	if p := asksOf(t, a, letters, "USB"); !p.LastCopy || p.Unsure || !strings.HasSuffix(p.Why, ", so the stored copy is the only copy") {
		t.Errorf("while the other is about to be deleted: %+v", p)
	}
	let()
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	src, _ := settings(t, a).Source(letters)
	if !src.Archived || !slices.Equal(src.ArchivedIn(), []string{"USB"}) || src.ArchivedAt.IsZero() ||
		!slices.Equal(src.Storages(), []string{"Here", "USB"}) {
		t.Errorf("deleted from the one, the settings have %+v", src)
	}
	if p := asksOf(t, a, letters, "USB"); !p.LastCopy || p.Unsure || p.Elsewhere != nil {
		t.Errorf("once the other is deleted: %+v", p)
	}
	// It would go there again if it were here. As it is, nothing becomes of it without that one.
	if u := a.StorageUse("Here"); u.Blocker != "" || strings.Contains(u.Text, "Letters") {
		t.Errorf("before removing the storage that it was deleted from: %+v", u)
	}
	if msg := a.StartRestoreSource(letters, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if _, err := os.Stat(file); err != nil {
		t.Errorf("it did not come back from the other: %v", err)
	}

	// Archived again, it is in both, and gone once both are deleted.
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	for i, name := range []string{"USB", "Here"} {
		deleted(t, a, letters, name)
		if src, _ := settings(t, a).Source(letters); src.Archived != (i == 0) || len(src.ArchivedIn()) != 1-i {
			t.Errorf("deleted from %s, the settings have %+v", name, src)
		}
	}
}

// Whoever is asked whether a folder's backups may go is told where its files are, and can take
// their time over it. An archive that was under way then and has ended since deleted the files
// that were here, and one of the backups on the list is what brings them back. Both ways to
// delete took the answer for a yes to that, and the only copy was gone.
func TestAnArchiveThatEndsWhileADeleteIsAskedAbout(t *testing.T) {
	a, home := freshPC(t, "Letters")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	letters, dir := backUp(t, a, "Letters"), filepath.Join(home, "Letters")
	drive := opened(t, a, "Drive")
	// The archive has stored everything, and is making sure of that.
	stored, err := drive.Backup(t.Context(), []string{dir},
		restic.BackupOptions{Tags: []string{restic.ArchiveTag, "source=" + letters}}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	asked := asksOf(t, a, letters, "Drive")
	if asked.LastCopy || asked.ArchivedAs != "" || asked.Count != 2 || !slices.Contains(asked.SnapshotIDs, stored.SnapshotID) {
		t.Fatalf("with its files still here: %+v", asked)
	}
	ways := map[string]func(DeletePreview) string{
		"its row": func(p DeletePreview) string {
			return a.StartDeleteRemote("source", letters, "Drive", p.SnapshotIDs, p.ArchivedAs, p.LastCopy)
		},
		"Files": func(p DeletePreview) string {
			return a.StartDeleteStored(sourceKey("Drive", letters), p.SnapshotIDs, p.ArchivedAs, p.LastCopy)
		},
	}
	const overtaken = "Letters was archived after you were asked about this, so its files are not on this PC any more, " +
		"and one of these backups is what brings them back. Nothing was deleted. " +
		"Open the delete again to see what it would remove now."
	left := func(when string, want int) {
		t.Helper()
		if snaps, err := drive.Snapshots(t.Context()); err != nil || len(snaps) != want {
			t.Fatalf("%s: %d backups are left, want %d: %v", when, len(snaps), want, err)
		}
	}

	// The answer comes right before the end, and waits its turn.
	let := heldUp(t)
	if msg := ways["its row"](asked); msg != "" {
		t.Fatal(msg)
	}
	if err := a.setArchived(letters, archive.Stored{Storage: "Drive", SnapshotID: stored.SnapshotID}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	let()
	idle(t, runner)
	if s, r := runner.snapshot(), lastRun(t); !s.Failed || s.Message != overtaken ||
		r.Action != history.ActionDelete || r.Outcome != history.OutcomeCancelled || r.ErrorMessage != overtaken {
		t.Errorf("once it was its turn: %q, and in the history %+v", s.Message, r)
	}
	left("answered before the end", 2)

	// And after it.
	for from, start := range ways {
		if msg := start(asked); msg != overtaken {
			t.Errorf("from %s: %q", from, msg)
		}
		idle(t, runner)
		left("answered after the end, from "+from, 2)
	}
	// What is older can go, whatever the question knew.
	asked.SnapshotIDs = slices.DeleteFunc(asked.SnapshotIDs, func(id string) bool { return id == stored.SnapshotID })
	if msg := ways["its row"](asked); msg != "" {
		t.Error(msg)
	}
	idle(t, runner)
	left("without the archive on the list", 1)
	if src, _ := settings(t, a).Source(letters); !src.Archived {
		t.Error("with its archive still there, it is not archived any more")
	}

	// Asked again, it is about the only copy. That one goes when somebody means it, but not
	// while nobody can tell what has become of the folder since.
	asked = asksOf(t, a, letters, "Drive")
	if !asked.LastCopy || asked.Unsure || asked.ArchivedAs != stored.SnapshotID {
		t.Fatalf("asked again: %+v", asked)
	}
	let = heldUp(t)
	if msg := ways["Files"](asked); msg != "" {
		t.Fatal(msg)
	}
	file, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	unlock := lockAlone(t, file)
	let()
	idle(t, runner)
	unlock()
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, "Spareshelf could not look up whether Letters has been archived since, so nothing was deleted: ") {
		t.Errorf("with settings that cannot be read: %+v", s)
	}
	left("with settings that cannot be read", 1)
	if msg := ways["Files"](asked); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	left("meant", 0)
	if src, _ := settings(t, a).Source(letters); src.Archived {
		t.Errorf("with nothing of it left, it is archived: %+v", src)
	}
}

// Two PCs that share a storage can each have a folder of one name, and the backups of the
// one are no copy of the other's.
func TestAnotherPCsBackupsStandInForNothing(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	for _, name := range []string{"Here", "USB"} {
		given(t, a, name, filepath.Join(t.TempDir(), "backups"))
	}
	letters, dir := configIDFor(t, a, "Letters"), filepath.Join(home, "Letters")
	for _, name := range []string{"Here", "USB"} {
		repo := opened(t, a, name)
		repo.Host = "LAPTOP"
		if _, err := repo.Backup(t.Context(), []string{dir}, restic.BackupOptions{Tags: []string{"source=" + letters}}, func(restic.Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	goTo(t, a, "Here")
	moveAway(t, a, letters)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Repo, c.Sources[0].Also = "Here", []string{"USB"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if src, _ := settings(t, a).Source(letters); !src.GoesTo("USB") || !slices.Equal(src.ArchivedIn(), []string{"Here"}) {
		t.Fatalf("it was to go to both, and to be archived in the one: %+v", src)
	}
	if p := asksOf(t, a, letters, "Here"); !p.LastCopy || p.Unsure || p.Elsewhere != nil {
		t.Errorf("with the laptop's in the other: %+v", p)
	}

	// Nor is this PC's one of the laptop's.
	if p := a.PreviewDeleteStored(t.Context(), sourceKey("USB", letters)+"@LAPTOP"); p.Error+p.Blocker != "" || p.Count != 1 ||
		!p.LastCopy || !p.Unsure || p.Elsewhere != nil {
		t.Errorf("the laptop's, with this PC's in the other: %+v", p)
	}
}

// What is deleted is stored again by the folder's next backup, if it goes there on a
// schedule. Switched off, a folder that goes elsewhere as well would have none at all.
func TestWhatIsStoredAgainAfterADelete(t *testing.T) {
	const (
		one     = "It is backed up there again when it is next due. To stop that, switch it off in Folders."
		several = "It is backed up there again when it is next due. To stop that, change its storage in Folders."
	)
	work := config.Source{Name: "Work", Kind: config.KindFolder, Paths: []string{`C:\Work`}, Schedule: "6h", Enabled: true, Repo: "Here"}
	with := func(change func(*config.Source)) config.Source { s := work; change(&s); return s }
	both := with(func(s *config.Source) { s.Also = []string{"USB"} })
	for _, x := range []struct {
		what string
		src  config.Source
		from string
		want string
	}{
		{"the storage it goes to", work, "Here", one},
		{"one it went to before", work, "USB", ""},
		{"the first of two", both, "Here", several},
		{"the second of two", both, "USB", several},
		{"neither of two", both, "NAS", ""},
		{"only when asked for", with(func(s *config.Source) { s.Schedule = "" }), "Here", ""},
		{"switched off", with(func(s *config.Source) { s.Enabled = false }), "Here", ""},
		{"archived", with(func(s *config.Source) { s.Archived = true }), "Here", ""},
	} {
		if got := comesBack(x.src, x.from); got != x.want {
			t.Errorf("%s: %q, want %q", x.what, got, x.want)
		}
	}
}

// A folder that is archived to one storage has old backups in another, where it went before.
// Deleting those took the archive's mark off, and Restore with it, although the archive
// was where it had always been.
func TestDeletingOldBackupsLeavesTheArchiveElsewhere(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	given(t, a, "Old", filepath.Join(t.TempDir(), "old"))
	letters := backUp(t, a, "Letters")
	given(t, a, "New", filepath.Join(t.TempDir(), "new"))
	goTo(t, a, "New")
	if msg := a.StartArchiveSource(letters, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	was, _ := settings(t, a).Source(letters)
	if !was.Archived || !slices.Equal(was.ArchivedIn(), []string{"New"}) {
		t.Fatalf("archived, the settings have %+v", was)
	}

	if p := asksOf(t, a, letters, "Old"); p.LastCopy || !slices.Equal(p.Elsewhere, []string{"New"}) {
		t.Errorf("the old backups are asked about like this: %+v", p)
	}
	// The other way round, what is left is from before it was archived.
	if p := asksOf(t, a, letters, "New"); !p.LastCopy || !p.Unsure || p.Elsewhere != nil ||
		!strings.Contains(p.Why, ". “Old” has only older backups of it, the newest from ") {
		t.Errorf("the archive is asked about like this: %+v", p)
	}
	deleted(t, a, letters, "Old")
	if src, _ := settings(t, a).Source(letters); !src.Archived || src.ArchiveSnapshot != was.ArchiveSnapshot || !src.ArchivedAt.Equal(was.ArchivedAt) {
		t.Errorf("with the old backups deleted, the settings have %+v", src)
	}
	if c := a.ArchiveCopy(letters); c.Repo != "New" || c.Snapshot != was.ArchiveSnapshot {
		t.Errorf("it comes back from %+v", c)
	}
	if msg := a.StartRestoreSource(letters, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if _, err := os.Stat(filepath.Join(home, "Letters", "Letters.txt")); err != nil {
		t.Error(err)
	}
}

// Recordings are archived the night that they get old enough, each night by itself, so what
// the folder's second storage has of them begins on the day that it was added.
func TestDeletingOldRecordingsFromOneOfTheirStorages(t *testing.T) {
	a, home := freshPC(t, "Clips")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id := configIDFor(t, a, "Clips")
	night := func(name string) {
		t.Helper()
		old := putFile(t, filepath.Join(home, "Clips"), name, 1000)
		month := time.Now().AddDate(0, -1, 0)
		if err := os.Chtimes(old, month, month); err != nil {
			t.Fatal(err)
		}
		backUp(t, a, "Clips")
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Fatalf("%s was to go: %v", name, err)
		}
	}
	asks := func(repoName string) DeletePreview {
		t.Helper()
		files.relist()
		p := a.PreviewDeleteStored(t.Context(), repoName+"/aged:"+id)
		if p.Error+p.Blocker != "" {
			t.Fatalf("deleting them from %s: %+v", repoName, p)
		}
		return p
	}

	goTo(t, a, "Here", "USB")
	night("first.mkv")
	for from, other := range map[string]string{"Here": "USB", "USB": "Here"} {
		if p := asks(from); p.LastCopy || !slices.Equal(p.Elsewhere, []string{other}) {
			t.Errorf("with both having all of them, deleting them from %s asks %+v", from, p)
		}
	}
	goTo(t, a, "Here")
	night("second.mkv")
	if p := asks("Here"); !p.LastCopy || !p.Unsure ||
		p.Why != "These recordings were deleted from disk once they were archived. “USB” has only some of them" {
		t.Errorf("with the other having some of them: %+v", p)
	}
	if p := asks("USB"); p.LastCopy || !slices.Equal(p.Elsewhere, []string{"Here"}) {
		t.Errorf("with the other having more of them: %+v", p)
	}
}

// Backups in two storages are made at different times, and with nothing on the disk to go by
// only what is certain to be in the other counts as being there.
func TestWhatStandsInForABackup(t *testing.T) {
	at := func(day int, files int64, paths ...string) restic.Snapshot {
		s := restic.Snapshot{ID: strings.Repeat(string(rune('a'+day)), 64), Time: time.Date(2026, 12, day, 4, 0, 0, 0, time.Local), Paths: paths}
		if files >= 0 {
			s.Summary = &restic.SnapshotSummary{TotalFiles: files}
		}
		return s
	}
	all := func(s ...restic.Snapshot) []restic.Snapshot { return s }
	const (
		mail  = `C:\Mail`
		older = "has only older backups of it, the newest from 3 Dec 2026, 04:00"
		less  = "has backups of it too, but the newest may lack some of what is in these"
		few   = "has backups of it too, but none with even half as many files"
		some  = "has only some of them"
		torn  = "has it too, but with some of it missing, since that could not be read there any more"
	)
	cut := func(s restic.Snapshot) restic.Snapshot { s.Tags = []string{restic.PartlyTag}; return s }
	for _, x := range []struct {
		name          string
		kind, archive string
		snaps, other  []restic.Snapshot
		want          string
	}{
		{"made at the same time", "source", "", all(at(5, 9, mail)), all(at(5, 9, mail)), ""},
		{"a newer one", "source", "", all(at(5, 9, mail), at(4, 9, mail)), all(at(6, 10, mail)), ""},
		{"written in another way", "source", "", all(at(5, 9, `C:\Mail`)), all(at(5, 9, `c:\mail\`)), ""},
		{"an older one", "source", "", all(at(5, 9, mail)), all(at(2, 9, mail), at(3, 9, mail)), older},
		{"a newer one after some of it had gone", "source", "", all(at(5, 9, mail)), all(at(6, 8, mail)), less},
		{"a newer one without one of its folders", "source", "", all(at(5, 9, mail, `D:\Mail`)), all(at(6, 9, mail)), less},
		{"and one that has them", "source", "", all(at(5, 9, mail)), all(at(8, 2, mail), at(6, 9, mail)), ""},
		{"it does not say how much it has", "source", "", all(at(5, 9, mail)), all(at(6, -1, mail)), ""},
		{"nothing is in the newer one", "source", "", all(at(5, 9, mail)), all(at(6, 0, mail), at(3, 9, mail)), older},
		{"nothing is in any of them", "source", "", all(at(5, 9, mail)), all(at(6, 0, mail)), "has only backups of it with nothing in them"},
		{"nothing is in these", "source", "", all(at(5, 0, mail)), all(at(3, 9, mail)), ""},
		{"nothing is in the newest of these", "source", "", all(at(5, 0, mail), at(4, 9, mail)), all(at(4, 9, mail)), ""},

		// Somebody clears the folder out, and only then does it go to the other storage as well.
		{"most of it had gone by then", "source", "", all(at(5, 4, mail), at(4, 9, mail)), all(at(6, 4, mail)), few},
		{"half of it was still there", "source", "", all(at(5, 5, mail), at(4, 9, mail)), all(at(6, 5, mail)), ""},
		{"it went there before that already", "source", "", all(at(5, 4, mail), at(4, 9, mail)), all(at(6, 4, mail), at(3, 9, mail)), ""},
		{"it does not say how much was there by then", "source", "", all(at(5, 4, mail), at(4, 9, mail)), all(at(6, -1, mail)), ""},

		{"the archive itself", "source", strings.Repeat("d", 64), all(at(5, 9, mail)), all(at(3, 9, mail)), ""},
		{"the archive has gone", "source", "ffff", all(at(5, 9, mail)), all(at(3, 9, mail)), older},
		// What a later one has may be only what was left on the disk.
		{"the archive has gone, and there is a later one", "source", "ffff", all(at(5, 9, mail)), all(at(7, 9, mail)), less},

		{"the same recordings", "aged", "", all(at(5, 1, `C:\V\a.mp4`), at(6, 2, `C:\V\b.mp4`, `C:\V\c.mp4`)),
			all(at(9, 3, `C:\V\C.mp4`, `C:\V\b.mp4`, `C:\V\a.mp4`)), ""},
		{"one is missing", "aged", "", all(at(5, 1, `C:\V\a.mp4`), at(6, 1, `C:\V\b.mp4`)), all(at(6, 1, `C:\V\b.mp4`)), some},
		{"two under one name", "aged", "", all(at(5, 1, `C:\V\a.mp4`), at(6, 1, `C:\V\a.mp4`)), all(at(6, 1, `C:\V\a.mp4`)), some},

		// A repair took out what could not be read, and the numbers are those of before.
		{"a newer one that is not whole", "source", "", all(at(5, 9, mail)), all(cut(at(6, 9, mail))), torn},
		{"and one that is", "source", "", all(at(5, 9, mail)), all(cut(at(7, 9, mail)), at(6, 9, mail)), ""},
		{"the archive itself, not whole", "source", strings.Repeat("d", 64), all(at(5, 9, mail)), all(cut(at(3, 9, mail))), torn},
		{"recordings that are not whole", "aged", "", all(at(5, 1, `C:\V\a.mp4`)), all(cut(at(5, 1, `C:\V\a.mp4`))), torn},
		{"what was archived later, not whole", "rest", "", all(at(5, 9, mail)), all(cut(at(5, 9, mail))), torn},
		{"the same, and it is whole", "rest", "", all(cut(at(5, 9, mail))), all(at(5, 9, mail)), ""},
	} {
		if got := lacks(x.kind, x.archive, x.snaps, x.other); got != x.want {
			t.Errorf("%s: the other %q, want %q", x.name, got, x.want)
		}
	}
}

// The backups of one night are begun one after the other, and which storage's is first is chance.
// By the lists of what is in them it makes no difference, and none that another one with less in it
// came after them. That made the answer one thing on one night, and another on the next.
func TestAnOlderBackupWithAllOfItInIt(t *testing.T) {
	m := ownFiles(t, &App{})
	night := time.Date(2026, 12, 5, 4, 0, 0, 0, time.Local)
	made := func(minute int, sizes map[string]int64) restic.Snapshot {
		s := restic.Snapshot{ID: strings.Repeat(strconv.Itoa(minute), 64), Paths: []string{`C:\Mail`},
			Time: night.Add(time.Duration(minute) * time.Minute), Summary: &restic.SnapshotSummary{TotalFiles: int64(len(sizes))}}
		b := catalog.NewBuilder(s.ID, s.Paths)
		for name, size := range sizes {
			b.Add(restic.Entry{Name: name, Path: "/C/Mail/" + name, Type: "file", Size: size, MTime: night})
		}
		m.mem[s.ID] = &memIndex{x: b.Finish(), used: time.Now()}
		return s
	}
	const (
		older = "has only older backups of it, the newest from 5 Dec 2026, 04:01"
		less  = "has backups of it too, but the newest may lack some of what is in these"
	)
	first := made(1, map[string]int64{"a": 1, "b": 2, "c": 3})
	second := made(2, map[string]int64{"a": 1, "b": 2, "c": 3})
	later := made(3, map[string]int64{"a": 1, "b": 2})
	changed := made(4, map[string]int64{"a": 1, "b": 7})
	for _, x := range []struct {
		name string
		it   restic.Snapshot
		in   []restic.Snapshot
		want string
	}{
		{"the other was first", second, []restic.Snapshot{first}, ""},
		{"the other was second", first, []restic.Snapshot{second}, ""},
		{"and has one with less in it since", second, []restic.Snapshot{first, later}, ""},
		{"in any order", second, []restic.Snapshot{later, first}, ""},
		{"it has only that one", second, []restic.Snapshot{later}, less},
		{"one of them is another version", changed, []restic.Snapshot{first, later}, "has only older backups of it, the newest from 5 Dec 2026, 04:03"},
	} {
		if got := lacks("source", "", []restic.Snapshot{x.it}, x.in); got != x.want {
			t.Errorf("%s: the other %q, want %q", x.name, got, x.want)
		}
	}
	// Spareshelf doesn't keep the lists of old backups for long, and without them it can't tell.
	delete(m.mem, first.ID)
	for want, in := range map[string][]restic.Snapshot{older: {first}, less: {first, later}} {
		if got := lacks("source", "", []restic.Snapshot{second}, in); got != want {
			t.Errorf("without its list, the other %q, want %q", got, want)
		}
	}
}
