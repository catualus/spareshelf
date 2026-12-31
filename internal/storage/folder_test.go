package storage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
)

// drives has this program see these drives, letter to serial number, and no
// others.
func drives(t *testing.T, serials map[string]string) {
	t.Helper()
	there, letters, at, network := driveThere, driveLetters, volumeAt, onNetwork
	t.Cleanup(func() { driveThere, driveLetters, volumeAt, onNetwork = there, letters, at, network })
	driveThere = func(l string) bool { _, ok := serials[l]; return ok }
	driveLetters = func() (out []string) {
		for l := range serials {
			out = append(out, l)
		}
		return out
	}
	volumeAt = func(l string) (string, string) {
		if serials[l] == "" {
			return "", ""
		}
		return "BACKUP", serials[l]
	}
	onNetwork = func(string) bool { return false }
}

// Windows gives a USB drive whichever letter is free. The backups on it are
// where the drive is, and nothing is looked for, or made, on another drive that
// has its letter today.
func TestADriveIsFoundUnderItsLetterOfToday(t *testing.T) {
	r := config.Repo{Name: "usb", URL: `E:\Spareshelf backups`, Backend: "local", Drive: &config.Volume{Serial: "1234-ABCD", Label: "BACKUP"}}
	for _, c := range []struct {
		name  string
		there map[string]string
		want  string
	}{
		{"where it was", map[string]string{"C:": "0000-0001", "E:": "1234-ABCD"}, `E:\Spareshelf backups`},
		{"another letter", map[string]string{"C:": "0000-0001", "G:": "1234-ABCD"}, `G:\Spareshelf backups`},
		{"its letter is another drive's", map[string]string{"C:": "0000-0001", "E:": "9999-9999", "F:": "1234-ABCD"}, `F:\Spareshelf backups`},
		{"gone, and its letter another drive's", map[string]string{"C:": "0000-0001", "E:": "9999-9999"}, ""},
		{"gone", map[string]string{"C:": "0000-0001"}, ""},
	} {
		drives(t, c.there)
		got, err := Find(r)
		var absent *AbsentError
		switch {
		case c.want != "" && (err != nil || got != c.want):
			t.Errorf("%s: %s, %v, want %s", c.name, got, err, c.want)
		case c.want == "" && !errors.As(err, &absent):
			t.Errorf("%s: %s, %v, want it to be known as absent", c.name, got, err)
		case c.want == "" && absent.Drive != "the drive BACKUP":
			t.Errorf("%s: called %q", c.name, absent.Drive)
		}
	}
}

// A drive in a drawer keeps none of a folder's other backups waiting, and nobody is asked
// to plug it in for them. It is asked for where it is all that the folder goes to.
func TestWhatAFolderCanBeBackedUpToNow(t *testing.T) {
	drives(t, map[string]string{"C:": "0000-0001"})
	c := &config.Config{Repos: []config.Repo{
		{Name: "box", URL: "sftp://ann@box.example:22/spareshelf"},
		{Name: "usb", URL: `E:\Backups`, Drive: &config.Volume{Serial: "1234-ABCD", Label: "BACKUP"}},
		{Name: "old usb", URL: `F:\Backups`, Drive: &config.Volume{Serial: "9999-9999"}},
		{Name: "theirs", URL: "sftp://ann@friend.example:22/spareshelf", LentBy: "Bob", SheetDue: true},
	}}
	absent := Absent(c)
	if len(absent) != 2 || absent["usb"] != "the drive BACKUP" || absent["old usb"] != "the drive that was F:" {
		t.Errorf("not plugged in: %q", absent)
	}
	now := func(c *config.Config, goes ...string) (out []string) {
		s := config.Source{ID: "letters", Paths: []string{`C:\Letters`}, Enabled: true}
		if len(goes) > 0 {
			s.Repo, s.Also = goes[0], goes[1:]
		}
		for _, in := range AtHand(c, absent, s) {
			if in.ID != "letters" || len(in.Also) > 0 {
				t.Errorf("going to %q, it is handed %+v", goes, in)
			}
			out = append(out, in.Repo)
		}
		return out
	}
	for _, x := range []struct{ goes, want []string }{
		{[]string{"box"}, []string{"box"}},
		{[]string{"box", "usb"}, []string{"box"}},
		{[]string{"usb", "box"}, []string{"box"}},
		{[]string{"usb"}, []string{"usb"}},
		{[]string{"usb", "old usb"}, []string{"usb", "old usb"}},
		// Nothing goes to somebody else's storage before its recovery sheet is saved.
		{[]string{"theirs", "box"}, []string{"box"}},
		{[]string{"theirs", "usb"}, []string{"usb"}},
		{[]string{"theirs"}, []string{"theirs"}},
	} {
		if got := now(c, x.goes...); !slices.Equal(got, x.want) {
			t.Errorf("going to %q, it is backed up to %q now, want %q", x.goes, got, x.want)
		}
	}
	if got := now(&config.Config{}); !slices.Equal(got, []string{""}) {
		t.Errorf("on a PC without storage it is backed up to %q", got)
	}
}

// Storage written into the settings by hand names no drive, and goes by its
// letter; what is not on a drive at all is always where it says.
func TestStorageThatNamesNoDrive(t *testing.T) {
	drives(t, map[string]string{"C:": "0000-0001"})
	for url, there := range map[string]bool{
		`C:\Backups`: true, "C:/Backups": true, `local:C:\Backups`: true, `D:\Backups`: false,
		`\\nas\backups`: true, "sftp://ann@nas:22/spareshelf": true, "rclone:": true, "s3:https://s3.example.com/a/b": true,
	} {
		got, err := Find(config.Repo{URL: url})
		if there && (err != nil || got != url) {
			t.Errorf("%s: %s, %v", url, got, err)
		}
		if !there && err == nil {
			t.Errorf("%s is on a drive there is none of, and was found at %s", url, got)
		}
	}
}

// What to do about a shared folder depends on what Windows has against it. These
// are its own numbers for that: finding out for real takes a NAS that is off,
// and asks around in whatever network the tests are run in.
func TestWhatIsWrongWithASharedFolder(t *testing.T) {
	const share = `\\nas\backups`
	for no, says := range map[syscall.Errno]string{
		windows.ERROR_BAD_NETPATH:   "nas gave no answer.",
		windows.ERROR_SEM_TIMEOUT:   "nas gave no answer.",
		windows.ERROR_BAD_NET_NAME:  "nas shares no folder called backups.",
		windows.ERROR_LOGON_FAILURE: "Windows is not signed in to nas.",
		windows.ERROR_NOT_READY:     share + " could not be opened: ",
	} {
		err := &fs.PathError{Op: "CreateFile", Path: share + `\`, Err: no}
		if got := shareTrouble(share, err); !strings.HasPrefix(got, says) {
			t.Errorf("error %d: %q", no, got)
		}
		if gone := notThere(err); gone != strings.Contains(says, "shares no folder") {
			t.Errorf("error %d: is the folder gone? %v", no, gone)
		}
	}
}

// A letter that stands for a folder on a NAS is that NAS, however Windows has it written down.
// These are what it has for such letters, and for a drive that is in this PC.
func TestWhatALetterStandsFor(t *testing.T) {
	for device, share := range map[string]string{
		`\Device\LanmanRedirector\;Z:00000000000a3d2e\nas\films`:      `\\nas\films`,
		`\Device\Mup\;LanmanRedirector\;Z:0000000000a3d2e\nas\a b\in`: `\\nas\a b\in`,
		`\Device\WinDfs\X:000000000001a2b3\office\files`:              `\\office\files`,
		`\??\UNC\nas\films`:                            `\\nas\films`,
		`\??\C:\Users\ann\Films`:                       "",
		`\Device\HarddiskVolume3`:                      "",
		`\Device\LanmanRedirector\;Z:00000000000a3d2e`: "",
		"": "",
	} {
		if got := shareIn(device); got != share {
			t.Errorf("%s stands for %q, want %q", device, got, share)
		}
	}
	for _, letter := range []string{os.Getenv("SystemDrive"), "no letter", "a\x00b"} {
		if got := SharedAs(letter); got != "" {
			t.Errorf("%q stands for %q", letter, got)
		}
	}
}

// Where the storage is, is kept out of the backups that go into it.
func TestTheStoragesOwnFolders(t *testing.T) {
	c := &config.Config{Repos: []config.Repo{
		{URL: `E:\Spareshelf backups`, Drive: &config.Volume{Serial: "1234-ABCD"}},
		{URL: `D:\not plugged in`},
		{URL: "C:/Backups/"},
		{URL: `\\nas\backups`},
		{URL: "sftp://ann@nas:22/spareshelf"},
	}}
	drives(t, map[string]string{"C:": "0000-0001", "G:": "1234-ABCD", "Z:": ""})
	c.Sources = []config.Source{{Paths: []string{`C:\Users\ann`, "/odd"}}}
	if got, want := Folders(c), []string{`G:\Spareshelf backups`, `C:\Backups`}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// Only a folder that is on the network itself can have the NAS's in it.
	c.Sources = append(c.Sources, config.Source{Paths: []string{`\\nas\photos`}})
	if got := Folders(c); !slices.Contains(got, `\\nas\backups`) {
		t.Errorf("got %q, without the one on the network", got)
	}
	c.Sources[1].Paths = []string{`Z:\photos`}
	onNetwork = func(l string) bool { return l == "Z:" }
	if got := Folders(c); !slices.Contains(got, `\\nas\backups`) {
		t.Errorf("got %q, without the one a letter may lead to", got)
	}
}

// Storage that has moved mostly is where it was as well, until somebody deletes that. In a folder
// that is backed up it would go into the backups, with everything that is stored in it.
func TestWhereStorageWasIsKeptOutToo(t *testing.T) {
	const c = "0000-0001"
	drives(t, map[string]string{"C:": c, "E:": "1234-ABCD", "Z:": ""})
	onNetwork = func(l string) bool { return l == "Z:" }
	was, empty, other := filepath.Join(t.TempDir(), "was"), t.TempDir(), t.TempDir()
	put(t, filepath.Join(was, "config"), "sealed")
	put(t, filepath.Join(was, "keys", "one"), "sealed")
	put(t, filepath.Join(other, "holiday.jpg"), "theirs")
	on := func(path, serial string) config.OldPlace {
		return config.OldPlace{URL: path, Drive: &config.Volume{Serial: serial}}
	}
	cfg := &config.Config{Sources: []config.Source{{Paths: []string{`C:\Users\ann`}}}, Repos: []config.Repo{{URL: `E:\Backups`,
		Drive: &config.Volume{Serial: "1234-ABCD"}, Was: []config.OldPlace{
			on(was, c), on(empty, c), on(other, c), on(filepath.Join(empty, "gone"), c), on(`D:\Backups`, "not plugged in"),
			{URL: `\\nas\backups`}, {URL: `Z:\backups`}, {URL: "s3:https://s3.example.com/a"}, {URL: "sftp://ann@nas:22/spareshelf"},
		}}}}
	if got, want := Folders(cfg), []string{`E:\Backups`, was, `Z:\backups`}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	cfg.Sources[0].Paths = []string{`Z:\photos`}
	if got := Folders(cfg); !slices.Contains(got, `\\nas\backups`) {
		t.Errorf("got %q, without the one on the network", got)
	}
}

func TestTheSameStorageIsKnownAgain(t *testing.T) {
	on := func(url, serial string) config.Repo {
		return config.Repo{URL: url, Drive: &config.Volume{Serial: serial}}
	}
	ssh := func(who string) config.Repo {
		return config.Repo{URL: "rclone:", Options: []string{"rclone.program=ssh " + who}}
	}
	for _, c := range []struct {
		a, b config.Repo
		same bool
	}{
		{on(`E:\Spareshelf backups`, "1"), on(`F:\spareshelf backups\`, "1"), true},
		{on(`E:\Spareshelf backups`, "1"), on(`E:\Spareshelf backups`, "2"), false},
		{on(`E:\one`, "1"), on(`E:\two`, "1"), false},
		{config.Repo{URL: "D:/Backups"}, config.Repo{URL: `local:d:\backups`}, true},
		{config.Repo{URL: `\\nas\backups`}, config.Repo{URL: `\\NAS\backups\`}, true},
		{config.Repo{URL: `\\nas\backups`}, config.Repo{URL: `\\nas\other`}, false},
		{ssh("ann@one"), ssh("ann@one"), true},
		{ssh("ann@one"), ssh("ann@two"), false},
		{config.Repo{URL: "sftp://ann@nas:22/a", Options: []string{"sftp.args=-i one"}},
			config.Repo{URL: "sftp://ann@nas:22/a", Options: []string{"sftp.args=-i two"}}, true},
		{config.Repo{URL: "s3:https://s3.example.com/a/b"}, config.Repo{URL: "s3:https://s3.example.com/a/c"}, false},
		{config.Repo{URL: `C:\a`}, config.Repo{URL: "rclone:"}, false},
	} {
		if got := Same(c.a, c.b); got != c.same || Same(c.b, c.a) != got {
			t.Errorf("%s %v and %s %v: same %v, want %v", c.a.URL, c.a.Drive, c.b.URL, c.b.Drive, got, c.same)
		}
	}
}

// restic makes "data", "index" and "keys" wherever it is pointed at. Among
// someone's own files they get a folder of their own.
func TestARepositoryGetsAFolderOfItsOwn(t *testing.T) {
	at := func(path string) string {
		t.Helper()
		r, err := Draft{Kind: KindFolder, Path: path}.Repo()
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return r.URL
	}
	dir := t.TempDir()
	empty, new := filepath.Join(dir, "empty"), filepath.Join(dir, "not yet", "made")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := at(empty); got != empty {
		t.Errorf("an empty folder: %s", got)
	}
	if got := at(new); got != new {
		t.Errorf("one that is not there yet: %s", got)
	}
	if _, err := os.Stat(filepath.Dir(new)); err == nil {
		t.Error("asking where it would go made the folder")
	}
	if got := at(`"` + filepath.ToSlash(empty) + `/"`); got != empty {
		t.Errorf("pasted with quotes: %s", got)
	}

	photos := filepath.Join(dir, "photos")
	put(t, filepath.Join(photos, "holiday.jpg"), "a picture")
	own := filepath.Join(photos, OwnFolder)
	if got := at(photos); got != own {
		t.Errorf("a folder with photos in it: %s", got)
	}
	// Someone else's folder that happens to have the name is not touched.
	put(t, filepath.Join(own, "notes.txt"), "mine")
	if got := at(photos); got != own+" 2" {
		t.Errorf("with a folder by that name already: %s", got)
	}
	// Backups that are there are found, whether the folder they are in was
	// picked or the one around it.
	put(t, filepath.Join(own+" 2", "config"), "a repository's")
	if err := os.MkdirAll(filepath.Join(own+" 2", "keys"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{photos, own + " 2"} {
		if got := at(path); got != own+" 2" {
			t.Errorf("backups in %s 2, and %s picked: %s", own, path, got)
		}
	}
	// Nothing else goes among what those are made of.
	if _, err := (Draft{Kind: KindFolder, Path: filepath.Join(own+" 2", "data", "00")}).Repo(); err == nil || field(err) != "path" {
		t.Errorf("a folder inside a repository was picked: %v", err)
	}
	// A file is no folder.
	if _, err := (Draft{Kind: KindFolder, Path: filepath.Join(photos, "holiday.jpg")}).Repo(); err == nil || field(err) != "path" {
		t.Errorf("a file was picked: %v", err)
	}
	// What FileSync has put there comes before what Spareshelf would.
	before := filepath.Join(photos, ownBefore)
	put(t, filepath.Join(before, "notes.txt"), "not a repository")
	if got := at(photos); got != own+" 2" {
		t.Errorf("beside somebody's folder that is called like one of FileSync's: %s", got)
	}
	put(t, filepath.Join(before+" 2", "config"), "a repository's")
	if err := os.MkdirAll(filepath.Join(before+" 2", "keys"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := at(photos); got != before+" 2" {
		t.Errorf("with backups of FileSync's: %s", got)
	}
	for _, folder := range []string{own, before, photos} {
		if got := Picked(folder); got != photos {
			t.Errorf("to get to %s somebody picks %s", folder, got)
		}
	}
}

// Which drive it is, is written down for one that can be unplugged. The one
// with Windows on it keeps its letter.
func TestTheDriveIsWrittenDown(t *testing.T) {
	dir := t.TempDir()
	letter := filepath.VolumeName(dir)
	drives(t, map[string]string{letter: "1234-ABCD"})
	d := Draft{Kind: KindFolder, Path: dir}

	t.Setenv("SystemRoot", `Q:\Windows`)
	r, err := d.Repo()
	if err != nil || r.Drive == nil || r.Drive.Serial != "1234-ABCD" || r.Drive.Label != "BACKUP" {
		t.Errorf("another drive: %+v, %v", r.Drive, err)
	}
	t.Setenv("SystemRoot", letter+`\Windows`)
	if r, err := d.Repo(); err != nil || r.Drive != nil {
		t.Errorf("the drive Windows is on: %+v, %v", r.Drive, err)
	}
	drives(t, map[string]string{letter: "0000-0000"})
	t.Setenv("SystemRoot", `Q:\Windows`)
	if r, err := d.Repo(); err != nil || r.Drive != nil {
		t.Errorf("a disk that has no number of its own: %+v, %v", r.Drive, err)
	}
}

func TestADriveThatIsNotThere(t *testing.T) {
	letter := ""
	for l := 'Z'; l > 'C' && letter == ""; l-- {
		if !hasDrive(string(l) + ":") {
			letter = string(l) + ":"
		}
	}
	if letter == "" {
		t.Skip("every letter is taken")
	}
	_, err := Draft{Kind: KindFolder, Path: letter + `\Backups`}.Repo()
	if err == nil || field(err) != "path" || !strings.Contains(err.Error(), letter) {
		t.Errorf("got %v", err)
	}
}

func TestAskingWhetherAFolderCanBeWrittenLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := writable(filepath.Join(dir, "not", "there", "yet")); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
}

func TestOneDriveIsPointedOut(t *testing.T) {
	synced := t.TempDir()
	t.Setenv("OneDrive", synced)
	in := strings.Join(cautions(filepath.Join(synced, "Backups")), " ")
	beside := strings.Join(cautions(synced+" of mine"), " ")
	if !strings.Contains(in, "OneDrive") || strings.Contains(beside, "OneDrive") {
		t.Errorf("inside: %q\nbeside: %q", in, beside)
	}
}
