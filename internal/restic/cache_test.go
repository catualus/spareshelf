package restic

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Two that begin together on new storage: one reads the cache's version as the other has made the
// file for it and not written it yet. The storage said to be broken was only just being used.
func TestACacheThatAnotherIsJustMaking(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	r := localRepo(t, filepath.Join(dir, "storage"), "test")
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	letter := filepath.Join(dir, "letter.txt")
	if err := os.WriteFile(letter, []byte("dear all"), 0o600); err != nil {
		t.Fatal(err)
	}
	backUp := func() error {
		_, err := r.Backup(ctx, []string{letter}, BackupOptions{}, func(ev Event) {
			if e, ok := ev.(ErrorEvent); ok {
				t.Errorf("a backup told of %+v", e)
			}
		})
		return err
	}
	if err := backUp(); err != nil {
		t.Fatal(err)
	}
	made, err := filepath.Glob(filepath.Join(r.CacheDir, "*", "version"))
	if err != nil || len(made) != 1 {
		t.Fatalf("its version is in %q, %v", made, err)
	}

	for what, do := range map[string]func() error{
		"a backup":          backUp,
		"the list":          func() error { _, err := r.Snapshots(ctx); return err },
		"its ID":            func() error { _, err := r.ID(ctx); return err },
		"a folder":          func() error { _, err := r.Browse(ctx, "latest", dir); return err },
		"all of it":         func() error { _, err := r.BrowseAll(ctx, "latest"); return err },
		"one after another": func() error { return r.WalkSnapshot(ctx, "latest", func(Entry) {}) },
		"the names":         func() error { _, err := r.ListFiles(ctx, "latest"); return err },
		"a file": func() error {
			b, _, err := r.ReadFile(ctx, "latest", letter, 100)
			if err == nil && string(b) != "dear all" {
				t.Errorf("the file has %q", b)
			}
			return err
		},
		"a copy of it": func() error {
			return r.DumpTar(ctx, "latest", func(in io.Reader) error { _, err := io.Copy(io.Discard, in); return err })
		},
		"a key": func() error { return r.AddKey(ctx, "desk", "ann") },
	} {
		// Held open like this it can't be deleted, as while restic writes it.
		f, err := os.Create(made[0])
		if err != nil {
			t.Fatal(err)
		}
		written := make(chan error, 1)
		time.AfterFunc(400*time.Millisecond, func() {
			_, err := f.WriteString("1")
			written <- errors.Join(err, f.Close())
		})
		err = do()
		if werr := <-written; werr != nil {
			t.Error(werr)
		}
		if err != nil {
			t.Errorf("%s, as another one makes the cache: %v", what, err)
		}
	}
}

// The PC went off as the storage was used for the first time, and left the cache for it half
// made. Every run of restic failed over that, until somebody who knew deleted it by hand.
func TestACacheThatWasLeftHalfMadeIsMadeAgain(t *testing.T) {
	ctx := t.Context()
	r := localRepo(t, filepath.Join(t.TempDir(), "storage"), "test")
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	list := func(when string) {
		t.Helper()
		if _, err := r.Snapshots(ctx); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	}
	list("at first")
	made, err := filepath.Glob(filepath.Join(r.CacheDir, "*", "version"))
	if err != nil || len(made) != 1 {
		t.Fatalf("its version is in %q, %v", made, err)
	}
	version := func() string {
		b, err := os.ReadFile(made[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	was := version()
	for name, left := range map[string]string{"empty": "", "never written": "\x00"} {
		if err := os.WriteFile(made[0], []byte(left), 0o600); err != nil {
			t.Fatal(err)
		}
		list(name)
		if now := version(); now != was {
			t.Errorf("%s: it says %q now, not %q", name, now, was)
		}
	}

	// What is in it, and any other folder there, is none of this one's business.
	kept := filepath.Join(filepath.Dir(made[0]), "index", "kept")
	other := filepath.Join(r.CacheDir, "somebody else's", "version")
	for _, f := range []string{kept, other} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("2"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mendCaches(r.CacheDir)
	mendCaches(filepath.Join(r.CacheDir, "there is none here"))
	for _, f := range []string{kept, other, made[0]} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
}
