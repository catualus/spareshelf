package online_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/catualus/spareshelf/internal/online"
	"github.com/catualus/spareshelf/internal/online/onlinetest"
)

func TestWhatIsOnlyOnline(t *testing.T) {
	dir := t.TempDir()
	onlinetest.Folder(t, dir)
	onlinetest.File(t, filepath.Join(dir, "film.bin"), 5<<20)
	onlinetest.FolderIn(t, filepath.Join(dir, "sub"))
	onlinetest.File(t, filepath.Join(dir, "sub", "deep.bin"), 7)
	for _, name := range []string{"plain.txt", "here.txt", "gone.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("here"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	onlinetest.Here(t, filepath.Join(dir, "here.txt"))
	onlinetest.TakeOff(t, filepath.Join(dir, "gone.txt"))
	for name, want := range map[string]bool{
		"film.bin": true, `sub\deep.bin`: true, "gone.txt": true, "plain.txt": false, "here.txt": false, "sub": false,
	} {
		p := filepath.Join(dir, name)
		// As a walk has it, which is from the listing of the folder, and as it is asked for itself.
		all, err := os.ReadDir(filepath.Dir(p))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			if e.Name() != filepath.Base(p) {
				continue
			}
			if info, err := e.Info(); err != nil || online.Only(info) != want {
				t.Errorf("%s in its folder: %v, %v", name, online.Only(info), err)
			}
		}
		if info, err := os.Lstat(p); err != nil || online.Only(info) != want {
			t.Errorf("%s: %v, %v", name, online.Only(info), err)
		}
	}
	if online.Only(nil) {
		t.Error("nothing at all is online")
	}
}
