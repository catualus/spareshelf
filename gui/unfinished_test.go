package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// cutOff has a restore from the NAS begin, and stops it when the first two films have come and
// the third has not. After that the NAS has the third one only, so that nothing but going on
// from what has come can bring back all of them. It returns how it ended.
func (s *shelf) cutOff(t *testing.T, begin func() string) JobState {
	t.Helper()
	t.Setenv("RESTIC_PROGRESS_FPS", "60")               // or it is through with the two before it says so
	unlock := lockAlone(t, s.pack["NAS"]["film 3.bin"]) // which restic tries to read again and again
	if msg := begin(); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "the first two films to have come", func() bool {
		half := halfRestores()
		if len(half) == 0 || len(half[len(half)-1].Folders) == 0 {
			return false
		}
		come := 0
		_ = filepath.WalkDir(half[len(half)-1].Folders[0], func(p string, d os.DirEntry, err error) error {
			if err == nil && (d.Name() == "film 1.bin" || d.Name() == "film 2.bin") {
				if b, err := os.ReadFile(p); err == nil && bytes.Equal(b, s.made[d.Name()]) {
					come++
				}
			}
			return nil
		})
		return come == 2 && runner.snapshot().BytesDone >= 6<<20
	})
	if half := onHome(t); len(half) != 0 {
		t.Errorf("while it is on, Home says that it was cut off: %+v", half)
	}
	if msg := s.a.CancelJob(runner.snapshot().TargetID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	unlock()
	for _, film := range []string{"film 1.bin", "film 2.bin"} {
		is := s.pack["NAS"][film]
		aside := filepath.Join(t.TempDir(), "aside")
		if err := os.Rename(is, aside); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Rename(aside, is) })
	}
	return runner.snapshot()
}

func onHome(t *testing.T) []HalfRestore {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cutOffRestores(cfg)
}

func onlyHalf(t *testing.T) HalfRestore {
	t.Helper()
	half := onHome(t)
	if len(half) != 1 {
		t.Fatalf("Home has %d restores that were cut off: %+v", len(half), half)
	}
	return half[0]
}

func TestARestoreGoesOnFromHome(t *testing.T) {
	for _, c := range []struct {
		what  string
		begin func(s *shelf, dest string) string
		into  func(s *shelf, dest string) string
		check func(t *testing.T, s *shelf, dest string, half HalfRestore)
	}{
		{"an archived folder", func(s *shelf, _ string) string {
			return s.a.StartRestoreSource(s.id, "NAS", "newer", 0)
		}, func(s *shelf, _ string) string { return s.dir }, func(t *testing.T, s *shelf, _ string, half HalfRestore) {
			if half.Name != "Films" || half.Dest != "" || half.Folder != "" {
				t.Errorf("Home has %+v", half)
			}
		}},
		{"files into a folder", func(s *shelf, dest string) string {
			return s.a.filesRestore(sourceKey("NAS", s.id), "", []string{""}, dest, restore.Skip, time.Time{})
		}, func(_ *shelf, dest string) string { return filepath.Join(dest, "Films") }, func(t *testing.T, _ *shelf, dest string, half HalfRestore) {
			if half.Dest != dest || half.Folder != "" {
				t.Errorf("Home has %+v", half)
			}
		}},
		{"a whole backup", func(s *shelf, dest string) string {
			cfg, err := s.a.cfg()
			if err != nil {
				return err.Error()
			}
			repo, err := openRepo(cfg, "NAS")
			if err != nil {
				return err.Error()
			}
			snaps, err := repo.Snapshots(context.Background())
			if err != nil {
				return err.Error()
			}
			i := slices.IndexFunc(snaps, func(x restic.Snapshot) bool { return x.ID == s.to[0].Snapshot })
			return s.a.restoreInto(cfg, repo, "NAS", &snaps[i], dest, "")
		}, func(s *shelf, dest string) string {
			return filepath.Join(dest, filepath.FromSlash(restic.SnapshotPath(s.dir)))
		}, func(t *testing.T, _ *shelf, dest string, half HalfRestore) {
			if half.Dest != dest || !strings.HasPrefix(half.Folder, dest) {
				t.Errorf("Home has %+v", half)
			}
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			s := shelved(t)
			s.away(t, s.to...)
			dest := t.TempDir()
			end := s.cutOff(t, func() string { return c.begin(s, dest) })
			if !end.Cancelled || !strings.Contains(end.Message, "“Go on” on Home fetches the rest") {
				t.Errorf("it ends with %q", end.Message)
			}
			half := onlyHalf(t)
			if half.Bytes < 6<<20 || half.Total < half.Bytes || half.Why != "" || half.Until.Sub(half.Ended) != restore.Kept {
				t.Errorf("Home has %+v", half)
			}
			c.check(t, s, dest, half)
			folder := halfRestores()[0].Folders[0]

			if msg := s.a.GoOnRestoring(half.ID); msg != "" {
				t.Fatal(msg)
			}
			idle(t, runner)
			if end := runner.snapshot(); end.Failed || end.Cancelled {
				t.Errorf("going on ends with %q", end.Message)
			}
			if here := s.here(t, c.into(s, dest)); here != all3 {
				t.Errorf("there is %q", here)
			}
			if half := halfRestores(); len(half) != 0 {
				t.Errorf("it is still said to be cut off: %+v", half)
			}
			if fileThere(folder) {
				t.Errorf("%s is still there", folder)
			}
			if msg := s.a.GoOnRestoring(half.ID); !strings.Contains(msg, "restore it anew") {
				t.Errorf("going on once more says %q", msg)
			}
		})
	}
}

// What had come is of use to a restore of the same that somebody asks for in the ordinary way as
// well, and then Home has nothing more to say about it.
func TestTheSameRestoreAskedForAnew(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	begin := func() string { return s.a.StartRestoreSource(s.id, "NAS", "newer", 0) }
	s.cutOff(t, begin)
	if msg := begin(); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if here := s.here(t, s.dir); here != all3 || s.archived(t) || len(halfRestores()) != 0 {
		t.Errorf("there is %q, archived: %v, and Home has %+v", here, s.archived(t), halfRestores())
	}
}

func TestDroppingWhatCameOfARestore(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	s.cutOff(t, func() string { return s.a.StartRestoreSource(s.id, "NAS", "newer", 0) })
	folder := halfRestores()[0].Folders[0]
	if !fileThere(folder) {
		t.Fatalf("%s is not there", folder)
	}
	if msg := s.a.DropRestore(onlyHalf(t).ID); msg != "" {
		t.Error(msg)
	}
	if fileThere(folder) || len(halfRestores()) != 0 {
		t.Errorf("%s is there: %v, and Home has %+v", folder, fileThere(folder), halfRestores())
	}
	if !s.archived(t) {
		t.Error("the folder is no longer archived")
	}
}

// The PC loses its power, or somebody ends Spareshelf in the Task Manager: nobody has said then
// that the restore is over.
func TestARestoreThatEndedWithoutAWord(t *testing.T) {
	gone := exec.Command("cmd", "/c", "exit")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	s := shelved(t)
	s.away(t, s.to...)
	s.cutOff(t, func() string { return s.a.StartRestoreSource(s.id, "NAS", "newer", 0) })
	folder := halfRestores()[0].Folders[0]
	died := func(folders ...string) {
		t.Helper()
		changeHalves(func(all []halfRestore) []halfRestore {
			all[0].Ended, all[0].Why, all[0].PID, all[0].Folders = time.Time{}, "", gone.Process.Pid, folders
			return all
		})
	}
	now := time.Now()

	died(folder)
	if half := onHome(t); len(half) != 0 {
		t.Errorf("before anybody has looked, Home has %+v", half)
	}
	tidyHalves(now)
	if half := onlyHalf(t); half.Why == "" || !half.Ended.Equal(now) {
		t.Errorf("Home has %+v", half)
	}
	tidyHalves(now.Add(restore.Kept - time.Hour))
	if len(halfRestores()) != 1 || !fileThere(folder) {
		t.Errorf("before the week is over, %s is there: %v", folder, fileThere(folder))
	}

	// One on a drive that is not there now may be there yet.
	died(`Q:\.filesync-restore-desk-1-1`)
	if _, err := os.Stat(`Q:\`); err == nil {
		t.Skip("there is a drive Q here")
	}
	tidyHalves(now)
	tidyHalves(now.Add(restore.Kept + time.Hour))
	if len(halfRestores()) != 1 {
		t.Error("what is on a drive that isn't plugged in is forgotten")
	}
	was := halfRestores()
	if msg := s.a.DropRestore(was[0].ID); !strings.Contains(msg, "can't be reached right now, so it stays there") || len(halfRestores()) != 0 {
		t.Errorf("deleting that says %q, and Home has %+v", msg, halfRestores())
	}
	changeHalves(func([]halfRestore) []halfRestore { return was })
	if tidyHalves(now.Add(restore.Kept + awayFor + time.Hour)); len(halfRestores()) != 0 {
		t.Error("what is on a drive that never comes back is on Home for good")
	}
	changeHalves(func([]halfRestore) []halfRestore { return was })

	died(folder)
	tidyHalves(now)
	tidyHalves(now.Add(restore.Kept + time.Hour))
	if len(halfRestores()) != 0 || fileThere(folder) {
		t.Errorf("after the week, %s is there: %v, and Home has %+v", folder, fileThere(folder), halfRestores())
	}
}

// Going on ends as soon as it has begun where the storage can't be opened. What there is to go on
// from is what it was before, and Home still says so.
func TestGoingOnWithoutTheStorage(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to[0]) // the NAS alone, or the other one would have it
	s.cutOff(t, func() string { return s.a.StartRestoreSource(s.id, "NAS", "newer", 0) })
	was, folder := onlyHalf(t), halfRestores()[0].Folders[0]
	if err := os.Rename(s.in["NAS"], s.in["NAS"]+" is away"); err != nil {
		t.Fatal(err)
	}
	if msg := s.a.GoOnRestoring(was.ID); msg == "" {
		idle(t, runner)
		if end := runner.snapshot(); !end.Failed {
			t.Errorf("it ends with %q", end.Message)
		}
	}
	if is := onlyHalf(t); is.Bytes < was.Bytes || !is.Kept || !fileThere(folder) {
		t.Errorf("Home had %+v, and has %+v now; the folder is there: %v", was, is, fileThere(folder))
	}
}

// Another storage was at it when it was cut off, since the first had lost something. That one is
// asked first when it goes on.
func TestGoingOnBeginsWithTheLastStorage(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	if msg := s.a.restoreArchived(askedArchive{Source: s.id, Repo: "NAS", Last: "Box", Conflict: restore.Newer, Asked: time.Now()}, ""); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if runs, _ := s.since(t); !slices.Equal(runs, []string{"Box success 3"}) {
		t.Errorf("the history has %q", runs)
	}
	// The archive in the NAS was damaged, and somebody has deleted it since.
	s.away(t, s.to[1])
	if msg := s.a.restoreArchived(askedArchive{Source: s.id, Repo: "NAS", Last: "Box", Conflict: restore.Newer, Asked: time.Now()}, ""); msg != "" {
		t.Error(msg)
	}
	idle(t, runner)
	s.away(t, s.to[1])
	if msg := s.a.restoreArchived(askedArchive{Source: s.id, Repo: "NAS", Conflict: restore.Newer, Asked: time.Now()}, ""); !strings.Contains(msg, "was not archived to “NAS”") {
		t.Errorf("asked of the NAS alone, it says %q", msg)
	}
}

// Somebody has brought the folder back some other way meanwhile. Going on said that it was not
// archived, and nothing else.
func TestWhatCameOfAFolderThatIsBack(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	s.cutOff(t, func() string { return s.a.StartRestoreSource(s.id, "NAS", "newer", 0) })
	if half := onlyHalf(t); half.Settled != "" {
		t.Errorf("while it is archived, Home has %+v", half)
	}
	s.away(t)
	half := onlyHalf(t)
	if half.Settled != "The folder is no longer archived." {
		t.Errorf("Home has %+v", half)
	}
	if msg := s.a.DropRestore(half.ID); msg != "" || len(onHome(t)) != 0 {
		t.Errorf("deleting it says %q, and Home has %+v", msg, onHome(t))
	}
}

// night archives a new recording from the folder to the NAS, and returns the file in there that
// has it.
func (s *shelf) night(t *testing.T, rel string) (pack string) {
	t.Helper()
	repo, err := openRepo(settings(t, s.a), "NAS")
	if err != nil {
		t.Fatal(err)
	}
	was := films(s.in["NAS"])
	p := putNoise(t, s.dir, rel, 300<<10)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	sel, err := archive.SelectAged([]string{s.dir}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.RunFiles(t.Context(), []archive.Storage{{Repo: repo}}, sel,
		archive.Options{Tags: []string{restic.ArchiveTag, "aged=" + s.id}}, func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
	now := slices.DeleteFunc(films(s.in["NAS"]), func(p string) bool { return slices.Contains(was, p) })
	if len(now) != 1 {
		t.Fatalf("the storage got %q with %s", now, rel)
	}
	return now[0]
}

// Two of three nights were through, and somebody deletes the folder that both had come into. The
// second had not made it, so it counted as there still, and its recordings were never missed.
func TestAFolderOfSeveralBackupsIsMissed(t *testing.T) {
	s := shelved(t)
	first := s.night(t, `Game\first.mp4`)
	for _, rel := range []string{`Game\second.mp4`, `Game\third.mp4`} {
		time.Sleep(1100 * time.Millisecond) // so that it is clear which one is the later
		s.night(t, rel)
	}
	indexNow(t)
	dest := t.TempDir()
	unlock := lockAlone(t, first)
	if msg := s.a.filesRestore("NAS/aged:"+s.id, "", []string{"Game"}, dest, restore.Skip, time.Now()); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "two of them to be through", func() bool {
		all := halfRestores()
		return len(all) == 1 && all[0].through() == 2
	})
	if msg := s.a.CancelJob(runner.snapshot().TargetID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	unlock()
	if err := os.RemoveAll(filepath.Join(dest, "Game")); err != nil {
		t.Fatal(err)
	}
	if msg := s.a.GoOnRestoring(onlyHalf(t).ID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	for _, name := range []string{"first.mp4", "second.mp4", "third.mp4"} {
		if !fileThere(filepath.Join(dest, "Game", name)) {
			t.Errorf("%s is not there, and it ends with %q", name, runner.snapshot().Message)
		}
	}
}

// One more night was archived since a restore of all of them was cut off. It was to come first,
// went on in what there was of the one before, and deleted that.
func TestWhatHasComeOfGoesFirst(t *testing.T) {
	freshPC(t)
	dir := filepath.Join(t.TempDir(), ".filesync-restore-abc-1-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "filesync-restore.json"), []byte(`{"items":["/C/Game"],"snapshot":"bbbbbbbb"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	parts := []restorePart{}
	for _, id := range []string{"cccccccc", "bbbbbbbb", "aaaaaaaa"} {
		parts = append(parts, restorePart{snap: groupSnap{ID: id}})
	}
	for _, c := range []struct {
		what        string
		ended       time.Time
		dest, after string
		want        string
	}{
		{"it goes on with that", time.Now(), `D:\Elsewhere`, "half", "bca"},
		{"it is asked for anew", time.Now(), `D:\Out`, "", "bca"},
		{"another one", time.Now(), `D:\Elsewhere`, "", "cba"},
		{"one that is still at it", time.Time{}, `D:\Out`, "", "cba"},
	} {
		changeHalves(func([]halfRestore) []halfRestore {
			return []halfRestore{{ID: "half", Ended: c.ended, Folders: []string{dir}, Files: &askedFiles{Dest: `D:\Out`}}}
		})
		got := ""
		for _, p := range halfwayFirst(parts, c.after, c.dest) {
			got += p.snap.ID[:1]
		}
		if got != c.want {
			t.Errorf("%s: the order is %s, want %s", c.what, got, c.want)
		}
	}
	changeHalves(func([]halfRestore) []halfRestore { return nil })
}

// Recordings that were archived night by night come back from as many backups. One that was
// through when it was cut off is not fetched once more, nor put there twice.
func TestSeveralBackupsGoOnFromHome(t *testing.T) {
	s := shelved(t)
	night := func(rel string) string { return s.night(t, rel) }
	first := night(`Game\first.mp4`)
	time.Sleep(1100 * time.Millisecond) // so that it is clear which one is the later
	second := night(`Game\second.mp4`)
	indexNow(t)
	key := "NAS/aged:" + s.id
	if g := files.group(key); g == nil || !g.latest().merged() || len(g.latest().Parts) != 2 {
		t.Fatalf("they are %+v", g)
	}

	dest := t.TempDir()
	there := func(rel string) bool { return fileThere(filepath.Join(dest, "Game", rel)) }
	unlock := lockAlone(t, first)
	if msg := s.a.filesRestore(key, "", []string{"Game"}, dest, restore.Skip, time.Now()); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "the first of them to be through", func() bool {
		all := halfRestores()
		return there("second.mp4") && len(all) == 1 && all[0].through() == 1
	})
	if msg := s.a.CancelJob(runner.snapshot().TargetID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	unlock()
	half := onlyHalf(t)
	if end := runner.snapshot(); !end.Cancelled || !strings.Contains(end.Message, "“Go on” on Home fetches the rest") || half.Total != 0 {
		t.Errorf("it ends with %q, and Home has %+v", end.Message, half)
	}
	if tidyHalves(time.Now()); len(onHome(t)) != 1 {
		t.Error("tidying up has forgotten it")
	}

	// There is one more by the time that it goes on, and all of them as one go by another ID.
	night(`Game\third.mp4`)
	indexNow(t)
	aside := filepath.Join(t.TempDir(), "aside")
	if err := os.Rename(second, aside); err != nil { // so that it can't be fetched again
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(aside, second) })
	if msg := s.a.GoOnRestoring(half.ID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if end := runner.snapshot(); end.Failed {
		t.Errorf("going on ends with %q", end.Message)
	}
	all, _ := os.ReadDir(dest)
	if !there("first.mp4") || !there("second.mp4") || !there("third.mp4") || len(all) != 1 || len(halfRestores()) != 0 {
		t.Errorf("there is %v, with the first: %v, the second: %v, the third: %v, and Home has %+v",
			all, there("first.mp4"), there("second.mp4"), there("third.mp4"), halfRestores())
	}
}

// How notes of restores follow on each other, without any restore.
func TestOneNoteInThePlaceOfAnother(t *testing.T) {
	freshPC(t)
	dir := t.TempDir()
	folder := func(name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := folder("a"), folder("b")
	gone := filepath.Join(dir, "gone")
	now := time.Now()
	half := func(id, job string, folders ...string) halfRestore {
		return halfRestore{ID: id, JobID: job, Ended: now, Folders: folders, Bytes: 100, Total: 200, Files: &askedFiles{Dest: dir}}
	}
	has := func() (ids []string) {
		for _, h := range halfRestores() {
			ids = append(ids, h.ID)
		}
		return ids
	}
	with := func(notes ...halfRestore) {
		changeHalves(func([]halfRestore) []halfRestore { return notes })
	}
	cut := errors.New("cut off")

	// One that has taken over the folder of another is all there is to say, and never less than
	// was known already.
	with(half("smaller", "one", a), half("other", "two", b))
	u := beginRestore(halfRestore{Name: "all of it", JobID: "three", Files: &askedFiles{Dest: dir}})
	u.fetching(a)
	if home := onHome(t); len(home) != 1 || home[0].ID != "other" {
		t.Errorf("while its folder is in use, Home has %+v", home)
	}
	if say := u.over(&restore.Result{Left: a, LeftBytes: 7}, cut); !strings.Contains(say, "The 100 B that had come") {
		t.Errorf("it says %q", say)
	}
	if ids := has(); !slices.Equal(ids, []string{"other", u.half.ID}) {
		t.Errorf("there is %q", ids)
	}

	// One that has not come to anything leaves the other as it was.
	with(half("smaller", "one", a))
	u = beginRestore(halfRestore{JobID: "three", Files: &askedFiles{Dest: dir}})
	u.fetching(a)
	if say := u.over(&restore.Result{Left: a, LeftBytes: 100, LeftBefore: true}, cut); say != "" || !slices.Equal(has(), []string{"smaller"}) {
		t.Errorf("it says %q, and there is %q", say, has())
	}

	// What is through is there, also with nothing to go on from. The folder that was not got to
	// this time is not forgotten.
	was := half("before", "one", a)
	was.Files.Through = []throughBackup{{Snapshot: "aa"}}
	with(was)
	u = beginRestore(halfRestore{After: "before", JobID: "one", Files: &askedFiles{Dest: dir, Through: was.Files.Through}})
	u.through("bb", &restore.FilesResult{})
	u.over(&restore.Result{}, cut)
	if all := halfRestores(); len(all) != 1 || all[0].through() != 2 || !slices.Equal(all[0].Folders, []string{a}) {
		t.Errorf("there is %+v", all)
	}

	// Once all of it is there, whatever was left of the same goes, and of nothing else.
	with(half("the same", "one", gone), half("other", "two", b))
	u = beginRestore(halfRestore{JobID: "one", Files: &askedFiles{Dest: dir}})
	u.over(&restore.Result{}, nil)
	if ids := has(); !slices.Equal(ids, []string{"other"}) {
		t.Errorf("there is %q", ids)
	}

	// All of a backup is there, but something had a file open, so it could not be moved out of
	// the folder that the first restore had begun. That was deleted for having been begun there.
	whole := folder("Unfinished restore of backup abcdef12")
	putFile(t, whole, "C/film.bin", 5)
	with(half("the first", "one", whole))
	u = beginRestore(halfRestore{After: "the first", JobID: "one", Files: &askedFiles{Dest: dir}})
	u.fetching(whole)
	if u.over(&restore.Result{Target: whole}, nil); len(has()) != 0 || !fileThere(filepath.Join(whole, "C", "film.bin")) {
		t.Errorf("there is %q, and what was restored: %v", has(), fileThere(filepath.Join(whole, "C", "film.bin")))
	}

	// It ended well as far as it could, but one of two drives is not plugged in.
	came := folder(".filesync-restore-abc-1-7")
	putFile(t, came, "D/film.bin", 5)
	with(half("the first", "one", came))
	u = beginRestore(halfRestore{After: "the first", JobID: "one", Files: &askedFiles{}})
	u.over(&restore.Result{Unreached: true, Lost: []restore.Lost{{Path: "/D/film.bin", Why: `D:\ is not there right now`}}}, nil)
	if ids := has(); !slices.Equal(ids, []string{"the first"}) || !fileThere(filepath.Join(came, "D", "film.bin")) {
		t.Errorf("there is %q, and what had come: %v", ids, fileThere(filepath.Join(came, "D", "film.bin")))
	}
	// Or one of two backups turned out to be damaged, and what had come of it is kept for another.
	u = beginRestore(halfRestore{After: "the first", JobID: "one", Files: &askedFiles{}})
	u.fetching(a)
	say := u.over(&restore.Result{Left: a, LeftBytes: 100, Lost: []restore.Lost{{Path: "/C/film.bin", Unsound: true, Why: "a pack is gone"}}}, nil)
	if all := halfRestores(); !strings.Contains(say, "“Go on” on Home") || len(all) != 1 || all[0].ID != u.half.ID ||
		all[0].Why != "What is stored of film.bin is damaged: a pack is gone" {
		t.Errorf("it says %q, and there is %+v", say, all)
	}
	with()
}

// Two notes have the same folder while one restore goes on with what another left, and
// afterwards if the power fails. What was fetched is only deleted for the last of them.
func TestTwoNotesOfOneFolder(t *testing.T) {
	freshPC(t)
	gone := exec.Command("cmd", "/c", "exit")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	dir := filepath.Join(t.TempDir(), ".filesync-restore-abc-1-1")
	film := putFile(t, dir, "C/film.bin", 5)
	put := func(notes ...halfRestore) { changeHalves(func([]halfRestore) []halfRestore { return notes }) }
	old := halfRestore{ID: "old", JobID: "one", Ended: now.Add(-restore.Kept - time.Hour), Folders: []string{dir}, Files: &askedFiles{}}
	on := halfRestore{ID: "on", After: "old", JobID: "one", PID: gone.Process.Pid, Began: now.Add(-48 * time.Hour), Folders: []string{dir}, Files: &askedFiles{}}

	put(old, on)
	if tidyHalves(now); !fileThere(film) || len(halfRestores()) != 1 || halfRestores()[0].ID != "on" {
		t.Errorf("after a power cut what came is there: %v, and the notes are %+v", fileThere(film), halfRestores())
	}
	// After a restart this Spareshelf can have the ID that the last one had.
	on.PID = os.Getpid()
	put(on)
	if tidyHalves(now); len(onHome(t)) != 1 {
		t.Errorf("the notes are %+v", halfRestores())
	}

	// One that is through with some of its backups stays, but without what another has gone on with.
	some := old
	some.Ended, some.Bytes, some.Files = now, 5, &askedFiles{Through: []throughBackup{{Snapshot: "aa"}}}
	more := halfRestore{ID: "more", JobID: "two", Ended: now, Folders: []string{dir}, Files: &askedFiles{}}
	put(some, more)
	if err := some.drop(); err != nil || !fileThere(film) || len(halfRestores()) != 1 {
		t.Errorf("%v; what came is there: %v, and the notes are %+v", err, fileThere(film), halfRestores())
	}
	put(some, more)
	superseded("more")
	if all := halfRestores(); len(all) != 2 || len(all[0].Folders) != 0 || all[0].Bytes != 0 || len(all[1].Folders) != 1 {
		t.Errorf("the notes are %+v", all)
	}
	if err := more.drop(); err != nil || fileThere(film) {
		t.Errorf("%v; after the last of them what came is there: %v", err, fileThere(film))
	}
	put()
}

// The recordings of two nights go back to where they were, and it is cut off in the second. What
// was there of the first by then counted as there for good, whatever became of it.
func TestWhatWasPutBackIsLookedForAgain(t *testing.T) {
	r := recordings(t, []string{"NAS"}, "a.mp4", "b.mp4", "c.mp4")
	unlock := lockAlone(t, r.in["b.mp4"])
	r.begin(t, "", restore.Skip)
	waitUntil(t, "the first of them to be through", func() bool {
		all := halfRestores()
		return len(all) == 1 && all[0].through() > 0
	})
	if msg := r.a.CancelJob(runner.snapshot().TargetID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	unlock()
	back, err := os.ReadDir(r.dir)
	if err != nil || len(back) == 0 {
		t.Fatalf("nothing is back: %v", err)
	}
	for _, e := range back {
		if err := os.Remove(filepath.Join(r.dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	id := onlyHalf(t).ID

	// It may have to wait, and is no longer on Home then. Nobody deletes what it is to go on with.
	wait := make(chan struct{})
	goOn := sync.OnceFunc(func() { close(wait) })
	defer goOn()
	if msg := runner.enqueue("restore", "Something else", "else", func(ctx context.Context) {
		<-wait
		runner.finish(ctx, false, "done")
	}); msg != "" {
		t.Fatal(msg)
	}
	changeHalf(id, func(h *halfRestore) { h.JobID = "by last night's name" })
	if msg := r.a.GoOnRestoring(id); msg != "" {
		t.Fatal(msg)
	}
	if home, msg := onHome(t), r.a.DropRestore(id); len(home) != 0 || !strings.Contains(msg, "being restored right now") {
		t.Errorf("while it waits, Home has %+v, and deleting what came says %q", home, msg)
	}
	goOn()
	idle(t, runner)
	if end := runner.snapshot(); end.Failed || len(halfRestores()) != 0 {
		t.Errorf("it ends with %q, and Home has %+v", end.Message, halfRestores())
	}
	r.check(t, r.dir, "a.mp4", "b.mp4", "c.mp4")
}

// A folder with something on two drives is not back while one of them is not plugged in. It
// counted as that, and was backed up without what was still in the archive.
func TestAFolderIsNotBackWithoutOneOfItsDrives(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	src, _ := settings(t, s.a).Source(s.id)
	if msg := runner.enqueue("restore", "Films", s.id, func(ctx context.Context) {
		half := beginRestore(halfRestore{Name: "Films", Repo: "NAS", JobID: s.id, Archive: &askedArchive{Source: s.id}})
		b := &bringing{a: s.a, src: src, first: ArchiveCopyView{Repo: "NAS"}, half: half, some: true, asked: []brought{{repo: "NAS", files: 1}}}
		b.all.Same, b.all.Unreached = 1, true
		b.all.Lost = []restore.Lost{{Path: "/D/Films", Why: `D:\ is not there right now, so nothing was restored to it`}}
		b.finish(ctx)
	}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if end := runner.snapshot(); !end.Failed || !strings.Contains(end.Message, "stays archived") || !s.archived(t) {
		t.Errorf("it ends with %q, and is archived: %v", end.Message, s.archived(t))
	}
}

// Nothing had come yet, or somebody has deleted it since.
func TestNothingToGoOnFrom(t *testing.T) {
	freshPC(t)
	dir := t.TempDir()
	empty := filepath.Join(dir, ".filesync-restore-desk-1-1")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	changeHalves(func([]halfRestore) []halfRestore {
		return []halfRestore{
			{ID: "nothing came", PID: 4, Began: now.Add(-1000 * time.Hour), Folders: []string{empty}, Archive: &askedArchive{}},
			{ID: "deleted", Ended: now, Folders: []string{filepath.Join(dir, "gone")}, Archive: &askedArchive{}},
		}
	})
	tidyHalves(now)
	for _, h := range halfRestores() {
		if h.ID == "deleted" {
			t.Errorf("Home still has %+v", h)
		}
	}
	changeHalves(func(all []halfRestore) []halfRestore {
		for i := range all {
			all[i].PID = -1
		}
		return all
	})
	tidyHalves(now)
	if all := halfRestores(); len(all) != 0 || fileThere(empty) {
		t.Errorf("there is %+v, and the empty folder: %v", all, fileThere(empty))
	}
}

// A restore that was cut off without a word is in the history as that, and as nothing that was
// being sent, which cleaning up would wait for.
func TestARestoreIsNotedWhileItIsOn(t *testing.T) {
	s := shelved(t)
	s.away(t, s.to...)
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	unlock := lockAlone(t, s.pack["NAS"]["film 3.bin"])
	if msg := s.a.StartRestoreSource(s.id, "NAS", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	begun := log.Running
	waitUntil(t, "it to be written down", func() bool {
		all, _ := os.ReadDir(begun)
		return len(all) == 1
	})
	unlock()
	idle(t, runner)
	if all, _ := os.ReadDir(begun); len(all) != 0 {
		t.Errorf("once it is over, there is still %v", all)
	}
	if runs, _ := s.since(t); !slices.Equal(runs, []string{"NAS success 3"}) {
		t.Errorf("the history has %q", runs)
	}
}
