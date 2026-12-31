package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// overShare is dir by the name of a share of this PC, on which no other has to be asked.
func overShare(t *testing.T, dir string) string {
	t.Helper()
	letter, rest, _ := strings.Cut(dir, ":")
	p := `\\localhost\` + letter + `$` + rest
	if _, err := os.Stat(p); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	return p
}

// deletable is a folder for a restore from C:\Users, whose copy nobody but an administrator may
// delete before it has other permissions.
func deletable(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { _ = exec.Command("icacls", dir, "/reset", "/T", "/C", "/Q").Run() })
	return dir
}

// files is what there is in dir and below it, each by its path from there and with what is in it.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			t.Error(err)
		} else if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Error(err)
			}
			got[filepath.ToSlash(strings.TrimPrefix(p[len(dir):], `\`))] = string(b)
		}
		return nil
	})
	return got
}

// A folder on a share is backed up and comes back as one on a drive does. restic has the share as
// one name with backslashes in it, and takes those for a pattern in one place and for a way out of
// the target in another.
func TestAFolderOnAShare(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	put := func(rel, body string) {
		t.Helper()
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(`build\Photos [2026]\a.jpg`, "a")
	put(`build\Photos [2026]\summer\b.jpg`, "bb")
	put(`build\Photos [2026]\build\made.o`, "skipped, though it is right in the folder")
	put(`build\Photos [2026]\summer\build\made.o`, "skipped")
	put(`keys\id`, "a key")
	put(`keys\id.before-restore`, "what was there before it came back")
	put(`keys\old\id.before-restore-2`, "and further down")
	put(`letters\c.txt`, "ccc")

	photos, keys := overShare(t, filepath.Join(tmp, `build\Photos [2026]`)), overShare(t, filepath.Join(tmp, "keys"))
	letters := filepath.Join(tmp, "letters")
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test"), Aside: []string{keys}}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	paths := []string{photos, letters, keys}
	sum, err := repo.Backup(t.Context(), paths, BackupOptions{Excludes: []string{"**/build/**"}}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}

	at := map[string]string{
		SnapshotPath(photos) + "/a.jpg":        "a",
		SnapshotPath(photos) + "/summer/b.jpg": "bb",
		SnapshotPath(keys) + "/id":             "a key",
		SnapshotPath(letters) + "/c.txt":       "ccc",
	}
	stored := map[string]bool{}
	if err := repo.WalkSnapshot(t.Context(), sum.SnapshotID, func(e Entry) {
		if e.Type == "file" {
			stored[e.Path] = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	for p := range at {
		if !stored[p] {
			t.Errorf("the backup has no %s", p)
		}
		delete(stored, p)
	}
	for p := range stored {
		t.Errorf("the backup has %s, which was to be left out", p)
	}

	// Where each of them is in a restore. A share is below its server there, as in Windows.
	where := func(p string) string { return strings.TrimLeft(strings.ReplaceAll(p, `\`, "/"), "/") }
	for _, c := range []struct {
		name  string
		items []string
		want  []string
	}{
		{"all of it", Tops(paths), []string{photos + "/a.jpg", photos + "/summer/b.jpg", keys + "/id", letters + "/c.txt"}},
		{"a file on the share", []string{photos + `\a.jpg`}, []string{photos + "/a.jpg"}},
		{"a folder of each", []string{photos + `\summer`, letters}, []string{photos + "/summer/b.jpg", letters + "/c.txt"}},
		{"a file of the drive", []string{letters + `\c.txt`}, []string{letters + "/c.txt"}},
		{"and what the backup does not have", []string{letters + `\c.txt`, `Q:\of a drive\d.txt`, `\\nas\of a share\e.txt`},
			[]string{letters + "/c.txt"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var items []string
			for _, p := range c.items {
				items = append(items, SnapshotPath(p))
			}
			want := map[string]string{}
			var size int64
			for _, p := range c.want {
				p = SnapshotPath(p)
				want[where(p)], size = at[p], size+int64(len(at[p]))
			}
			dest := deletable(t)
			var last Status
			// On the way down there is C:\Users, of whose copy nobody but an administrator may
			// set the date. That is no reason for anything not to come back.
			dates := 0
			none := func(ev Event) {
				switch e := ev.(type) {
				case ErrorEvent:
					if !IsMetadataError(e.Message) {
						t.Errorf("%+v", e)
					}
					dates++
				case Status:
					last = e
				}
			}
			sum1, err := repo.Restore(t.Context(), sum.SnapshotID, dest, RestoreOptions{Include: items}, none)
			if sum1 == nil || err != nil && dates == 0 {
				t.Fatal(err)
			}
			got := files(t, dest)
			for p, body := range want {
				if got[p] != body {
					t.Errorf("%s came back as %q, and was %q", p, got[p], body)
				}
				delete(got, p)
			}
			for p := range got {
				t.Errorf("%s came back as well", p)
			}
			if sum1.Bytes != size || sum1.BytesRestored != size {
				t.Errorf("%d bytes of %d, and there are %d", sum1.BytesRestored, sum1.Bytes, size)
			}
			if last.Bytes > size || last.BytesDone > last.Bytes { // it does not always say how far it got at the very end
				t.Errorf("the last it said on the way was %d bytes of %d, and there are %d", last.BytesDone, last.Bytes, size)
			}

			// What is not as the backup has it goes by its path in the backup.
			other := SnapshotPath(c.want[0])
			if err := os.WriteFile(filepath.Join(dest, filepath.FromSlash(other)), []byte("?"), 0o600); err != nil {
				t.Fatal(err)
			}
			unlike, _, err := repo.Compare(t.Context(), sum.SnapshotID, dest, items, none)
			if err != nil || len(unlike) != 1 || unlike[0].Path != other || unlike[0].Size != int64(len(at[other])) || unlike[0].Gone {
				t.Errorf("only %s is not as it was, and it says %+v (%v)", other, unlike, err)
			}
			if err := os.Remove(filepath.Join(dest, filepath.FromSlash(other))); err != nil {
				t.Fatal(err)
			}
			unlike, _, err = repo.Compare(t.Context(), sum.SnapshotID, dest, items, none)
			if err != nil || len(unlike) != 1 || unlike[0].Path != other || !unlike[0].Gone {
				t.Errorf("only %s is gone, and it says %+v (%v)", other, unlike, err)
			}
		})
	}
}

// What did not come back is named by its path in the backup, from a share as well.
func TestWhatDoesNotComeBackFromAShare(t *testing.T) {
	bin, tmp := resticHere(t), t.TempDir()
	src := filepath.Join(tmp, "letters")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("dear all"), 0o600); err != nil {
		t.Fatal(err)
	}
	from := overShare(t, src)
	repo := &Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: StaticPassword("test")}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(t.Context(), []string{from, src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	// Of its content there is nothing any more, so of neither place it can come back.
	packs, _ := filepath.Glob(filepath.Join(tmp, "repo", "data", "*", "*"))
	for _, p := range packs {
		_ = os.Chmod(p, 0o600)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, len(b)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var named []string
	_, err = repo.Restore(t.Context(), sum.SnapshotID, deletable(t), RestoreOptions{Include: Tops([]string{from, src})}, func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok {
			named = append(named, e.Item)
		}
	})
	if err == nil {
		t.Error("nothing of it can be read, and it says that all is well")
	}
	for _, p := range []string{SnapshotPath(from) + "/a.txt", SnapshotPath(src) + "/a.txt"} {
		if !slices.Contains(named, p) {
			t.Errorf("%s did not come back, and it names %q", p, named)
		}
	}
}

// Each drive and each share by itself, in the order in which they are first there.
func TestTops(t *testing.T) {
	got := Tops([]string{`C:\Users\ann\Documents`, `\\nas\photos\2024`, `c:\Music`, `\\nas\photos`, `\\nas\music\old`, `D:\`})
	if want := []string{"/C", `/\\nas\photos`, "/c", `/\\nas\music`, "/D"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
