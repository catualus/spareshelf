package restic

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Patterns are left alone unless they match the folder being backed up, so
// the command line of an ordinary backup is what it always was.
func TestExcludesAreTiedToTheFolderOnlyWhenTheyMatchIt(t *testing.T) {
	photos := `D:\build\Photos`
	for _, c := range []struct {
		name            string
		patterns, paths []string
		want            []string
	}{
		{"an ordinary folder", []string{"**/build/**", "*.tmp"}, []string{`C:\Users\x\Documents`},
			[]string{"**/build/**", "*.tmp"}},
		{"a folder inside build", []string{"**/build/**", "*.tmp"}, []string{photos},
			[]string{`D:\build\Photos\**\build\**`, "*.tmp"}},
		{"build itself", []string{"**/build/**"}, []string{`D:\build`}, []string{`D:\build\**\build\**`}},
		{"each path of the source", []string{"**/build/**"}, []string{`C:\Music`, photos},
			[]string{`C:\Music\**\build\**`, `D:\build\Photos\**\build\**`}},
		{"a pair of names", []string{"**/vendor/bundle/**"}, []string{`C:\vendor\bundle\app`, `C:\vendor`},
			[]string{`C:\vendor\bundle\app\**\vendor\bundle\**`, `C:\vendor\**\vendor\bundle\**`}},
		{"a pair that begins with the folder's own name", []string{"**/vendor/bundle/**"}, []string{`C:\app\vendor`},
			[]string{`C:\app\vendor\**\vendor\bundle\**`}},
		{"half a pair elsewhere in the path", []string{"**/vendor/bundle/**"}, []string{`C:\vendor\app`},
			[]string{"**/vendor/bundle/**"}},
		{"a file kind", []string{"*.tmp"}, []string{`C:\old.tmp\docs`}, []string{`C:\old.tmp\docs\**\*.tmp`}},
		{"another case is another name to restic", []string{"**/build/**"}, []string{`D:\Build\Photos`},
			[]string{"**/build/**"}},
		{"glob characters in the path stay literal", []string{"**/build/**"}, []string{`D:\build\Keys [x]`},
			[]string{`D:\build\Keys [[]x]\**\build\**`}},
		{"a full path means one place already", []string{`D:\build\Photos\Raw`}, []string{photos},
			[]string{`D:\build\Photos\Raw`}},
		{"an exception is passed on", []string{"!**/build/keep/**"}, []string{photos}, []string{"!**/build/keep/**"}},
		{"a folder on a share", []string{"**/build/**"}, []string{`\\nas\build\Photos`}, []string{`nas\build\Photos\**\build\**`}},
		{"an ordinary folder on a share", []string{"**/build/**"}, []string{`\\nas\photos\2024`}, []string{"**/build/**"}},
	} {
		if got := scopedExcludes(c.patterns, c.paths); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q on %q\n got %q\nwant %q", c.name, c.patterns, c.paths, got, c.want)
		}
	}
}

// What restic really stores. Before patterns were tied to the folder, each of
// these backups held no files at all and finished as a success.
func TestAFolderNamedLikeASkippedOneIsStillBackedUp(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tmp := t.TempDir()
	r := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	put := func(rel string) {
		p := filepath.Join(tmp, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(`build\Photos [2026]\a.jpg`)
	put(`build\Photos [2026]\summer\b.jpg`)
	put(`build\Photos [2026]\build\made.o`) // in the folder, so still skipped
	put(`build\Photos [2026]\summer\build\made.o`)
	put(`old.tmp\letter.txt`)
	put(`old.tmp\~draft.tmp`)

	for _, c := range []struct {
		dir  string
		want []string
	}{
		{`build\Photos [2026]`, []string{"a.jpg", "summer/b.jpg"}},
		{`build`, []string{"Photos [2026]/a.jpg", "Photos [2026]/summer/b.jpg"}},
		{`old.tmp`, []string{"letter.txt"}},
	} {
		root := filepath.Join(tmp, c.dir)
		sum, err := r.Backup(ctx, []string{root}, BackupOptions{Excludes: []string{"**/build/**", "*.tmp"}}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		if err := r.WalkSnapshot(ctx, sum.SnapshotID, func(e Entry) {
			if e.Type == "file" {
				got = append(got, strings.TrimPrefix(e.Path, SnapshotPath(root)+"/"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("a backup of %s holds %q, want %q", c.dir, got, c.want)
		}
	}
}
