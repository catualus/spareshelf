package restic

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A folder can have thousands of links that lead out of it, each of them a path of its own, and
// hundreds of things that it leaves out. restic gets both in files then, and reads some of what
// it is to leave out in another way there than on a command line.
func TestBackingUpMoreThanACommandLineHolds(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	letters, films := filepath.Join(tmp, "letters"), filepath.Join(tmp, "build", "films")
	file := func(dir, name string) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	paths, want := []string{letters}, []string{file(letters, "kept.txt"), file(letters, "$HOME.txt"), file(letters, "1.txt")}
	file(films, "nobody asked for this one.mkv")
	without := []string{"$TEMP.txt", "#1.txt", " blank.txt", "**/build/**", "**/Überblick/**"}
	for _, name := range []string{"$TEMP.txt", "#1.txt", " blank.txt", `build\a.o`, `Überblick\a.txt`} {
		file(letters, name)
	}
	long := strings.Repeat("a somewhat longer name, ", 5)
	for i := range 250 {
		film := file(films, fmt.Sprintf("%03d of the films, %s.mkv", i, long))
		paths, want = append(paths, film), append(want, film)
		without = append(without, fmt.Sprintf("**/%03d of what is left out, %s/**", i, long))
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}

	lists := t.TempDir()
	t.Setenv("TMP", lists)
	for name, list := range map[string][]string{"paths": paths, "patterns": without} {
		if size := len(strings.Join(list, " --exclude ")); size < 32767 {
			t.Fatalf("a command line holds these %s: %d characters", name, size)
		}
	}
	sum, err := repo.Backup(t.Context(), paths, BackupOptions{Excludes: without}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := repo.WalkSnapshot(t.Context(), sum.SnapshotID, func(e Entry) {
		if e.Type == "file" {
			got = append(got, LocalPath(e.Path))
		}
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		for _, p := range got {
			if !slices.Contains(want, p) {
				t.Errorf("%s was stored", p)
			}
		}
		for _, p := range want {
			if !slices.Contains(got, p) {
				t.Errorf("%s was not stored", p)
			}
		}
	}
	if left, _ := filepath.Glob(filepath.Join(lists, "spareshelf-*")); len(left) > 0 {
		t.Errorf("%v was left behind", left)
	}
}
