package invite

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/storage"
)

var now = time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)

func toAServer() Invitation {
	return Invitation{From: "Ann", To: "Björn", LimitBytes: 100 << 30, Until: now.Add(Lasts),
		Login: storage.Draft{Kind: storage.KindSFTP, Host: "127.0.0.1", Port: "22", User: "bjorn", Secret: "pass word \"1\"", Folder: "data/spareshelf"}}
}

func TestAnInvitationArrivesAsItWasSent(t *testing.T) {
	for _, login := range []storage.Draft{
		toAServer().Login,
		{Kind: storage.KindHetzner, User: "u123456-sub1", Secret: "x"},
		{Kind: storage.KindS3, Endpoint: "https://127.0.0.1:9000", Bucket: "theirs", Region: "eu-west-9", KeyID: "KEYID", Secret: "SECRET/KEY"},
	} {
		sent := toAServer()
		sent.Login = login
		file, code, err := New(sent)
		if err != nil {
			t.Fatal(err)
		}
		sent.Login = login.Spelled()
		sent.Login.Passed = true // it comes from somebody else now
		if bytes.Contains(file, []byte(login.Secret)) && len(login.Secret) > 1 || bytes.Contains(file, []byte("Björn")) ||
			bytes.Contains(file, []byte(code)) {
			t.Errorf("the file can be read without the code:\n%s", file)
		}
		for _, way := range []string{code, strings.ToUpper(code), strings.ReplaceAll(code, "-", ""), " " + strings.ReplaceAll(code, "-", " – ") + "\n"} {
			got, err := Open(file, way, now)
			if err != nil || got != sent {
				t.Errorf("typed as %q: %+v, %v", way, got, err)
			}
		}
		// As a mail program or an editor may hand it on.
		if got, err := Open(append([]byte("\ufeff"), bytes.ReplaceAll(file, []byte("\n"), []byte("\r\n"))...), code, now); err != nil || got != sent {
			t.Errorf("passed on: %+v, %v", got, err)
		}
	}
}

func TestWhatOpensNoInvitation(t *testing.T) {
	sent := toAServer()
	file, code, err := New(sent)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := New(sent)
	if err != nil {
		t.Fatal(err)
	}
	// change is the file with something else in it.
	change := func(do func(*letter)) []byte {
		var l letter
		if err := json.Unmarshal(file, &l); err != nil {
			t.Fatal(err)
		}
		do(&l)
		out, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, c := range map[string]struct {
		file []byte
		code string
		now  time.Time
		want string
	}{
		"another code":       {file, other, now, "does not open this invitation"},
		"half a code":        {file, code[:9], now, "The code has 16 letters and digits, and this is 8."},
		"no code":            {file, "", now, "and this is 0."},
		"a misread letter":   {file, "O" + code[1:], now, "There is no “o” in a code"},
		"just in time":       {file, code, now.Add(Lasts), ""},
		"too late":           {file, code, now.Add(Lasts + time.Second), "Ask Ann for a new one"},
		"another file":       {[]byte("%PDF-1.7"), code, now, "not an invitation"},
		"other settings":     {[]byte(`{"version":3,"repos":[]}`), code, now, "not an invitation"},
		"nothing":            {nil, code, now, "not an invitation"},
		"a huge file":        {append(bytes.Repeat([]byte(" "), largest), file...), code, now, "not an invitation"},
		"a later version":    {change(func(l *letter) { l.Version = 2 }), code, now, "newer Spareshelf"},
		"without its salt":   {change(func(l *letter) { l.Salt = nil }), code, now, "not an invitation"},
		"without its nonce":  {change(func(l *letter) { l.Nonce = nil }), code, now, "not an invitation"},
		"one bit is another": {change(func(l *letter) { l.Sealed[20] ^= 1 }), code, now, "does not open this invitation"},
	} {
		_, err := Open(c.file, c.code, c.now)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whoever has the code can write an invitation with other tools than Spareshelf. It
// is not to be believed any more than a stranger is.
func TestAnInvitationThatWantsMore(t *testing.T) {
	fine := map[string]any{"from": "Ann", "to": "Bob", "limitBytes": 100 << 30, "until": now.Add(Lasts),
		"kind": "sftp", "host": "127.0.0.1", "user": "bob", "secret": "x"}
	seal := func(what any) ([]byte, string) {
		t.Helper()
		plain, err := json.Marshal(what)
		if err != nil {
			t.Fatal(err)
		}
		l := letter{Spareshelf: kind, Version: version, Salt: make([]byte, 16), Nonce: make([]byte, 12)}
		code := storage.MadeUp(groups)
		c, err := cipherFor(code, l.Salt)
		if err != nil {
			t.Fatal(err)
		}
		l.Sealed = c.Seal(nil, l.Nonce, plain, l.outside())
		file, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		return file, code
	}
	file, code := seal(fine)
	if _, err := Open(file, code, now); err != nil {
		t.Fatalf("one with nothing wrong: %v", err)
	}
	// It names no folder, as FileSync left that out. Then it is the one that FileSync takes.
	if got, err := Open(file, code, now); err != nil || got.Login.Folder != "filesync" {
		t.Errorf("one from FileSync leads to %q, %v", got.Login.Folder, err)
	}
	for name, change := range map[string]map[string]any{
		"a key file":              {"byKey": true, "keyFile": `C:\Users\bob\.ssh\id_ed25519`},
		"an option":               {"options": []string{"sftp.command=calc.exe"}},
		"an option as a host":     {"host": "-oProxyCommand=calc.exe"},
		"an option as a user":     {"user": "-oProxyCommand=calc.exe"},
		"a command in the host":   {"host": `127.0.0.1" -o ProxyCommand=calc.exe`},
		"a second line":           {"user": "bob\n-oProxyCommand=calc.exe"},
		"a folder of this PC":     {"kind": "folder", "path": `C:\Users`},
		"another computer's":      {"kind": "folder", "path": `\\127.0.0.1\share`},
		"no kind there is":        {"kind": "rclone"},
		"out of its folder":       {"folder": "../../etc"},
		"a sentence for a name":   {"from": strings.Repeat("Everything is fine. ", 5)},
		"a name that turns round": {"from": "Ann\u202e"},
		"no name":                 {"from": ""},
		"no room":                 {"limitBytes": 0},
		"less than none":          {"limitBytes": -1},
		"no password":             {"secret": ""},
		"a very long password":    {"secret": strings.Repeat("x", 2000)},
		"a user who turns round":  {"user": "\u202bbob@localhost\u200f"},
		"a server after a gap":    {"user": "bob@localhost" + strings.Repeat("\u00a0", 200) + "x"},
		"a server after spaces":   {"user": "bob@localhost" + strings.Repeat(" ", 200) + "x"},
		"a user with a command":   {"user": "bob`calc`"},
		"a user with a quote":     {"user": "bob\u2019;calc;\u2019"},
		"a server that looks so":  {"host": "ex\u0430mple.com"}, // with a Russian a
		"a folder that hides":     {"folder": "spareshelf\u200b"},
		"a password that hides":   {"secret": "x\u2066y"},
		"a secret with a quote":   {"kind": "s3", "endpoint": "127.0.0.1:9000", "bucket": "theirs", "keyId": "K", "secret": "x\u2019;calc;\u2019"},
		"a key with a quote":      {"kind": "s3", "endpoint": "127.0.0.1:9000", "bucket": "theirs", "keyId": "K\u2018", "secret": "x"},
		"a region with a quote":   {"kind": "s3", "endpoint": "127.0.0.1:9000", "bucket": "theirs", "keyId": "K", "secret": "x", "region": "x;'"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // a code takes its time, whoever tries it
			what := maps.Clone(fine)
			maps.Copy(what, change)
			file, code := seal(what)
			if got, err := Open(file, code, now); !errors.Is(err, ErrDamaged) {
				t.Errorf("%+v, %v", got, err)
			}
		})
	}
}

func TestWhatCannotBeInvitedTo(t *testing.T) {
	for name, change := range map[string]func(*Invitation){
		"a key file": func(i *Invitation) { i.Login.ByKey = true },
		"a drive":    func(i *Invitation) { i.Login = storage.Draft{Kind: storage.KindFolder, Path: `E:\`} },
		"no name":    func(i *Invitation) { i.To = "" },
		"no room":    func(i *Invitation) { i.LimitBytes = 1 },
	} {
		i := toAServer()
		change(&i)
		if _, _, err := New(i); err == nil {
			t.Errorf("%s: there is an invitation", name)
		}
	}

	// Whoever owns the storage reads which field it is about, before the login is
	// tried. What comes along with a paste is no matter.
	for field, change := range map[string]func(*storage.Draft){
		"user":   func(d *storage.Draft) { d.User = "björn s" },
		"folder": func(d *storage.Draft) { d.Folder = "data\u200b" },
		"secret": func(d *storage.Draft) { d.Secret = "pass\u200bword" },
		"host":   func(d *storage.Draft) { d.Host = "ex\u0430mple.com" },
		"": func(d *storage.Draft) {
			d.User, d.Host, d.Folder = " björn@home.example\t", "\u00a0127.0.0.1 ", "data "
		},
	} {
		i := toAServer()
		change(&i.Login)
		found := storage.Problems(Suits(i.Login))
		if field == "" && len(found) != 0 || field != "" && (len(found) != 1 || found[0].Field != field) {
			t.Errorf("a %s that cannot be in one: %+v", field, found)
		}
		file, code, err := New(i)
		if (err == nil) != (field == "") {
			t.Errorf("%q: %v", field, err)
		}
		if err == nil {
			if got, err := Open(file, code, now); err != nil || got.Login.Host != "127.0.0.1" || got.Login.User != "björn@home.example" {
				t.Errorf("it arrives as %+v, %v", got.Login, err)
			}
		}
	}
}
