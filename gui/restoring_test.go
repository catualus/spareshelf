package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// shelf is a folder with three films that two storages have, each film in a file of its own
// there, so that one can go bad and the others not.
type shelf struct {
	a       *App
	id, dir string
	made    map[string][]byte            // what each film is made of, by its name
	in      map[string]string            // the folder that each storage is
	pack    map[string]map[string]string // the file there with a film's data, by storage and film
	to      []config.ArchivedTo
	runs    int // how many the history had when this was last asked
}

// films is every file in a storage that has a film's data in it, or a recording's.
func films(storage string) (all []string) {
	_ = filepath.WalkDir(filepath.Join(storage, "data"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil && info.Size() >= 200<<10 {
				all = append(all, p)
			}
		}
		return nil
	})
	return all
}

// goBad has a file in storage be something else than what was put there, and as large. What it
// returns puts that right.
func goBad(t *testing.T, p string) (mend func()) {
	t.Helper()
	sound, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	put := func(b []byte) {
		t.Helper()
		if err := errors.Join(os.Chmod(p, 0o600), os.WriteFile(p, b, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	bad := slices.Clone(sound)
	copy(bad[len(bad)/2:], "this is not what was stored")
	put(bad)
	return func() { t.Helper(); put(sound) }
}

func shelved(t *testing.T) *shelf {
	t.Helper()
	onAnotherDrive(t)
	a, home := freshPC(t, "Films")
	s := &shelf{a: a, id: configIDFor(t, a, "Films"), dir: filepath.Join(home, "Films"),
		made: map[string][]byte{}, in: map[string]string{}, pack: map[string]map[string]string{}}
	for _, name := range []string{"NAS", "Box"} {
		s.in[name], s.pack[name] = filepath.Join(t.TempDir(), "backups"), map[string]string{}
		given(t, a, name, s.in[name])
	}
	goTo(t, a, "NAS", "Box")
	if err := os.Remove(filepath.Join(s.dir, "Films.txt")); err != nil {
		t.Fatal(err)
	}
	for i, size := range []int{200 << 10, 6 << 20, 200 << 10} { // restic stores the second one in several parts
		film := fmt.Sprintf("film %d.bin", i+1)
		b, err := os.ReadFile(putNoise(t, s.dir, film, size))
		if err != nil {
			t.Fatal(err)
		}
		s.made[film] = b
		was := map[string][]string{"NAS": films(s.in["NAS"]), "Box": films(s.in["Box"])}
		backUp(t, a, "Films")
		for storage := range was {
			now := slices.DeleteFunc(films(s.in[storage]), func(p string) bool { return slices.Contains(was[storage], p) })
			if len(now) != 1 {
				t.Fatalf("%s got %q with %s", storage, now, film)
			}
			s.pack[storage][film] = now[0]
		}
	}
	moveAway(t, a, s.id)
	src, _ := settings(t, a).Source(s.id)
	for _, name := range src.ArchivedIn() {
		s.to = append(s.to, config.ArchivedTo{Repo: name, Snapshot: src.ArchiveIn(name)})
	}
	if len(s.to) != 2 {
		t.Fatalf("it was archived to %+v", s.to)
	}
	s.reads(t, false)
	listNow(t)
	s.since(t)
	return s
}

// reads has what comes back be compared with the backup, or not, which is quicker.
func (s *shelf) reads(t *testing.T, back bool) {
	t.Helper()
	if err := s.a.updateCfg(func(c *config.Config) error { c.Settings.VerifyRestores = back; return nil }); err != nil {
		t.Fatal(err)
	}
}

// away has the films be in storage only, as they were when they had just been archived, and
// both storages count as sound.
func (s *shelf) away(t *testing.T, to ...config.ArchivedTo) {
	t.Helper()
	if err := errors.Join(os.RemoveAll(s.dir), os.Mkdir(s.dir, 0o755),
		s.a.updateCfg(func(c *config.Config) error { return c.SetArchived(s.id, to...) })); err != nil {
		t.Fatal(err)
	}
	mended("NAS", "Box")
	s.since(t)
}

// spoil has storage lose films without anybody noticing. What it returns puts them right.
func (s *shelf) spoil(t *testing.T, storage string, films ...string) (mend func()) {
	t.Helper()
	var all []func()
	for _, film := range films {
		all = append(all, goBad(t, s.pack[storage][film]))
	}
	return func() {
		t.Helper()
		for _, mend := range all {
			mend()
		}
	}
}

// lose takes the backup away that a storage has of the archive, and what restic keeps of it
// here. What it returns puts it back.
func (s *shelf) lose(t *testing.T, storage string) (mend func()) {
	t.Helper()
	i := slices.IndexFunc(s.to, func(to config.ArchivedTo) bool { return to.Repo == storage })
	is, aside := filepath.Join(s.in[storage], "snapshots", s.to[i].Snapshot), filepath.Join(t.TempDir(), "aside")
	if err := errors.Join(os.Rename(is, aside), filepath.WalkDir(os.Getenv("LOCALAPPDATA"), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == s.to[i].Snapshot {
			return errors.Join(os.Chmod(p, 0o600), os.Remove(p))
		}
		return err
	})); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Rename(aside, is); err != nil {
			t.Fatal(err)
		}
	}
}

// here is which films are in a folder, each as it was, and whatever else is there.
func (s *shelf) here(t *testing.T, dir string) string {
	t.Helper()
	var all []string
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		name := strings.TrimSuffix(strings.TrimPrefix(e.Name(), "film "), ".bin")
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err != nil || !bytes.Equal(b, s.made[e.Name()]) {
			name += " (not as it was)"
		}
		all = append(all, name)
	}
	return strings.Join(all, " ")
}

// since is what the history has got since it was last asked, the oldest first: the storage,
// what came of it, and for a restore the files.
func (s *shelf) since(t *testing.T) (new []string, all []history.Run) {
	t.Helper()
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if all, err = log.Recent(0); err != nil {
		t.Fatal(err)
	}
	for _, r := range all[:len(all)-s.runs] {
		switch {
		case r.Action == history.ActionRestore:
			new = append(new, fmt.Sprintf("%s %s %d", r.Repo, r.Outcome, r.Files))
		case r.Action == history.ActionCheck && r.Damaged:
			new = append(new, r.Repo+" is damaged")
		default:
			new = append(new, fmt.Sprintf("%s %s %s", r.Repo, r.Action, r.Outcome))
		}
	}
	slices.Reverse(new)
	s.runs = len(all)
	return new, all
}

// back has the folder come back from a storage, or from the best with "", and is how it ends.
// Whatever meanwhile does comes between the question and the job.
func (s *shelf) back(t *testing.T, storage string, meanwhile ...func()) JobState {
	t.Helper()
	let := func() {}
	if len(meanwhile) > 0 {
		let = heldUp(t)
	}
	if msg := s.a.StartRestoreSource(s.id, storage, "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	for _, do := range meanwhile {
		do()
	}
	let()
	idle(t, runner)
	return runner.snapshot()
}

func (s *shelf) archived(t *testing.T) bool {
	t.Helper()
	src, _ := settings(t, s.a).Source(s.id)
	return src.Archived
}

// partOf is which part of the data a check would find a film's file in.
func (s *shelf) partOf(t *testing.T, storage, film string) int {
	t.Helper()
	first, err := strconv.ParseUint(filepath.Base(s.pack[storage][film])[:2], 16, 8)
	if err != nil {
		t.Fatal(err)
	}
	return int(first)%checkParts + 1
}

const all3 = "1 2 3"

// An archived folder is in storage and nowhere else, and that is where it turns out that one
// of its files is lost there. Nobody had noticed. The rest came back from the same storage or
// not at all, and the other one was not asked.
func TestWhatOneStorageHasLostComesFromTheOther(t *testing.T) {
	s := shelved(t)
	unplugged := func(name string) (do, undo func()) {
		var plugIn func()
		return func() { plugIn = unplug(t, s.a, name) }, func() { plugIn() }
	}
	nasOut, nasIn := unplugged("NAS")
	boxOut, boxIn := unplugged("Box")
	spoil := func(storage string, films ...string) (do, undo func()) {
		var mend func()
		return func() { mend = s.spoil(t, storage, films...) }, func() { mend() }
	}
	one, two, three := "film 1.bin", "film 2.bin", "film 3.bin"
	nas2, nas2Whole := spoil("NAS", two)
	nas, nasWhole := spoil("NAS", one, two, three)
	nas1, nas1Whole := spoil("NAS", one)
	nas12, nas12Whole := spoil("NAS", one, two)
	box2, box2Whole := spoil("Box", two)
	box, boxWhole := spoil("Box", one, two, three)
	lose := func(storage string) (do, undo func()) {
		var mend func()
		return func() { mend = s.lose(t, storage) }, func() { mend() }
	}
	nasForgets, nasRemembers := lose("NAS")
	boxForgets, boxRemembers := lose("Box")
	list := func() { t.Helper(); listNow(t) }
	var listed []config.Source
	sources := func(change func(c *config.Config)) func() {
		return func() {
			t.Helper()
			if err := s.a.updateCfg(func(c *config.Config) error { change(c); return nil }); err != nil {
				t.Fatal(err)
			}
		}
	}
	takeOff := sources(func(c *config.Config) { listed, c.Sources = c.Sources, nil })
	putOn := sources(func(c *config.Config) { c.Sources = listed })

	for _, c := range []struct {
		what         string
		before       []func() // it is asked for
		between      []func() // that and the job
		after        []func()
		only         bool   // archived to the first storage and no other
		older        bool   // the last backup from before that is what comes back
		says         string // in the end
		here         string // the films then
		stays        bool   // archived
		runs         []string
		wellInTheEnd bool
	}{
		{
			what: "all is well", says: "Films restored — 3 brought back", here: all3, wellInTheEnd: true,
			runs: []string{"NAS success 3"},
		}, {
			what: "the first storage has lost a film", before: []func(){nas2}, after: []func(){nas2Whole},
			says: "Films restored — 3 brought back. 1 file came from “Box”, because it is damaged in “NAS”.",
			here: all3, wellInTheEnd: true, runs: []string{"NAS partial 2", "NAS is damaged", "Box success 1"},
		}, {
			what: "the second has lost one that nobody asks it for", before: []func(){nas1, box2}, after: []func(){nas1Whole, box2Whole},
			says: "Films restored — 3 brought back. 1 file came from “Box”, because it is damaged in “NAS”.",
			here: all3, wellInTheEnd: true, runs: []string{"NAS partial 2", "NAS is damaged", "Box success 1"},
		}, {
			what: "both have lost the same one", before: []func(){nas2, box2}, after: []func(){nas2Whole, box2Whole},
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS” and “Box”",
			here: "1 3", runs: []string{"NAS partial 2", "NAS is damaged", "Box failed 0", "Box is damaged"},
		}, {
			what: "the first has lost all of it", before: []func(){nas}, after: []func(){nasWhole},
			says: "Films restored — 3 brought back. 3 files came from “Box”, because they are damaged in “NAS”.",
			here: all3, wellInTheEnd: true, runs: []string{"NAS failed 0", "NAS is damaged", "Box success 3"},
		}, {
			what: "both have", before: []func(){nas, box}, after: []func(){nasWhole, boxWhole},
			says:  "Films was not restored. What “NAS” has of it is damaged. What “Box” has of it is damaged.",
			stays: true, runs: []string{"NAS failed 0", "NAS is damaged", "Box failed 0", "Box is damaged"},
		}, {
			what: "the only one has", before: []func(){nas}, after: []func(){nasWhole}, only: true,
			says: "Films was not restored: what “NAS” has of it is damaged", stays: true, runs: []string{"NAS failed 0", "NAS is damaged"},
		}, {
			what: "the only one has lost a film", before: []func(){nas2}, after: []func(){nas2Whole}, only: true,
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS”",
			here: "1 3", runs: []string{"NAS partial 2", "NAS is damaged"},
		}, {
			what: "somebody deleted the archive, but not the backups", before: []func(){nasForgets, list}, after: []func(){nasRemembers, list},
			only: true, older: true, says: "Films restored — 3 brought back", here: all3, wellInTheEnd: true, runs: []string{"NAS success 3"},
		}, {
			what: "the first is taken away before its turn", between: []func(){nasOut}, after: []func(){nasIn},
			says: "Films restored — 3 brought back. It came from “Box”, because “NAS” did not give it back. Activity has the reason.",
			here: all3, wellInTheEnd: true, runs: []string{"NAS failed 0", "Box success 3"},
		}, {
			what: "so it is, and the other has lost a film", before: []func(){box2}, between: []func(){nasOut}, after: []func(){nasIn, box2Whole},
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “Box”. From “NAS” nothing came: " +
				"The drive BACKUP is not plugged in. Plug it in, and unlock it if it is encrypted. " +
				"Restore it once more later. Until then it stays archived.",
			here: "1 3", stays: true, runs: []string{"NAS failed 0", "Box partial 2", "Box is damaged"},
		}, {
			what: "the first does not have that backup any more", between: []func(){nasForgets}, after: []func(){nasRemembers},
			says: "Films restored — 3 brought back. It came from “Box”, because “NAS” did not give it back. Activity has the reason.",
			here: all3, wellInTheEnd: true, runs: []string{"NAS failed 0", "Box success 3"},
		}, {
			what: "nor does the second, and the first has lost a film", before: []func(){nas2, boxForgets}, after: []func(){nas2Whole, boxRemembers},
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS”. " +
				"From “Box” nothing came: That backup is no longer in storage.",
			here: "1 3", runs: []string{"NAS partial 2", "NAS is damaged", "Box failed 0"},
		}, {
			what: "the first does not, and the second has lost a film", before: []func(){box2}, between: []func(){nasForgets},
			after: []func(){nasRemembers, box2Whole},
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “Box”. " +
				"From “NAS” nothing came: That backup is no longer in storage.",
			here: "1 3", runs: []string{"NAS failed 0", "Box partial 2", "Box is damaged"},
		}, {
			// What an older one has of the film may be older as well.
			what: "the second is known to have nothing but older backups", before: []func(){nas2, boxForgets, list},
			after: []func(){nas2Whole, boxRemembers, list},
			says:  "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS”",
			here:  "1 3", runs: []string{"NAS partial 2", "NAS is damaged"},
		}, {
			what: "the first has lost two, and the second one of them", before: []func(){nas12, box2}, after: []func(){nas12Whole, box2Whole},
			says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS” and “Box”. " +
				"1 file came from “Box”, because it is damaged in “NAS”.",
			here: "1 3", runs: []string{"NAS partial 1", "NAS is damaged", "Box partial 1", "Box is damaged"},
		}, {
			what: "it is taken off the list meanwhile", between: []func(){takeOff}, after: []func(){putOn},
			says: "Films restored — 3 brought back", here: all3, stays: true, wellInTheEnd: true, runs: []string{"NAS success 3"},
		}, {
			what: "neither is there when it begins", between: []func(){nasOut, boxOut}, after: []func(){nasIn, boxIn},
			says: "The drive BACKUP is not plugged in. Plug it in, and unlock it if it is encrypted. " +
				"“Box” has it as well, but can't be opened right now: the drive BACKUP is not plugged in.",
			here: "", stays: true, runs: []string{"NAS failed 0"},
		},
	} {
		to := s.to
		if c.only {
			to = to[:1]
		}
		s.away(t, to...)
		for _, do := range c.before {
			do()
		}
		if c.older {
			c.says += ", from the backup of " + s.a.ArchiveCopy(s.id).When + ", the last one there from before it was archived"
		}
		end := s.back(t, "NAS", c.between...)
		runs, all := s.since(t)
		if len(c.between) > 0 {
			runs = slices.DeleteFunc(runs, func(r string) bool { return strings.HasPrefix(r, "Here ") }) // what held it up
		}
		for _, do := range c.after {
			do()
		}
		if end.Message != c.says || end.Failed == c.wellInTheEnd {
			t.Errorf("%s: it ends with\n%s\nfailed: %v, want\n%s", c.what, end.Message, end.Failed, c.says)
		}
		if got := s.here(t, s.dir); got != c.here {
			t.Errorf("%s: here now is %q, want %q", c.what, got, c.here)
		}
		if got := s.archived(t); got != c.stays {
			t.Errorf("%s: it is archived: %v", c.what, got)
		}
		if !slices.Equal(runs, c.runs) {
			t.Errorf("%s: the history has %q, want %q; the last of them %+v", c.what, runs, c.runs, all[0])
		}
	}

	// Whoever stops it does not want it from the other one either.
	s.away(t, s.to...)
	if msg := s.a.StartRestoreSource(s.id, "NAS", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	waitUntil(t, "it to have begun", func() bool { return runner.snapshot().Phase == "from “NAS”" })
	if msg := s.a.CancelJob(s.id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	runs, _ := s.since(t)
	if end := runner.snapshot(); end.Message != "Restore of Films cancelled." || !s.archived(t) || !slices.Equal(runs, []string{"NAS cancelled 0"}) {
		t.Errorf("stopped, it ends with %q, it is archived: %v, and the history has %q", end.Message, s.archived(t), runs)
	}
}

// Of three storages the second can't be opened, and the third is known to be damaged. That
// says nothing about the one film that the first has lost.
func TestAnArchiveThatThreeStoragesHave(t *testing.T) {
	s := shelved(t)
	attic, _ := settings(t, s.a).Repo("Box")
	attic.Name, attic.ID, attic.URL = "Attic", "", filepath.Join(t.TempDir(), "backups")
	if err := errors.Join(os.CopyFS(attic.URL, os.DirFS(s.in["Box"])),
		s.a.updateCfg(func(c *config.Config) error { c.Repos = append(c.Repos, attic); return nil })); err != nil {
		t.Fatal(err)
	}
	s.pack["Attic"] = map[string]string{}
	for film, p := range s.pack["Box"] {
		s.pack["Attic"][film] = strings.Replace(p, s.in["Box"], attic.URL, 1)
	}
	to := append(slices.Clone(s.to), config.ArchivedTo{Repo: "Attic", Snapshot: s.to[1].Snapshot})
	s.spoil(t, "NAS", "film 2.bin")
	unplug(t, s.a, "Box")

	for _, c := range []struct {
		what, says string
		before     func()
		failed     bool
		runs       []string
	}{
		{what: "the third has it", says: "Films restored — 3 brought back. 1 file came from “Attic”, because it is damaged in “NAS”.",
			before: func() {}, runs: []string{"NAS partial 2", "NAS is damaged", "Attic success 1"}},
		{what: "the third has lost it as well", says: "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS” and “Attic”. " +
			"“Box” has it as well, but can't be opened right now: the drive BACKUP is not plugged in. " +
			"Restore it once more when “Box” can be opened. Until then it stays archived.",
			before: func() { s.spoil(t, "Attic", "film 2.bin") }, failed: true,
			runs: []string{"NAS partial 2", "NAS is damaged", "Attic failed 0", "Attic is damaged"}},
	} {
		s.away(t, to...)
		spoiled("Attic")
		s.since(t)
		c.before()
		end := s.back(t, "NAS")
		if end.Message != c.says || end.Failed != c.failed || s.archived(t) != c.failed {
			t.Errorf("%s: it ends with\n%s\nfailed: %v, archived: %v, want\n%s", c.what, end.Message, end.Failed, s.archived(t), c.says)
		}
		if runs, _ := s.since(t); !slices.Equal(runs, c.runs) {
			t.Errorf("%s: the history has %q, want %q", c.what, runs, c.runs)
		}
	}
}

// What came of asking one storage decides whether the next is asked, and for what.
func TestWhatTheNextStorageIsAskedFor(t *testing.T) {
	const all = "/C/Films"
	damaged := func(name string) restore.Lost {
		return restore.Lost{Path: all + "/" + name, Unsound: true, Why: "ciphertext verification failed"}
	}
	notWritten := func(name string) restore.Lost {
		return restore.Lost{Path: all + "/" + name, Why: `open C:\Films\` + name + ": Access is denied."}
	}
	partly := func(files int64, lost ...restore.Lost) *restore.FilesResult {
		res := &restore.FilesResult{Result: restore.Result{Files: files, Lost: lost}}
		for _, l := range lost {
			if l.Unsound {
				res.Unsound = append(res.Unsound, l)
			}
		}
		return res
	}
	never := func(files int64, names ...string) *restore.FilesResult {
		res := partly(files)
		for _, name := range names {
			res.Absent = append(res.Absent, all+"/"+name)
		}
		return res
	}
	type came struct {
		res     *restore.FilesResult
		err     error
		stopped bool
	}
	noRoom := restore.GaveUp("C: is full, so this was given up. Make room there, or restore less at once.")
	inUse := restore.Refused(`replace C:\Films\a: The process cannot access the file because it is being used by another process.`)
	for what, c := range map[string]struct {
		of    []came
		next  string // what is still to come, by the end of its name
		lost  string // what is lost until then
		later bool   // the last one asked may have it another time
		ends  bool   // no other is asked
	}{
		"it had everything":                            {of: []came{{res: partly(3)}}},
		"it has lost one, and another was not written": {of: []came{{res: partly(1, damaged("a"), notWritten("b"))}}, next: "a", lost: "a b"},
		"the next one had that":                        {of: []came{{res: partly(1, damaged("a"), notWritten("b"))}, {res: partly(1)}}, lost: "b"},
		"nor could that be written": {of: []came{{res: partly(1, damaged("a"))},
			{res: partly(0, notWritten("a")), err: &restore.LostError{Lost: []restore.Lost{notWritten("a")}}}}, lost: "a"},
		"nor could that be put in place": {of: []came{{res: partly(1, damaged("a"))}, {res: partly(0, notWritten("a")), err: inUse}}, lost: "a"},
		"none could be put in place":     {of: []came{{res: partly(0, notWritten("a")), err: inUse}}, next: "Films", lost: "a", ends: true},
		"none, and one is damaged":       {of: []came{{res: partly(0, notWritten("a"), damaged("b")), err: inUse}}, next: "b", lost: "a b"},
		"it stopped answering":           {of: []came{{res: partly(0), err: stallError{after: 15 * time.Minute}}}, next: "Films", later: true},
		"the next one has lost it as well": {of: []came{{res: partly(1, damaged("a"))},
			{res: partly(0, damaged("a")), err: &restore.LostError{Lost: []restore.Lost{damaged("a")}}}}, next: "a", lost: "a"},
		"the next one never had it":          {of: []came{{res: partly(1, damaged("a"))}, {res: never(0, "a"), err: restore.Refused("a was not in the backup")}}, next: "a", lost: "a"},
		"the next one never had one of them": {of: []came{{res: partly(1, damaged("a"), damaged("b"))}, {res: never(1, "b")}}, next: "b", lost: "b"},
		"there is no room here":              {of: []came{{res: partly(0), err: noRoom}}, next: "Films", ends: true},
		"no room for the rest":               {of: []came{{res: partly(1, damaged("a"))}, {res: partly(0), err: noRoom}}, next: "a", lost: "a", ends: true},
		"it was gone in the middle":          {of: []came{{res: partly(0), err: restore.ErrGone}}, next: "Films", later: true},
		"it does not have the backup":        {of: []came{{res: partly(0), err: errors.New(`no matching ID found for prefix "abcdef12"`)}}, next: "Films"},
		"somebody stopped it":                {of: []came{{res: partly(0), err: errCancelled, stopped: true}}, next: "Films", ends: true},
		"somebody stopped it at the end":     {of: []came{{res: partly(3), stopped: true}}},
	} {
		b := &bringing{rest: []string{all}}
		for i, got := range c.of {
			b.take(fmt.Sprintf("storage %d", i+1), got.res, got.err, got.stopped)
		}
		var next, lost []string
		for _, p := range b.rest {
			next = append(next, p[strings.LastIndex(p, "/")+1:])
		}
		for _, l := range b.all.Lost {
			lost = append(lost, l.Name())
		}
		last := b.asked[len(b.asked)-1]
		if strings.Join(next, " ") != c.next || strings.Join(lost, " ") != c.lost || last.later != c.later || (b.err != nil) != c.ends {
			t.Errorf("%s: still to come is %q, lost %q, later %v, and it ends there: %v", what, next, lost, last.later, b.err)
		}
	}
}

// While a restore is on its way the window says what it is at, and counts what is lost. That
// a date could not be set, as always under C:\Users, is nothing of the kind.
func TestWhatIsSeenOfARestore(t *testing.T) {
	newProfile(t)
	var seen []string
	if msg := runner.enqueue("restore", "Films", "restore:Films", func(ctx context.Context) {
		phase, emit := follow(ctx)
		phase("from “NAS”")
		for _, ev := range []restic.Event{
			restic.Fetching{Again: true},
			restic.Status{FilesDone: 0, Files: 2},
			restic.Status{Percent: 0.1, FilesDone: 0, Files: 2, Writing: true},
			restic.ErrorEvent{Item: "a", Message: `failed to restore timestamp of "C:\\r\\C\\Users": Access is denied.`},
			restic.Status{Percent: 0.5, FilesDone: 1, Files: 2},
			restic.ErrorEvent{Item: "b", Message: "ciphertext verification failed"},
			restic.Status{Percent: 1, FilesDone: 2, Files: 2},
			restic.ReadingBack{},
			restic.Status{Percent: 0.5, FilesDone: 1, Files: 2, Writing: true},
			restic.Fetching{}, // for another drive, or from an older backup
			restic.Status{FilesDone: 0, Files: 5},
		} {
			emit(ev)
			s := runner.snapshot()
			seen = append(seen, fmt.Sprintf("%s, %d of %d, %d lost", s.Phase, s.FilesDone, s.Files, s.Errors))
			limit := stallAfter
			if s.Phase != "from “NAS”" {
				limit = quietStallAfter
			}
			if got := stallLimit(s); got != limit {
				t.Errorf("%s may stand still for %s", s.Phase, got)
			}
		}
		runner.finish(ctx, false, "")
	}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if want := []string{
		lookingHere + ", 0 of 0, 0 lost", lookingHere + ", 0 of 2, 0 lost", "from “NAS”, 0 of 2, 0 lost",
		"from “NAS”, 0 of 2, 0 lost", "from “NAS”, 1 of 2, 0 lost", "from “NAS”, 1 of 2, 0 lost",
		"from “NAS”, 2 of 2, 1 lost", comparing + ", 2 of 2, 1 lost", comparing + ", 1 of 2, 1 lost",
		"from “NAS”, 1 of 2, 1 lost", "from “NAS”, 0 of 5, 1 lost",
	}; !slices.Equal(seen, want) {
		t.Errorf("the window has %q, want %q", seen, want)
	}
}

// The sentence in Activity has the first few of what did not come back. Whoever opens it finds
// more of them, and all in the log, except that they do not drive everything else out of that.
func TestActivityNamesWhatDidNotComeBack(t *testing.T) {
	newProfile(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, c := range []struct {
		lost   int
		none   bool // of it came back
		says   string
		more   int
		ended  history.Outcome
		last   string
		logged string
	}{
		{lost: 3, says: "Not everything came back: 1, 2 and 3 are damaged in “NAS”.", ended: history.OutcomePartial},
		{lost: 4, says: "Not everything came back: 1, 2, 3 and 1 more are damaged in “NAS”.", more: 4, ended: history.OutcomePartial,
			last: `C:\Films\4 did not come back`, logged: `restore Films: C:\Films\4 did not come back`},
		{lost: 60, says: "Not everything came back: 1, 2, 3 and 57 more are damaged in “NAS”.", more: 21, ended: history.OutcomePartial,
			last: "and 40 more, in the log", logged: `restore Films: C:\Films\60 did not come back`},
		{lost: 1002, says: "Not everything came back: 1, 2, 3 and 999 more are damaged in “NAS”.", more: 21, ended: history.OutcomePartial,
			last: "and 981 more, in the log", logged: "restore Films: nor did 2 more"},
		{lost: 2, none: true, says: "Nothing came back: 1 and 2 are damaged in “NAS”.", ended: history.OutcomeFailed},
	} {
		logged.Reset()
		res, err := &restore.Result{}, error(nil)
		for i := range c.lost {
			res.Lost = append(res.Lost, restore.Lost{Path: fmt.Sprintf("/C/Films/%d", i+1), Unsound: true, Why: "ciphertext verification failed"})
		}
		if c.none {
			err = &restore.LostError{Lost: res.Lost}
		}
		noteRestore(history.Run{Started: time.Now(), SourceName: "Films", Repo: "NAS"}, res, err)
		r := lastRun(t)
		if r.ErrorMessage != c.says || r.Outcome != c.ended || len(r.Warnings) != c.more || c.more > 0 && r.Warnings[c.more-1] != c.last {
			t.Errorf("%d lost: it %s with %q, and %d warnings, the last of %q", c.lost, r.Outcome, r.ErrorMessage, len(r.Warnings), r.Warnings)
		}
		if !strings.Contains(logged.String(), c.logged) {
			t.Errorf("%d lost: the log does not have %q", c.lost, c.logged)
		}
	}
}

// Whoever has to do without something is told of other storage only where that may have it.
func TestWhoElseHasBackupsOfIt(t *testing.T) {
	newProfile(t)
	cfg := &config.Config{Repos: []config.Repo{{Name: "NAS"}, {Name: "Box"}, {Name: "USB"}}}
	of := func(repoName, id, name string) *filesGroup {
		return &filesGroup{Key: sourceKey(repoName, id), Repo: repoName, Name: name}
	}
	m := ownFiles(t, &App{})
	m.groups = []*filesGroup{of("NAS", "films", "Films"), of("Box", "films", "Films"), of("USB", "letters", "Letters")}
	damaged := []restore.Lost{{Path: "/C/Films/a", Why: "Access is denied."}, {Path: "/C/Films/b", Unsound: true, Why: "ciphertext verification failed"}}
	says := func(what, repoName, id string, lost []restore.Lost, want string) {
		t.Helper()
		if got := elsewhere(cfg, sourceKey(repoName, id), lost); got != want {
			t.Errorf("%s: it says %q, want %q", what, got, want)
		}
	}
	says("another has it", "NAS", "films", damaged, "“Box” has backups of Films as well")
	says("Windows did not take it", "NAS", "films", damaged[:1], "")
	says("no other has it", "USB", "letters", damaged, "")
	m.groups = append(m.groups, of("USB", "films", "Films"))
	says("two others have it", "NAS", "films", damaged, "“Box” and “USB” have backups of Films as well")
	spoiled("Box")
	says("one of them is damaged, too", "NAS", "films", damaged, "“USB” has backups of Films as well")
}

// A drive in a drawer has the film that the storage at hand has lost. What did come back is
// there already, and the folder has to stay archived, or nobody could ask for the rest.
func TestTheRestOfAnArchiveComesOnceItsStorageIsThere(t *testing.T) {
	s := shelved(t)
	s.reads(t, true)
	mend := s.spoil(t, "NAS", "film 2.bin")
	plugIn := unplug(t, s.a, "Box")
	const says = "Films restored — 2 brought back, but not film 2.bin, which is damaged in “NAS”. “Box” has it as well, " +
		"but can't be opened right now: the drive BACKUP is not plugged in. Restore it once more when “Box” can be opened. " +
		"Until then it stays archived."
	if end := s.back(t, ""); end.Message != says || !end.Failed {
		t.Errorf("it ends with\n%s\nfailed: %v, want\n%s", end.Message, end.Failed, says)
	}
	if here := s.here(t, s.dir); here != "1 3" || !s.archived(t) {
		t.Errorf("here now is %q, and it is archived: %v", here, s.archived(t))
	}
	runs, all := s.since(t)
	if !slices.Equal(runs, []string{"NAS partial 2", "NAS is damaged"}) {
		t.Fatalf("the history has %q", runs)
	}
	if r := all[1]; r.ErrorMessage != "Not everything came back: film 2.bin is damaged in “NAS”." || r.SourceID != s.id || r.SnapshotID != s.to[0].Snapshot {
		t.Errorf("the restore in the history: %+v", r)
	}

	// Home goes by the last check, and the next one reads that part of it again.
	if r := all[0]; r.ErrorMessage != "Found by restoring Films: film 2.bin is damaged in “NAS”." || r.Part != s.partOf(t, "NAS", "film 2.bin") {
		t.Errorf("the check in the history: %+v, and it is in part %d", r, s.partOf(t, "NAS", "film 2.bin"))
	}
	if part, err := partToCheck("NAS"); err != nil || part != s.partOf(t, "NAS", "film 2.bin") {
		t.Errorf("the next check reads part %d (%v)", part, err)
	}
	if d := s.a.buildDashboard(true).Damaged; len(d) != 1 || d[0].Name != "NAS" {
		t.Errorf("Home says that these are damaged: %+v", d)
	}

	plugIn()
	if c := s.a.ArchiveCopy(s.id); c.Repo != "Box" || c.Away != "" {
		t.Errorf("with the drive there again, it comes back from %+v", c)
	}
	if end := s.back(t, ""); end.Message != "Films restored — 1 brought back, 2 already matched" || end.Failed {
		t.Errorf("then it ends with %q, failed: %v", end.Message, end.Failed)
	}
	if here := s.here(t, s.dir); here != all3 || s.archived(t) {
		t.Errorf("here now is %q, and it is archived: %v", here, s.archived(t))
	}

	mend()
	if msg := s.a.StartCheck("NAS"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if d := s.a.buildDashboard(true).Damaged; len(d) != 0 {
		t.Errorf("mended, and checked again: %+v", d)
	}
}

// Whoever takes something out of Files, or a whole backup, gets what there is of it, and is
// told what was not to be had and who else has it.
func TestARestoreSaysWhatItDidWithout(t *testing.T) {
	s := shelved(t)
	mend := s.spoil(t, "NAS", "film 2.bin")
	s.away(t)
	key := sourceKey("NAS", s.id)
	for _, c := range []struct {
		what       string
		rels       []string
		says, here string
		run        string
	}{
		{"all of it", []string{""}, "Films (NAS) saved to %s — 2 files, 400.0 KiB, but not film 2.bin, which is damaged in “NAS”. " +
			"“Box” has backups of Films as well.", "1 3", "NAS partial 2"},
		{"the damaged one", []string{"film 2.bin"}, "film 2.bin was not restored: what “NAS” has of it is damaged. “Box” has backups of Films as well.",
			"", "NAS failed 0"},
	} {
		dest := t.TempDir()
		says := c.says
		if strings.Contains(says, "%s") {
			says = fmt.Sprintf(says, dest)
		}
		if msg := s.a.filesRestore(key, "", c.rels, dest, restore.Skip, time.Now()); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		if end := runner.snapshot(); end.Message != says || !end.Failed {
			t.Errorf("%s: it ends with\n%s\nfailed: %v, want\n%s", c.what, end.Message, end.Failed, says)
		}
		into := dest
		if c.here != "" {
			into = filepath.Join(dest, "Films")
		}
		if here := s.here(t, into); here != c.here {
			t.Errorf("%s: there is %q, want %q", c.what, here, c.here)
		}
		if runs, _ := s.since(t); !slices.Equal(runs, []string{c.run, "NAS is damaged"}) {
			t.Errorf("%s: the history has %q", c.what, runs)
		}
	}

	// Back where they were, and what is there and as it was is not missed.
	putBack := func() JobState {
		t.Helper()
		if msg := s.a.FilesPutBack(key, "", []string{""}, "newer", 0); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return runner.snapshot()
	}
	if end := putBack(); end.Message != "Films (NAS) restored — 2 brought back, but not film 2.bin, which is damaged in “NAS”. "+
		"“Box” has backups of Films as well." || !end.Failed || s.here(t, s.dir) != "1 3" {
		t.Errorf("put back: %q, failed: %v, and there is %q", end.Message, end.Failed, s.here(t, s.dir))
	}
	mend()
	if end := putBack(); end.Failed || s.here(t, s.dir) != all3 {
		t.Fatalf("mended: %+v, and there is %q", end, s.here(t, s.dir))
	}
	mend = s.spoil(t, "NAS", "film 2.bin")
	s.since(t)
	if end := putBack(); end.Failed || end.Message != "Films (NAS) restored — 3 already matched" {
		t.Errorf("with all of them there: %q, failed: %v", end.Message, end.Failed)
	}
	if runs, _ := s.since(t); !slices.Equal(runs, []string{"NAS success 3"}) {
		t.Errorf("with all of them there the history has %q, and none had to be fetched", runs)
	}
	mend()
}

// A folder's page said what differs, and has been open since. What was worked on after that
// isn't what somebody agreed to have replaced.
func TestReplacingWhatChangedAfterItWasCompared(t *testing.T) {
	a, home := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	backUp(t, a, "Letters")
	letter := filepath.Join(home, "Letters", "Letters.txt")
	was, err := os.ReadFile(letter)
	if err != nil {
		t.Fatal(err)
	}
	key := sourceKey("Here", configIDFor(t, a, "Letters"))
	indexNow(t)

	writeText(t, letter, "changed")
	early := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(letter, early, early); err != nil {
		t.Fatal(err)
	}
	c := a.FilesRestoreCheck(key, "", []string{""})
	if c.Error != "" || c.At < time.Now().Add(-time.Minute).UnixMilli() || c.At > time.Now().UnixMilli() {
		t.Fatalf("compared: %+v", c)
	}
	writeText(t, letter, "worked on since")
	at := time.UnixMilli(c.At).Add(time.Second) // the clock of a test hardly moves
	time.Sleep(time.Until(at) + 10*time.Millisecond)
	if err := os.Chtimes(letter, at, at); err != nil {
		t.Fatal(err)
	}
	putBack := func(compared int64) string {
		t.Helper()
		if msg := a.FilesPutBack(key, "", []string{""}, "replace", compared); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		return runner.snapshot().Message
	}
	said := putBack(c.At)
	if got, _ := os.ReadFile(letter); string(got) != "worked on since" || !strings.Contains(said, "1 changed on this PC in the meantime") {
		t.Errorf("%q, and there is %q", said, got)
	}
	if both, _ := filepath.Glob(filepath.Join(home, "Letters", "Letters (*).txt")); len(both) != 1 {
		t.Errorf("beside it: %q", both)
	}
	// Whoever compares again has seen that one as well.
	said = putBack(a.FilesRestoreCheck(key, "", []string{""}).At)
	if got, _ := os.ReadFile(letter); string(got) != string(was) || strings.Contains(said, "meantime") {
		t.Errorf("compared again: %q, and there is %q", said, got)
	}
}

// A whole backup, on Backups, goes into a folder that somebody chooses.
func TestRestoringAWholeBackup(t *testing.T) {
	s := shelved(t)
	s.spoil(t, "NAS", "film 2.bin")
	cfg, repo, dest := settings(t, s.a), opened(t, s.a, "NAS"), t.TempDir()
	snaps, err := repo.Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	last := &snaps[slices.IndexFunc(snaps, func(x restic.Snapshot) bool { return x.ID == s.to[0].Snapshot })]
	begin := func() {
		t.Helper()
		if msg := s.a.restoreInto(cfg, repo, "NAS", last, dest, ""); msg != "" {
			t.Fatal(msg)
		}
	}
	at := func(in string) string { return filepath.Join(in, filepath.FromSlash(restic.SnapshotPath(s.dir))) }
	ofFriday := filepath.Join(dest, "from backup "+last.Time.Local().Format("2006-01-02 15.04"))
	// Another one goes beside the first, whoever has been at work on that.
	for _, c := range []struct{ into, says string }{
		{dest, dest}, {ofFriday, ofFriday + ", since " + dest + " has some of the same already"},
	} {
		begin()
		waitUntil(t, "it to say of when the backup is", func() bool {
			return runner.snapshot().Phase == "from the backup of "+humanTime(last.Time)
		})
		idle(t, runner)
		if end := runner.snapshot(); !end.Failed || end.Message != "restored 400.0 KiB across 2 files to "+c.says+
			", but not film 2.bin, which is damaged in “NAS”. “Box” has backups of Films as well." {
			t.Errorf("into %s: %q, failed: %v", c.into, end.Message, end.Failed)
		}
		if here := s.here(t, at(c.into)); here != "1 3" {
			t.Errorf("in %s there is %q", c.into, here)
		}
	}

	// One that is stopped, or whose storage goes, says where what it has is, and goes on there.
	// This stands for what had come by then.
	left := filepath.Join(dest, "Unfinished restore of backup "+last.ID[:8])
	putFile(t, at(left), "film 9.bin", 5)
	where := "What had come by then is in " + left + ", where files may still be incomplete. “Go on” on Home fetches the rest."
	begin()
	waitUntil(t, "it to have begun", func() bool { return runner.snapshot().Running })
	if msg := s.a.CancelJob(last.ShortID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if end := runner.snapshot(); !end.Cancelled || end.Message != "Restore of "+s.dir+" cancelled. "+where {
		t.Errorf("stopped: %q, cancelled: %v", end.Message, end.Cancelled)
	}
	if err := os.Rename(s.in["NAS"], s.in["NAS"]+" is away"); err != nil {
		t.Fatal(err)
	}
	begin()
	idle(t, runner)
	if end := runner.snapshot(); !end.Failed || !strings.HasSuffix(end.Message, where) {
		t.Errorf("without the storage: %q, failed: %v", end.Message, end.Failed)
	}
	if !fileThere(left) {
		t.Error("what had come is not there any more")
	}
	if half := cutOffRestores(cfg); len(half) != 1 || half[0].Folder != left || half[0].Dest != dest {
		t.Errorf("Home has %+v", half)
	}
}

func fileThere(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// A scanner holds a file back that storage has. The folder stays archived for that, or nobody
// could ask for it once more, but not for ever: it would not be backed up.
func TestAFileThatThisPCDoesNotTake(t *testing.T) {
	s := shelved(t)
	src, _ := settings(t, s.a).Source(s.id)
	older := src.ArchivedAt.AddDate(0, 0, -1)
	const held = "but not film 2.bin, which could not be written here: The process cannot access the file because it is being used by another process. "
	p := putFile(t, s.dir, "film 2.bin", 5)
	if err := os.Chtimes(p, older, older); err != nil {
		t.Fatal(err)
	}
	unlock := lockAlone(t, p)
	first := func() {
		t.Helper()
		if end := s.back(t, "NAS"); !end.Failed || !s.archived(t) || end.Message != "Films restored — 2 brought back, "+held+
			"Films stays archived for now, so it is not backed up. Restore it once more when that can be written. "+
			"If it still can't be, the folder counts as back without it." {
			t.Errorf("the first time it ends with\n%s\nfailed: %v, archived: %v", end.Message, end.Failed, s.archived(t))
		}
	}
	first()
	if runs, _ := s.since(t); !slices.Equal(runs, []string{"NAS partial 2"}) {
		t.Errorf("the history has %q", runs)
	}
	if end := s.back(t, "NAS"); !end.Failed || s.archived(t) || end.Message != "Films restored — 2 already matched, "+held+
		"Films is no longer archived all the same. What is missing is still in its backup of "+s.when(t, "NAS")+
		" in “NAS”, and Files can save a copy of it somewhere else." {
		t.Errorf("the second time it ends with\n%s\nfailed: %v, archived: %v", end.Message, end.Failed, s.archived(t))
	}
	if err := errors.Join(os.Remove(filepath.Join(s.dir, "film 1.bin")), os.Remove(filepath.Join(s.dir, "film 3.bin")),
		s.a.updateCfg(func(c *config.Config) error { return c.SetArchived(s.id, s.to...) })); err != nil {
		t.Fatal(err)
	}
	first()
	unlock()
	if end := s.back(t, "NAS"); end.Failed || s.archived(t) || end.Message != "Films restored — 1 replaced, 2 already matched" {
		t.Errorf("once it can be written it ends with\n%s\nfailed: %v, archived: %v", end.Message, end.Failed, s.archived(t))
	}
	if here := s.here(t, s.dir); here != all3 {
		t.Errorf("here now is %q", here)
	}
}

// when is of when a storage's backup of the archive is, as the window has it.
func (s *shelf) when(t *testing.T, storage string) string {
	t.Helper()
	i := slices.IndexFunc(s.to, func(to config.ArchivedTo) bool { return to.Repo == storage })
	snap, ok := files.group(sourceKey(storage, s.id)).snap(s.to[i].Snapshot)
	if !ok {
		t.Fatalf("the archive is not on the list of %s", storage)
	}
	return humanTime(snap.Time)
}

// Storage can stop answering without a word. Then the next one is asked, as it is when it says
// that something is wrong, and whoever stops a restore stops all of it.
func TestStorageThatStopsAnsweringIsGivenUpAlone(t *testing.T) {
	newProfile(t)
	for _, c := range []struct {
		what    string
		end     func(j *jobs, l *lane)
		stopped bool
	}{
		{"it stands still", func(j *jobs, l *lane) {
			if !j.giveUp(l, 15*time.Minute) {
				t.Error("the whole job was given up")
			}
		}, false},
		{"it is stopped", func(j *jobs, l *lane) { l.cancel(errCancelled) }, true},
	} {
		if msg := runner.enqueue("restore", "Films", "films", func(ctx context.Context) {
			one, stop := context.WithCancelCause(ctx)
			defer stop(nil)
			runner.ifStalled(ctx, stop)
			c.end(runner, runner.laneOf(ctx))
			<-one.Done()
			err := context.Cause(one)
			b := &bringing{rest: []string{"/C/Films"}}
			b.take("NAS", &restore.FilesResult{}, err, ctx.Err() != nil)
			if goesOn := b.err == nil && b.asked[0].later; goesOn == c.stopped {
				t.Errorf("%s: another is asked: %v", c.what, goesOn)
			}
			if !c.stopped && text(err) != "Stopped after 15 minutes without progress. The connection to the storage has probably dropped." {
				t.Errorf("it says %q", text(err))
			}
			// The next one that stands still, with none after it, ends the job.
			if !c.stopped && runner.giveUp(runner.laneOf(ctx), 15*time.Minute) || ctx.Err() == nil {
				t.Errorf("%s: the job goes on for ever", c.what)
			}
			runner.finish(ctx, false, "")
		}); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
	}
}

// recorded is a folder whose recordings were archived night by night. Files shows them as one.
type recorded struct {
	a        *App
	dir, key string            // the folder, and what its recordings are called in Files
	names    []string          // the first night's, the second's, and so on
	made     map[string][]byte // what each is made of
	in       map[string]string // the file in the first storage that has it
}

// recordings are archived to each of these storages, one a night.
func recordings(t *testing.T, storages []string, names ...string) *recorded {
	t.Helper()
	onAnotherDrive(t)
	a, home := freshPC(t, "Clips")
	id := configIDFor(t, a, "Clips")
	r := &recorded{a: a, dir: filepath.Join(home, "Clips"), key: storages[0] + "/aged:" + id, names: names,
		made: map[string][]byte{}, in: map[string]string{}}
	if err := os.Remove(filepath.Join(r.dir, "Clips.txt")); err != nil {
		t.Fatal(err)
	}
	var to []archive.Storage
	for _, name := range storages {
		given(t, a, name, filepath.Join(t.TempDir(), "backups"))
		to = append(to, archive.Storage{Name: name, Repo: opened(t, a, name)})
	}
	for _, name := range names {
		p, old, was := putNoise(t, r.dir, name, 200<<10), time.Now().AddDate(0, 0, -30), films(to[0].Repo.URL)
		var err error
		if r.made[name], err = os.ReadFile(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		night, err := archive.SelectAged([]string{r.dir}, nil, []string{"mp4"}, 14*24*time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.RunFiles(t.Context(), to, night,
			archive.Options{Tags: []string{restic.ArchiveTag, "aged=" + id}}, func(restic.Event) {}); err != nil {
			t.Fatal(err)
		}
		now := slices.DeleteFunc(films(to[0].Repo.URL), func(p string) bool { return slices.Contains(was, p) })
		if len(now) != 1 {
			t.Fatalf("%s got %q with %s", storages[0], now, name)
		}
		r.in[name] = now[0]
	}
	listNow(t)
	a.FilesList(r.key, "", "") // which asks for what is in each of them
	for range names {
		files.run(files.next())
	}
	// All of it took a minute, and they are to be told apart.
	snaps := files.group(r.key).Snaps // all of them as one, and then each, the last one first
	files.mu.Lock()
	defer files.mu.Unlock()
	for i := range snaps[1:] {
		snaps[1+i].Time = snaps[1+i].Time.AddDate(0, 0, -i)
	}
	return r
}

// begin restores all of them, and at waits until those of one night are on their way.
func (r *recorded) begin(t *testing.T, dest string, how restore.Conflict) {
	t.Helper()
	if msg := r.a.filesRestore(r.key, "", r.names, dest, how, time.Now()); msg != "" {
		t.Fatal(msg)
	}
}

func (r *recorded) at(t *testing.T, night int) {
	t.Helper()
	snaps := files.group(r.key).Snaps
	phase := "from the backup of " + humanTime(snaps[len(snaps)-1-night].Time)
	waitUntil(t, "it to be "+phase, func() bool { return runner.snapshot().Phase == phase })
}

// check looks for these recordings in dir, and for nothing else.
func (r *recorded) check(t *testing.T, dir string, want ...string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if got = append(got, e.Name()); err != nil || !bytes.Equal(b, r.made[e.Name()]) {
			t.Errorf("%s is not what was archived (%v)", e.Name(), err)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("in %s there is %q, want %q", dir, got, want)
	}
}

// That the recordings of one night are lost in storage is no reason to leave the other
// nights' there.
func TestOtherNightsRecordingsComeBackAllTheSame(t *testing.T) {
	r := recordings(t, []string{"NAS"}, "a.mp4", "b.mp4")
	goBad(t, r.in["a.mp4"])
	dest := t.TempDir()
	r.begin(t, dest, restore.Skip)
	r.at(t, 0)
	idle(t, runner)
	if end := runner.snapshot(); !end.Failed || end.Message != "2 items from Clips — archived recordings saved to "+dest+
		" — 1 file, 200.0 KiB, but not a.mp4, which is damaged in “NAS”" {
		t.Errorf("it ends with %q, failed: %v", end.Message, end.Failed)
	}
	r.check(t, dest, "b.mp4")
}

// Nor is it one that some program has open here.
func TestOtherNightsRecordingsComeBackBesideOneInUse(t *testing.T) {
	r := recordings(t, []string{"NAS"}, "a.mp4", "b.mp4", "c.mp4")
	unlock := lockAlone(t, putFile(t, r.dir, "a.mp4", 5))
	r.begin(t, "", restore.Replace)
	idle(t, runner)
	if end := runner.snapshot(); !end.Failed || end.Message != "3 items from Clips — archived recordings restored — 2 brought back, "+
		"but not a.mp4, which could not be written here: The process cannot access the file because it is being used by another process" {
		t.Errorf("it ends with %q, failed: %v", end.Message, end.Failed)
	}
	unlock()
	if err := os.Remove(filepath.Join(r.dir, "a.mp4")); err != nil {
		t.Fatal(err)
	}
	r.check(t, r.dir, "b.mp4", "c.mp4")
}

// Somebody stops it at the second night, once the first one's turned out to be damaged. That is
// something they did, and it was put as a failure because there was that to say as well.
func TestARestoreOfSeveralNightsIsStopped(t *testing.T) {
	r := recordings(t, []string{"NAS", "Box"}, "a.mp4", "b.mp4", "c.mp4")
	goBad(t, r.in["b.mp4"])
	if err := os.Chmod(r.in["c.mp4"], 0o600); err != nil {
		t.Fatal(err)
	}
	lockAlone(t, r.in["c.mp4"]) // which restic tries to read again and again
	dest := t.TempDir()
	r.begin(t, dest, restore.Skip)
	for night := range r.names {
		r.at(t, night)
	}
	if msg := r.a.CancelJob(runner.snapshot().TargetID); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if end := runner.snapshot(); !end.Cancelled || end.Failed || end.Message != "Restore of 3 items from Clips — archived recordings (NAS) cancelled. "+
		"By then 1 file was saved to "+dest+". “Go on” on Home fetches the rest." {
		t.Errorf("it ends with %q, cancelled: %v, failed: %v", end.Message, end.Cancelled, end.Failed)
	}
	r.check(t, dest, "a.mp4")
	if hurt := unsound(settings(t, r.a)); !hurt["NAS"] || hurt["Box"] {
		t.Errorf("damaged is %v", hurt)
	}
}

func TestHowALossIsPut(t *testing.T) {
	damaged := func(names ...string) (lost []restore.Lost) {
		for _, name := range names {
			lost = append(lost, restore.Lost{Path: "/C/Films/" + name, Unsound: true, Why: "ciphertext verification failed"})
		}
		return lost
	}
	refused := restore.Lost{Path: "/C/Films/notes.txt", Why: `open C:\Films\notes.txt: Access is denied.`}
	for _, c := range []struct {
		lost     []restore.Lost
		in       []string
		is, less string
	}{
		{damaged("a"), []string{"NAS"}, "a is damaged in “NAS”", ", but not a, which is damaged in “NAS”"},
		{damaged("a", "b"), []string{"NAS", "Box"}, "a and b are damaged in “NAS” and “Box”", ", but not a and b, which are damaged in “NAS” and “Box”"},
		{damaged("a", "b", "c", "d", "e"), []string{"NAS"}, "a, b, c and 2 more are damaged in “NAS”",
			", but not a, b, c and 2 more, which are damaged in “NAS”"},
		{[]restore.Lost{refused}, []string{"NAS"}, "notes.txt could not be written here: Access is denied",
			", but not notes.txt, which could not be written here: Access is denied"},
		{append(damaged("a"), refused), []string{"NAS"}, "a is damaged in “NAS”, and notes.txt could not be written here: Access is denied",
			", but not a, which is damaged in “NAS”, nor notes.txt, which could not be written here: Access is denied"},
	} {
		if got := lossOf(c.lost, c.in...); got != c.is {
			t.Errorf("%q, want %q", got, c.is)
		}
		if got := without(c.lost, c.in...); got != c.less {
			t.Errorf("%q, want %q", got, c.less)
		}
	}
	if got := without(nil, "NAS"); got != "" {
		t.Errorf("of nothing it says %q", got)
	}
	for err, want := range map[error]string{
		&restore.LostError{Lost: damaged("a", "b")}:          "What is stored of it is damaged, so none of it came back.",
		&restore.LostError{Lost: []restore.Lost{refused}}:    "notes.txt could not be written here: Access is denied.",
		restore.Refused("a did not come from a local drive"): "a did not come from a local drive",
		restore.GaveUp("Quota (E:) is full"):                 "Quota (E:) is full",
		restore.ErrGone:                                      restore.ErrGone.Error(),
		stallError{after: 15 * time.Minute}:                  "Stopped after 15 minutes without progress. The connection to the storage has probably dropped; it will be tried again.",
		stallError{after: 15 * time.Minute, once: true}:      "Stopped after 15 minutes without progress. The connection to the storage has probably dropped.",
		stallError{after: 4 * time.Hour, here: true}:         "Stopped after 4 hours without progress.",
	} {
		if got := text(err); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	for want, say := range map[string][]string{
		"":                 {"", ""},
		"One":              {"", "One", ""},
		"One.":             {"One."},
		"One. Two. Three.": {"One.", "", "Two", "Three."},
	} {
		if got := sentences(say...); got != want {
			t.Errorf("%q make %q, want %q", say, got, want)
		}
	}
}
