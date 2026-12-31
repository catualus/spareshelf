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

// The two ways to delete a folder's backups say the same about whether they are
// the only copy there is. Its row went by the archive mark alone, and asked
// about the last copy of a folder that had gone from this disk, or been emptied,
// as if every file were still there.
func TestBothDeleteQuestionsSayWhenItIsTheOnlyCopy(t *testing.T) {
	a, _, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)
	plans, photos := filepath.Join(home, "Plans"), filepath.Join(home, "Photos")
	house := putFile(t, plans, "house.dwg", 4096)
	putFile(t, photos, "a.jpg", 10)
	setSources(t, a, config.Source{ID: "src-plans", Name: "Plans", Kind: config.KindFolder, Category: "documents",
		Paths: []string{plans, photos}, Enabled: true})
	if msg := a.StartBackup("src-plans"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	files.relist()

	for _, c := range []struct {
		what string
		do   func() error
		why  string // "" when it is not the only copy
	}{
		{"with both folders in place", func() error { return nil }, ""},
		{"with one of them emptied", func() error { return os.Remove(house) }, "What was in " + plans + " is not on this disk"},
		{"with one of them gone", func() error { return os.Remove(plans) }, "What was in " + plans + " is not on this disk"},
		{"with both gone", func() error { return os.RemoveAll(photos) }, "The folder it was backed up from is not on this disk"},
	} {
		if err := c.do(); err != nil {
			t.Fatal(err)
		}
		row := a.PreviewRemoteDelete(t.Context(), "source", "src-plans", "personal")
		stored := a.PreviewDeleteStored(t.Context(), "personal/source:src-plans")
		for from, p := range map[string]DeletePreview{"its row": row, "Files": stored} {
			if p.Error+p.Blocker != "" || p.Count != 1 || p.Unsure ||
				p.LastCopy != (c.why != "") || (p.Why == "") != (c.why == "") || !strings.Contains(p.Why, c.why) {
				t.Errorf("%s, %s asks this: %+v", c.what, from, p)
			}
		}
		if row.Why != stored.Why {
			t.Errorf("%s, its row says %q and Files %q", c.what, row.Why, stored.Why)
		}
	}
}

// A folder whose backups were deleted has none until its next one. Home said
// that everything was backed up. And a folder that someone had looked at in Files
// before deleting it was "unchanged" since the backup that was gone, every hour,
// so it was in no backup at all for up to a week.
func TestAFolderWhoseBackupsWereDeleted(t *testing.T) {
	a, _ := freshPC(t, "Letters", "Photos")
	given(t, a, "Drive", filepath.Join(t.TempDir(), "backups"))
	if err := a.updateCfg(func(c *config.Config) error { c.Sources[0].Schedule = "1h"; return nil }); err != nil {
		t.Fatal(err)
	}
	id := configIDFor(t, a, "Letters")
	key := sourceKey("Drive", id)
	unchanged := func() (since, why string) {
		cfg := settings(t, a)
		src, _ := cfg.Source(id)
		return a.unchanged(cfg.Resolve(src), time.Now())
	}
	// stands is what Home and Folders say of the folder.
	stands := func(when string, deleted bool) {
		t.Helper()
		row, home := a.Sources().Sources[0], a.buildDashboard(true)
		p := home.Protection[0]
		if row.Deleted != deleted || row.NeverRun != deleted || row.LastOK == deleted || (row.LastRun == "") != deleted {
			t.Errorf("%s, Folders has %+v", when, row)
		}
		if p.Deleted != deleted || p.LastGood.IsZero() != deleted || (home.ProtectedCount == 1) != deleted {
			t.Errorf("%s, Home has %d protected and %+v", when, home.ProtectedCount, p)
		}
		if row.DueNow {
			t.Errorf("%s, it is due at once: %s", when, row.DueReason)
		}
	}
	// dueNow presses the button that Home offers about every folder that isn't
	// protected, and returns what ran last.
	dueNow := func(when string) history.Run {
		t.Helper()
		if msg := a.RunDueNow(); msg != "" {
			t.Fatalf("%s, Back up what's due says %q", when, msg)
		}
		idle(t, runner)
		r := lastRun(t)
		if r.Outcome != history.OutcomeSuccess {
			t.Fatalf("%s: %+v", when, r)
		}
		return r
	}
	// Photos has no schedule, and is no more protected than the other. They are
	// backed up side by side, so either can be the last to finish.
	dueNow("with no backup of either")
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	made, err := log.LastGoodBySource(history.ActionBackup)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Letters", "Photos"} {
		if made[configIDFor(t, a, name)].SnapshotID == "" {
			t.Errorf("with no backup of either, none was made of %s: %+v", name, made)
		}
	}
	for _, from := range []string{"Folders", "Files"} {
		files.relist()
		for queued := true; queued; { // the contents of each, as Files shows them
			files.run(files.next())
			files.mu.Lock()
			queued = len(files.queue) > 0
			files.mu.Unlock()
		}
		if since, why := unchanged(); since == "" {
			t.Errorf("straight after its backup, the folder has changed: %s", why)
		}
		stands("backed up", false)

		var p DeletePreview
		var msg string
		if from == "Folders" {
			p = a.PreviewRemoteDelete(t.Context(), "source", id, "Drive")
			msg = a.StartDeleteRemote("source", id, "Drive", p.SnapshotIDs, p.ArchivedAs, p.LastCopy)
		} else {
			p = a.PreviewDeleteStored(t.Context(), key)
			msg = a.StartDeleteStored(key, p.SnapshotIDs, p.ArchivedAs, p.LastCopy)
		}
		if msg != "" || p.Again == "" {
			t.Fatalf("from %s: %q, %+v", from, msg, p)
		}
		idle(t, runner)
		if s := runner.snapshot(); s.Failed {
			t.Fatalf("from %s: %s", from, s.Message)
		}
		waitUntil(t, "Files to have noticed", func() bool { return files.group(key) == nil })
		if since, why := unchanged(); since != "" {
			t.Errorf("deleted from %s, it is unchanged since a backup that is gone: %s %s", from, short(since), why)
		}
		stands("deleted from "+from, true)
		if p := a.PreviewRemoteDelete(t.Context(), "source", id, ""); p.Repo != "Drive" || p.Error != "" ||
			p.Blocker != "This PC has stored nothing for it in Drive." {
			t.Errorf("with nothing known to be stored, deleting it says %+v", p)
		}

		if r := dueNow("deleted from " + from); r.SourceID != id {
			t.Errorf("deleted from %s, what ran is %+v", from, r)
		}
		stands("backed up again", false)
	}
	recordRun(history.Run{Started: time.Now(), Action: history.ActionBackup, SourceID: id, Repo: "Drive", Outcome: history.OutcomeFailed})
	if r := dueNow("before its next try"); r.SourceID != id {
		t.Errorf("before its next try, what ran is %+v", r)
	}
	if msg := a.RunDueNow(); msg != "nothing is due" {
		t.Errorf("with everything backed up, Back up what's due says %q", msg)
	}
}

// Whether a folder is still archived after a delete goes by what is in storage,
// not by what was to be deleted. A delete that stopped part way left the mark on
// a folder with nothing stored, or took it from one that had to be restored.
func TestTheArchiveMarkGoesWithTheLastOfWhatIsStored(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	cfg, err := a.cfg()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Docs")
	putFile(t, dir, "letter.txt", 10)
	for i, b := range []struct{ pc, tag string }{
		{cfg.PC, "source=src-docs"}, {cfg.PC, "source=src-docs"}, {cfg.PC, "source=src-docs"},
		// Neither says anything about this folder here.
		{"LAPTOP", "source=src-docs"}, {cfg.PC, "source=src-letters"},
	} {
		backUpAt(t, repo, b.pc, fmt.Sprintf("2026-12-%02d 09:00:00", 1+i), dir, b.tag)
	}
	stored, err := repo.Snapshots(t.Context())
	if err != nil || len(stored) != 5 {
		t.Fatalf("%d backups: %v", len(stored), err)
	}
	slices.SortFunc(stored, func(a, b restic.Snapshot) int { return a.Time.Compare(b.Time) })
	ids := maintenance.IDs(stored[:3])
	archive := ids[2]

	cfg = setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Paths: []string{dir}, Enabled: true, Archived: true, ArchiveSnapshot: archive, ArchivedAt: time.Now()})
	// last is which one is then the last there is of it, counted from one, or 0.
	after := func(what string, repo *restic.Repo, asked []string, done bool, left, last int, archived bool) {
		t.Helper()
		got, err := a.afterDelete(cfg, repo, "personal", "src-docs", asked, done)
		if err != nil || got.asked != left {
			t.Errorf("%s: %d of %d are said to be left, want %d: %v", what, got.asked, len(asked), left, err)
		}
		// Where it could not be looked up, a delete that got through is taken to
		// have left nothing: better one backup too many than none.
		if got.nothing != (last == 0 && (done || left >= 0)) {
			t.Errorf("%s: the folder is said to have no backup left: %v", what, got.nothing)
		}
		want := time.Time{}
		if last > 0 {
			want = stored[last-1].Time
		}
		if !got.last.Equal(want) {
			t.Errorf("%s: the last backup of the folder is said to be of %v, want %v", what, got.last, want)
		}
		now, err := a.cfg()
		if err != nil {
			t.Fatal(err)
		}
		src, _ := now.Source("src-docs")
		if src.Archived != archived || (src.ArchiveSnapshot != "") != archived || src.ArchivedAt.IsZero() == archived {
			t.Errorf("%s: archived %v as %q; want %v", what, src.Archived, short(src.ArchiveSnapshot), archived)
		}
	}
	forget := func(ids ...string) {
		t.Helper()
		if err := repo.ForgetIDs(t.Context(), ids, false, "0"); err != nil {
			t.Fatal(err)
		}
	}
	away := *repo
	away.URL = filepath.Join(home, "not connected")

	after("cut off before anything went", repo, ids, false, 3, 3, true)
	after("cut off, and storage out of reach", &away, ids, false, -1, 0, true)
	after("an older one deleted, and storage out of reach", &away, ids[:1], true, -1, 0, true)
	forget(ids[0])
	after("an older one deleted", repo, ids[:1], true, 0, 3, true)
	// The archive itself is gone, but Restore can use the one before it.
	forget(archive)
	after("cut off once the archive had gone", repo, ids[1:], false, 1, 2, true)
	// Trying again names only what was left, and the archive is not among it.
	forget(ids[1])
	after("the rest deleted", repo, ids[1:2], true, 0, 0, false)

	setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Paths: []string{dir}, Enabled: true, Archived: true, ArchiveSnapshot: archive, ArchivedAt: time.Now()})
	after("all deleted, and storage out of reach", &away, ids, true, -1, 0, false)

	// Something that is no folder on the list has no mark to clear.
	if left, err := a.afterDelete(cfg, repo, "personal", "", ids, true); left != (remains{}) || err != nil {
		t.Errorf("without a folder: %+v, %v", left, err)
	}

	// Nor does a backup of where the folder was before say anything of what is there now, unless
	// it is on record as one of this folder, which goes by when it last had nothing new.
	elsewhere := filepath.Join(home, "Old", "Docs")
	putFile(t, elsewhere, "letter.txt", 10)
	backUpAt(t, repo, cfg.PC, "2026-12-06 09:00:00", elsewhere, "source=src-docs")
	if stored, err = repo.Snapshots(t.Context()); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(stored, func(a, b restic.Snapshot) int { return b.Time.Compare(a.Time) })
	setSources(t, a, config.Source{ID: "src-docs", Name: "Docs", Kind: config.KindFolder, Category: "documents",
		Paths: []string{dir}, Enabled: true})
	after("of another folder", repo, ids, true, 0, 0, false)
	stored[0].Time = time.Date(2026, 12, 7, 9, 0, 0, 0, time.Local)
	recordRun(history.Run{Started: stored[0].Time, Action: history.ActionBackup, Unchanged: true,
		SourceID: "src-docs", Repo: "personal", Outcome: history.OutcomeSuccess, SnapshotID: stored[0].ID})
	after("of where it was before", repo, ids, true, 0, 1, false)
}

// A delete that did not get through used to say why and nothing else, whether
// everything was still there or all of it had gone.
func TestADeleteThatWasCutOffSaysWhatIsLeft(t *testing.T) {
	broke, open := errors.New("the disk is full"), errors.New("ssh: connect to host 127.0.0.1 port 1: Connection refused")
	for _, c := range []struct {
		res  maintenance.Result
		left int // of 4
		want string
	}{
		{maintenance.Result{Closed: true, PruneErr: broke}, 4, "the disk is full. Nothing was deleted."},
		{maintenance.Result{Closed: true, Began: true, PruneErr: broke}, 1,
			"the disk is full. 3 of 4 backups were deleted before it stopped. Delete it again to remove the rest."},
		{maintenance.Result{Closed: true, Began: true, PruneErr: broke}, 0,
			"the disk is full. Its backups are gone, but the space they took is not free yet: " +
				"the next cleanup that deletes something frees it."},
		{maintenance.Result{Closed: true, Began: true, PruneErr: broke}, -1,
			"the disk is full. Some of its backups may be gone already: look in Files once the storage can be read."},
		{maintenance.Result{Closed: true, Began: true, PruneErr: errCancelled}, 2,
			"Cancelled. 2 of 4 backups were deleted before it stopped. Delete it again to remove the rest."},
		// The job bar goes by this one word to show that it was stopped on purpose.
		{maintenance.Result{Closed: true, PruneErr: errCancelled}, 4, "cancelled"},
	} {
		if got := cutOff(c.res, 4, c.left); got != c.want {
			t.Errorf("%d left: %q\nwant %q", c.left, got, c.want)
		}
	}
	// It is the storage left writable that matters most here, whatever else there is to
	// say, and all of it went.
	for _, res := range []maintenance.Result{
		{Began: true, CloseErr: open},
		{Began: true, CloseErr: open, PruneErr: errCancelled},
	} {
		got := cutOff(res, 4, 0)
		if !strings.Contains(got, "so its backups can still be deleted from this PC: The storage could not be reached.") || !strings.Contains(got, "Its backups are gone") {
			t.Errorf("with the window left open, and the prune %v: %q", res.PruneErr, got)
		}
	}
}
