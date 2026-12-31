// Command licences writes down whose work is in the program, with the licence of
// each: Go itself, the Go modules, and the packages in the page. The same for the
// restic that comes with it. All of them ask for that wherever a program is handed
// on, so the installer brings the file.
//
// It goes by what is really built in, and not by what is installed for building:
// the packages that Go compiles, the list that Vite makes of the page, and what
// restic.exe says of itself. So it runs after the page is built. Anything without a
// licence is an error, because then nobody has looked whether it may be handed on
// at all.
//
//	go run ./build/licences gui/bin/THIRD-PARTY-LICENSES.txt gui/bin/restic.exe
package main

import (
	"debug/buildinfo"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
)

const (
	page   = "gui/frontend/dist/licences.json" // see gui/frontend/vite.config.ts
	nanoid = "gui/frontend/node_modules/@wailsio/runtime/dist/nanoid.js"
	wails  = "github.com/wailsapp/wails/v3"
	pinned = "build/quickrestic" // has the modules of restic's release in its go.mod
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: licences <file to write> <restic.exe>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(1)
	}
}

func run(out, restic string) error {
	version, goText, err := goItself()
	if err != nil {
		return err
	}
	mods, err := fromModules(".", "production", "./gui")
	if err != nil {
		return err
	}
	list, err := os.ReadFile(page)
	if err != nil {
		return fmt.Errorf("the page has to be built first: %w", err)
	}
	pkgs, err := fromPage(list, mods)
	if err != nil {
		return err
	}
	copied, err := os.ReadFile(nanoid)
	if err != nil {
		return fmt.Errorf("whose work is copied into Wails' part of the page: %w", err)
	}
	text, err := atItsHead(string(copied))
	if err != nil {
		return fmt.Errorf("%s: %w", nanoid, err)
	}
	at, err := goSays(".", "list", "-m", "-f", "{{.Dir}}", wails)
	if err != nil {
		return err
	}
	inWails, err := copiedInto(at[0])
	if err != nil {
		return err
	}
	ours := slices.Concat([]part{{name: "Go " + version, text: goText}}, mods, inWails, pkgs,
		[]part{{name: "nanoid, in @wailsio/runtime", text: text}})

	theirs, err := inRestic(restic, goText)
	if err != nil {
		return err
	}
	fmt.Printf("%d parts by others, and %d in restic, each with its licence\n", len(ours), len(theirs))
	return os.WriteFile(out, []byte(document(ours, theirs)), 0o644)
}

// Of three that Wails has copied files from, it names the authors and has no licence. These are
// from where the files came from.
var (
	//go:embed w32.txt
	w32 string
	//go:embed winc.txt
	winc string
	//go:embed clipboard.txt
	clipboard string
)

// copiedInto is the work of others that is in files of Wails' own packages, which no file with a
// licence beside them speaks of. It is an error once one of them no longer names whose it is:
// then it is to be looked at anew.
func copiedInto(dir string) (parts []part, err error) {
	for _, c := range []struct{ name, file, whose, text string }{
		{"ringqueue", "internal/assetserver/ringqueue.go", "Erik Dubbelboer", ""},
		{"w32", "pkg/w32/typedef.go", "The W32 Authors", w32},
		{"winc", "pkg/w32/typedef.go", "Tad Vizbaras", winc},
		{"clipboard", "pkg/w32/clipboard.go", "Ato Araki", clipboard},
		{"go-ole", "pkg/w32/guid.go", "Yasuhiro Matsumoto", ""},
	} {
		code, err := os.ReadFile(filepath.Join(dir, c.file))
		if err != nil {
			return nil, fmt.Errorf("whose work is copied into Wails: %w", err)
		}
		if !strings.Contains(string(code), c.whose) {
			return nil, fmt.Errorf("%s in Wails no longer says that it is by %s", c.file, c.whose)
		}
		if c.text == "" {
			_, block, _ := strings.Cut(string(code), "/*")
			if c.text, err = atItsHead("/*" + block); err != nil {
				return nil, fmt.Errorf("%s in Wails: %w", c.file, err)
			}
		}
		parts = append(parts, part{name: c.name + ", in " + wails, text: tidy(c.text)})
	}
	return parts, nil
}

// part is something by others, and the text it has to be handed on with.
type part struct {
	name, text string
	module     string // of Go, where it is the licence of a whole one
	version    string // of that module
}

func goItself() (version, text string, err error) {
	said, err := goSays(".", "env", "GOROOT", "GOVERSION")
	if err != nil {
		return "", "", err
	}
	if len(said) != 2 {
		return "", "", fmt.Errorf("go env said %q", said)
	}
	if text, err = licenceIn(said[0]); err != nil {
		return "", "", err
	}
	if text == "" {
		return "", "", fmt.Errorf("there is no licence in %s", said[0])
	}
	return strings.TrimPrefix(said[1], "go"), text, nil
}

// fromModules goes through the packages that a program is built from. A module can
// have others' work in a folder of its own, with a licence of its own, as Wails has
// twice. So every folder is looked at, from the package up.
func fromModules(in, tags, program string) ([]part, error) {
	said, err := goSays(in, "list", "-deps", "-tags", tags,
		"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}", program)
	if err != nil {
		return nil, err
	}
	var parts []part
	seen := map[string]bool{}
	for _, line := range said {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			return nil, fmt.Errorf("go list said %q", line)
		}
		path, version, root, dir := f[0], f[1], f[2], f[3]
		for !seen[dir] {
			seen[dir] = true
			text, err := licenceIn(dir)
			if err != nil {
				return nil, err
			}
			p := part{name: path + " " + version, text: text}
			if dir == root {
				if text == "" {
					return nil, fmt.Errorf("%s has no licence", path)
				}
				p.module, p.version = path, version
			} else if below, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(below) {
				return nil, fmt.Errorf("%s is not in %s", dir, root)
			} else {
				p.name = path + "/" + filepath.ToSlash(below) + " " + version
			}
			if wantsSource.MatchString(text) {
				p.name += "\n  Its source: " + sourceOf(path, version)
			}
			if text != "" {
				parts = append(parts, p)
			}
			if dir == root {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	return parts, nil
}

// wantsSource is a licence by which people have to be told where the source is.
// None that asks for more than that is known to be in here.
var wantsSource = regexp.MustCompile(`(?i)Mozilla Public License`)

// sourceOf is where anybody gets the source of a module, just as it was built in.
// Go's proxy writes a capital letter as "!" and the small one.
func sourceOf(path, version string) string {
	at := regexp.MustCompile(`[A-Z]`).ReplaceAllStringFunc(path+"/@v/"+version, func(s string) string {
		return "!" + strings.ToLower(s)
	})
	return "https://proxy.golang.org/" + at + ".zip"
}

// inRestic is whose work is in restic.exe. The texts come from the modules that
// build/quickrestic has pinned, which have to be those of the program itself.
func inRestic(exe, goText string) ([]part, error) {
	info, err := buildinfo.ReadFile(exe)
	if err != nil {
		return nil, err
	}
	tags := ""
	for _, s := range info.Settings {
		if s.Key == "-tags" {
			tags = s.Value
		}
	}
	mods, err := fromModules(pinned, tags, info.Path)
	if err != nil {
		return nil, err
	}
	if err := sameModules(info, mods); err != nil {
		return nil, fmt.Errorf("%s is not what %s has pinned: %w", exe, pinned, err)
	}
	// restic's own is in a file of its own.
	mods = slices.DeleteFunc(mods, func(p part) bool { return p.module == info.Main.Path })
	return slices.Concat([]part{{name: "Go " + strings.TrimPrefix(info.GoVersion, "go"), text: goText}}, mods), nil
}

// sameModules compares what a program says is in it with the modules gone through.
// Of the program itself only the name counts: a release is built from a folder, and
// has no version there.
func sameModules(info *debug.BuildInfo, mods []part) error {
	if info.Main.Path == "" || len(info.Deps) == 0 {
		return errors.New("it doesn't say what is in it")
	}
	in := map[string]bool{}
	for _, d := range info.Deps {
		if d.Replace != nil {
			d = d.Replace
		}
		in[d.Path+" "+d.Version] = true
	}
	for _, m := range mods {
		if m.module == "" || m.module == info.Main.Path {
			continue
		}
		if name := m.module + " " + m.version; !in[name] {
			return fmt.Errorf("%s is not in it", name)
		}
		delete(in, m.module+" "+m.version)
	}
	for name := range in {
		return fmt.Errorf("it has %s as well", name)
	}
	return nil
}

// fromPage reads Vite's list of the packages in the page.
func fromPage(list []byte, mods []part) ([]part, error) {
	var pkgs []struct{ Name, Version, Text string }
	if err := json.Unmarshal(list, &pkgs); err != nil {
		return nil, fmt.Errorf("%s: %w", page, err)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("%s names no package", page)
	}
	var parts []part
	for _, p := range pkgs {
		text := tidy(p.Text)
		// The page's own part of Wails comes without the file. It is made from the
		// same repository, which has one licence.
		if text == "" && p.Name == "@wailsio/runtime" {
			if i := slices.IndexFunc(mods, func(m part) bool { return m.module == wails }); i >= 0 {
				text = mods[i].text
			}
		}
		if text == "" {
			return nil, fmt.Errorf("%s %s has no licence", p.Name, p.Version)
		}
		parts = append(parts, part{name: p.Name + " " + p.Version, text: text})
	}
	return parts, nil
}

// atItsHead is the licence that a file by others has in the comment it begins with.
func atItsHead(code string) (string, error) {
	var text []string
	block := false
	for line := range strings.Lines(tidy(code)) {
		said := strings.TrimSpace(line)
		if said == "/*" {
			block, text = true, nil
			continue
		}
		if !block {
			var ok bool
			if said, ok = strings.CutPrefix(said, "//"); !ok {
				break
			}
			said = strings.TrimSpace(said)
		}
		text = append(text, said)
		if isEnd := said == "SOFTWARE." || strings.HasSuffix(said, "DEALINGS IN THE SOFTWARE."); isEnd {
			return strings.Join(text, "\n"), nil
		}
		if said == "*/" {
			break
		}
	}
	return "", errors.New("there is no licence at its head any more")
}

var isLicence = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)([.-].*)?$`)

// licenceIn is what a folder says about licences, or "" if it says nothing.
func licenceIn(dir string) (string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var texts []string
	for _, f := range files {
		if f.IsDir() || !isLicence.MatchString(f.Name()) || strings.HasSuffix(f.Name(), ".go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return "", err
		}
		if text := tidy(string(b)); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n"), nil
}

func tidy(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

// document puts the parts under each other, those of Spareshelf and then those of
// restic.
func document(ours, theirs []part) string {
	return "Spareshelf contains work by others, under the licences below.\n" +
		"restic comes with it as a program of its own. Its licence is in restic-LICENSE.txt,\n" +
		"and the licences of the work by others in it are in the second half of this file.\n\n" +
		"================================ In Spareshelf =================================\n\n" +
		under(ours) +
		"================================== In restic ===================================\n\n" +
		under(theirs)
}

// under has every text once, below the names of all that have it word for word.
func under(parts []part) string {
	const line = "--------------------------------------------------------------------------------\n"
	var texts []string
	names := map[string][]string{}
	for _, p := range parts {
		if names[p.text] == nil {
			texts = append(texts, p.text)
		}
		names[p.text] = append(names[p.text], p.name)
	}
	var b strings.Builder
	for _, text := range texts {
		b.WriteString(line + strings.Join(names[text], "\n") + "\n" + line + "\n" + text + "\n\n")
	}
	return b.String()
}

// goSays runs go in a folder and returns the lines it writes.
func goSays(in string, args ...string) ([]string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = in
	out, err := cmd.Output()
	if err != nil {
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("go %s: %s", args[0], strings.TrimSpace(string(e.Stderr)))
		}
		return nil, err
	}
	return slices.DeleteFunc(strings.Split(tidy(string(out)), "\n"), func(s string) bool {
		return strings.TrimSpace(s) == ""
	}), nil
}
