package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestLicencesInThePage(t *testing.T) {
	mods := []part{{name: wails + " v1", text: "Wails' text", module: wails}}
	got, err := fromPage([]byte(`[{"name":"one","version":"1.0","text":"MIT\r\nby one\n"},
		{"name":"@wailsio/runtime","version":"2.0","text":""}]`), mods)
	if err != nil || len(got) != 2 || got[0].text != "MIT\nby one" || got[1].text != "Wails' text" {
		t.Errorf("got %+v, %v", got, err)
	}
	for what, list := range map[string]string{
		"a package without a licence": `[{"name":"other","version":"1.0","text":" "}]`,
		"an empty list":               `[]`,
		"no list":                     `<html>`,
	} {
		if got, err := fromPage([]byte(list), mods); err == nil {
			t.Errorf("%s was taken: %+v", what, got)
		}
	}
	if _, err := fromPage([]byte(`[{"name":"@wailsio/runtime","version":"2.0"}]`), nil); err == nil {
		t.Error("the page's part of Wails was taken without the licence of Wails")
	}
}

func TestLicenceInAFolder(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"LICENSE.md": "the licence", "PATENTS": "the patents", "NOTICE": "",
		"license.go": "package x", "licensing": "no", "README.md": "no",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := licenceIn(dir); err != nil || got != "the licence\n\nthe patents" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestTheSameTextIsThereOnce(t *testing.T) {
	got := document([]part{{name: "a 1", text: "same"}, {name: "b 2", text: "other"}, {name: "c 3", text: "same"}},
		[]part{{name: "d 4", text: "restic's"}})
	if strings.Count(got, "\nsame\n") != 1 || !strings.Contains(got, "a 1\nc 3\n") || !strings.Contains(got, "\nother\n") {
		t.Errorf("got:\n%s", got)
	}
	if ours, theirs, ok := strings.Cut(got, " In restic "); !ok || strings.Contains(ours, "d 4") || !strings.Contains(theirs, "d 4\n") {
		t.Errorf("restic's parts are not in a half of their own:\n%s", got)
	}
}

func TestTheLicenceAtTheHeadOfAFile(t *testing.T) {
	got, err := atItsHead("// Copyright Ann\r\n//\r\n//   as is,\r\n// DEALINGS IN THE SOFTWARE.\r\n// what it does\r\ncode()")
	if err != nil || got != "Copyright Ann\n\nas is,\nDEALINGS IN THE SOFTWARE." {
		t.Errorf("got %q, %v", got, err)
	}
	got, err = atItsHead("// Code from ann\n/*\nCopyright Ann\n\nas is, DEALINGS IN THE\nSOFTWARE.\n*/\npackage x")
	if err != nil || got != "Copyright Ann\n\nas is, DEALINGS IN THE\nSOFTWARE." {
		t.Errorf("of a block it got %q, %v", got, err)
	}
	for _, without := range []string{"// what it does\ncode()\n// DEALINGS IN THE SOFTWARE.", "/*\nwhat it does\n*/\nSOFTWARE."} {
		if got, err := atItsHead(without); err == nil {
			t.Errorf("a file without one gave %q", got)
		}
	}
}

// Wails has files by others among its own, and no licence beside them.
func TestWhatIsCopiedIntoWails(t *testing.T) {
	dir, err := goSays(".", "list", "-m", "-f", "{{.Dir}}", wails)
	if err != nil {
		t.Fatal(err)
	}
	got, err := copiedInto(dir[0])
	if err != nil || len(got) != 5 {
		t.Fatalf("%+v, %v", got, err)
	}
	for i, whose := range []string{"2015 Erik Dubbelboer", "The w32 Authors", "2019 winc Authors", "Ato Araki", "Yasuhiro Matsumoto"} {
		if !strings.Contains(got[i].text, whose) || !strings.Contains(got[i].text, "THE SOFTWARE") && !strings.Contains(got[i].text, "THIS SOFTWARE") {
			t.Errorf("%s has the text %q", got[i].name, got[i].text)
		}
	}
	if got, err := copiedInto(t.TempDir()); err == nil {
		t.Errorf("without the files it got %+v", got)
	}
}

func TestResticHasToBeWhatIsPinned(t *testing.T) {
	info := &debug.BuildInfo{Main: debug.Module{Path: "restic", Version: "(devel)"},
		Deps: []*debug.Module{{Path: "a", Version: "v1"}, {Path: "b", Version: "v2"}}}
	mods := func(more ...part) []part {
		return append([]part{{module: "restic", version: "v0.20.0"}, {module: "a", version: "v1"}, {name: "a/folder"}}, more...)
	}
	if err := sameModules(info, mods(part{module: "b", version: "v2"})); err != nil {
		t.Errorf("the same modules: %v", err)
	}
	for what, got := range map[string][]part{
		"one that nobody looked at": mods(),
		"another version":           mods(part{module: "b", version: "v3"}),
		"one that isn't in it":      mods(part{module: "b", version: "v2"}, part{module: "c", version: "v1"}),
	} {
		if sameModules(info, got) == nil {
			t.Errorf("%s was taken", what)
		}
	}
	if sameModules(&debug.BuildInfo{}, nil) == nil {
		t.Error("a program that says nothing was taken")
	}
}

func TestWhereTheSourceIs(t *testing.T) {
	const want = "https://proxy.golang.org/github.com/!some!one/lib/v2/@v/v2.0.7.zip"
	if got := sourceOf("github.com/SomeOne/lib/v2", "v2.0.7"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
