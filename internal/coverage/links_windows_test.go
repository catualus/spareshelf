package coverage

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
)

// junction makes a link to a folder as anybody can in Windows, and as programs that move
// folders to another drive leave them behind.
func junction(t *testing.T, target, name string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink %s: %v %s", name, err, out)
	}
}

func same(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// Only the first link by name was seen: SkipDir, said of a link, skips the rest of the
// folder it is in, with every link and folder after it.
func TestEveryLinkInAFolderIsFollowed(t *testing.T) {
	base := t.TempDir()
	docs := filepath.Join(base, "Documents")
	write(t, filepath.Join(docs, "letter.txt"))
	want := []string{docs}
	for name, in := range map[string]string{"Archive": docs, "Photos": docs, "Recordings": filepath.Join(docs, "Work", "2026")} {
		target := filepath.Join(base, "elsewhere", name)
		write(t, filepath.Join(target, "kept.txt"))
		if err := os.MkdirAll(in, 0o755); err != nil {
			t.Fatal(err)
		}
		junction(t, target, filepath.Join(in, name))
		want = append(want, target)
	}
	if got, _ := expand(t, []string{docs}); !same(got, want) {
		t.Errorf("handed over %q, want %q", got, want)
	}
}

// Windows puts three hidden links into everybody's Documents, which lead to the folders
// beside it. Whoever wants those backed up has them on the list. One whose backups have had
// their music so far keeps it.
func TestWindowsOwnLinksAreNotFollowed(t *testing.T) {
	base := t.TempDir()
	docs, music, archive := filepath.Join(base, "Documents"), filepath.Join(base, "Music"), filepath.Join(base, "Archive")
	write(t, filepath.Join(docs, "letter.txt"))
	write(t, filepath.Join(music, "song.mp3"))
	write(t, filepath.Join(archive, "old.txt"))
	junction(t, music, filepath.Join(docs, "My Music"))
	junction(t, archive, filepath.Join(docs, "Old things"))
	own, err := syscall.UTF16PtrFromString(filepath.Join(docs, "My Music"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetFileAttributes(own, syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM); err != nil {
		t.Fatal(err)
	}

	if got, _ := expand(t, []string{docs}); !same(got, []string{docs, archive}) {
		t.Errorf("handed over %q, want Documents and what somebody's own link leads to", got)
	}
	if got, _ := expand(t, []string{docs}, docs, music); !same(got, []string{docs, archive, music}) {
		t.Errorf("handed over %q, want the music as well, which is in the backups so far", got)
	}
	for _, l := range Scan(listed(docs), nil) {
		if l.Gap() {
			t.Errorf("nobody has to be told of %s, which Windows made", l.Path)
		}
	}
}

// A drive that dies takes what a link leads to along. Without a word, that went from every
// backup, and each of them counted as whole.
func TestWhatALinkLedToIsMissed(t *testing.T) {
	base := t.TempDir()
	docs, photos := filepath.Join(base, "Documents"), filepath.Join(base, "Photos")
	write(t, filepath.Join(docs, "letter.txt"))
	write(t, filepath.Join(photos, "beach.jpg"))
	junction(t, photos, filepath.Join(docs, "Photos"))
	junction(t, filepath.Join(base, "never was"), filepath.Join(docs, "Dead for years"))
	had, _ := expand(t, []string{docs})
	if !same(had, []string{docs, photos}) {
		t.Fatalf("handed over %q at first", had)
	}

	if err := os.Rename(photos, photos+" away"); err != nil {
		t.Fatal(err)
	}
	got, followed := expand(t, []string{docs}, had...)
	if !same(got, had) {
		t.Errorf("handed over %q, want the photos as well, for restic to say that they are missing", got)
	}
	if len(followed) != 1 || !followed[0].Gone {
		t.Errorf("followed %+v, want the one link, whose target is gone", followed)
	}
	if got, _ := expand(t, []string{docs}); !same(got, []string{docs}) {
		t.Errorf("handed over %q, though no backup has ever had what is missing", got)
	}
}

// Of two links of which one leads to a folder in the other's, the smaller one came first by
// name, and the rest of the larger was left out for being “around” it.
func TestTheLargerOfTwoIsFollowed(t *testing.T) {
	base := t.TempDir()
	docs, photos := filepath.Join(base, "Documents"), filepath.Join(base, "Photos")
	write(t, filepath.Join(docs, "letter.txt"))
	write(t, filepath.Join(photos, "old.jpg"))
	write(t, filepath.Join(photos, "2024", "beach.jpg"))
	junction(t, filepath.Join(photos, "2024"), filepath.Join(docs, "Best of"))
	junction(t, photos, filepath.Join(docs, "Photos"))
	junction(t, filepath.Join(photos, "2024"), filepath.Join(docs, "The same again"))
	got, followed := expand(t, []string{docs})
	if !same(got, []string{docs, photos}) || len(followed) != 1 {
		t.Errorf("handed over %q by %d links, want all the photos, once", got, len(followed))
	}
}

// By whatever drive or computer it lies on, each target is handed over once, and none that is
// in another.
func TestWhichLinksAreFollowed(t *testing.T) {
	for name, c := range map[string]struct{ own, links, had, want []string }{
		"a whole drive":           {[]string{`C:\Docs`}, []string{`E:\Photos`, `E:\`, `e:\photos\2024`}, nil, []string{`E:\`}},
		"of a folder on it":       {[]string{`E:\`}, []string{`e:\Photos`, `D:\Films`}, nil, []string{`D:\Films`}},
		"another computer":        {[]string{`C:\Docs`}, []string{`\\nas\films\new`, `\\nas\films`, `\\nas\filmsets`}, nil, []string{`\\nas\films`, `\\nas\filmsets`}},
		"beside, not in":          {[]string{`C:\Docs`}, []string{`C:\Docs and more`, `C:\Doc`}, nil, []string{`C:\Docs and more`, `C:\Doc`}},
		"around it":               {[]string{`C:\Users\ann\Docs`}, []string{`C:\Users\ann`, `C:\`, `C:\Users\ann\Music`}, nil, []string{`C:\Users\ann\Music`}},
		"written in another case": {[]string{`C:\Docs`}, []string{`D:\Films`, `d:\FILMS\`}, nil, []string{`D:\Films`}},
		"gone":                    {[]string{`C:\Docs`}, []string{`X:\Gone`, `X:\Never was`}, []string{`c:\docs`, `x:\gone`}, []string{`X:\Gone`}},
	} {
		var links []Link
		for _, target := range c.links {
			links = append(links, Link{Path: target, Target: target, Holds: target[0] != 'X', Gone: target[0] == 'X'})
		}
		if got, followed := follow(c.own, links, c.had); !slices.Equal(got, slices.Concat(c.own, c.want)) || len(followed) != len(c.want) {
			t.Errorf("%s: handed over %q, want %q", name, got[len(c.own):], c.want)
		}
	}

	// As a mod manager leaves them in a game's folder, one for each file.
	var links []Link
	for i := range 50_000 {
		links = append(links, Link{Target: fmt.Sprintf(`E:\Mods\%d\textures\%d.dds`, i/100, i), Holds: true})
	}
	began := time.Now()
	if got, _ := follow([]string{`C:\Game`}, links, nil); len(got) != 1+len(links) {
		t.Errorf("handed over %d of %d", len(got)-1, len(links))
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("%d links took %v", len(links), took)
	}
}

// listed is settings with these folders on the list, by their own names. One is archived when
// it says so.
func listed(paths ...string) *config.Config {
	cfg := &config.Config{
		Repos:      []config.Repo{{Name: "NAS", URL: `\\localhost\nowhere`}},
		Categories: []config.Category{{ID: "c", Name: "Things", Repo: "NAS", Schedule: "@daily"}},
	}
	for _, p := range paths {
		name := filepath.Base(p)
		cfg.Sources = append(cfg.Sources, config.Source{ID: name, Name: name, Category: "c", Paths: []string{p},
			Enabled: true, Archived: name == "Archived"})
	}
	return cfg
}

// Whatever a link leads to that is handed to restic for no folder at all has to be named,
// for whichever reason it is not.
func TestWhatNothingBacksUpIsNamed(t *testing.T) {
	base := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{base}, parts...)...) }
	for _, f := range []string{at("Documents", "letter.txt"), at("Photos", "beach.jpg"), at("Films", "one.mkv"),
		at("Big", "Work", "plan.txt"), at("Big", "rest.txt"), at("Left", "new.jpg"), at("Archived", "link lies here.txt")} {
		write(t, f)
	}
	junction(t, at("Photos"), at("Documents", "Photos"))
	junction(t, at("Films"), at("Photos", "Films"))      // in what the first one leads to
	junction(t, at("Big"), at("Documents", "Big"))       // around a folder that is backed up
	junction(t, at("Left"), at("Archived", "Left here")) // in a folder whose space was freed
	junction(t, at("Photos"), at("Archived", "Photos"))  // which “Documents” takes along
	junction(t, at("Documents"), at("Documents", "Me"))  // round in a circle

	cfg := listed(at("Documents"), at("Archived"))
	cfg.Sources[0].Paths = append(cfg.Sources[0].Paths, at("Big", "Work"))
	var gaps []string
	for _, l := range Scan(cfg, nil) {
		if l.Gap() {
			gaps = append(gaps, l.Target)
			if l.Files == 0 || l.Bytes == 0 {
				t.Errorf("%s: %d files, %d bytes", l.Path, l.Files, l.Bytes)
			}
		}
	}
	if want := []string{at("Films"), at("Big"), at("Left")}; !same(gaps, want) {
		t.Errorf("named %q, want %q", gaps, want)
	}
}
