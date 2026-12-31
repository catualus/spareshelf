package restic

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// More files can be asked for at once than a command line holds the names of. restic gets
// them in a file then, and reads some things into it that it does not on a command line.
func TestRestoringMoreFilesThanACommandLineHolds(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	src := filepath.Join(tmp, "letters")
	want := []string{"$HOME.txt", "a $TEMP b.txt", "$$.txt", "%PATH%.txt", "a [x].txt", "#1.txt", "Überblick.txt"}
	for i := range 250 {
		want = append(want, fmt.Sprintf("%03d of the letters, %s.txt", i, strings.Repeat("a somewhat longer name, ", 5)))
	}
	others := []string{"a x.txt", ".txt", "$.txt", "a  b.txt", "a letter that nobody asked for.txt"}
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(slices.Clone(want), others...) {
		if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}

	lists := t.TempDir()
	t.Setenv("TMP", lists)
	var items []string
	for _, name := range want {
		items = append(items, "/letters/"+name)
	}
	if size := len(strings.Join(items, " --include ")); size < 32767 {
		t.Fatalf("a command line holds these: %d characters", size)
	}
	dest := t.TempDir()
	if _, err := repo.Restore(t.Context(), sum.SnapshotID+":"+SnapshotPath(tmp), dest, RestoreOptions{Include: items}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	var got []string
	entries, err := os.ReadDir(filepath.Join(dest, "letters"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		for _, name := range got {
			if !slices.Contains(want, name) {
				t.Errorf("%s came as well", name)
			}
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("%s did not come", name)
			}
		}
	}
	if left, _ := filepath.Glob(filepath.Join(lists, "spareshelf-*")); len(left) > 0 {
		t.Errorf("%v was left behind", left)
	}
}

// With short names it is what stands before each that makes the line long.
func TestShortNamesMakeALongLineToo(t *testing.T) {
	t.Setenv("TMP", t.TempDir())
	var many []string
	for i := range 2000 {
		many = append(many, fmt.Sprintf("/a/%d", i))
	}
	for _, n := range []int{1, 100, 1000, 2000} {
		args, done, err := including(many[:n])
		if err != nil {
			t.Fatal(err)
		}
		line := ""
		for _, a := range args {
			line += " " + strconv.Quote(a)
		}
		if len(line) > 20<<10 || n <= 100 && len(args) != 2*n {
			t.Errorf("for %d files the line has %d characters and %d arguments", n, len(line), len(args))
		}
		done()
	}
}

// Of the lists that say what is where in storage, restic reads all before anything else. With a
// damaged one nothing can be restored, and restic names no file that this is about: it has to be
// known for damage by that alone, and not as a file here that could not be written.
func TestAListOfWhatIsStoredThatIsDamaged(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	src := filepath.Join(tmp, "letters")
	if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, "a.txt"), []byte("Dear Ann,"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	lists, err := filepath.Glob(filepath.Join(repo.URL, "index", "*"))
	if err != nil || len(lists) != 1 {
		t.Fatalf("the lists are %v, and %v", lists, err)
	}
	b, err := os.ReadFile(lists[0])
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := errors.Join(os.Chmod(lists[0], 0o600), os.WriteFile(lists[0], b, 0o600)); err != nil {
		t.Fatal(err)
	}
	repo.CacheDir = filepath.Join(tmp, "another PC's cache") // this one's has it as it was

	quiet := func(Event) {}
	_, restored := repo.Restore(t.Context(), sum.SnapshotID, t.TempDir(), RestoreOptions{}, quiet)
	_, _, compared := repo.Compare(t.Context(), sum.SnapshotID, t.TempDir(), nil, quiet)
	for what, err := range map[string]error{"a restore": restored, "comparing": compared, "a check": repo.Check(t.Context(), "", quiet),
		"looking whether all is there": repo.AllThere(t.Context(), []string{ArchiveTag}, quiet)} {
		if err == nil {
			t.Errorf("%s went well", what)
			continue
		}
		msg := err.Error()
		if !Unsound(msg) || !Damaged(msg) || OutOfReach(msg) || NoSuchBackup(msg) || !strings.Contains(Explain(msg), "until that is repaired") {
			t.Errorf("%s ended with %q\n  Unsound %v, Damaged %v, OutOfReach %v, NoSuchBackup %v\n  told as %q",
				what, msg, Unsound(msg), Damaged(msg), OutOfReach(msg), NoSuchBackup(msg), Explain(msg))
		}
	}
}

// restic's restore summary uses files_restored / bytes_restored, not the
// files_done / bytes_done that backup uses.
func TestDecodeRestoreSummary(t *testing.T) {
	line := `{"message_type":"summary","seconds_elapsed":1200,"total_files":50002,"files_restored":50000,"files_skipped":2,"total_bytes":12000000000,"bytes_restored":12000000000,"bytes_skipped":4096}`

	ev, err := decode([]byte(line), KindRestore)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	s, ok := ev.(RestoreSummary)
	if !ok {
		t.Fatalf("got %T, want RestoreSummary", ev)
	}
	if s.FilesRestored != 50000 {
		t.Errorf("FilesRestored = %d, want 50000", s.FilesRestored)
	}
	if s.BytesRestored != 12000000000 {
		t.Errorf("BytesRestored = %d, want 12000000000", s.BytesRestored)
	}
	if s.Files != 50002 || s.Bytes != 12000000000 {
		t.Errorf("totals = %d/%d", s.Files, s.Bytes)
	}
	if s.Same != 2 || s.SameBytes != 4096 {
		t.Errorf("found as they were: %d/%d", s.Same, s.SameBytes)
	}
	if s.Duration != 1200*time.Second {
		t.Errorf("Duration = %v, want 1200s", s.Duration)
	}
}

// The same payload read as a backup summary must not be mistaken for one.
func TestRestoreSummaryIsNotABackupSummary(t *testing.T) {
	line := `{"message_type":"summary","files_restored":10,"bytes_restored":100}`

	if ev, _ := decode([]byte(line), KindRestore); func() bool { _, ok := ev.(RestoreSummary); return !ok }() {
		t.Error("KindRestore did not yield a RestoreSummary")
	}
	if ev, _ := decode([]byte(line), KindBackup); func() bool { _, ok := ev.(BackupSummary); return !ok }() {
		t.Error("KindBackup did not yield a BackupSummary")
	}
}

// A restore that reports metadata failures still produced correct data, so the
// distinction has to hold for the exact message restic emits when restoring a
// tree whose ACLs deny the current user a timestamp write.
func TestRealRestoreMetadataErrorIsClassified(t *testing.T) {
	const real = `failed to restore timestamp of "C:\\C\\Program Files (x86)": Access is denied.`
	if !IsMetadataError(real) {
		t.Error("the observed restic metadata error was classified as a data error")
	}
}
