package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// hear is what a command puts on the screen, and how it ends.
func hear(t *testing.T, command func() error) (string, error) {
	t.Helper()
	screen, err := os.Create(filepath.Join(t.TempDir(), "told.txt"))
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdout
	os.Stdout = screen
	end := command()
	os.Stdout = was
	said, err := os.ReadFile(screen.Name())
	if err := errors.Join(err, screen.Close()); err != nil {
		t.Fatal(err)
	}
	return string(said), end
}

// says reports what is missing of it in what a command said.
func says(t *testing.T, said string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(said, w) {
			t.Errorf("it says %q, and nothing of %q", said, w)
		}
	}
}

// The command is there to try out whether a backup comes back. With a file of it damaged in
// storage it brings back the others, says which is missing, and fails. The app goes by that as
// well, until a check of where it was finds nothing any more.
func TestARestoreThatLacksAFileFails(t *testing.T) {
	cfg, docs, _ := aPC(t, "Here")
	// Each in a backup of its own, so that each is in a file of its own there.
	packs := func() (all []string) {
		t.Helper()
		if err := run(t.Context(), "backup", "src-docs"); err != nil {
			t.Fatal(err)
		}
		all, err := filepath.Glob(filepath.Join(cfg.Repos[0].URL, "data", "*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := packs()
	film := make([]byte, 200<<10)
	_, _ = rand.Read(film)
	if err := os.WriteFile(filepath.Join(docs, "film.bin"), film, 0o600); err != nil {
		t.Fatal(err)
	}
	var pack string // the file there that has the film
	for _, p := range packs() {
		if info, err := os.Stat(p); err != nil {
			t.Fatal(err)
		} else if !slices.Contains(before, p) && info.Size() >= int64(len(film)) {
			pack = p
		}
	}
	sound, err := os.ReadFile(pack)
	if err != nil {
		t.Fatal(err)
	}
	put := func(b []byte) {
		t.Helper()
		if err := errors.Join(os.Chmod(pack, 0o600), os.WriteFile(pack, b, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	bad := bytes.Clone(sound)
	copy(bad[len(bad)/2:], "this is not what was stored")
	put(bad)
	first, err := strconv.ParseUint(filepath.Base(pack)[:2], 16, 8)
	if err != nil {
		t.Fatal(err)
	}
	part := int(first)%history.Parts + 1
	damage := func(when string, want ...int) {
		t.Helper()
		runs, err := history.Default()
		if err != nil {
			t.Fatal(err)
		}
		if known, err := runs.LastDamaged(); err != nil || !slices.Equal(known["Here"].Parts, want) {
			t.Errorf("%s, damage is known in %v (%v), want %v", when, known["Here"].Parts, err, want)
		}
	}
	damage("before anybody has looked")

	// Without the folders above it, which have permissions of their own.
	target := t.TempDir()
	said, err := hear(t, func() error {
		return run(t.Context(), "restore", "Here", "latest:"+restic.SnapshotPath(docs), target)
	})
	if err == nil || !strings.HasPrefix(err.Error(), "not all of it came back: what is stored of film.bin is damaged: ") {
		t.Errorf("it ends with %v", err)
	}
	says(t, said, "comparing what came back with the backup", "restored 1 file, ", "missing: ", "film.bin: ")
	if b, err := os.ReadFile(filepath.Join(target, "letter.txt")); err != nil || string(b) != "Dear Ann" {
		t.Errorf("the letter: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(target, "film.bin")); !os.IsNotExist(err) {
		t.Errorf("the film is there although it is not what was backed up: %v", err)
	}
	damage("after the restore", part)

	check := func(subset string) (string, error) {
		t.Helper()
		return hear(t, func() error { return cmdCheck(t.Context(), "Here", subset) })
	}
	of := func(part int) string { return fmt.Sprintf("%d/%d", part, history.Parts) }
	if said, err = check(""); err != nil {
		t.Errorf("a check of what holds it together: %v", err)
	}
	says(t, said, "no errors found", "spareshelf check Here "+of(part))
	damage("after a check that read no data", part)
	if _, err = check(of(part)); err == nil {
		t.Error("a check of where the film is finds nothing")
	}
	put(sound)
	if _, err = check(of(part%history.Parts + 1)); err != nil {
		t.Errorf("a check of another part: %v", err)
	}
	damage("after a check of another part", part)
	if said, err = check(of(part)); err != nil || strings.Contains(said, "there was damage") {
		t.Errorf("mended, a check of that part says %q, %v", said, err)
	}
	damage("mended")
	put(bad)
	if _, err = check("100%"); err == nil {
		t.Error("a check of everything finds nothing")
	}
	damage("after a check of everything", 0)
	put(sound)
}

// A whole one goes into the folder, and the next beside it.
func TestRestoringBesideTheLastOne(t *testing.T) {
	cfg, docs, _ := aPC(t, "Here")
	for _, letter := range []string{"Dear Ann", "Dear Bob"} {
		if err := errors.Join(os.WriteFile(filepath.Join(docs, "letter.txt"), []byte(letter), 0o600), run(t.Context(), "backup", "src-docs")); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := openRepo(cfg, "Here", 1)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%d backups, %v", len(snaps), err)
	}
	older := slices.MinFunc(snaps, func(a, b restic.Snapshot) int { return a.Time.Compare(b.Time) })

	target := t.TempDir()
	for _, c := range []struct{ id, into, letter string }{
		{"latest", target, "Dear Bob"},
		{older.ID[:12], filepath.Join(target, "from backup "+older.Time.Local().Format("2006-01-02 15.04")), "Dear Ann"},
	} {
		said, err := hear(t, func() error { return run(t.Context(), "restore", "Here", c.id, target) })
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		says(t, said, " into "+c.into+"\n")
		letter := filepath.Join(c.into, filepath.FromSlash(restic.SnapshotPath(docs)), "letter.txt")
		if b, err := os.ReadFile(letter); err != nil || string(b) != c.letter {
			t.Errorf("%s: the letter is %q, %v", c.id, b, err)
		}
	}
	for id, want := range map[string]string{
		"0123456789": `no snapshot "0123456789" in Here`,
		":/C":        "an ID is missing: give at least how it begins",
	} {
		if err := run(t.Context(), "restore", "Here", id, target); err == nil || err.Error() != want {
			t.Errorf("%q: %v", id, err)
		}
	}
}

// Two PCs back up into one storage, and somebody asks on one of them for the latest to go back
// to where it was. That was the other PC's where that was the last to make one, and where the
// folder is called the same on both, its files went over the ones here.
func TestTheLatestIsThatOfThisPC(t *testing.T) {
	cfg, docs, save := aPC(t, "Here")
	letter := filepath.Join(docs, "letter.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(letter, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(letter)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	restored := func(args ...string) (string, error) {
		t.Helper()
		return hear(t, func() error { return run(t.Context(), append([]string{"restore", "Here"}, args...)...) })
	}
	if _, err := restored("latest", "--in-place"); err == nil || err.Error() != "there is no snapshot in Here" {
		t.Errorf("with nothing in it: %v", err)
	}

	other, err := openRepo(cfg, "Here", 1)
	if err != nil {
		t.Fatal(err)
	}
	other.Host = "laptop"
	fromTheOther := func() string {
		t.Helper()
		sum, err := other.Backup(t.Context(), []string{docs}, restic.BackupOptions{Tags: []string{"source=src-docs"}, Force: true}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	write("From the laptop")
	fromTheOther()
	write("Written since")
	if _, err := restored("latest", "--in-place"); err == nil ||
		!strings.Contains(err.Error(), "no snapshot in Here is of this PC, which is desk there. They are of laptop") {
		t.Errorf("with none of this PC: %v", err)
	}

	write("Dear Ann")
	if err := run(t.Context(), "backup", "src-docs"); err != nil {
		t.Fatal(err)
	}
	write("From the laptop")
	theirs := fromTheOther()
	write("Written since")
	said, err := restored("latest", "--in-place")
	if err != nil || read() != "Dear Ann" {
		t.Errorf("the latest of this PC brings back %q, %v", read(), err)
	}
	says(t, said, " by desk, IN PLACE (", "\n  "+docs+"\n")

	// One folder of it in place would be all of it.
	write("Written since")
	if _, err := restored("latest:/C", "--in-place"); err == nil || !strings.Contains(err.Error(), "not one folder of it") || read() != "Written since" {
		t.Errorf("one folder in place: %v, and the letter is %q", err, read())
	}

	// Named by its ID, the other's comes back too.
	said, err = restored(theirs, "--in-place")
	if err != nil || read() != "From the laptop" {
		t.Errorf("the other PC's brings back %q, %v", read(), err)
	}
	says(t, said, " by laptop, IN PLACE (")

	// A storage that another machine writes to has none but that one's, and there the latest is
	// what was meant. It goes over what is here only if somebody says which one it is.
	cfg.Repos[0].External = true
	save()
	target := t.TempDir()
	if said, err = restored("latest", target); err != nil {
		t.Errorf("of a storage that another machine writes to: %v", err)
	}
	says(t, said, " by laptop, into "+target)
	write("Written since")
	if _, err = restored("latest", "--in-place"); err == nil || !strings.Contains(err.Error(), "it is not of this PC but of laptop") || read() != "Written since" {
		t.Errorf("in place from there: %v, and the letter is %q", err, read())
	}
}

func TestWhichSnapshotIsMeant(t *testing.T) {
	snaps := []restic.Snapshot{{ID: "ab12cd"}, {ID: "ab34ef"}, {ID: "77"}}
	for id, want := range map[string]string{"ab12cd": "ab12cd", "ab3": "ab34ef", "7": "77", "ab": "", "9": "", "": ""} {
		if s, err := byID(snaps, "Here", id); want == "" != (err != nil) || err == nil && s.ID != want {
			t.Errorf("%q is %v (%v), want %q", id, s, err, want)
		}
	}
}

func TestWhichPartACheckReads(t *testing.T) {
	for subset, want := range map[string]string{
		"": "0 false", "3/8": "3 false", "3/12": "0 false", "5%": "0 false", "1/1": "0 true", "100%": "0 true", "50M": "0 false",
	} {
		if part, whole := partRead(subset); fmt.Sprint(part, whole) != want {
			t.Errorf("%q: part %d, all of it: %v", subset, part, whole)
		}
		if subset != "" && !readable(subset) {
			t.Errorf("%q is refused", subset)
		}
	}
	// None of these is one to restic, which says so only once the storage is open.
	for _, subset := range []string{"5", "0/8", "9/8", "3/", "/8", "3/8/2", "1/257", "-1/8", "101%", "%", "five%", "M", "5MB", "5 M", "0G", "all"} {
		if readable(subset) {
			t.Errorf("%q is taken", subset)
		}
	}
}
