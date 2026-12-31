package maintenance

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// Before a cleanup takes a file away of which something is still needed, it stores
// that again. Where there is no room for it, what can go without has to go first, or
// storage that is full once is full for good.
func TestACleanupOfFullStorage(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	root, tmp := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "space"), 0o755); err != nil {
		t.Fatal(err)
	}
	held := func() (n int64) {
		t.Helper()
		err := filepath.WalkDir(root, func(_ string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return nil // gone since, as a lock is
			}
			if info, err := e.Info(); err == nil {
				n += info.Size()
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	var quota, refused atomic.Int64
	endpoint := storagetest.InFront(t, storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRET", root),
		func(r *http.Request, _, _ string) int {
			if most := quota.Load(); most > 0 && r.Method == http.MethodPut && held()+r.ContentLength > most {
				refused.Add(1)
				return http.StatusForbidden
			}
			return 0
		})
	repo := &restic.Repo{Binary: testRepo(t).Binary, URL: "s3:" + endpoint + "/space/spareshelf", Backend: "s3", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test"),
		Account: func() (restic.Account, error) { return restic.Account{Name: "KEYID", Secret: "SECRET"}, nil }}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	file := func(name string, size int) string {
		t.Helper()
		data := make([]byte, size)
		rand.Read(data)
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	backup := func(paths ...string) string {
		t.Helper()
		sum, err := repo.Backup(t.Context(), paths, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	letters := file("letters", 2*mib)
	both := backup(letters, file("photos", 2*mib)) // which go into one file there
	kept := backup(letters)
	film := backup(file("film", 5*mib))

	quota.Store(held() + mib/2)
	before := held()
	res := Delete(t.Context(), repo, Window{Direct: true}, []string{both, film}, "5G", nil)
	if err := res.Err(); err != nil || !res.Began || !res.Closed {
		t.Fatalf("%+v", res)
	}
	if refused.Load() == 0 {
		t.Error("there was room for everything, so this shows nothing")
	}
	if freed := before - held(); freed < 5*mib {
		t.Errorf("%d bytes came free", freed)
	}
	snaps, err := repo.Snapshots(t.Context())
	if err != nil || len(snaps) != 1 || snaps[0].ID != kept {
		t.Errorf("what is left: %+v, %v", snaps, err)
	}
	if err := repo.AllThere(t.Context(), nil, func(restic.Event) {}); err != nil {
		t.Errorf("what is left is not whole: %v", err)
	}

	// Now there is room again, and the rest of it goes as well.
	if res := Prune(t.Context(), repo, Window{Direct: true}, Plan{}, "5G", nil); res.Err() != nil {
		t.Errorf("%+v", res)
	}
	if left := held(); left > 3*mib {
		t.Errorf("%d bytes are left of 2 MiB of letters", left)
	}

	// Something else can be wrong, and then that is what is said.
	repo.Password = restic.StaticPassword("another")
	if err := Prune(t.Context(), repo, Window{Direct: true}, Plan{}, "5G", nil).Err(); err == nil ||
		restic.Explain(err.Error()) != restic.Explain(errors.New("wrong password").Error()) {
		t.Errorf("with another password: %v", err)
	}
}
