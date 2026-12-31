package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// takeAway deletes files of a storage, and has that on record as found by a check.
func takeAway(t *testing.T, name string, packs ...string) {
	t.Helper()
	var broken []string
	var parts []int
	for _, p := range packs {
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		broken = append(broken, filepath.Base(p))
		if part := restic.PartOf("from pack "+filepath.Base(p), checkParts); !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	noteDamage(name, "Found by a test.", parts, broken)
}

// newPacks is what a storage has got since before was asked for, the largest first.
func newPacks(t *testing.T, storage string, before map[string]bool) []string {
	t.Helper()
	var out []string
	size := map[string]int64{}
	for p := range packsOf(t, storage) {
		if !before[p] {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			out, size[p] = append(out, p), info.Size()
		}
	}
	slices.SortFunc(out, func(x, y string) int { return int(size[y] - size[x]) })
	return out
}

// withoutAList is a storage that has lost the list of what is in the folder "deep", which two
// backups have in common. The older of them can't be read at all.
func withoutAList(t *testing.T) (a *App, work, id string, snaps []restic.Snapshot) {
	t.Helper()
	a, work, here, _ := inBoth(t)
	putNoise(t, work, `deep\scan.bin`, 1<<20)
	was := packsOf(t, here)
	id = backUp(t, a, "Work")
	lists := newPacks(t, here, was)
	putFile(t, work, "later.txt", 100)
	backUp(t, a, "Work")
	snaps, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil || len(snaps) != 2 || len(lists) < 2 {
		t.Fatalf("%d backups, %d files: %v", len(snaps), len(lists), err)
	}
	slices.SortFunc(snaps, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })
	takeAway(t, "Here", lists[len(lists)-1])
	return a, work, id, snaps
}

// A folder that is still here as it was has its list made anew.
func TestALostFolderIsPutBackFromHere(t *testing.T) {
	a, work, id, snaps := withoutAList(t)
	scan := filepath.Join(work, "deep", "scan.bin")
	run, said := repaired(t, a.StartRepair, "Here")
	if run.Outcome == history.OutcomeFailed || run.Lost != nil && run.Lost.Folders > 0 {
		t.Fatalf("the repair: %+v, lost %+v, %q", run, run.Lost, said)
	}
	if contentOf(t, a, "Here", snaps[1].ID, scan) != string(readAll(t, scan)) {
		t.Error("the scan is not in the newer backup")
	}
	if run.Lost == nil {
		return // this time the folders above it were as they had been as well
	}
	if run.Lost.Backups != 1 || run.Lost.Files > 0 {
		t.Fatalf("lost: %+v", run.Lost)
	}

	// The backup that can't be read is given up, and that is this PC's own doing.
	if run, _ = repaired(t, a.StartKeepReadable, "Here"); run.Outcome != history.OutcomeSuccess {
		t.Fatalf("giving it up: %+v", run)
	}
	soundAll(t, a, "Here")
	gone := lastOf(t, history.ActionDelete)
	if gone.SourceID != id || gone.Repo != "Here" || gone.Left.IsZero() || gone.Emptied || !gone.Found.IsZero() {
		t.Errorf("what is on record of the backup that went: %+v", gone)
	}
	listNow(t)
	if last := lastOf(t, history.ActionDelete); !last.Started.Equal(gone.Started) {
		t.Errorf("it came as news that a backup is gone: %+v", last)
	}
}

// One that has changed can't be, and it is said where it still is.
func TestALostFolderThatOnlyOtherStorageHas(t *testing.T) {
	a, work, _, snaps := withoutAList(t)
	putFile(t, work, `deep\another.txt`, 10)
	run, _ := repaired(t, a.StartRepair, "Here")
	m, said := run.Lost, run.ErrorMessage
	if m == nil || m.Folders != 1 || !slices.Equal(m.FolderIn, []string{"USB"}) || len(m.FolderNames) != 1 || m.FolderNames[0] != filepath.Join(work, "deep") {
		t.Fatalf("the repair: %+v, lost %+v", run, m)
	}
	if !strings.Contains(said, "“USB” has that in its own backups") || strings.Contains(said, "No copy was found") {
		t.Errorf("it said %q", said)
	}
	if run, _ = repaired(t, a.StartKeepReadable, "Here"); run.Outcome != history.OutcomeSuccess {
		t.Fatalf("giving it up: %+v", run)
	}
	soundAll(t, a, "Here")
	all, err := opened(t, a, "Here").Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if (s.Original == snaps[1].ID) != s.Partly() {
			t.Errorf("backup %s, made of %q, is marked as one with something missing: %v", s.ShortID, s.Original, s.Partly())
		}
	}
	if !slices.ContainsFunc(all, restic.Snapshot.Partly) {
		t.Error("nothing shows that the backup has not everything any more")
	}
}

// It was cut off right after something was taken out, and before the backup was marked for that. The
// next repair marks it.
func TestABackupThatWasCutIsMarkedLater(t *testing.T) {
	a, work, id, snaps := withoutAList(t)
	putFile(t, work, `deep\another.txt`, 10)
	if run, _ := repaired(t, a.StartRepair, "Here"); run.Lost == nil {
		t.Fatalf("the repair: %+v", run)
	}
	ids := []string{snaps[0].ID, snaps[1].ID}
	if err := agreeable.cutting("Here", ids); err != nil {
		t.Fatal(err)
	}
	repo := opened(t, a, "Here")
	cmd := exec.Command(repo.Binary, append([]string{"repair", "snapshots", "--forget"}, ids...)...)
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD="+storagePassword)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	marked := func() (of []string) {
		t.Helper()
		all, err := repo.Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.Partly() {
				of = append(of, s.Original)
			}
		}
		return of
	}
	if got := marked(); len(got) > 0 {
		t.Fatalf("marked already: %q", got)
	}
	repaired(t, a.StartRepair, "Here")
	if got := marked(); !slices.Equal(got, ids[1:]) {
		t.Errorf("marked are those made of %q, want of %q", got, ids[1:])
	}
	if _, all, err := agreeable.read(); err != nil || len(all["Here"].Cutting) > 0 {
		t.Errorf("it would be done once more: %+v, %v", all, err)
	}

	// Nothing is damaged any more, so nobody repairs it once more. A check marks it as well, and
	// until then it counts as one with something missing.
	after, err := repo.Snapshots(t.Context(), restic.PartlyTag)
	if err != nil || len(after) != 1 {
		t.Fatalf("%d are marked: %v", len(after), err)
	}
	cmd = exec.Command(repo.Binary, "tag", "--remove", restic.PartlyTag, after[0].ID)
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD="+storagePassword)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := agreeable.cutting("Here", ids); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	partly := 0
	for _, s := range files.folder("Here", id).Snaps {
		if s.Partly {
			partly++
		}
	}
	if len(marked()) > 0 || partly != 1 {
		t.Errorf("marked are %q, and %d count as one with something missing", marked(), partly)
	}
	if msg := a.StartCheck("Here"); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if got := marked(); !slices.Equal(got, ids[1:]) {
		t.Errorf("after a check marked are those made of %q, want of %q", got, ids[1:])
	}
}

// The other storage has lost one of two files as well, and its lists know of that. The other file
// comes from there all the same, and nobody says that there is a copy of the first.
func TestACopyThatIsLostThereAsWell(t *testing.T) {
	a, work, here, usb := inBoth(t)
	id := backUp(t, a, "Work")
	add := func(name string) (path string, packs [2]string) {
		t.Helper()
		was := [2]map[string]bool{packsOf(t, here), packsOf(t, usb)}
		path = putNoise(t, work, name, 1<<20)
		backUp(t, a, "Work")
		return path, [2]string{newPacks(t, here, was[0])[0], newPacks(t, usb, was[1])[0]}
	}
	gone, goneIn := add("gone.bin")
	film, filmIn := add("film.bin")
	filmWas := string(readAll(t, film))
	with, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil {
		t.Fatal(err)
	}
	last := slices.MaxFunc(with, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })
	for _, p := range []string{gone, film} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Chmod(goneIn[1], 0o600), os.Remove(goneIn[1])); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	if err := opened(t, a, "USB").Relist(t.Context(), func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
	takeAway(t, "Here", goneIn[0], filmIn[0])
	run, said := repaired(t, a.StartRepair, "Here")
	m := run.Lost
	if m == nil || m.Files != 1 || m.Refused != 0 || filepath.Base(m.Names[0]) != "gone.bin" {
		t.Fatalf("the repair: %+v, lost %+v", run, m)
	}
	if !strings.Contains(run.ErrorMessage, "No copy was found of gone.bin") {
		t.Errorf("it said %q, and %q", run.ErrorMessage, said)
	}
	if contentOf(t, a, "Here", last.ID, film) != filmWas {
		t.Error("the film did not come from the USB drive")
	}

	// Asked for by itself, it is no copy that this PC could not read either.
	run, _ = repaired(t, a.StartRepair, "Here")
	if m := run.Lost; m == nil || m.Files != 1 || m.Refused != 0 {
		t.Errorf("once more: %+v, lost %+v", run, m)
	}
}

// A folder on the list is inside another one, and each goes to a storage of its own. What the one
// has lost is in the backups of the other, under the same path.
func TestACopyInTheBackupsOfAFolderInside(t *testing.T) {
	a, home := freshPC(t, "Work")
	here, usb := filepath.Join(t.TempDir(), "here"), filepath.Join(t.TempDir(), "usb")
	given(t, a, "Here", here)
	given(t, a, "USB", usb)
	deep := filepath.Join(home, "Work", "deep")
	scan := putNoise(t, deep, "scan.bin", 1<<20)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Repo = "Here"
		in := c.Sources[0]
		in.ID, in.Name, in.Paths, in.Repo = "src-deep", "Deep", []string{deep}, "USB"
		c.Sources = append(c.Sources, in)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	was := packsOf(t, here)
	id := backUp(t, a, "Work")
	backUp(t, a, "Deep")
	pack := newPacks(t, here, was)[0]
	scanWas := string(readAll(t, scan))
	if err := os.Remove(scan); err != nil {
		t.Fatal(err)
	}
	takeAway(t, "Here", pack)
	if run, said := repaired(t, a.StartRepair, "Here"); run.Lost != nil || run.Outcome != history.OutcomeSuccess {
		t.Fatalf("the repair: %+v, lost %+v, %q", run, run.Lost, said)
	}
	snaps, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("%d backups: %v", len(snaps), err)
	}
	if contentOf(t, a, "Here", snaps[0].ID, scan) != scanWas {
		t.Error("the scan did not come from the USB drive")
	}
}

// A folder that is paused is not backed up after a repair, and nobody says that it is.
func TestAPausedFolderIsNotStoredAgain(t *testing.T) {
	for _, on := range []bool{true, false} {
		a, work, id, _ := withoutAList(t)
		putFile(t, work, `deep\another.txt`, 10)
		if msg := a.SetSourceEnabled(id, on); msg != "" {
			t.Fatal(msg)
		}
		run, said := repaired(t, a.StartRepair, "Here")
		if run.Lost == nil {
			t.Fatalf("the repair: %+v", run)
		}
		// What it says is gone as soon as the backup after it begins, and stays if there is none.
		if !on && !strings.Contains(said, "could not be repaired all the way") || !on && strings.Contains(said, "backed up there now") {
			t.Errorf("with its backups paused it said %q", said)
		}
		idle(t, runner)
		if last := lastOf(t, history.ActionBackup); last.Started.After(run.Started) != on {
			t.Errorf("with its backups on %v, the last backup is %+v", on, last)
		}
	}
}

// Files that there is a copy of are given up too, if somebody says so. The history does not have
// it that there was none.
func TestWhatIsSaidOfWhatWasGivenUp(t *testing.T) {
	l := &lacking{in: []restic.Snapshot{{ID: "one"}}, unknown: map[string]bool{}, files: map[lack][]restic.Snapshot{{path: "/C/a.txt"}: nil, {path: "/C/big.iso"}: nil, {path: "/C/open.doc"}: nil}}
	told := l.missing(map[lack]bool{{path: "/C/big.iso"}: true}, map[lack]string{{path: "/C/open.doc"}: "it is in use"})
	const want = "No copy was found of a.txt. There is a copy of big.iso, but not enough room on this PC to bring it over. " +
		"There is a copy of open.doc, but this PC could not read or write it: it is in use"
	if got := givenUp(l, told); got != want {
		t.Errorf("it says %q", got)
	}
	if got := givenUp(l, nil); got != "No copy was found of a.txt, big.iso and open.doc" {
		t.Errorf("with nothing known of it, it says %q", got)
	}
}

// There is a copy, and this PC can't read it for now. That is not one that nobody has.
func TestACopyThatThisPCCanNotRead(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Work")
	here, work := filepath.Join(t.TempDir(), "here"), filepath.Join(home, "Work")
	given(t, a, "Here", here)
	backUp(t, a, "Work")
	was := packsOf(t, here)
	film := putNoise(t, work, "film.bin", 1<<20)
	backUp(t, a, "Work")
	takeAway(t, "Here", newPacks(t, here, was)[0])

	let := heldOpen(t, film, 0)
	run, _ := repaired(t, a.StartRepair, "Here")
	if m := run.Lost; run.Outcome != history.OutcomePartial || m == nil || m.Files != 0 || m.Refused != 1 || m.RefusedWhy == "" ||
		len(m.RefusedNames) != 1 || filepath.Base(m.RefusedNames[0]) != "film.bin" {
		t.Fatalf("the repair: %+v, lost %+v", run, m)
	}
	if said := run.ErrorMessage; strings.Contains(said, "No copy was found") || !strings.Contains(said, run.Lost.RefusedWhy) {
		t.Errorf("it said %q", said)
	}
	let()
	if run, _ = repaired(t, a.StartRepair, "Here"); run.Outcome != history.OutcomeSuccess || run.Lost != nil {
		t.Fatalf("once it can be read: %+v, lost %+v", run, run.Lost)
	}
	soundAll(t, a, "Here")
}

// Two versions of a film with the same size and nearly the same date are two films.
func TestVersionsThatLookTheSameBothComeBack(t *testing.T) {
	a, work, here, _ := inBoth(t)
	film := filepath.Join(work, "film.bin")
	day := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	id := backUp(t, a, "Work") // so that what else is in there is in no piece with the film
	var packs, were []string
	for i := range 2 {
		putNoise(t, work, "film.bin", 1<<20)
		if err := os.Chtimes(film, day, day.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
		was := packsOf(t, here)
		id = backUp(t, a, "Work")
		packs, were = append(packs, newPacks(t, here, was)[0]), append(were, string(readAll(t, film)))
	}
	snaps, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil || len(snaps) != 3 {
		t.Fatalf("%d backups, %v", len(snaps), err)
	}
	slices.SortFunc(snaps, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	takeAway(t, "Here", packs...)
	run, _ := repaired(t, a.StartRepair, "Here")
	if run.Outcome != history.OutcomeSuccess || run.Lost != nil || run.Files != 2 {
		t.Fatalf("the repair: %+v, lost %+v", run, run.Lost)
	}
	for i, s := range snaps[1:] {
		if contentOf(t, a, "Here", s.ID, film) != were[i] {
			t.Errorf("version %d is another one now", i+1)
		}
	}
	tidied(t, a, "Here")
}

// Where the other storage has lost something too, whatever else it has is still used.
func TestCopiesFromStorageThatIsDamagedAsWell(t *testing.T) {
	a, work, here, usb := inBoth(t)
	putNoise(t, work, `gone\a.bin`, 1<<20)
	wasUSB := packsOf(t, usb)
	backUp(t, a, "Work")
	lists := newPacks(t, usb, wasUSB)
	was := packsOf(t, here)
	film := putNoise(t, work, `kept\film.bin`, 1<<20)
	id := backUp(t, a, "Work")
	filmWas := string(readAll(t, film))
	pack := newPacks(t, here, was)[0]
	all := newPacks(t, here, nil)
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, "gone", "a.bin")); err != nil {
		t.Fatal(err)
	}
	// Here the film is broken, and the other file as well. The list of the folder that this one
	// is in is what the USB drive has lost.
	hit := []string{pack}
	for _, p := range all {
		if info, err := os.Stat(p); err == nil && info.Size() > 1<<20 && p != pack {
			hit = append(hit, p)
		}
	}
	takeAway(t, "Here", hit...)
	if err := os.Chmod(lists[len(lists)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lists[len(lists)-1]); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir()) // or restic takes it from what it has kept on this PC
	run, _ := repaired(t, a.StartRepair, "Here")
	if run.Lost == nil || run.Lost.Files != 1 || filepath.Base(run.Lost.Names[0]) != "a.bin" || len(run.Lost.Unasked) > 0 {
		t.Fatalf("the repair: %+v, lost %+v", run, run.Lost)
	}
	snaps, err := ownSnapshots(t.Context(), settings(t, a), opened(t, a, "Here"), "Here", id)
	if err != nil {
		t.Fatal(err)
	}
	newest := slices.MaxFunc(snaps, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })
	if s := slices.IndexFunc(snaps, func(s restic.Snapshot) bool { return s.ID == newest.ID }); s < 0 {
		t.Fatal("no backup")
	}
	with := slices.IndexFunc(snaps, func(s restic.Snapshot) bool {
		found := false
		_ = opened(t, a, "Here").WalkSnapshot(t.Context(), s.ID, func(e restic.Entry) { found = found || strings.HasSuffix(e.Path, "/film.bin") })
		return found
	})
	if with < 0 || contentOf(t, a, "Here", snaps[with].ID, film) != filmWas {
		t.Error("the film did not come from the USB drive")
	}
	if len(isDamaged(t, "USB").Parts) == 0 {
		t.Error("nobody noted that the USB drive is damaged")
	}
}

// Only what somebody was told of is given up, and not as much of something else.
func TestOnlyWhatWasAgreedToIsGivenUp(t *testing.T) {
	freshPC(t, "Work")
	t0 := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	if agreeable.covers("Here", t0, nil) {
		t.Error("before anything was agreed to")
	}
	if err := agreeable.keep("Here", t0, []string{"file|/C/a|1|2", "backup|aa", "backup|bb"}); err != nil {
		t.Fatal(err)
	}
	if err := agreeable.keep("USB", t0, []string{"file|/C/b|1|2"}); err != nil {
		t.Fatal(err)
	}
	for what, x := range map[string]struct {
		at   time.Time
		now  []string
		want bool
	}{
		"the same":           {t0, []string{"backup|aa", "backup|bb", "file|/C/a|1|2"}, true},
		"less":               {t0, []string{"backup|bb", "file|/C/a|1|2"}, true},
		"as much of another": {t0, []string{"backup|aa", "backup|bb", "file|/C/b|1|2"}, false},
		"another version":    {t0, []string{"file|/C/a|1|3"}, false},
		"another repair":     {t0.Add(time.Hour), []string{"backup|aa"}, false},
	} {
		if got := agreeable.covers("Here", x.at, x.now); got != x.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}

// What a repair of last year found no copy of is not what is broken now.
func TestWhichDamageARepairWasAbout(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 12, day, 4, 0, 0, 0, time.UTC) }
	repair := history.Run{Started: at(10), Lost: &history.Missing{Files: 1}}
	for what, x := range map[string]struct {
		d    history.Damage
		want bool
	}{
		"found before it":              {history.Damage{Since: at(9), Named: at(9), Found: at(9), Parts: []int{1}}, true},
		"and once more by a check":     {history.Damage{Since: at(9), Named: at(9), Found: at(11), Parts: []int{1}}, true},
		"with more files broken since": {history.Damage{Since: at(9), Named: at(11), Found: at(11), Parts: []int{1}}, false},
		"found after it":               {history.Damage{Since: at(12), Found: at(12), Parts: []int{1}}, false},
		"sound":                        {history.Damage{}, false},
	} {
		if got := lostOfRepair(x.d, repair) != nil; got != x.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}

// Storage that was repaired is checked by itself, unless somebody has stopped that.
func TestTheCheckAfterARepair(t *testing.T) {
	a, _ := freshPC(t, "Work")
	cfg := settings(t, a)
	at := func(day int) time.Time { return time.Date(2026, 12, day, 4, 0, 0, 0, time.UTC) }
	d := history.Damage{Since: at(9), Found: at(9), Parts: []int{1}}
	repair := history.Run{Started: at(10)}
	for what, x := range map[string]struct {
		every            int
		last             history.Run
		checking, mended bool
	}{
		"before the first":     {0, history.Run{Started: at(9), Outcome: history.OutcomeFailed}, true, false},
		"after a sound part":   {0, history.Run{Started: at(11), Outcome: history.OutcomeSuccess}, true, false},
		"one that failed":      {0, history.Run{Started: at(11), Outcome: history.OutcomeFailed}, true, false},
		"one that was stopped": {0, history.Run{Started: at(11), Outcome: history.OutcomeCancelled}, false, true},
		"with checks by plan":  {7, history.Run{Started: at(11), Outcome: history.OutcomeCancelled}, true, false},
	} {
		cfg.Settings.CheckEveryDays = x.every
		if checking, mended := afterRepair(cfg, d, repair, x.last); checking != x.checking || mended != x.mended {
			t.Errorf("%s: %v, %v", what, checking, mended)
		}
	}
}
