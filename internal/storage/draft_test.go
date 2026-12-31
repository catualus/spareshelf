package storage

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// People paste an address the way their provider or their other programs show
// it, and all of these are the same storage.
func TestWhatIsTypedBecomesAnAddress(t *testing.T) {
	for _, c := range []struct {
		name    string
		d       Draft
		url     string
		account string
	}{
		{"a server", Draft{Kind: KindSFTP, Host: "nas.local", User: "ann", Secret: "x"},
			"sftp://ann@nas.local:22/spareshelf", "ann"},
		{"all of it in one", Draft{Kind: KindSFTP, Host: " sftp://ann@nas.local:2222/ ", Secret: "x"},
			"sftp://ann@nas.local:2222/spareshelf", "ann"},
		{"a folder of the user's", Draft{Kind: KindSFTP, Host: "192.168.1.20", User: "ann", Folder: `~/my backups\pc/`, Secret: "x"},
			"sftp://ann@192.168.1.20:22/my%20backups/pc", "ann"},
		{"a folder from the top", Draft{Kind: KindSFTP, Host: "nas.local", Port: "2222", User: "ann", Folder: "/volume1/backups", Secret: "x"},
			"sftp://ann@nas.local:2222//volume1/backups", "ann"},
		{"an IPv6 address", Draft{Kind: KindSFTP, Host: "[fd00::5]:2222", User: "ann", Secret: "x"},
			"sftp://ann@[fd00::5]:2222/spareshelf", "ann"},
		// The page has 22 in the field for the port from the start.
		{"a port with the server", Draft{Kind: KindSFTP, Host: "nas.local:2222", Port: "22", User: "ann", Secret: "x"},
			"sftp://ann@nas.local:2222/spareshelf", "ann"},
		{"the same port twice", Draft{Kind: KindSFTP, Host: "nas.local:2222", Port: "2222", User: "ann", Secret: "x"},
			"sftp://ann@nas.local:2222/spareshelf", "ann"},
		{"a colon too many", Draft{Kind: KindSFTP, Host: "nas.local:", Port: "2222", User: "ann", Secret: "x"},
			"sftp://ann@nas.local:2222/spareshelf", "ann"},
		{"an IPv6 address with a colon at its end", Draft{Kind: KindSFTP, Host: "fd00::", Port: "22", User: "ann", Secret: "x"},
			"sftp://ann@[fd00::]:22/spareshelf", "ann"},
		{"a box", Draft{Kind: KindHetzner, User: " U123456 ", Secret: "x"},
			"sftp://u123456@u123456.your-storagebox.de:22/spareshelf", "u123456"},
		{"a box by its address", Draft{Kind: KindHetzner, User: "u123456-sub2.your-storagebox.de", Secret: "x"},
			"sftp://u123456-sub2@u123456-sub2.your-storagebox.de:22/spareshelf", "u123456-sub2"},
		{"a box by the whole of it", Draft{Kind: KindHetzner, User: "u123456@u123456.your-storagebox.de", Folder: "pc", Secret: "x"},
			"sftp://u123456@u123456.your-storagebox.de:22/pc", "u123456"},
		{"a bucket", Draft{Kind: KindS3, Endpoint: "s3.eu-central-1.amazonaws.com", Bucket: "mine", KeyID: "ID", Secret: "x"},
			"s3:https://s3.eu-central-1.amazonaws.com/mine/spareshelf", "ID"},
		{"a bucket at the end of its address", Draft{Kind: KindS3, Endpoint: "https://Account.r2.cloudflarestorage.com/mine/", KeyID: "ID", Secret: "x"},
			"s3:https://account.r2.cloudflarestorage.com/mine/spareshelf", "ID"},
		{"a bucket with a folder", Draft{Kind: KindS3, Endpoint: "s3.example.com", Bucket: "mine/pcs/one", KeyID: "ID", Secret: "x"},
			"s3:https://s3.example.com/mine/pcs/one", "ID"},
		{"a server at home", Draft{Kind: KindS3, Endpoint: "http://192.168.1.20:9000", Bucket: "mine", Folder: "/pc", KeyID: " ID ", Secret: "x"},
			"s3:http://192.168.1.20:9000/mine/pc", "ID"},
	} {
		r, err := c.d.Repo()
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if r.URL != c.url || r.Account != c.account {
			t.Errorf("%s: %s for %s, want %s for %s", c.name, r.URL, r.Account, c.url, c.account)
		}
		if strings.Contains(r.URL+strings.Join(r.Options, " "), "secret") {
			t.Errorf("%s: the secret is in the settings: %+v", c.name, r)
		}
		// The same place, said in full, is where any version of this program looks.
		spelled, err := c.d.Spelled().Repo()
		if err != nil || spelled.URL != c.url {
			t.Errorf("%s, in full: %s, %v", c.name, spelled.URL, err)
		}
		// FileSync put it into a folder of its own name, where nobody had said which.
		was, open := c.d.Before()
		if open != strings.HasSuffix(c.url, "/"+defaultFolder) {
			t.Errorf("%s: it says %v of whether nobody named a folder", c.name, open)
		}
		if old, err := was.Repo(); err != nil || old.URL != strings.TrimSuffix(c.url, defaultFolder)+map[bool]string{true: folderBefore}[open] {
			t.Errorf("%s: it was in %s, %v", c.name, old.URL, err)
		}
	}
}

func TestAFolderThatIsNamed(t *testing.T) {
	for folder, open := range map[string]bool{"": true, " ": true, "/": true, "./": true, "~/": true, `~\`: true,
		"spareshelf": false, "filesync": false, "/pc": false, "..": false, "~": false, "a/..": false} {
		for _, d := range []Draft{{Kind: KindSFTP}, {Kind: KindHetzner}, {Kind: KindS3, Bucket: "mine"}} {
			d.Folder = folder
			if _, got := d.Before(); got != open || (d.Spelled().Folder == folder) == open {
				t.Errorf("%s in %q: open is %v, and in full it is %q", d.Kind, folder, got, d.Spelled().Folder)
			}
		}
	}
	d := Draft{Kind: KindFolder, Path: `D:\`}
	if _, open := d.Before(); open || d.Spelled() != d {
		t.Error("a drive got a folder")
	}
}

// Whoever was given a login gets in with it wherever it works, and not only where it was meant
// for.
func TestTheSameLogin(t *testing.T) {
	server := Draft{Kind: KindSFTP, Host: "nas.local", User: "ann", Secret: "pass word "}
	box := Draft{Kind: KindHetzner, User: "u123456-sub1", Secret: "x"}
	bucket := Draft{Kind: KindS3, Endpoint: "s3.example.com", Bucket: "ann", KeyID: "ID", Secret: "x"}
	with := func(d Draft, change func(*Draft)) Draft { change(&d); return d }
	for name, c := range map[string]struct {
		a, b Draft
		same bool
	}{
		"itself":                   {server, server, true},
		"another folder of it":     {server, with(server, func(d *Draft) { d.Folder = "data/spareshelf" }), true},
		"the server by its number": {server, with(server, func(d *Draft) { d.Host, d.Port = "192.168.1.20", "2222" }), true},
		"pasted with a line's end": {server, with(server, func(d *Draft) { d.Secret += "\r\n" }), true},
		"another password":         {server, with(server, func(d *Draft) { d.Secret = "pass word" }), false},
		"another user":             {server, with(server, func(d *Draft) { d.User = "ben" }), false},
		"with a key file":          {server, with(server, func(d *Draft) { d.ByKey = true }), false},
		"a box as a server": {box, Draft{Kind: KindSFTP, Host: "u123456-sub1.your-storagebox.de", Port: "23", User: "u123456-sub1",
			Secret: "x"}, true},
		"another sub-account":     {box, with(box, func(d *Draft) { d.User = "u123456-sub2" }), false},
		"a key for more buckets":  {bucket, with(bucket, func(d *Draft) { d.Bucket, d.KeyID = "ben", " ID " }), true},
		"a key made once more":    {bucket, with(bucket, func(d *Draft) { d.Secret = "y" }), false},
		"a user called like that": {bucket, with(server, func(d *Draft) { d.User = "ID" }), false},
		"a folder on a NAS":       {server, Draft{Kind: KindFolder, Path: `\\127.0.0.1\ann`, User: "ann", Secret: "pass word "}, false},
		"none that is known":      {server, Draft{}, false},
	} {
		if one, two := c.a.SameLogin(c.b), c.b.SameLogin(c.a); one != c.same || two != c.same {
			t.Errorf("%s: %v, and the other way round %v, want %v", name, one, two, c.same)
		}
	}
}

// What the page suggests to call storage, and how it says where that is.
func TestStorageIsCalledAfterWhereItIs(t *testing.T) {
	t.Setenv("SystemRoot", `C:\Windows`)
	for _, c := range []struct {
		r           config.Repo
		name, place string
	}{
		{config.Repo{URL: `E:\Spareshelf backups`, Drive: &config.Volume{Serial: "1", Label: "BACKUP"}}, "BACKUP", `E:\Spareshelf backups`},
		{config.Repo{URL: `e:\Backups`, Drive: &config.Volume{Serial: "1"}}, "Drive E", `e:\Backups`},
		{config.Repo{URL: `c:\Backups`}, "This PC", `c:\Backups`},
		{config.Repo{URL: `\\nas\backups\pc`}, "nas", `\\nas\backups\pc`},
		// Written into the settings by hand.
		{config.Repo{URL: "E:/Backups"}, "Drive E", `E:\Backups`},
		{config.Repo{URL: "//nas/backups"}, "nas", `\\nas\backups`},
		{config.Repo{URL: "sftp://ann@nas.local:22/spareshelf"}, "nas.local", "spareshelf on ann@nas.local"},
		{config.Repo{URL: "sftp://ann@192.168.1.20:2222//volume1/pc"}, "192.168.1.20", "/volume1/pc on ann@192.168.1.20, port 2222"},
		{config.Repo{URL: "sftp://u123456@u123456.your-storagebox.de:22/spareshelf"}, "Storage Box",
			"spareshelf on u123456@u123456.your-storagebox.de"},
		{config.Repo{URL: "s3:https://s3.example.com/mine/pc/one"}, "mine", "mine/pc/one at s3.example.com"},
		{config.Repo{URL: "rclone:"}, "Storage", "rclone:"},
	} {
		c.r.Backend = config.BackendOf(c.r.URL)
		if name, place := Name(c.r), Place(c.r); name != c.name || place != c.place {
			t.Errorf("%s is called %q and is at %q, want %q at %q", c.r.URL, name, place, c.name, c.place)
		}
	}
}

// Whoever typed something that cannot be is shown which of the fields it is.
func TestAProblemNamesItsField(t *testing.T) {
	server := Draft{Kind: KindSFTP, Host: "nas.local", User: "ann", Secret: "x"}
	bucket := Draft{Kind: KindS3, Endpoint: "s3.example.com", Bucket: "mine", KeyID: "ID", Secret: "x"}
	with := func(d Draft, change func(*Draft)) Draft { change(&d); return d }
	for _, c := range []struct {
		field string
		d     Draft
	}{
		{"path", Draft{Kind: KindFolder}},
		{"path", Draft{Kind: KindFolder, Path: "Backups"}},
		{"host", with(server, func(d *Draft) { d.Host = " " })},
		{"host", with(server, func(d *Draft) { d.Host = "my nas" })},
		{"host", with(server, func(d *Draft) { d.Host = "-oProxyCommand=calc" })},
		{"host", with(server, func(d *Draft) { d.Host = "nas.local/backups" })},
		{"host", with(server, func(d *Draft) { d.Host = "n\u0430s.local" })}, // a Russian a
		{"host", with(server, func(d *Draft) { d.Host = "nas.local\u200b" })},
		{"user", with(server, func(d *Draft) { d.User = "" })},
		{"user", with(server, func(d *Draft) { d.User = "-oProxyCommand=calc" })},
		{"port", with(server, func(d *Draft) { d.Port = "sftp" })},
		{"port", with(server, func(d *Draft) { d.Port = "70000" })},
		{"folder", with(server, func(d *Draft) { d.Folder = "../elsewhere" })},
		{"secret", with(server, func(d *Draft) { d.Secret = "" })},
		{"keyFile", with(server, func(d *Draft) { d.ByKey = true })},
		{"keyFile", with(server, func(d *Draft) { d.ByKey, d.KeyFile = true, filepath.Join(t.TempDir(), "gone") })},
		{"user", Draft{Kind: KindHetzner, User: "ann", Secret: "x"}},
		{"secret", Draft{Kind: KindHetzner, User: "u123456"}},
		{"endpoint", with(bucket, func(d *Draft) { d.Endpoint = "" })},
		{"endpoint", with(bucket, func(d *Draft) { d.Endpoint = "amazon" })},
		{"bucket", with(bucket, func(d *Draft) { d.Bucket = "" })},
		{"bucket", with(bucket, func(d *Draft) { d.Bucket = "my bucket" })},
		{"bucket", with(bucket, func(d *Draft) { d.Bucket = "pc" })}, // S3 takes none under three letters
		{"endpoint", with(bucket, func(d *Draft) { d.Endpoint = "s3.\u0435xample.com" })},
		{"keyId", with(bucket, func(d *Draft) { d.KeyID = "" })},
		{"keyId", with(bucket, func(d *Draft) { d.KeyID = "KEY\u200bID" })},
		{"secret", with(bucket, func(d *Draft) { d.Secret = " " })},
		{"secret", with(bucket, func(d *Draft) { d.Secret = "secret\u2019;calc;\u2019" })},
		{"region", with(bucket, func(d *Draft) { d.Region = "EU (Frankfurt)" })},
	} {
		if _, err := c.d.Repo(); err == nil || field(err) != c.field {
			t.Errorf("%+v: %v, about %q, want it to be about %q", c.d, err, field(err), c.field)
		}
	}
	if _, err := (Draft{Kind: "ftp"}).Repo(); err == nil || len(Problems(err)) != 0 {
		t.Errorf("a kind of storage there is none of: %v", err)
	}
}

// All of them in one go, in the order they are on the page.
func TestEveryFieldThatIsWrongIsNamed(t *testing.T) {
	for _, c := range []struct {
		d    Draft
		want []string
	}{
		{Draft{Kind: KindS3}, []string{"endpoint", "bucket", "keyId", "secret"}},
		{Draft{Kind: KindS3, Endpoint: "s3.example.com", Bucket: "pc", KeyID: "ID", Folder: ".."}, []string{"bucket", "secret", "folder"}},
		{Draft{Kind: KindSFTP, Port: "x"}, []string{"host", "port", "user", "secret"}},
		{Draft{Kind: KindSFTP, Host: "-nas:2222", Port: "2200"}, []string{"host", "port", "user", "secret"}},
		{Draft{Kind: KindSFTP, Host: "nas.local:2222", Port: "x", User: "ann", Secret: "x"}, []string{"port"}},
		{Draft{Kind: KindSFTP, Host: "nas.local", ByKey: true, KeyFile: "gone", Folder: "~"}, []string{"user", "keyFile", "folder"}},
		{Draft{Kind: KindFolder}, []string{"path"}},
	} {
		_, err := c.d.Repo()
		var got []string
		for _, p := range Problems(err) {
			got = append(got, p.Field)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.d, got, c.want)
		}
	}
	if len(Problems(nil)) != 0 || len(Problems(errors.New("no network"))) != 0 {
		t.Error("a problem was made of what is none")
	}
}

func TestOnlyAKeyThatWorksUnattendedIsTaken(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	dir := filepath.Join(t.TempDir(), "with a space")
	make := func(name, passphrase string, more ...string) string {
		path := filepath.Join(dir, name)
		put(t, filepath.Join(dir, "beside"), "")
		out, err := exec.Command("ssh-keygen", append([]string{"-q", "-N", passphrase, "-f", path}, more...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		return path
	}
	// The older two forms are for RSA only: what ssh-keygen makes by itself today
	// cannot be written in them.
	open := make("open", "", "-t", "ed25519")
	for path, ok := range map[string]bool{
		open:                         true,
		make("rsa", "", "-t", "rsa"): true,
		make("pem", "", "-t", "rsa", "-m", "PEM"):     true,
		make("pkcs8", "", "-t", "rsa", "-m", "PKCS8"): true,
		open + ".pub":          false,
		make("shut", "secret"): false,
		make("shut-pem", "a word", "-t", "rsa", "-m", "PEM"):                                                  false,
		make("shut-pkcs8", "a word", "-t", "rsa", "-m", "PKCS8"):                                              false,
		put(t, filepath.Join(dir, "putty.ppk"), "PuTTY-User-Key-File-3: ssh-ed25519\r\nEncryption: none\r\n"): false,
	} {
		if err := checkKey(path); (err == nil) != ok {
			t.Errorf("%s: %v", filepath.Base(path), err)
		} else if err != nil && field(err) != "keyFile" {
			t.Errorf("%s: about %q", filepath.Base(path), field(err))
		}
	}
	// Its path has a space in it, which has to reach ssh as one word.
	r, err := Draft{Kind: KindSFTP, Host: "nas.local", User: "ann", ByKey: true, KeyFile: `"` + open + `"`}.Repo()
	if err != nil {
		t.Fatal(err)
	}
	words, err := restic.Words(strings.TrimPrefix(r.Options[0], "sftp.args="))
	if err != nil || len(words) < 2 || filepath.FromSlash(words[len(words)-1]) != open || words[len(words)-2] != "-i" {
		t.Errorf("ssh is given %q, %v", words, err)
	}
	if r.Account != "" {
		t.Errorf("signing in with a key, and yet %s would be asked for a password", r.Account)
	}
}

// The key Spareshelf makes is made once, and works on the server with the line it
// shows.
func TestSpareshelfsOwnKeyIsMadeOnce(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	home := newProfile(t)
	k, err := MakeKey(t.Context(), "MY-PC")
	if err != nil {
		t.Fatal(err)
	}
	if k.Path != filepath.Join(home, ".ssh", ownKey) || !strings.HasPrefix(k.Public, "ssh-ed25519 ") ||
		!strings.HasSuffix(k.Public, " Spareshelf on MY-PC") || strings.ContainsAny(k.Public, "\r\n") {
		t.Errorf("made %+v", k)
	}
	again, err := MakeKey(t.Context(), "MY-PC")
	if err != nil || again != k {
		t.Errorf("asked again: %+v, %v", again, err)
	}
	// Given a password since, it is no use to a backup, and not one to replace.
	if out, err := exec.Command("ssh-keygen", "-q", "-p", "-N", "secret", "-f", k.Path).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := MakeKey(t.Context(), "MY-PC"); err == nil {
		t.Error("a key nobody can use unattended was offered")
	}

	// Servers let this PC in by the one that it has from FileSync, so there is no second.
	home = newProfile(t)
	if k, err = MakeKey(t.Context(), "MY-PC"); err != nil {
		t.Fatal(err)
	}
	before := filepath.Join(home, ".ssh", keyBefore)
	if err := os.Rename(k.Path, before); err != nil {
		t.Fatal(err)
	}
	if again, err := MakeKey(t.Context(), "MY-PC"); err != nil || again.Path != before || again.Public != k.Public {
		t.Errorf("with one from FileSync: %+v, %v", again, err)
	}
	if _, err := os.Stat(k.Path); err == nil {
		t.Error("there are two keys now")
	}
}
