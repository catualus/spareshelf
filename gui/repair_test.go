package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// inBoth is a PC with a folder that goes to two storages, each of them a folder too.
func inBoth(t *testing.T) (a *App, work, here, usb string) {
	t.Helper()
	a, home := freshPC(t, "Work")
	here, usb = filepath.Join(t.TempDir(), "here"), filepath.Join(t.TempDir(), "usb")
	given(t, a, "Here", here)
	given(t, a, "USB", usb)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Repo, c.Sources[0].Also = "Here", []string{"USB"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, filepath.Join(home, "Work"), here, usb
}

// packsOf is the files in a storage with data in them.
func packsOf(t *testing.T, storage string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	if err := filepath.WalkDir(filepath.Join(storage, "data"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[p] = true
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// storing is the largest file that a storage has got since before was asked for.
func storing(t *testing.T, storage string, before map[string]bool) (pack string) {
	t.Helper()
	most := int64(0)
	for p := range packsOf(t, storage) {
		if info, err := os.Stat(p); err != nil {
			t.Fatal(err)
		} else if !before[p] && info.Size() > most {
			pack, most = p, info.Size()
		}
	}
	return pack
}

func spoil(t *testing.T, pack string) {
	t.Helper()
	data := []byte(readAll(t, pack))
	data[len(data)/3] ^= 1
	if err := os.Chmod(pack, 0o600); err != nil {
		t.Fatal(err)
	}
	writeText(t, pack, string(data))
}

// readThrough has a storage checked until all of its parts have been read, or one was not sound.
func readThrough(t *testing.T, a *App, name string) history.Run {
	t.Helper()
	var run history.Run
	for range checkParts {
		if msg := a.StartCheck(name); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		if run = lastRun(t); run.Outcome != history.OutcomeSuccess {
			break
		}
	}
	return run
}

// soundAll has restic itself read all of a storage back.
func soundAll(t *testing.T, a *App, name string) {
	t.Helper()
	if err := opened(t, a, name).Check(t.Context(), "100%", func(restic.Event) {}); err != nil {
		t.Errorf("“%s” is not sound: %v", name, err)
	}
}

func isDamaged(t *testing.T, name string) history.Damage {
	t.Helper()
	known, err := lastDamaged()
	if err != nil {
		t.Fatal(err)
	}
	return known[name]
}

// repaired is the last run of a repair, and what was said at the end of it.
func repaired(t *testing.T, start func(string) string, name string) (history.Run, string) {
	t.Helper()
	if msg := start(name); msg != "" {
		t.Fatal(msg)
	}
	var said string
	deadline := time.Now().Add(4 * time.Minute)
	for said == "" && time.Now().Before(deadline) {
		if s := runner.snapshot(); s.Kind == "repair" && !s.Running {
			said = s.Message
		} else if last, err := lastRepairs(); err == nil && !last[name].Started.IsZero() && s.Kind != "repair" {
			break // the check that comes after it has begun
		}
		time.Sleep(10 * time.Millisecond)
	}
	idle(t, runner)
	runs, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	all, err := runs.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(r history.Run) bool { return r.Action == history.ActionRepair })
	if i < 0 {
		t.Fatalf("there is no repair in the history: %q", said)
	}
	return all[i], said
}

// contentOf is a file as a backup in a storage has it.
func contentOf(t *testing.T, a *App, name, snapshot, file string) string {
	t.Helper()
	to := t.TempDir()
	defer restore.RemoveStaging(to)
	at := restic.SnapshotPath(file)
	res, err := restore.ToFolder(t.Context(), opened(t, a, name), snapshot, to, restore.Options{Include: []string{at}}, func(restic.Event) {})
	if err != nil || len(res.Lost) > 0 {
		t.Errorf("%s from backup %s in “%s”: %v", filepath.Base(file), snapshot[:8], name, err)
		return ""
	}
	return string(readAll(t, filepath.Join(res.Target, filepath.FromSlash(at))))
}

// tidied is that a repair has left nothing of its own anywhere.
func tidied(t *testing.T, a *App, name string) {
	t.Helper()
	snaps, err := opened(t, a, name).Snapshots(context.Background(), restic.MendingTag)
	if err != nil || len(snaps) > 0 {
		t.Errorf("a repair left %d backups of its own in “%s”: %v", len(snaps), name, err)
	}
	dir, err := repairsAt()
	if err != nil {
		t.Fatal(err)
	}
	if fileExists(dir) {
		t.Errorf("a repair left %s on this PC", dir)
	}
}

func fileExists(p string) bool { _, err := os.Lstat(p); return err == nil }

// A file of the storage is damaged, and one is gone altogether. What was in them is partly still
// here, and partly only in the other storage.
func TestDamagedStorageIsRepairedFromWhatThereIs(t *testing.T) {
	a, work, here, _ := inBoth(t)
	film, scan := filepath.Join(work, "film.bin"), filepath.Join(work, "scan [1].bin")
	putNoise(t, work, "film.bin", 3<<20)
	was := packsOf(t, here)
	id := backUp(t, a, "Work")
	first := storing(t, here, was)
	putNoise(t, work, "scan [1].bin", 2<<20)
	was = packsOf(t, here)
	backUp(t, a, "Work")
	second := storing(t, here, was)
	filmWas, scanWas := string(readAll(t, film)), string(readAll(t, scan))
	olds, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil || len(olds) != 2 {
		t.Fatalf("%d backups, %v", len(olds), err)
	}
	slices.SortFunc(olds, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })

	// The film is something else here by now, so its old self is only in the USB drive.
	putNoise(t, work, "film.bin", 1<<20)
	spoil(t, first)
	if err := os.Chmod(second, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if run := readThrough(t, a, "Here"); !run.Damaged || len(run.Broken) == 0 {
		t.Fatalf("the check of it: %+v", run)
	}

	plan := a.PreviewRepair("Here")
	if plan.Error != "" || !slices.Equal(plan.From, []string{"USB"}) || len(plan.Away) > 0 || plan.Lost != nil {
		t.Errorf("what is said before it: %+v", plan)
	}
	run, _ := repaired(t, a.StartRepair, "Here")
	if run.Outcome == history.OutcomeFailed {
		t.Fatalf("the repair: %+v", run)
	}
	// The damaged file may have been in a part that no check had read by then. A check finds it
	// after that, and it is repaired in the same way.
	if last := readThrough(t, a, "Here"); last.Outcome != history.OutcomeSuccess {
		if len(last.Broken) == 0 {
			t.Fatalf("the check after it: %+v", last)
		}
		if run, _ = repaired(t, a.StartRepair, "Here"); run.Outcome != history.OutcomeSuccess {
			t.Fatalf("the second repair: %+v", run)
		}
		readThrough(t, a, "Here")
	}
	if run.Lost != nil {
		t.Errorf("still missing: %+v", run.Lost)
	}
	if d := isDamaged(t, "Here"); len(d.Parts) > 0 {
		t.Errorf("it still counts as damaged: %+v", d)
	}
	soundAll(t, a, "Here")
	for _, s := range olds {
		if contentOf(t, a, "Here", s.ID, film) != filmWas {
			t.Errorf("the film is not what it was in backup %s", s.ShortID)
		}
	}
	if contentOf(t, a, "Here", olds[1].ID, scan) != scanWas {
		t.Error("the scan is not what it was")
	}
	tidied(t, a, "Here")
	tidied(t, a, "USB")
}

// Of what no copy is left, the part that can be read is kept, but only once somebody says so.
func TestWhatNoCopyIsLeftOf(t *testing.T) {
	a, work, here, usb := inBoth(t)
	onAnotherDrive(t)
	film := filepath.Join(work, "film.bin")
	backUp(t, a, "Work") // so that what else is in there is not stored in one piece with the film
	putNoise(t, work, "film.bin", 24<<20)
	was, wasUSB := packsOf(t, here), packsOf(t, usb)
	id := backUp(t, a, "Work")
	filmWas := string(readAll(t, film))
	moveAway(t, a, id)
	as := sourceIn(t, a, id).ArchiveIn("Here")
	if as == "" || fileExists(film) {
		t.Fatalf("it is not archived: %q", as)
	}
	for _, pack := range []string{storing(t, here, was), storing(t, usb, wasUSB)} {
		if err := os.Chmod(pack, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(pack); err != nil {
			t.Fatal(err)
		}
	}
	if run := readThrough(t, a, "Here"); !run.Damaged {
		t.Fatalf("the check of it: %+v", run)
	}
	if msg := a.StartKeepReadable("Here"); !strings.Contains(msg, "repaired first") {
		t.Errorf("giving up what nobody has looked for: %q", msg)
	}

	run, _ := repaired(t, a.StartRepair, "Here")
	if run.Outcome != history.OutcomePartial || run.Lost == nil || run.Lost.Files != 1 || len(run.Lost.Names) != 1 || run.Lost.Names[0] != film {
		t.Fatalf("the repair: %+v, lost %+v", run, run.Lost)
	}
	if d := isDamaged(t, "Here"); len(d.Parts) == 0 {
		t.Error("it counts as sound with the film missing")
	}
	if got := sourceIn(t, a, id).ArchiveIn("Here"); got != as {
		t.Errorf("the archive is %q, and was %q", got, as)
	}
	if d := isDamaged(t, "USB"); len(d.Parts) == 0 {
		t.Error("what was found of the USB drive on the way is not written down")
	}

	plan := a.PreviewRepair("Here")
	if plan.Lost == nil || plan.Lost.Files != 1 {
		t.Errorf("what is said before it is given up: %+v", plan)
	}

	// Something else goes missing before that is agreed to. Nobody said yes to losing that too.
	for pack := range was {
		if err := os.Rename(pack, pack+" away"); err != nil {
			t.Fatal(err)
		}
	}
	if msg := a.StartKeepReadable("Here"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "Something else is missing there now") {
		t.Errorf("giving up more than was agreed to: %+v", s)
	}
	for pack := range was {
		if err := os.Rename(pack+" away", pack); err != nil {
			t.Fatal(err)
		}
	}
	if run, _ = repaired(t, a.StartRepair, "Here"); run.Lost == nil || run.Lost.Files != 1 {
		t.Fatalf("the repair after that: %+v, lost %+v", run, run.Lost)
	}
	run, _ = repaired(t, a.StartKeepReadable, "Here")
	if run.Outcome != history.OutcomeSuccess || run.Lost != nil {
		t.Fatalf("what can be read: %+v", run)
	}
	soundAll(t, a, "Here")
	if d := isDamaged(t, "Here"); len(d.Parts) > 0 {
		if run := readThrough(t, a, "Here"); run.Outcome != history.OutcomeSuccess {
			t.Errorf("a check after it: %+v", run)
		}
	}
	listNow(t)
	now := sourceIn(t, a, id).ArchiveIn("Here")
	if now == "" || now == as {
		t.Fatalf("the archive is called %q, and was %q", now, as)
	}
	kept := contentOf(t, a, "Here", now, film)
	if len(kept) >= len(filmWas) {
		t.Errorf("of %d bytes there are %d", len(filmWas), len(kept))
	}
	if contentOf(t, a, "Here", now, filepath.Join(work, "Work.txt")) == "" {
		t.Error("what was whole is not there any more")
	}
}

func sourceIn(t *testing.T, a *App, id string) config.Source {
	t.Helper()
	cfg := settings(t, a)
	s, ok := cfg.Source(id)
	if !ok {
		t.Fatalf("there is no %s", id)
	}
	return cfg.Resolve(s)
}

// Storage that is not at hand is named, and once it is, another repair gets the rest from it.
func TestARepairWithTheOtherStorageAway(t *testing.T) {
	a, work, here, usb := inBoth(t)
	film := filepath.Join(work, "film.bin")
	putNoise(t, work, "film.bin", 2<<20)
	was := packsOf(t, here)
	backUp(t, a, "Work")
	pack := storing(t, here, was)
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	spoil(t, pack)
	noteDamage("Here", "Found by a test.", []int{restic.PartOf("from pack "+filepath.Base(pack), checkParts)}, []string{filepath.Base(pack)[:10]})

	if err := os.Rename(usb, usb+" away"); err != nil {
		t.Fatal(err)
	}
	run, _ := repaired(t, a.StartRepair, "Here")
	if run.Lost == nil || run.Lost.Files != 1 || !slices.Equal(run.Lost.Unasked, []string{"USB"}) {
		t.Fatalf("without the USB drive: %+v, lost %+v", run, run.Lost)
	}
	if err := os.Rename(usb+" away", usb); err != nil {
		t.Fatal(err)
	}
	run, _ = repaired(t, a.StartRepair, "Here")
	if run.Outcome != history.OutcomeSuccess || run.Lost != nil || run.Files != 1 {
		t.Fatalf("with it: %+v, lost %+v", run, run.Lost)
	}
	soundAll(t, a, "Here")
	tidied(t, a, "Here")
}

// The lists that say where everything is are in no other copy. restic makes them anew from the
// data itself, and nothing is missing then. After that the schedule has all of the parts read
// that something was found in, and a repair that was cut off has left nothing lying around.
func TestADamagedIndexIsMadeAnew(t *testing.T) {
	a, home := freshPC(t, "Letters")
	at := filepath.Join(t.TempDir(), "backups")
	given(t, a, "Drive", at)
	backUp(t, a, "Letters")
	file := filepath.Join(home, "Letters", "Letters.txt")
	was := string(readAll(t, file))
	snaps, err := opened(t, a, "Drive").Snapshots(t.Context())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("%d backups, %v", len(snaps), err)
	}
	goBad(t, largest(t, filepath.Join(at, "index")))
	noteDamage("Drive", "Found by a test.", []int{0, 2, 7}, nil)
	dir, err := repairsAt()
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, dir, `from-1\C\Users\ann\film.bin`, 100)

	if plan := a.PreviewRepair("Drive"); plan.Reads != 2 || len(plan.From)+len(plan.Away) > 0 {
		t.Errorf("what is said before it: %+v", plan)
	}
	run, said := repaired(t, a.StartRepair, "Drive")
	if run.Outcome != history.OutcomeSuccess || run.Lost != nil {
		t.Fatalf("the repair: %+v, %q", run, said)
	}
	soundAll(t, a, "Drive")
	if contentOf(t, a, "Drive", snaps[0].ID, file) != was {
		t.Error("the letter is not what it was")
	}
	tidied(t, a, "Drive")

	for range 3 {
		if goOn(t, a); len(isDamaged(t, "Drive").Parts) == 0 {
			break
		}
	}
	if d := isDamaged(t, "Drive"); len(d.Parts) > 0 {
		t.Errorf("nothing has looked at %v since", d.Parts)
	}
}

// What another machine looks after is repaired there, and what somebody lent takes nothing out.
func TestWhatIsNotRepairedHere(t *testing.T) {
	cfg := &config.Config{}
	lent := config.Repo{Name: "Ben's", LentBy: "Ben", Options: []string{"rclone.program=ssh -p23 -i C:/nowhere/key ann@127.0.0.1 rclone"}}
	for _, x := range []struct {
		r    config.Repo
		want string
	}{
		{config.Repo{Name: "server", External: true}, "Another machine writes"},
		{lent, "belongs to Ben"},
		{config.Repo{Name: "USB"}, ""},
	} {
		if got := noRepair(cfg, x.r); (got == "") != (x.want == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: %q, want %q", x.r.Name, got, x.want)
		}
	}
}

// Storage that was repaired is checked part by part until all of the damage has been looked at.
func TestWhatWaitsForACheckOnceItIsRepaired(t *testing.T) {
	found := time.Now().Add(-time.Hour)
	d := history.Damage{Found: found, Parts: []int{2, 5}}
	for what, x := range map[string]struct {
		d      history.Damage
		repair history.Run
		want   bool
	}{
		"not repaired":     {d, history.Run{}, false},
		"repaired before":  {d, history.Run{Started: found.Add(-time.Minute)}, false},
		"repaired since":   {d, history.Run{Started: found.Add(time.Minute)}, true},
		"with some lost":   {d, history.Run{Started: found.Add(time.Minute), Lost: &history.Missing{Files: 1}}, false},
		"sound since then": {history.Damage{}, history.Run{Started: found.Add(time.Minute)}, false},
	} {
		if got := awaitsCheck(x.d, x.repair); got != x.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}
