package coverage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// Asked only after restic has stored no files, so what matters is telling a
// folder that skips what it holds from one that holds nothing.
func TestNothingStoredNamesWhatWasSkipped(t *testing.T) {
	root := t.TempDir()
	raw := filepath.Join(root, "Raw")
	const some = "though it has files in it"
	for _, c := range []struct {
		name  string
		file  string
		skips []string
		want  string // what the message says, or "" for an empty folder
	}{
		{"a skipped name", `Old\build\plans.pdf`, []string{"**/build/**"}, "“build”"},
		{"a kind of file", `scan.tmp`, []string{"*.tmp"}, "“*.tmp”"},
		{"a folder by its full path", `Raw\a.dng`, []string{raw}, "Raw"},
		{"what Windows leaves", `desktop.ini`, config.DefaultExcludes(), ""},
		{"nothing at all", "", config.DefaultExcludes(), ""},
		{"what a restore was cut off with", `.filesync-restore-desk-1-1\C\film.mkv`, config.DefaultExcludes(), ""},
		// Written by hand, in shapes only restic reads. The run was a success
		// with no files in it, for as long as the pattern stayed.
		{"everything", `plan.dwg`, []string{"*"}, some},
		{"a kind with a wildcard", `plan.dwg`, []string{"*.dw?"}, some},
		{"names by their letters", `plan.dwg`, []string{"**/[a-z]*"}, some},
		{"an exception that excepts nothing", `plan.dwg`, []string{"*.dwg", "!keep.dwg"}, some},
	} {
		dir := filepath.Join(root, strings.ReplaceAll(c.name, " ", "-"))
		if filepath.IsAbs(c.skips[0]) {
			dir = root
		}
		if c.file != "" {
			write(t, filepath.Join(dir, c.file))
		}
		got := NothingStored(config.Source{Name: "Home", Excludes: c.skips}, []string{dir}, nil, Missed{})
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q; want it to say %q", c.name, got, c.want)
		}
	}
}

// A key that lives on a USB stick only is left out on purpose, by Spareshelf and
// not by the folder's list, so a folder with nothing else in it has nothing to
// store.
func TestAKeyOnUSBOnlyIsNotMissingFromABackup(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "keys", "id_ed25519")
	write(t, key)
	src := config.Source{Name: "Keys"}
	never := []string{strings.ToUpper(key)} // Windows: case is not identity
	if got := NothingStored(src, []string{dir}, never, Missed{}); got != "" {
		t.Errorf("a folder holding only a USB-only key: %q", got)
	}
	write(t, filepath.Join(dir, "notes.txt"))
	if got := NothingStored(src, []string{dir}, never, Missed{}); !strings.Contains(got, "Nothing in Keys was stored") {
		t.Errorf("with a file beside the key: %q", got)
	}
}

func TestHasFiles(t *testing.T) {
	root := t.TempDir()
	at := func(rel string) string { return filepath.Join(root, rel) }
	for _, f := range []string{
		`full\a\b\letter.txt`,
		`windows\Desktop.ini`, `windows\sub\Thumbs.db`, `windows\__MACOSX\x`,
	} {
		write(t, at(f))
	}
	if err := os.MkdirAll(at(`empty\a\b`), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		want bool
		gone bool
	}{
		{`full`, true, false},
		{`full\a\b\letter.txt`, true, false},
		{`windows\Desktop.ini`, true, false}, // named itself, so it is what was meant
		{`windows`, false, false},
		{`empty`, false, false},
		{`not there`, false, true},
	} {
		got, err := HasFiles(at(c.path))
		if got != c.want || errors.Is(err, fs.ErrNotExist) != c.gone || (err != nil) != c.gone {
			t.Errorf("HasFiles(%s) = %v, %v; want %v, gone %v", c.path, got, err, c.want, c.gone)
		}
	}
}

// A folder whose space was freed may keep what it skips, and that is nothing to tell anybody
// about. Whatever else is in it is in no backup.
func TestHasMore(t *testing.T) {
	root := t.TempDir()
	at := func(rel string) string { return filepath.Join(root, rel) }
	for _, f := range []string{
		`skipped\Desktop.ini`, `skipped\web\Node_Modules\a\x.js`, `skipped\scan.TMP`, `skipped\Raw\a.dng`, `skipped\.dropbox`,
		`skipped\.filesync-restore-desk-1-1\C\film.mkv`, `more\web\node_modules\x.js`, `more\web\index.html`,
		`named\node_modules`, // a file, which the pattern for a folder is not about
		`one.txt`,
	} {
		write(t, at(f))
	}
	skips := []string{"**/node_modules/**", "*.tmp", "**/.dropbox", at(`skipped\raw`)}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		paths string
		ctx   context.Context
		want  bool
	}{
		{"skipped", t.Context(), false},
		{"more", t.Context(), true},
		{"skipped more", t.Context(), true},
		{"named", t.Context(), true},
		{"one.txt", t.Context(), true},
		{"gone", t.Context(), false},
		{"more", over, false},
	} {
		var paths []string
		for p := range strings.FieldsSeq(c.paths) {
			paths = append(paths, at(p))
		}
		if got := HasMore(c.ctx, paths, skips); got != c.want {
			t.Errorf("in %s, with %v, there is more: %v", c.paths, c.ctx.Err(), got)
		}
	}
}

// What cannot be read is not the same as what is not there: one of them says
// the stored copy is the last one.
func TestHasFilesSaysWhatItCouldNotRead(t *testing.T) {
	shut := filepath.Join(os.Getenv("SystemDrive")+`\`, "System Volume Information")
	if _, err := os.ReadDir(shut); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Skip("no folder here that cannot be read")
	}
	if has, err := HasFiles(shut); has || err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("HasFiles(%s) = %v, %v; want an error that is not “not there”", shut, has, err)
	}
}
