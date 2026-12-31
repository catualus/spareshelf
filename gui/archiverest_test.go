package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// restKey is what was archived later of a folder, in Files.
func restKey(repo, id string) string {
	return strings.Replace(sourceKey(repo, id), "source:", "rest:", 1)
}

// sized fails unless the file is there with so many bytes in it. -1 is that it is not there.
func sized(t *testing.T, what, path string, size int64) {
	t.Helper()
	got := int64(-1)
	if info, err := os.Stat(path); err == nil {
		got = info.Size()
	}
	if got != size {
		t.Errorf("%s: %s has %d bytes, want %d", what, filepath.Base(path), got, size)
	}
}

// putAway archives what is left of an archived folder.
func putAway(t *testing.T, a *App, id string) JobState {
	t.Helper()
	if msg := a.StartArchiveRest(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	return runner.snapshot()
}

// A film was open as its folder was archived, and is cut further after that. It is archived
// too then, as it is by now, in each storage that has the folder. The folder comes back with
// the later one of what is there twice, and with everything else.
func TestWhatWasLeftOfAnArchiveIsArchivedToo(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films", "Diary")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Repo, c.Sources[0].Also = "Here", []string{"USB"}
		c.Sources[0].Excludes = []string{"**/.venv/**"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	films, diary := configIDFor(t, a, "Films"), configIDFor(t, a, "Diary")
	dir := filepath.Join(home, "Films")
	whole, cut := filepath.Join(dir, "Films.txt"), putFile(t, dir, `new\cut.mkv`, 700)

	if msg := a.StartArchiveRest(diary); !strings.Contains(msg, "Diary is not archived") {
		t.Errorf("a folder that is not archived: %q", msg)
	}
	let := heldOpen(t, cut, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE)
	moveAway(t, a, films)
	if s := runner.snapshot(); !strings.Contains(s.Message, "“Archive the rest”") {
		t.Errorf("nobody is told what to do with what is left: %q", s.Message)
	}

	// Still open: nothing is lost by trying, and it says why.
	if s := putAway(t, a, films); !s.Failed || !strings.Contains(s.Message, "was not archived") {
		t.Errorf("with the file still open it ends with %q, failed: %v", s.Message, s.Failed)
	}
	sized(t, "still open", cut, 700)
	let()

	putFile(t, dir, `new\cut.mkv`, 900)
	late, skipped := putFile(t, dir, "late.srt", 30), putFile(t, dir, `.venv\x.py`, 5)
	p := a.PreviewArchiveRest(films)
	if p.Blocker+p.Error != "" || p.StoredFiles != 2 || p.StoredBytes != 930 || len(p.To) != 2 {
		t.Errorf("the question: %+v", p)
	}
	if s := putAway(t, a, films); s.Failed || !strings.Contains(s.Message, "2 more files of Films") {
		t.Errorf("it ends with %q, failed: %v", s.Message, s.Failed)
	}
	sized(t, "archived", cut, -1)
	sized(t, "archived", late, -1)
	sized(t, "what the folder skips", skipped, 5)
	if src, _ := settings(t, a).Source(films); !src.Archived || !slices.Equal(src.ArchivedIn(), []string{"Here", "USB"}) {
		t.Errorf("the folder is archived as %+v", src)
	}
	if v := sourceView(t, a, films); v.InUse {
		t.Error("Folders says that there is still something of it here")
	}
	if p := a.PreviewArchiveRest(films); p.Blocker == "" {
		t.Errorf("asked once more: %+v", p)
	}

	listNow(t)
	for _, repo := range []string{"Here", "USB"} {
		g := files.group(restKey(repo, films))
		if g == nil {
			t.Fatalf("%s: Files does not show it", repo)
		}
		if g.Name != "Films — archived later" || !g.Archived || len(g.Snaps) == 0 {
			t.Errorf("%s: Files shows %q, archived: %v, %d backups", repo, g.Name, g.Archived, len(g.Snaps))
		}
		other := map[string]string{"Here": "USB", "USB": "Here"}[repo]
		if p := a.PreviewDeleteStored(t.Context(), g.Key); p.Error+p.Blocker != "" || p.LastCopy || !slices.Equal(p.Elsewhere, []string{other}) {
			t.Errorf("%s: deleting it asks %+v", repo, p)
		}
		if main := files.group(sourceKey(repo, films)); main == nil || !main.Archived {
			t.Errorf("%s: the archive itself is shown as %+v", repo, main)
		}
	}

	if err := os.Remove(skipped); err != nil {
		t.Fatal(err)
	}
	broughtBack(t, a, films, whole)
	if s := runner.snapshot(); s.Failed {
		t.Errorf("bringing it back ends with %q", s.Message)
	}
	sized(t, "back", whole, 100)
	sized(t, "back", cut, 900)
	sized(t, "back", late, 30)
	if src, _ := settings(t, a).Source(films); src.Archived {
		t.Error("it is still archived")
	}
	if r := lastRun(t); r.Action != history.ActionRestore || r.Outcome != history.OutcomeSuccess {
		t.Errorf("the history has %+v", r)
	}
	if s := runner.snapshot(); strings.Contains(s.Message, "has more that was archived") {
		t.Errorf("with everything back it says %q", s.Message)
	}
	listNow(t)
	for _, repo := range []string{"Here", "USB"} { // where the same is that came from the other
		if g := files.group(restKey(repo, films)); g == nil || g.Archived {
			t.Errorf("%s: with everything back Files has %+v", repo, g)
		}
	}

	// Once more: what was archived beside the first archive is none of the second one's.
	putFile(t, dir, `new\cut.mkv`, 40)
	moveAway(t, a, films)
	broughtBack(t, a, films, whole)
	sized(t, "back from the second archive", cut, 40)
}

// Somebody has other files in an archived folder backed up from now on. What was archived later is
// not here for that, and its backup is still the only copy.
func TestWhatWasArchivedLaterAndNeverBroughtBack(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	films, dir := configIDFor(t, a, "Films"), filepath.Join(home, "Films")
	moveAway(t, a, films)
	cut := putFile(t, dir, "cut.mkv", 700)
	if s := putAway(t, a, films); s.Failed {
		t.Fatal(s.Message)
	}
	other := putFile(t, dir, "another.txt", 10)
	if msg := a.StartBackingUpAgain(films); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, a, "Films")
	only := func(when string, want bool) {
		t.Helper()
		listNow(t)
		g := files.group(restKey("Here", films))
		if g == nil || g.Archived != want {
			t.Fatalf("%s: Files has %+v", when, g)
		}
		if p := a.PreviewDeleteStored(t.Context(), g.Key); p.Error+p.Blocker != "" || p.LastCopy != want {
			t.Errorf("%s: deleting it asks %+v", when, p)
		}
	}
	only("backed up again", true)

	// The next archive comes back with what belongs to that, and it is still not among it.
	moveAway(t, a, films)
	broughtBack(t, a, films, other)
	if _, err := os.Stat(cut); err == nil {
		t.Fatal("the film is here again")
	}
	only("another archive brought back", true)
}

// What was archived later is deleted from the storage that the folder then comes back from. The
// other one is the only one that has it, and nobody put that back.
func TestWhatWasArchivedLaterIsOnlyInTheOtherStorage(t *testing.T) {
	onAnotherDrive(t)
	a, work, _, _ := inBoth(t)
	id := configIDFor(t, a, "Work")
	moveAway(t, a, id)
	late := putFile(t, work, "late.txt", 700)
	if s := putAway(t, a, id); s.Failed {
		t.Fatal(s.Message)
	}
	repo := opened(t, a, "Here")
	rest, err := repo.Snapshots(t.Context(), restTag+id)
	if err != nil || len(rest) != 1 {
		t.Fatalf("Here has %d of it: %v", len(rest), err)
	}
	if err := repo.ForgetIDs(t.Context(), []string{rest[0].ID}, false, ""); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	broughtBack(t, a, id, filepath.Join(work, "Work.txt"))
	if _, err := os.Stat(late); err == nil {
		t.Fatal("it came from the USB drive, and that is all there is to it")
	}
	if s := runner.snapshot(); s.Failed || !strings.Contains(s.Message, "“USB” has more that was archived of it later") {
		t.Errorf("it ends with %+v", s)
	}
	listNow(t)
	g := files.group(restKey("USB", id))
	if g == nil || !g.Archived {
		t.Fatalf("Files has %+v", g)
	}
	if p := a.PreviewDeleteStored(t.Context(), g.Key); p.Error+p.Blocker != "" || !p.LastCopy {
		t.Errorf("deleting it asks %+v", p)
	}

	// Files is where the message says that it is, and once it is all back from there, it is here.
	indexNow(t)
	if msg := a.FilesPutBack(g.Key, g.Snaps[0].ID, []string{""}, "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	sized(t, "back from Files", late, 700)
	listNow(t)
	if g := files.group(restKey("USB", id)); g == nil || g.Archived {
		t.Errorf("with that back, Files has %+v", g)
	}
}

// Something was taken out of what had been archived later, in the storage that the folder then
// comes back from. That is not the whole one that the other storage has.
func TestWhatWasArchivedLaterIsWholeOnlyInTheOtherStorage(t *testing.T) {
	onAnotherDrive(t)
	a, work, _, _ := inBoth(t)
	id := configIDFor(t, a, "Work")
	moveAway(t, a, id)
	late := putFile(t, work, "late.txt", 700)
	if s := putAway(t, a, id); s.Failed {
		t.Fatal(s.Message)
	}
	repo := opened(t, a, "Here")
	rest, err := repo.Snapshots(t.Context(), restTag+id)
	if err != nil || len(rest) != 1 {
		t.Fatalf("Here has %d of it: %v", len(rest), err)
	}
	cmd := exec.Command(repo.Binary, "tag", "--add", restic.PartlyTag, rest[0].ID)
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD="+storagePassword)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	listNow(t)
	broughtBack(t, a, id, late)
	if s := runner.snapshot(); s.Failed || !strings.Contains(s.Message, "“USB” has more that was archived of it later") {
		t.Errorf("it ends with %+v", s)
	}
	listNow(t)
	g := files.group(restKey("USB", id))
	if g == nil || !g.Archived {
		t.Errorf("the whole one counts as back: %+v", g)
	}
	if g := files.group(restKey("Here", id)); g == nil || g.Archived {
		t.Errorf("the one that did come back doesn't: %+v", g)
	}
}

// What was archived later can't be read in the first storage. It comes from the second one, and
// is back then. That has the archive itself as well, which may have an older file of that name:
// if that is all that came, what was archived later is not back.
func TestWhatWasArchivedLaterComesFromTheOtherStorage(t *testing.T) {
	for name, back := range map[string]bool{"from the later one": true, "from the archive itself": false} {
		t.Run(name, func(t *testing.T) {
			onAnotherDrive(t)
			a, work, here, _ := inBoth(t)
			id := configIDFor(t, a, "Work")
			film := putNoise(t, work, "film.bin", 1<<20)
			moveAway(t, a, id)
			was := packsOf(t, here)
			putNoise(t, work, "film.bin", 2<<20)
			if s := putAway(t, a, id); s.Failed {
				t.Fatal(s.Message)
			}
			if err := os.Remove(film); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			pack := newPacks(t, here, was)[0]
			if err := errors.Join(os.Chmod(pack, 0o600), os.Remove(pack)); err != nil {
				t.Fatal(err)
			}
			size := int64(2 << 20)
			if !back {
				size = 1 << 20
				usb := opened(t, a, "USB")
				rest, err := usb.Snapshots(t.Context(), restTag+id)
				if err != nil || len(rest) != 1 {
					t.Fatalf("the USB drive has %d of it: %v", len(rest), err)
				}
				if err := usb.ForgetIDs(t.Context(), []string{rest[0].ID}, false, ""); err != nil {
					t.Fatal(err)
				}
			}
			listNow(t)
			broughtBack(t, a, id, film)
			sized(t, "the film", film, size)
			if s := runner.snapshot(); s.Failed || strings.Contains(s.Message, "more that was archived of it later") == back {
				t.Errorf("it ends with %+v", s)
			}
			listNow(t)
			if g := files.group(restKey("Here", id)); g == nil || g.Archived == back {
				t.Errorf("Files has %+v", g)
			}
		})
	}
}

// The question about what was archived later and the job go by the same numbers. The view of it
// all in one counts what was archived twice as two files.
func TestDeletingWhatWasArchivedLaterOfAFolderThatIsBack(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	films, dir := configIDFor(t, a, "Films"), filepath.Join(home, "Films")
	moveAway(t, a, films)
	var names []string
	for _, part := range []string{"a", "b"} {
		for i := range 6 {
			names = append(names, putFile(t, dir, fmt.Sprintf("%s%d.srt", part, i), 10+i))
		}
		if s := putAway(t, a, films); s.Failed {
			t.Fatal(s.Message)
		}
	}
	listNow(t)
	broughtBack(t, a, films, names[0])
	for _, name := range names[4:] { // with Films.txt there are five left: more than half of six, and less than half of twelve
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	listNow(t)
	key := restKey("Here", films)
	p := a.PreviewDeleteStored(t.Context(), key)
	if p.Error+p.Blocker != "" || p.LastCopy {
		t.Fatalf("the question is %+v", p)
	}
	if msg := a.StartDeleteStored(key, p.SnapshotIDs, p.ArchivedAs, p.LastCopy); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Errorf("the job says %q", s.Message)
	}
}

// Of what was archived later nothing can be read. The archive comes back all the same.
func TestWhatWasArchivedLaterIsDamaged(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	here := filepath.Join(t.TempDir(), "here")
	given(t, a, "Here", here)
	films, dir := configIDFor(t, a, "Films"), filepath.Join(home, "Films")
	whole := filepath.Join(dir, "Films.txt")
	putFile(t, dir, "cut.mkv", 700)
	moveAway(t, a, films)
	cut, lost := putNoise(t, dir, "cut.mkv", 100_000), putFile(t, dir, `deep\lost.srt`, 30)
	was := packsOf(t, here)
	if s := putAway(t, a, films); s.Failed {
		t.Fatal(s.Message)
	}
	listNow(t)
	rest := files.group(restKey("Here", films))
	if rest == nil {
		t.Fatal("Files does not show it")
	}
	// The lists of what was in the folders, and with them all of it.
	packs := newPacks(t, here, was)
	takeAway(t, "Here", packs[len(packs)-1])
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir()) // or restic takes it from what it has kept on this PC

	// While the folder waits to be brought back, what it is brought back with stays.
	let := heldUp(t)
	if msg := a.StartRestoreSource(films, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	var ids []string
	for _, s := range rest.Snaps[1:] {
		ids = append(ids, s.ID)
	}
	if msg := a.StartDeleteStored(rest.Key, ids, "", true); !strings.Contains(msg, "is being restored") {
		t.Errorf("deleting what was archived later: %q", msg)
	}
	let()
	idle(t, runner)
	sized(t, "of the archive", whole, 100)
	sized(t, "of the archive", cut, 700)
	sized(t, "what is lost", lost, -1)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "damaged") {
		t.Errorf("nobody is told that some of it is lost: %q", s.Message)
	}
}

// Of a backup with one folder that can't be read, everything else is known.
func TestALostFolderIsPassedOver(t *testing.T) {
	a, work, _, snaps := withoutAList(t)
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	repo, root := opened(t, a, "Here"), restic.SnapshotPath(work)
	for _, x := range []struct {
		items []string
		want  []string
	}{
		{[]string{root}, []string{"Work", "Work.txt", "deep", "later.txt"}},
		{[]string{root + "/later.txt", root + "/deep"}, []string{"deep", "later.txt"}},
		{[]string{root + "/none", root + "/deep/scan.bin"}, nil},
	} {
		var names []string
		if err := withoutLost(t.Context(), repo, snaps[1].ID, x.items, func(e restic.Entry) { names = append(names, e.Name) }); err != nil {
			t.Errorf("%q: %v", x.items, err)
		}
		if slices.Sort(names); !slices.Equal(names, x.want) {
			t.Errorf("%q: %q, want %q", x.items, names, x.want)
		}
	}
	gone, stop := context.WithCancel(t.Context())
	stop()
	if err := withoutLost(gone, repo, snaps[1].ID, []string{root}, func(restic.Entry) {}); err == nil {
		t.Error("cut off, it counts as having been read")
	}
}

// With more than one of them, the last has its way. What is here by then is handled as for any
// folder that is brought back.
func TestTheLastOfSeveralComesBack(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	films, dir := configIDFor(t, a, "Films"), filepath.Join(home, "Films")
	cut := putFile(t, dir, "cut.mkv", 100)
	moveAway(t, a, films)

	for i, size := range []int{200, 300} {
		putFile(t, dir, "cut.mkv", size)
		if i == 1 { // it goes by when it was archived, whatever a file says of itself
			long := time.Now().AddDate(-1, 0, 0)
			if err := os.Chtimes(cut, long, long); err != nil {
				t.Fatal(err)
			}
		}
		putFile(t, dir, []string{"one.srt", "two.srt"}[i], 10+i)
		if s := putAway(t, a, films); s.Failed {
			t.Fatal(s.Message)
		}
		time.Sleep(time.Second) // a backup's time is what tells which is later
	}
	listNow(t)
	// Together they are shown as one, and the film that is in both counts as often as it is stored.
	if g := files.group(restKey("Here", films)); g == nil || len(g.Snaps) != 3 || !g.Snaps[0].merged() || g.Snaps[0].Files != 4 {
		t.Errorf("Files shows %+v", g)
	}

	newer := putFile(t, dir, "one.srt", 77)
	ahead := time.Now().Add(time.Hour)
	if err := os.Chtimes(newer, ahead, ahead); err != nil {
		t.Fatal(err)
	}
	broughtBack(t, a, films, cut)
	sized(t, "back", cut, 300)
	sized(t, "changed here since", newer, 77)
	sized(t, "back", filepath.Join(dir, "two.srt"), 11)
	sized(t, "back", filepath.Join(dir, "Films.txt"), 100)
	if in, err := os.ReadDir(dir); err != nil || len(in) != 4 {
		t.Errorf("the ones from before that came as well: %v, %v", in, err)
	}
}
