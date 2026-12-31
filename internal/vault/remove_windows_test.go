package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// heldOpen has another program hold a file, which lets others do with it what share says.
func heldOpen(t *testing.T, path string, share uint32) (letGo func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	open := true
	letGo = func() {
		if open {
			windows.CloseHandle(h)
		}
		open = false
	}
	t.Cleanup(letGo)
	return letGo
}

// A key leaves this PC whole or not at all. One that another program had open stayed there full
// of zeros, passed for a newer key and went to the stick in place of the real one. Of a folder
// with a read-only file in it, the files before that one were gone.
func TestAKeyLeavesThisPCWholeOrNotAtAll(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	key, folder := filepath.Join(dir, "keys", "recovery.key"), filepath.Join(dir, "keys", "servers")
	put := map[string]string{
		key:                               "DUMMY RECOVERY KEY\n",
		filepath.Join(folder, "a.pem"):    "DUMMY A\n",
		filepath.Join(folder, "b.pem"):    "DUMMY B, READ-ONLY\n",
		filepath.Join(folder, "c", "c.p"): "DUMMY C\n",
	}
	for p, body := range put {
		write(t, p, body)
	}
	readOnly := filepath.Join(folder, "b.pem")
	if err := os.Chmod(readOnly, 0o400); err != nil {
		t.Fatal(err)
	}
	v := &config.KeyVault{Items: []config.KeyItem{
		{ID: "recovery", Name: "recovery key", Path: key, USBOnly: true},
		{ID: "servers", Name: "server keys", Path: folder, USBOnly: true},
	}}
	stick := repoAt(t, resticBin(t), filepath.Join(dir, "stick"), "pw", nil)
	res, err := Write(ctx, stick, v.Items, WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	v.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Label: "A", Snapshot: res.Snapshot, At: time.Now(), Items: res.Items})
	untouched := func(t *testing.T) {
		t.Helper()
		for p, body := range put {
			if got, err := os.ReadFile(p); err != nil || string(got) != body {
				t.Errorf("%s has %q in it (%v), want %q", p, got, err, body)
			}
		}
		if n := names(t, filepath.Dir(key)); len(n) != 2 {
			t.Errorf("beside them is %v", n)
		}
	}

	letGo := heldOpen(t, key, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err := RemoveFromPC(ctx, v, "recovery", stick); err == nil || !strings.Contains(err.Error(), "close that and try again") {
		t.Errorf("a key that another program has open was to be removed, and it says %v", err)
	}
	untouched(t)
	letGo()

	letGo = heldOpen(t, filepath.Join(folder, "c", "c.p"), windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err := RemoveFromPC(ctx, v, "servers", stick); err == nil || !strings.Contains(err.Error(), "close that and try again") {
		t.Errorf("a folder of which another program has a file open was to be removed, and it says %v", err)
	}
	untouched(t)
	letGo()

	if err := RemoveFromPC(ctx, v, "servers", stick); err != nil {
		t.Errorf("a folder with a read-only key in it: %v", err)
	}
	if n := names(t, filepath.Dir(key)); len(n) != 1 {
		t.Errorf("after the folder there is %v", n)
	}

	// Moved, and then held by a virus scanner.
	letGo = heldOpen(t, key, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
	err = RemoveFromPC(ctx, v, "recovery", stick)
	still, ok := errors.AsType[*StillThereError](err)
	if !ok || !fileThere(still.At) || fileThere(key) {
		t.Fatalf("a key that could be moved and not deleted: %v", err)
	}
	st := Check(v, nil)
	if is := st.Items[0]; is.State != StateWarn || !strings.Contains(strings.Join(is.Problems, " "), still.At) || is.OnPC {
		t.Errorf("of what is left it says %+v", is)
	}
	if said := strings.Join(st.Summary, " "); said != "Not all off this PC yet: recovery key." {
		t.Errorf("in short it says %q", said)
	}
	// No backup of the folder has it, wherever that goes to.
	for _, guard := range []func(*restic.Repo){
		func(r *restic.Repo) { r.Never = []string{key} },
		func(r *restic.Repo) { r.Aside = []string{key} },
	} {
		write(t, filepath.Join(filepath.Dir(key), "notes.txt"), "notes")
		repo := repoAt(t, stick.Binary, filepath.Join(t.TempDir(), "repo"), "pw", nil)
		guard(repo)
		if err := repo.Init(ctx); err != nil {
			t.Fatal(err)
		}
		sum, err := repo.Backup(ctx, []string{filepath.Dir(key)}, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		if entries, err := Contents(ctx, repo, sum.SnapshotID); err != nil || len(entries) != 1 {
			t.Errorf("a backup has %v (%v), and only the notes should be in it", paths(entries), err)
		}
	}
	if _, err := FinishRemoval(key); err == nil || !fileThere(still.At) {
		t.Errorf("it is still held, and it says %v", err)
	}
	letGo()
	if did, err := FinishRemoval(key); err != nil || len(did) != 1 || fileThere(still.At) {
		t.Errorf("once it is let go of: %v, %v", did, err)
	}
	if st := Check(v, nil); st.State != StateOK {
		t.Errorf("after that it says %v", st.Summary)
	}
}

// A removal that was cut off is gone on with. What somebody has named like that is theirs.
func TestARemovalThatWasCutOffIsFinished(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "Keys [x]", "id")
	write(t, key+sufRemoving+"0123456789ab", "\x00\x00\x00\x00")
	write(t, filepath.Join(key+sufRemoving+"ba9876543210", "sub", "one.pem"), "DUMMY")
	mine := []string{key + sufRemoving + "tomorrow", key + sufRemoving + "2026", key + "2" + sufRemoving + "0123456789ab"}
	for _, p := range append(mine, key) {
		write(t, p, "mine")
	}
	did, err := FinishRemoval(key)
	if err != nil || len(did) != 2 {
		t.Errorf("it did %v, %v", did, err)
	}
	if n := names(t, filepath.Dir(key)); len(n) != 4 {
		t.Errorf("there is %v now", n)
	}
	if did, err := FinishRemoval(filepath.Join(dir, "not there", "id")); err != nil || did != nil {
		t.Errorf("where there is no folder it did %v, %v", did, err)
	}
}

// What changes while the stick is read is not on it, and stays.
func TestAKeyThatChangesWhileTheStickIsReadStays(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	folder := filepath.Join(dir, "servers")
	write(t, filepath.Join(folder, "a.pem"), "DUMMY A\n")
	v := &config.KeyVault{Items: []config.KeyItem{{ID: "servers", Name: "server keys", Path: folder, USBOnly: true}}}
	stick := repoAt(t, resticBin(t), filepath.Join(dir, "stick"), "pw", nil)
	if _, err := Write(ctx, stick, v.Items, WriteOptions{USB: true, Create: true}); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(folder, "new.pem")
	runs, password := 0, stick.Password
	stick.Password = func() (string, error) {
		if runs++; runs == 2 { // first it lists the copies, and now it reads the one that is compared
			write(t, added, "DUMMY NEW\n")
		}
		return password()
	}
	err := RemoveFromPC(ctx, v, "servers", stick)
	if err == nil || !strings.Contains(err.Error(), "changed while the stick was read") || runs != 2 {
		t.Errorf("a key was added while the stick was read, and after %d runs it says %v", runs, err)
	}
	if !fileThere(added) || !fileThere(filepath.Join(folder, "a.pem")) {
		t.Error("it is not all there any more")
	}
}

func fileThere(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
