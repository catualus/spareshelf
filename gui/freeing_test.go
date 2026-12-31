package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
)

// What a folder skips is in no backup, and goes only where somebody was asked about it by
// name. It went by whatever the folder skipped once the job began: more could have been
// ticked while that waited, and what the measuring had not come to was never named.
func TestOnlyWhatWasAskedAboutIsDeleted(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "App", "Notes")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			c.Sources[i].Excludes = []string{"**/.venv/**", "**/desktop.ini"}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(name string) (dir string) {
		dir = filepath.Join(home, name)
		putFile(t, dir, "desktop.ini", 30)
		putFile(t, dir, `web\.venv\x.py`, 200)
		putFile(t, dir, `datasets\a.bin`, 5000)
		return dir
	}
	has := func(what, dir string, want ...string) {
		t.Helper()
		var got []string
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				got = append(got, inFolder([]string{dir}, p))
			}
			return nil
		})
		if !slices.Equal(got, want) {
			t.Errorf("%s: there are %q on the disk, want %q", what, got, want)
		}
	}

	app, dir := configIDFor(t, a, "App"), put("App")
	p := a.PreviewArchive(app)
	asked := skippedIn(p)
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"**/.venv/**", "**/desktop.ini"}) || p.StoredFiles != 2 || p.ExcludedFiles != 2 || p.ExcludedBytes != 230 {
		t.Fatalf("the question names %q: %+v", asked, p)
	}
	let := heldUp(t)
	if msg := a.StartArchiveSource(app, asked); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.ChangeSkips(app, []string{"**/datasets/**"}, nil); msg != "" {
		t.Fatal(msg)
	}
	let()
	idle(t, runner)
	has("with more skipped since", dir, `datasets\a.bin`)
	if s := runner.snapshot(); s.Failed || !strings.Contains(s.Message, "(including 230 B it skips, which is in no backup); 1 file it skips (4.9 KiB) left in place") {
		t.Errorf("with more skipped since: %q", s.Message)
	}

	// The measuring had not come to all of it, and named what Windows leaves in every folder.
	notes, dir := configIDFor(t, a, "Notes"), put("Notes")
	if msg := a.StartArchiveSource(notes, []string{"**/desktop.ini"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	has("with only some of it named", dir, `web\.venv\x.py`)
	for _, id := range []string{app, notes} {
		if src, _ := settings(t, a).Source(id); !src.Archived {
			t.Errorf("%s is not archived", src.Name)
		}
	}
}

// One file that is in use stays, and is named. The rest goes, and the folder is archived. Where
// none could be deleted, nothing has been archived, and the folder goes on being backed up.
func TestAFileInUseIsNotFreed(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films", "Diary")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	films := configIDFor(t, a, "Films")
	dir := filepath.Join(home, "Films")
	open := putFile(t, dir, `new\cut.mkv`, 700)
	let := heldOpen(t, open, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE)
	moveAway(t, a, films)
	const still = "1 file is still here: “new\\cut.mkv” (open in another program). While Films is archived, nothing in it is backed up"
	if s := runner.snapshot(); s.Failed || !strings.Contains(s.Message, still) {
		t.Errorf("it ends with %q, failed: %v", s.Message, s.Failed)
	}
	if !fileThere(open) || fileThere(filepath.Join(dir, "Films.txt")) {
		t.Errorf("the one in use is there: %v, and the other: %v", fileThere(open), fileThere(filepath.Join(dir, "Films.txt")))
	}
	// Files is what was stored, and that is both.
	if runs := archived(t, films); len(runs) != 1 || runs[0].Outcome != history.OutcomePartial || runs[0].Files != 2 || runs[0].BytesFreed != 100 ||
		!slices.Equal(runs[0].Warnings, []string{open + " is still here: open in another program"}) {
		t.Errorf("the history has %+v", runs)
	}
	if v := sourceView(t, a, films); !v.Archived || !v.InUse {
		t.Errorf("Folders says archived: %v, with a file in it: %v", v.Archived, v.InUse)
	}
	let()

	diary, only := configIDFor(t, a, "Diary"), filepath.Join(home, "Diary", "Diary.txt")
	let = heldOpen(t, only, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE)
	if msg := a.StartArchiveSource(diary, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "Diary was not archived") {
		t.Errorf("with nothing deleted it ends with %q, failed: %v", s.Message, s.Failed)
	}
	if src, _ := settings(t, a).Source(diary); src.Archived || !fileThere(only) {
		t.Errorf("with nothing deleted it is archived: %v, and the file is there: %v", src.Archived, fileThere(only))
	}
	if runs := archived(t, diary); len(runs) != 1 || runs[0].Outcome != history.OutcomeFailed {
		t.Errorf("with nothing deleted the history has %+v", runs)
	}
	let()
}

// A folder that is on the list by itself, and lies in one whose space is to be freed, would go
// with it. It may go to more storage than that, and be missing here ever after.
func TestAFolderWithAnotherInItIsNotFreed(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Documents", "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	inner := filepath.Join(home, "Documents", "Letters")
	putFile(t, inner, "to Ann.txt", 10)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[1].Paths = []string{strings.ToUpper(inner)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	documents, letters := configIDFor(t, a, "Documents"), configIDFor(t, a, "Letters")
	const why = "Documents was not archived, because everything in it goes, and “Letters” in it is on the list by itself. " +
		"Free the space of that first, or stop backing it up by itself."
	if msg, p := a.StartArchiveSource(documents, nil), a.PreviewArchive(documents); msg != why || p.Blocker != why {
		t.Errorf("it is refused with %q, and the question says %q", msg, p.Blocker)
	}
	moveAway(t, a, letters)
	moveAway(t, a, documents)
}

// What is deleted from a folder in OneDrive goes from every other device, and what a link leads
// to is stored without going anywhere. Whoever is asked has to know both.
func TestWhatTheQuestionAboutFreeingSays(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	cloud := filepath.Join(home, "OneDrive")
	t.Setenv("OneDrive", cloud)
	putFile(t, filepath.Join(cloud, "Shared"), "plan.txt", 20)
	outside := filepath.Join(home, "Elsewhere")
	far := putFile(t, outside, "far.txt", 50)
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(home, "Work", "elsewhere"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources = append(c.Sources, config.Source{ID: "src-shared", Name: "Shared", Kind: config.KindFolder, Category: c.Categories[0].ID,
			Paths: []string{filepath.Join(cloud, "Shared")}, Schedule: config.ScheduleManual, Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	work := configIDFor(t, a, "Work")
	if p := a.PreviewArchive(work); p.OneDrive || p.LinkedFiles != 1 || p.LinkedBytes != 50 || p.StoredFiles != 1 || p.StoredBytes != 100 {
		t.Errorf("of a folder with a link in it, the question says %+v", p)
	}
	if p := a.PreviewArchive("src-shared"); !p.OneDrive || p.LinkedFiles != 0 || p.StoredFiles != 1 {
		t.Errorf("of a folder in OneDrive, the question says %+v", p)
	}
	moveAway(t, a, work)
	if !fileThere(far) || fileThere(filepath.Join(home, "Work", "Work.txt")) {
		t.Errorf("what is elsewhere is there: %v, and what was in the folder: %v", fileThere(far), fileThere(filepath.Join(home, "Work", "Work.txt")))
	}
}

// Where a folder goes is written down on it once its archive is over. Changed in the meantime,
// that was gone again, and after a restore it was backed up where it had been before.
func TestAFolderIsSentNowhereWhileItIsArchived(t *testing.T) {
	a, _ := freshPC(t, "Letters", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	letters, work := configIDFor(t, a, "Letters"), configIDFor(t, a, "Work")
	category := settings(t, a).Categories[0].ID
	release := make(chan struct{})
	if msg := runner.enqueue("archive", "Letters", letters, func(ctx context.Context) {
		<-release
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	const why = "Letters is being archived. Change where it goes once that has finished."
	if msg := a.SetSourceStorage(letters, []string{"USB"}); msg != why {
		t.Errorf("sent elsewhere by itself: %q", msg)
	}
	if msg := a.SetCategoryStorage(category, []string{"USB"}); msg != why {
		t.Errorf("sent elsewhere with its category: %q", msg)
	}
	if msg := a.SetSourceStorage(work, []string{"USB"}); msg != "" {
		t.Errorf("another folder: %q", msg)
	}
	if src, _ := settings(t, a).Source(letters); !slices.Equal(src.Storages(), []string{"Here"}) {
		t.Errorf("it goes to %q", src.Storages())
	}
	close(release)
	idle(t, runner)
	if msg := a.SetCategoryStorage(category, []string{"USB"}); msg != "" {
		t.Errorf("once that is over: %q", msg)
	}
}

// A yes to deleting one of two copies is none to deleting the last. While it waited, a check
// found damage in the other storage, and what was left of the folder went.
func TestADeleteLooksForTheOtherCopyAgain(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	goTo(t, a, "Here", "USB")
	letters := configIDFor(t, a, "Letters")
	moveAway(t, a, letters)
	p := asksOf(t, a, letters, "Here")
	if p.LastCopy || !slices.Equal(p.Elsewhere, []string{"USB"}) {
		t.Fatalf("the question says %+v", p)
	}
	let := heldUp(t)
	if msg := a.StartDeleteRemote("source", letters, "Here", p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	spoiled("USB")
	let()
	idle(t, runner)
	const why = "Nothing was deleted, because these may be the only copy of Letters by now."
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, why) || !strings.Contains(s.Message, "damaged") {
		t.Errorf("it ends with %q, failed: %v", s.Message, s.Failed)
	}
	// Whoever is told so, and says yes to that, has it deleted.
	p = asksOf(t, a, letters, "Here")
	if !p.LastCopy || p.Count != 1 {
		t.Errorf("asked again, the question says %+v", p)
	}
	broughtBack(t, a, letters, filepath.Join(home, "Letters", "Letters.txt"))
	deleted(t, a, letters, "Here")
}

// The one file that is left of ten, in a folder that somebody has cleared out, said that all
// of it was still on this PC.
func TestAFewFilesDoNotStandInForAll(t *testing.T) {
	a, home := freshPC(t, "Photos")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	photos, dir := configIDFor(t, a, "Photos"), filepath.Join(home, "Photos")
	var jpgs []string
	for n := range 9 {
		jpgs = append(jpgs, putFile(t, dir, strconv.Itoa(n+1)+".jpg", 100))
	}
	backUp(t, a, "Photos")
	if p := asksOf(t, a, photos, "Here"); p.LastCopy {
		t.Errorf("with all of it here: %+v", p)
	}
	for _, f := range jpgs {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	p := asksOf(t, a, photos, "Here")
	if !p.LastCopy || !strings.HasPrefix(p.Why, "At least 9 of the 10 files in its backup of ") || !strings.Contains(p.Why, "are not on this disk any more") {
		t.Errorf("with one of ten here: %+v", p)
	}

	// Other storage that comes now has the one as well, and nothing of the nine.
	if msg := a.SetSourceStorage(photos, []string{"Here", "USB"}); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, a, "Photos")
	if p := asksOf(t, a, photos, "Here"); !p.LastCopy || !strings.HasSuffix(p.Why, "“USB” has backups of it too, but none with even half as many files") {
		t.Errorf("with that one in the other as well: %+v", p)
	}

	// With all ten in it, it is not the last copy, and the question names that. The backups of
	// one night are made one after the other, so one of the two is always the older, and that
	// they are the same can be told from the lists of what is in them.
	for _, f := range jpgs {
		putFile(t, dir, filepath.Base(f), 100)
	}
	backUp(t, a, "Photos")
	for _, f := range jpgs {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	files.relist()
	for more := true; more; {
		files.run(files.next())
		files.mu.Lock()
		more = len(files.queue) > 0
		files.mu.Unlock()
	}
	for here, other := range map[string]string{"Here": "USB", "USB": "Here"} {
		if p := asksOf(t, a, photos, here); p.LastCopy || !slices.Equal(p.Elsewhere, []string{other}) {
			t.Errorf("with all of it in %s as well as in %s: %+v", other, here, p)
		}
	}
}

// Restore pressed twice was two restores of the same, and the second found what the first had
// just put there. And nothing of what is on its way back is deleted under it.
func TestARestoreThatWaits(t *testing.T) {
	a, home := freshPC(t, "Letters", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, work := backUp(t, a, "Letters"), backUp(t, a, "Work")
	listNow(t)
	key := sourceKey("Here", letters)
	id := files.group(key).latest().ID
	file := filepath.Join(home, "Letters", "Letters.txt")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	p, other := asksOf(t, a, letters, "Here"), asksOf(t, a, work, "Here")

	let := heldUp(t)
	if msg := a.FilesPutBack(key, id, []string{""}, "skip", 0); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.FilesPutBack(key, id, []string{""}, "skip", 0); !strings.Contains(msg, "already") {
		t.Errorf("the same again: %q", msg)
	}
	if msg := a.FilesPutBack(key, id, []string{"Letters.txt"}, "skip", 0); msg != "" {
		t.Errorf("a part of it: %q", msg)
	}
	const why = "Letters is being restored. Delete its backups once that has finished, and you have seen that everything came back."
	if msg := a.StartDeleteRemote("source", letters, "Here", p.SnapshotIDs, p.ArchivedAs, true); msg != why {
		t.Errorf("deleted from its row: %q", msg)
	}
	if msg := a.StartDeleteStored(key, p.SnapshotIDs, p.ArchivedAs, true); msg != why {
		t.Errorf("deleted from Files: %q", msg)
	}
	if msg := a.StartDeleteRemote("source", work, "Here", other.SnapshotIDs, other.ArchivedAs, other.LastCopy); msg != "" {
		t.Errorf("another folder's: %q", msg)
	}
	let()
	idle(t, runner)
	if !fileThere(file) {
		t.Error("it is not back")
	}

	// Somebody has the backups deleted, and thinks better of it while that waits.
	p = asksOf(t, a, letters, "Here")
	let = heldUp(t)
	if msg := a.StartDeleteRemote("source", letters, "Here", p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	if msg := a.FilesPutBack(key, id, []string{""}, "skip", 0); msg != "" {
		t.Fatal(msg)
	}
	let()
	idle(t, runner)
	if r := lastOf(t, history.ActionDelete); r.Outcome != history.OutcomeCancelled || !strings.Contains(r.ErrorMessage, "is being restored") {
		t.Errorf("the delete that waited ended as %+v", r)
	}
	deleted(t, a, letters, "Here")
}
