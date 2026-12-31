package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

const gib = 1 << 30

// told is every finding in one text, each with whether it stops the invitation.
func told(t Trial) string {
	var b strings.Builder
	for _, f := range t.Findings {
		if f.Stops {
			b.WriteString("STOP ")
		}
		b.WriteString(f.What + " → " + f.Do + "\n")
	}
	return b.String()
}

func everything(t *testing.T, root string) (all []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(at string, _ os.DirEntry, err error) error {
		all = append(all, at)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// ownRepo is one of the owner's repositories as the settings open it.
func ownRepo(address, user, password string, options ...string) *restic.Repo {
	r := &restic.Repo{URL: address, Backend: config.BackendOf(address), Options: options}
	if user != "" {
		r.Account = func() (restic.Account, error) { return restic.Account{Name: user, Secret: password}, nil }
	}
	return r
}

// homes is a server with two homes on it, and the owner's backups in two places.
// Each login that begins in one of the homes needs a server of its own: the tries run
// side by side, and for a moment one would find what another stores there.
func homes(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	for _, name := range []string{"etc/passwd", "home/owner/spareshelf/config", "home/ann/.bashrc", "srv/own/config"} {
		put(t, filepath.Join(root, filepath.FromSlash(name)), "x")
	}
	return root
}

func TestALoginForSomebodyElse(t *testing.T) {
	newProfile(t)
	// Places to be locked into: an empty one, one with a folder to write in, and
	// ones with something in them.
	folder := func(parts ...string) string {
		dir := filepath.Join(append([]string{t.TempDir()}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	// One each, since the tries below run side by side.
	empty := map[string]string{"ann": folder(), "reader": folder(), "shell": folder(), "tunnel": folder()}
	withData, inData, asData := folder("a"), folder("b"), folder("c")
	for _, dir := range []string{withData, inData, asData} {
		if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	used := folder()
	put(t, filepath.Join(used, "holiday.jpg"), "x")
	begun := folder()
	put(t, filepath.Join(begun, "spareshelf", "config"), "x")
	put(t, filepath.Join(begun, "spareshelf", "keys", "0a"), "x")
	noted := folder()
	put(t, filepath.Join(noted, "spareshelf", TermsFile), "x")
	put(t, filepath.Join(noted, ".ssh", "authorized_keys"), "x")
	if err := os.MkdirAll(filepath.Join(noted, "lost+found"), 0o755); err != nil {
		t.Fatal(err)
	}
	before, byName := folder(), folder()
	put(t, filepath.Join(before, "filesync", TermsFile), "x")
	put(t, filepath.Join(byName, "filesync", TermsFile), "x")
	older := folder()
	put(t, filepath.Join(older, ".zfs", "snapshot", "monday", ".bashrc"), "x")
	put(t, filepath.Join(older, ".zfs", "snapshot", "tuesday", "tax return.pdf"), "x")

	in := func(root string, more func(*storagetest.Login)) storagetest.Login {
		l := storagetest.Login{Password: "pass word", Root: root, Start: "/", Hidden: []string{"/.zfs"}}
		if more != nil {
			more(&l)
		}
		return l
	}
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"owner":   {Password: "mine", Root: homes(t), Start: "/home/owner"},
		"ann":     in(empty["ann"], func(l *storagetest.Login) { l.Free, l.Total = 60*gib, 80*gib }),
		"data":    in(withData, nil),
		"in-data": in(inData, nil),
		"as-data": in(asData, nil),
		"used":    in(used, nil),
		"begun":   in(begun, nil),
		"noted":   in(noted, nil),
		"before":  in(before, nil),
		"b-named": in(byName, nil),
		"older":   in(older, nil),
		"reader":  in(empty["reader"], func(l *storagetest.Login) { l.ReadOnly = true }),
		"shell":   in(empty["shell"], func(l *storagetest.Login) { l.Shell = true }),
		"tunnel":  in(empty["tunnel"], func(l *storagetest.Login) { l.Tunnel = true }),
		"at-home": {Password: "pass word", Root: homes(t), Start: "/home/ann"},
		// Nothing can be listed outside the home, and what is there opens.
		"blind": {Password: "pass word", Root: homes(t), Start: "/home/ann", Closed: []string{"/", "/home", "/home/owner", "/srv"}},
	})
	address := func(user, folder string) string { return "sftp://" + user + "@127.0.0.1:" + port + "/" + folder }
	args := "sftp.args=" + sshOptions + " -o PubkeyAuthentication=no -o PreferredAuthentications=password"
	mine := []Own{
		// Its owner goes there by another name.
		{"Home", ownRepo(strings.Replace(address("owner", "spareshelf"), "127.0.0.1", "localhost", 1), "owner", "mine", args)},
		{"Top", ownRepo(address("owner", "/srv/own"), "owner", "mine", args)},
		{"Drive", ownRepo(`D:\backups`, "", "")},
	}

	for _, c := range []struct {
		user, folder string
		stops        []string // what each finding that stops it says, in any order
		notes        []string
	}{
		{user: "ann"},
		{user: "in-data", folder: "data/spareshelf"},
		{user: "as-data", folder: "data"},
		{user: "data", stops: []string{"something in / already: data. → Make them a folder of their own with nothing in it. " +
			"If one of these is meant to be theirs, type that one as the folder, such as data/spareshelf."}},
		{user: "noted"},
		{user: "before", stops: []string{"was given away before, in the folder filesync. → To give it away again, type filesync as the folder."}},
		{user: "b-named", folder: "filesync"},
		{user: "used", stops: []string{"something in / already: holiday.jpg."}},
		{user: "begun", stops: []string{"backups in /spareshelf already"}},
		{user: "older", stops: []string{"In /.zfs/snapshot/tuesday there is tax return.pdf"}},
		{user: "reader", stops: []string{"Nothing can be stored with this login"}},
		{user: "shell", stops: []string{"can run programs on your server"}},
		{user: "tunnel", stops: []string{"passes this login's connections on"}},
		{user: "at-home", stops: []string{"gets out of its folder. In /home it sees owner.",
			"gets to your own backups, in /home/owner/spareshelf.", "gets to your own backups, in /srv/own."}},
		{user: "blind", stops: []string{"gets to your own backups, in /home/owner/spareshelf.",
			"gets to your own backups, in /srv/own."}},
		{user: "owner", stops: []string{"your own login for that server"}},
	} {
		t.Run(c.user+" "+c.folder, func(t *testing.T) {
			t.Parallel()
			password := "pass word"
			if c.user == "owner" {
				password = "mine"
			}
			d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: c.user, Secret: password, Folder: c.folder}
			got, err := d.Try(t.Context(), 50*gib, mine)
			if err != nil {
				t.Fatal(err)
			}
			says := told(got)
			for _, want := range c.stops {
				if !slices.ContainsFunc(strings.Split(says, "\n"), func(l string) bool {
					return strings.HasPrefix(l, "STOP ") && strings.Contains(l, want)
				}) {
					t.Errorf("it does not say %q", want)
				}
			}
			if n := strings.Count(says, "STOP "); n != len(c.stops) || got.Passed() != (n == 0) {
				t.Errorf("%d findings stop it, want %d", n, len(c.stops))
			}
			if t.Failed() {
				t.Logf("it says:\n%s", says)
			}
			if c.user == "ann" && (got.Free != 60*gib || got.Total != 80*gib || len(got.Findings) != 0) {
				t.Errorf("%d free of %d; it says:\n%s", got.Free, got.Total, says)
			}
		})
	}
	t.Cleanup(func() {
		for user, dir := range empty {
			if left := everything(t, dir); len(left) != 1 {
				t.Errorf("trying %s left something behind: %v", user, left)
			}
		}
	})
}

// What was not looked at is said, or it would pass for having been looked at. None
// of it keeps anybody from being invited.
func TestWhatATryCannotFindOut(t *testing.T) {
	newProfile(t)
	home := t.TempDir()
	for _, f := range []string{".bashrc", ".netrc", ".ssh/authorized_keys", ".ssh/id_ed25519", ".zfs/snapshot/monday/.profile"} {
		put(t, filepath.Join(home, filepath.FromSlash(f)), "x")
	}
	states := t.TempDir()
	for i := range 45 {
		if err := os.MkdirAll(filepath.Join(states, ".zfs", "snapshot", strconv.Itoa(i), "spareshelf"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	put(t, filepath.Join(bin, "#recycle", "spareshelf", testFile+"0a"), "x")
	put(t, filepath.Join(bin, ofWindows, "IndexerVolumeGuid"), "x")
	full := t.TempDir()
	put(t, filepath.Join(full, "#recycle", "2024", "tax return.pdf"), "x")

	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"owner":   {Password: "mine", Root: homes(t), Start: "/srv"},
		"plain":   {Password: "x", Root: t.TempDir(), Start: "/"},
		"plain-2": {Password: "x", Root: t.TempDir(), Start: "/"},
		"blind":   {Password: "x", Root: homes(t), Start: "/home/ann", Closed: []string{"/", "/home"}},
		"blind-2": {Password: "x", Root: homes(t), Start: "/home/ann", Closed: []string{"/", "/home"}},
		"home":    {Password: "x", Root: home, Start: "/"},
		"states":  {Password: "x", Root: states, Start: "/", Hidden: []string{"/.zfs"}},
		"bin":     {Password: "x", Root: bin, Start: "/"},
		"full":    {Password: "x", Root: full, Start: "/"},
	})
	args := "sftp.args=" + sshOptions + " -o PubkeyAuthentication=no -o PreferredAuthentications=password -o NumberOfPasswordPrompts=1"
	address := "sftp://owner@127.0.0.1:" + port + "/"
	noPassword := ownRepo(address+"own", "", "", args)
	noPassword.Account = func() (restic.Account, error) {
		return restic.Account{}, &NoSecretError{Repo: "Lost", What: "password"}
	}

	for _, c := range []struct {
		user  string
		mine  []Own
		notes []string
		stop  string
	}{
		{user: "plain"},
		{user: "plain-2", mine: []Own{
			{"By rclone", ownRepo("rclone:", "", "")},
			{"By hand", ownRepo("sftp:nowhere:own", "", "", "sftp.command=ssh nowhere -s sftp")},
			{"Lost", noPassword},
			{"Changed", ownRepo(address+"own", "owner", "an old one", args)},
			{"Bucket", ownRepo("s3:http://127.0.0.1:1/b/x", "k", "s")},
			{"There", ownRepo(address+"/srv/own", "", "", args)},
		}, notes: []string{"where on a server your backups in “By rclone”, “By hand”, “Lost” and 1 more are"}},
		{user: "blind", notes: []string{"no list of what is in /home and /."}},
		{user: "blind-2", mine: []Own{{"There", ownRepo(address+"/srv/own", "", "", args)}},
			notes: []string{"no list of what is in"}, stop: "gets to your own backups, in /srv/own."},
		{user: "home", notes: []string{"hidden files where this login begins: .netrc and .ssh."}},
		{user: "states", notes: []string{"There are 45 older states of the storage in /.zfs/snapshot. Spareshelf looked into 20 of them"}},
		{user: "bin"},
		{user: "full", stop: "something in / already: #recycle."},
	} {
		t.Run(c.user, func(t *testing.T) {
			t.Parallel()
			d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: c.user, Secret: "x"}
			got, err := d.Try(t.Context(), 50*gib, c.mine)
			if err != nil {
				t.Fatal(err)
			}
			says := told(got)
			for _, want := range c.notes {
				if !strings.Contains(says, want) {
					t.Errorf("no word of %q", want)
				}
			}
			stops := strings.Count(says, "STOP ")
			if len(got.Findings) != len(c.notes)+stops || got.Passed() != (c.stop == "") || !strings.Contains(says, c.stop) {
				t.Errorf("passed is %v, for %q", got.Passed(), c.stop)
			}
			if t.Failed() {
				t.Logf("it says:\n%s", says)
			}
		})
	}
}

// A folder on a NAS. It is one on this PC here, but for how it is reached there is
// no difference to Spareshelf, and the last case goes the way a real one does.
func TestAFolderForSomebodyElse(t *testing.T) {
	newProfile(t)
	for _, c := range []struct {
		name string
		put  []string // what is in the shared folder, each a file
		mine string   // the owner's own backups, from the same place
		want string   // what stops it, or nothing
	}{
		{"empty", nil, "", ""},
		{"with what the NAS keeps there", []string{"#recycle/desktop.ini", "@snapshot/monday/@eaDir/desktop.ini", ofWindows + "/x"}, "", ""},
		{"tried before, and it keeps what is deleted", []string{"#recycle/Spareshelf backups/" + testFile + "0a"}, "", ""},
		{"given before", []string{"Spareshelf backups/" + TermsFile}, "", ""},
		{"with a recycle bin that is not empty", []string{"#recycle/2024/tax return.pdf"}, "", "already: #recycle"},
		{"with small pictures of what was there", []string{"@eaDir/photo.jpg/SYNOPHOTO_THUMB_M.jpg"}, "", "already: @eaDir"},
		{"with older states", []string{"#snapshot/monday/desktop.ini", "#snapshot/tuesday/photo.jpg"}, "", "already: #snapshot"},
		{"with files in it", []string{"photo.jpg", "Films/one"}, "", "Films and photo.jpg"},
		{"with files where the backups go", []string{"Spareshelf backups/config", "Spareshelf backups/keys/a"}, "", "There are backups in"},
		{"with the owner's backups", nil, "Mine", "Your own backups are in that shared folder"},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := t.TempDir()
			for _, f := range c.put {
				put(t, filepath.Join(top, filepath.FromSlash(f)), "x")
			}
			var mine []Own
			if c.mine != "" {
				mine = []Own{{"Mine", ownRepo(filepath.Join(top, c.mine), "", "")}, {"Server", ownRepo("sftp:nowhere:x", "", "")}}
			}
			before := everything(t, top)
			var got Trial
			if err := got.share(t.Context(), sharedAs(top), filepath.Join(top, OwnFolder), mine, nil); err != nil {
				t.Fatal(err)
			}
			if after := everything(t, top); !slices.Equal(before, after) {
				t.Errorf("left behind: %q, before %q", after, before)
			}
			if c.want == "" {
				if !got.Passed() || !strings.Contains(told(got), "theirs has not been tried") || got.Total == 0 {
					t.Errorf("%+v", got)
				}
			} else if got.Passed() || !strings.Contains(told(got), c.want) {
				t.Errorf("no word of %q in\n%s", c.want, told(got))
			}
		})
	}

	// This PC under the name every PC has for itself. The shared folder is the whole
	// drive then, with everything on it.
	dir := t.TempDir()
	letter := filepath.VolumeName(dir)[:1]
	d := Draft{Kind: KindFolder, Path: `\\localhost\` + letter + `$` + dir[2:]}
	got, err := d.Try(t.Context(), gib, nil)
	switch {
	case field(err) == "path":
		t.Skipf("this PC does not get at its own drives that way: %v", err)
	case err != nil || got.Passed() || !strings.Contains(told(got), "There is something in"):
		t.Errorf("%v\n%s", err, told(got))
	}
	if left := everything(t, dir); len(left) != 1 {
		t.Errorf("left behind: %q", left)
	}
	// Whoever has a folder further up could turn the way to it into another one.
	link := filepath.Join(dir, "a link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d.Path += `\a link\theirs`
	if got, err := d.Try(t.Context(), gib, nil); err != nil || got.Passed() || len(got.Findings) != 1 || !strings.Contains(told(got), `\a link is a link to somewhere else.`) {
		t.Errorf("a folder behind a link: %v\n%s", err, told(got))
	}
	d.Path = dir
	if _, err := d.Try(t.Context(), gib, nil); err == nil || field(err) != "path" || !strings.Contains(err.Error(), "A drive has no logins") {
		t.Errorf("a drive: %v", err)
	}
}

// Two logins can lead to the same folder, and so can two addresses of a NAS. Until somebody
// has moved in there, only the note in it says that it is theirs.
func TestAPlaceThatSomebodyElseHas(t *testing.T) {
	newProfile(t)
	folder := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: folder, Start: "/"},
		"ben": {Password: "y", Root: folder, Start: "/"},
	})
	login := func(user, secret string) Draft {
		return Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: user, Secret: secret}
	}
	hers, his := login("ann", "x"), login("ben", "y")
	r, err := hers.Repo()
	if err != nil {
		t.Fatal(err)
	}
	terms, err := NewTerms("Cat", gib)
	if err != nil {
		t.Fatal(err)
	}
	other, back := terms, terms
	other.ID, back.TakenBack = newID(), true
	ann := Theirs{"Ann", Given{URL: r.URL, Login: hers, Terms: terms}}

	const has, had = "STOP This is the folder that Ann has already, by another address. → Make them a folder of their own",
		"STOP This is the folder that Ann had, and the login you made for them may still open it. → Delete that login where you made it"
	for _, c := range []struct {
		name string
		says Terms // what the note there says
		who  Draft
		want string // what is found, or nothing
	}{
		{"hers, with another login", terms, his, has},
		{"hers, with her own", terms, hers, ""},
		{"it was hers", back, his, had},
		// The note is another one, and still her login gets there.
		{"somebody's that nobody here knows of", other, his, "STOP This folder is inside the one that Ann's login opens"},
	} {
		if err := hers.Give(t.Context(), c.says); err != nil {
			t.Fatal(err)
		}
		got, err := c.who.Try(t.Context(), gib, nil, ann)
		if err != nil || len(got.Findings) != strings.Count(c.want, "STOP") || !strings.Contains(told(got), c.want) {
			t.Errorf("%s: %v, it says:\n%s", c.name, err, told(got))
		}
	}

	// The same on a NAS, where nobody's login can be told from here.
	top := t.TempDir()
	at := filepath.Join(top, OwnFolder)
	put(t, filepath.Join(at, TermsFile), "")
	for _, c := range []struct {
		name   string
		says   Terms
		hers   string
		ending bool
		want   string
	}{
		{"by another address", terms, filepath.Join(t.TempDir(), OwnFolder), false, has},
		{"by another address, and it was hers", back, filepath.Join(t.TempDir(), OwnFolder), true, had},
		{"it was hers", back, at, true, "Ann had this folder before. → If it is for somebody else now, take away Ann's access to it on the NAS."},
		{"hers once more", terms, at, false, ""},
	} {
		if err := c.says.write(t.Context(), remote.Here(at)); err != nil {
			t.Fatal(err)
		}
		got := Trial{Repo: config.Repo{URL: at}}
		err := got.share(t.Context(), sharedAs(top), at, nil, []Theirs{{"Ann", Given{URL: c.hers, Terms: terms, Ending: c.ending}}})
		if err != nil || got.Passed() == strings.HasPrefix(c.want, "STOP ") || !strings.Contains(told(got), c.want) || c.want == "" && len(got.Findings) != 1 {
			t.Errorf("on a NAS, %s: %v, it says:\n%s", c.name, err, told(got))
		}
	}
}

// Whoever gives the first friend the folder "friends", and the next one "friends/ben", has the
// first one able to delete what the next one keeps. From in there it looks like any other.
func TestAFolderInsideSomebodyElses(t *testing.T) {
	newProfile(t)
	top := t.TempDir()
	friends := filepath.Join(top, "friends")
	inside, beside := filepath.Join(friends, "later", "ben"), filepath.Join(top, "cy")
	for _, name := range []string{"config", "keys/one", "snapshots/one"} {
		put(t, filepath.Join(friends, "spareshelf", name), "x")
	}
	for n := range 256 { // as restic has them, which are more than are looked into
		put(t, filepath.Join(friends, "spareshelf", "data", fmt.Sprintf("%02x", n), "pack"), "x")
	}
	put(t, filepath.Join(friends, "private", "letter.txt"), "x")
	many := filepath.Join(top, "many")
	for n := range mostFolders {
		if err := os.MkdirAll(filepath.Join(many, "photos", fmt.Sprint(n)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{inside, beside} {
		if err := os.MkdirAll(filepath.Join(dir, "spareshelf"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann":  {Password: "x", Root: friends, Start: "/", Closed: []string{"/private"}},
		"many": {Password: "x", Root: many, Start: "/"},
		"off":  {Password: "x", HangsUp: true},
		"ben":  {Password: "y", Root: inside, Start: "/"},
		"cy":   {Password: "y", Root: beside, Start: "/"},
	})
	of := func(host, user, secret string, ending bool) Theirs {
		d := Draft{Kind: KindSFTP, Host: host, Port: port, User: user, Secret: secret}
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		return Theirs{"Ann", Given{URL: r.URL, Login: d, Ending: ending}}
	}
	hers, lost := of("127.0.0.1", "ann", "x", false), of("127.0.0.1", "ann", "x", false)
	lost.Login = Draft{}
	clean := func(dir string) {
		t.Helper()
		if left := everything(t, dir); len(left) != 2 {
			t.Errorf("something was left behind: %v", left)
		}
	}
	const stops, unknown = insideAnns, notFoundOut
	for name, c := range map[string]struct {
		who  string
		has  Theirs
		want string // what is found, or nothing
	}{
		"inside hers":                       {"ben", hers, stops},
		"inside hers, which was taken back": {"ben", of("127.0.0.1", "ann", "x", true), stops},
		"beside hers":                       {"cy", hers, ""},
		"her login was changed":             {"cy", of("127.0.0.1", "ann", "old", false), unknown},
		"her login is gone, as it should":   {"cy", of("127.0.0.1", "ann", "old", true), ""},
		"her login is let in from nowhere":  {"cy", of("127.0.0.1", "off", "x", true), unknown},
		"nobody here knows her login":       {"cy", lost, unknown},
		"she has more than is looked into":  {"cy", of("127.0.0.1", "many", "x", false), unknown},
		"on another server":                 {"cy", of("localhost", "ann", "old", false), ""},
		"it is hers":                        {"cy", of("127.0.0.1", "cy", "y", false), ""},
		"she has a folder on a NAS":         {"cy", Theirs{"Ann", Given{URL: `\\127.0.0.1\ann`}}, ""},
	} {
		d := of("127.0.0.1", c.who, "y", false).Login
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		at, err := sshTo(d.open("", r, NobodysPassword))
		if err != nil {
			t.Fatal(err)
		}
		got := Trial{Repo: r}
		if err := got.insideLogin(t.Context(), at, "/spareshelf", []Theirs{c.has}); err != nil || !strings.HasPrefix(told(got), c.want) || c.want == "" && len(got.Findings) != 0 {
			t.Errorf("%s: %v, it says:\n%s", name, err, told(got))
		}
	}
	clean(inside)
	clean(beside)

	d := of("127.0.0.1", "ben", "y", false).Login
	if got, err := d.Try(t.Context(), gib, nil, hers); err != nil || got.Passed() || !strings.Contains(told(got), stops) {
		t.Errorf("all of it: %v, it says:\n%s", err, told(got))
	}
	clean(inside)

	// Somebody tires of waiting, and nothing is left behind all the same.
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	at, err := sshTo(d.open("", r, NobodysPassword))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(500*time.Millisecond, stop)
	defer stop()
	if err := (&Trial{Repo: r}).insideLogin(ctx, at, "/spareshelf", slices.Repeat([]Theirs{of("127.0.0.1", "many", "x", false)}, 200)); !errors.Is(err, context.Canceled) {
		t.Errorf("it was stopped, and says %v", err)
	}
	clean(inside)
}

const (
	insideAnns  = "STOP This folder is inside the one that Ann's login opens, so Ann could delete what is in it. → Make them a folder beside that one"
	notFoundOut = "Spareshelf could not find out whether this folder is inside the one Ann has. → If it is, Ann could delete what is in it."
)

// sharedAs stands for a NAS that shares some folders. The innermost comes first.
func sharedAs(folders ...string) func(string) string {
	return func(at string) string {
		for _, top := range folders {
			if config.Covers(top, at) {
				return top
			}
		}
		return at
	}
}

// A NAS can share the first friend's folder as \\nas\friends, and one in it as \\nas\ben.
func TestASharedFolderInsideSomebodyElses(t *testing.T) {
	top := t.TempDir()
	friends, many, shut := filepath.Join(top, "friends"), filepath.Join(top, "many"), filepath.Join(top, "shut")
	inside, beside := filepath.Join(friends, "later", "ben"), filepath.Join(top, "cy")
	put(t, filepath.Join(friends, OwnFolder, TermsFile), "")
	for n := range mostFolders {
		for _, dir := range []string{filepath.Join(many, "photos"), filepath.Join(friends, "#recycle")} {
			if err := os.MkdirAll(filepath.Join(dir, fmt.Sprint(n)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, dir := range []string{inside, beside, shut} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("icacls", shut, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", shut, "/reset").Run() })
	shared := func(at string) string {
		if strings.HasPrefix(at, `\\`) {
			return friends // which is not looked into then
		}
		return sharedAs(inside, friends, beside, many, shut)(at)
	}
	of := func(url string, ending bool) Theirs { return Theirs{"Ann", Given{URL: url, Ending: ending}} }
	hers := filepath.Join(friends, OwnFolder)
	for name, c := range map[string]struct {
		folder string
		has    Theirs
		want   string // what is found, or nothing
	}{
		"inside hers":                       {inside, of(hers, false), insideAnns},
		"inside hers, which was taken back": {inside, of(hers, true), insideAnns},
		"inside hers, in small letters":     {inside, of(strings.ToLower(hers), false), insideAnns},
		"beside hers":                       {beside, of(hers, false), ""},
		"hers is shared no more":            {beside, of(filepath.Join(top, "gone", OwnFolder), true), ""},
		"hers opens for nobody here":        {beside, of(filepath.Join(shut, OwnFolder), false), notFoundOut},
		"she has more than is looked into":  {beside, of(filepath.Join(many, OwnFolder), false), notFoundOut},
		"on another computer":               {inside, of(`\\127.0.0.1\friends`, false), ""},
		"it is hers":                        {inside, of(filepath.Join(inside, OwnFolder), false), ""},
		"she has a login on a server":       {inside, of("sftp://ann@127.0.0.1/spareshelf", false), ""},
	} {
		at := filepath.Join(c.folder, OwnFolder)
		got := Trial{Repo: config.Repo{URL: at}}
		err := got.share(t.Context(), shared, at, nil, []Theirs{c.has})
		if err != nil || got.Passed() != (c.want != insideAnns) || !strings.HasPrefix(told(got), c.want) || c.want == "" && len(got.Findings) != 1 {
			t.Errorf("%s: %v, it says:\n%s", name, err, told(got))
		}
		if left := everything(t, c.folder); len(left) != 1 {
			t.Errorf("%s: something was left behind: %v", name, left)
		}
	}

	// Somebody tires of waiting, and nothing is left behind all the same.
	ctx, stop := context.WithCancel(t.Context())
	stop()
	err := new(Trial).inside(ctx, inTime{remote.Here(inside)}, []Theirs{of(hers, false)}, func(context.Context, Theirs, string) (bool, error) { return false, nil })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("it was stopped, and says %v", err)
	}
	if left := everything(t, inside); len(left) != 1 {
		t.Errorf("something was left behind: %v", left)
	}
	if in, err := sees(ctx, remote.Here(friends), TermsFile, notThere, ""); in || !errors.Is(err, context.Canceled) {
		t.Errorf("it goes on looking: %v, %v", in, err)
	}
}

// inTime is a folder where nothing more is deleted for somebody who waits no longer.
type inTime struct{ remote.Folder }

func (f inTime) Remove(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Folder.Remove(ctx, name)
}

func TestTheComputerThatSharesAFolder(t *testing.T) {
	for at, want := range map[string]string{`\\nas\friends\ann`: "nas", `\\NAS.local\friends`: "NAS.local", `\\nas`: "nas", "": ""} {
		if got := computerOf(at); got != want {
			t.Errorf("%s: %q, want %q", at, got, want)
		}
	}
}

func TestTheSameServer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"nas.local", "NAS.local", true},
		{"nas.local", "nas", false},
		{"u123456-sub1.your-storagebox.de", "u123456-sub22.your-storagebox.de", true},
		{"u123456.your-storagebox.de", "U123456-sub1.your-storagebox.de", true},
		{"u123456-sub1.your-storagebox.de", "u1234567-sub1.your-storagebox.de", false},
		{"home-sub1.example.com", "home-sub2.example.com", false},
	} {
		if a, b := (onSSH{host: c.a}), (onSSH{host: c.b}); sameServer(a, b) != c.same || sameServer(b, a) != c.same {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.same)
		}
	}
}

func TestALoginWithTooLittleRoom(t *testing.T) {
	newProfile(t)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: t.TempDir(), Start: "/", Free: 30 * gib, Total: 80 * gib},
	})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x"}
	got, err := d.Try(t.Context(), 50*gib, nil)
	if err != nil || !got.Passed() || !strings.Contains(told(got), "There is room for 30 GiB there now, and you are giving them 50 GiB.") {
		t.Errorf("%v, it says:\n%s", err, told(got))
	}
	// A login that does not work is no finding about it.
	d.Secret = "a guess"
	if _, err := d.Try(t.Context(), 50*gib, nil); err == nil || !strings.Contains(err.Error(), "refused the sign-in") {
		t.Errorf("with another password: %v", err)
	}
	d.Secret = ""
	if _, err := d.Try(t.Context(), 50*gib, nil); err == nil || field(err) != "secret" {
		t.Errorf("with none: %v", err)
	}
}

// Nobody has to be asked for these.
func TestTheMainLoginOfABox(t *testing.T) {
	d := Draft{Kind: KindHetzner, User: "u123456", Secret: "x"}
	got, err := d.Try(t.Context(), 50*gib, nil)
	if err != nil || got.Passed() || !strings.Contains(told(got), "main login of the Storage Box") {
		t.Errorf("%v, it says:\n%s", err, told(got))
	}
	if _, err := (Draft{Kind: KindFolder, Path: t.TempDir()}).Try(t.Context(), 50*gib, nil); err == nil ||
		!strings.Contains(err.Error(), "has no logins") {
		t.Errorf("a drive: %v", err)
	}
}

// gate keeps rclone's key to some of its buckets.
func gate(t *testing.T, port string, showsNames bool, open ...string) (endpoint string) {
	t.Helper()
	return storagetest.InFront(t, port, func(_ *http.Request, bucket, _ string) int {
		if bucket == "" && !showsNames || bucket != "" && !slices.Contains(open, bucket) {
			return http.StatusForbidden
		}
		return 0
	})
}

func TestAKeyForSomebodyElse(t *testing.T) {
	newProfile(t)
	root := t.TempDir()
	for _, bucket := range []string{"theirs", "shared"} {
		if err := os.Mkdir(filepath.Join(root, bucket), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(root, "mine", "spareshelf", "config"), "x")
	put(t, filepath.Join(root, "used", "holiday.jpg"), "x")
	put(t, filepath.Join(root, "shared", "own", "config"), "x")
	put(t, filepath.Join(root, "before", "filesync", TermsFile), "x")
	put(t, filepath.Join(root, "begun", "spareshelf", "config"), "x")
	put(t, filepath.Join(root, "begun", "spareshelf", "keys", "0a"), "x")
	port := storagetest.Serve(t, "s3", "--auth-key", "THEIRS,SECRETKEY", root)

	shut := gate(t, port, false, "theirs", "used", "begun", "nowhere", "shared", "before")
	for name, c := range map[string]struct {
		endpoint, bucket string
		key              string
		stops, notes     []string
	}{
		"as it should be":      {endpoint: shut, bucket: "theirs"},
		"it shows names":       {endpoint: gate(t, port, true, "theirs"), bucket: "theirs", notes: []string{"what yours are called: "}},
		"it opens everything":  {endpoint: "http://127.0.0.1:" + port, bucket: "theirs", stops: []string{"This key opens other buckets too: "}},
		"it opens one of mine": {endpoint: gate(t, port, false, "theirs", "mine"), bucket: "theirs", stops: []string{"This key opens other buckets too: mine."}},
		"in use":               {endpoint: shut, bucket: "used", stops: []string{"something in the bucket used already: holiday.jpg."}},
		"given before":         {endpoint: shut, bucket: "before", stops: []string{"To give it away again, type filesync as the folder."}},
		"backups there":        {endpoint: shut, bucket: "begun", stops: []string{"backups in spareshelf of that bucket already"}},
		"mine beside it": {endpoint: shut, bucket: "shared", stops: []string{"something in the bucket shared already: own.",
			"gets to your own backups, in shared/own."}},
		"no such bucket": {endpoint: shut, bucket: "nowhere", stops: []string{"no bucket called nowhere"}},
	} {
		t.Run(name, func(t *testing.T) {
			mine := []Own{
				{"Mine", ownRepo("s3:"+c.endpoint+"/mine/spareshelf", "MINE", "x")},
				{"Shared", ownRepo("s3:"+c.endpoint+"/shared/own", "MINE", "x")},
				{"By hand", ownRepo("s3:"+c.endpoint+"/by-hand/spareshelf", "", "")},
			}
			d := Draft{Kind: KindS3, Endpoint: c.endpoint, Bucket: c.bucket, KeyID: "THEIRS", Secret: "SECRETKEY"}
			if name != "it opens everything" && name != "mine beside it" {
				mine = slices.Delete(mine, 1, 2)
			}
			got, err := d.Try(t.Context(), 50*gib, mine)
			if err != nil {
				t.Fatal(err)
			}
			says := told(got)
			for _, want := range c.stops {
				if !strings.Contains(says, "STOP ") || !strings.Contains(says, want) {
					t.Errorf("it does not say %q", want)
				}
			}
			for _, want := range c.notes {
				if !strings.Contains(says, want) {
					t.Errorf("it does not say %q", want)
				}
			}
			if n := strings.Count(says, "STOP "); n != len(c.stops) || got.Passed() != (n == 0) ||
				len(got.Findings) != len(c.stops)+len(c.notes) {
				t.Errorf("%d findings stop it, want %d", n, len(c.stops))
			}
			if t.Failed() {
				t.Logf("it says:\n%s", says)
			}
		})
	}

	own := []Own{{"Mine", ownRepo("s3:"+shut+"/theirs/spareshelf", "THEIRS", "SECRETKEY")}}
	d := Draft{Kind: KindS3, Endpoint: shut, Bucket: "theirs", KeyID: "THEIRS", Secret: "SECRETKEY"}
	if got, err := d.Try(t.Context(), 50*gib, own); err != nil || !strings.Contains(told(got), "This is your own access key") {
		t.Errorf("the owner's own key: %v, it says:\n%s", err, told(got))
	}
	// Once somebody lives there, their backups are no reason against it, and what else the key
	// opens still is.
	for name, c := range map[string]struct {
		endpoint, bucket string
		mine             []Own
		stops            string
	}{
		"as it should be":     {shut, "begun", []Own{{"Mine", ownRepo("s3:"+shut+"/mine/spareshelf", "MINE", "x")}}, ""},
		"it opens everything": {"http://127.0.0.1:" + port, "begun", nil, "This key opens other buckets too: "},
		"the owner's own":     {shut, "theirs", own, "This is your own access key"},
	} {
		later := Draft{Kind: KindS3, Endpoint: c.endpoint, Bucket: c.bucket, KeyID: "THEIRS", Secret: "SECRETKEY"}
		got, err := later.Beyond(t.Context(), c.mine)
		if err != nil || got.Passed() != (c.stops == "") || !strings.Contains(told(got), c.stops) {
			t.Errorf("%s, once somebody lives there: %v, it says:\n%s", name, err, told(got))
		}
	}
	d.Secret = "WRONG"
	if _, err := d.Try(t.Context(), 50*gib, nil); err == nil || !strings.Contains(err.Error(), "refused the secret access key") {
		t.Errorf("with another secret: %v", err)
	}
	if left := everything(t, filepath.Join(root, "theirs")); len(left) != 1 {
		t.Errorf("a try left something behind: %v", left)
	}
}

// Of two people with a key each, neither may get to what the other has: not with the new key,
// and not with the one that was given away before.
func TestKeysOfTwo(t *testing.T) {
	newProfile(t)
	root := t.TempDir()
	terms, err := NewTerms("Cat", gib)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "ann", "spareshelf", TermsFile), "")
	if err := terms.write(t.Context(), remote.Here(filepath.Join(root, "ann", "spareshelf"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "ben"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "ANN,ann-secret", "--auth-key", "BEN,ben-secret", root)
	// What each key may do: "ann" is all in that bucket, "ann/files" to read what is in it
	// without any list, and "ann/spareshelf" only what is in that folder.
	start := func(may map[string][]string) (endpoint string) {
		return storagetest.InFront(t, port, func(r *http.Request, bucket, name string) int {
			_, key, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
			key, _, _ = strings.Cut(key, "/")
			can := may[key]
			switch under := name + r.URL.Query().Get("prefix"); {
			case slices.Contains(can, "nothing that makes sense"):
				return http.StatusInternalServerError
			case bucket != "" && (slices.Contains(can, bucket) || name != "" && slices.Contains(can, bucket+"/files") ||
				strings.HasPrefix(under, "spareshelf/") && slices.Contains(can, bucket+"/spareshelf")):
				return 0
			}
			return http.StatusForbidden
		})
	}
	of := func(endpoint, bucket, key string) (Draft, string) {
		d := Draft{Kind: KindS3, Endpoint: endpoint, Bucket: bucket, KeyID: key, Secret: strings.ToLower(key) + "-secret"}
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		return d, r.URL
	}
	const all, files, hersOpens, lost = "STOP This key opens other buckets too: ann.", "STOP This key gets to Ann's space, in ann/spareshelf.",
		"STOP Ann's key opens this bucket too, so Ann could delete what is in it. → If Ann doesn't need that key any more, delete it at your provider.",
		"This PC doesn't have Ann's key, so Spareshelf could not find out whether that opens this bucket too. → "
	for name, c := range map[string]struct {
		his, hers []string
		had       string // the bucket that she has, "ann" unless it says so
		lost      bool   // whether this PC doesn't have her key any more
		over      bool   // whether hers was taken back
		out, in   string // what is found of his key, and what of hers
	}{
		"each has their own":                    {his: []string{"ben"}, hers: []string{"ann"}},
		"his opens hers":                        {his: []string{"ben", "ann"}, hers: []string{"ann"}, out: all},
		"his opens the files in hers":           {his: []string{"ben", "ann/files"}, hers: []string{"ann"}, out: files},
		"his opens hers, and hers is lost":      {his: []string{"ben", "ann"}, lost: true, out: all, in: lost + "Type it again under"},
		"hers is lost":                          {his: []string{"ben"}, lost: true, in: lost + "Type it again under"},
		"hers is lost, and her space is over":   {his: []string{"ben"}, lost: true, over: true, in: lost + "Ann's space was taken back."},
		"hers is lost, and she had his":         {his: []string{"ben"}, had: "ben", lost: true},
		"hers opens his":                        {his: []string{"ben"}, hers: []string{"ann", "ben"}, in: hersOpens},
		"hers opens the folder in his":          {his: []string{"ben"}, hers: []string{"ann", "ben/spareshelf"}, in: hersOpens},
		"she had his, and her key still works":  {his: []string{"ben"}, hers: []string{"ben"}, had: "ben", over: true, in: hersOpens},
		"she had his, and her key is deleted":   {his: []string{"ben"}, had: "ben", over: true},
		"nobody can tell what her key gets her": {his: []string{"ben"}, hers: []string{"nothing that makes sense"}, in: "STOP Spareshelf could not find out whether Ann's key opens this bucket too: Access Denied."},
	} {
		at := start(map[string][]string{"BEN": c.his, "ANN": c.hers})
		d, _ := of(at, "ben", "BEN")
		login, url := of(at, cmp.Or(c.had, "ann"), "ANN")
		if c.lost {
			login = Draft{}
		}
		ann := Theirs{"Ann", Given{URL: url, Login: login, Terms: terms, Ending: c.over}}
		finds := func(when string, found []Finding, err error, want ...string) {
			t.Helper()
			says := told(Trial{Findings: found})
			want = slices.DeleteFunc(want, func(s string) bool { return s == "" })
			if err != nil || len(found) != len(want) || slices.ContainsFunc(want, func(s string) bool { return !strings.Contains(says, s) }) {
				t.Errorf("%s%s: %v, it says:\n%s", name, when, err, says)
			}
		}
		got, err := d.Try(t.Context(), gib, nil, ann)
		finds("", got.Findings, err, c.out, c.in)
		got, err = d.Beyond(t.Context(), nil, ann)
		finds(", once he lives there", got.Findings, err, c.out)
		// Storage of the owner's own is no different from his. What their own key opens is their affair.
		found, err := d.OpenTo(t.Context(), ann)
		finds(", and it is the owner's", found, err, c.in)
	}

	if left := everything(t, filepath.Join(root, "ben")); len(left) != 1 {
		t.Errorf("a try left something behind: %v", left)
	}

	// The same place once more, for whoever has it: that key is theirs, and so is what is there.
	at := start(map[string][]string{"BEN": {"ben"}})
	d, url := of(at, "ben", "BEN")
	his := terms
	his.ID = newID()
	if err := d.Give(t.Context(), his); err != nil {
		t.Fatal(err)
	}
	for what, login := range map[string]Draft{"with the same key": d, "with another one": {}} {
		if got, err := d.Try(t.Context(), gib, nil, Theirs{"Ben", Given{URL: url, Login: login, Terms: his}}); err != nil || len(got.Findings) != 0 {
			t.Errorf("for the same one again, %s: %v, it says:\n%s", what, err, told(got))
		}
	}
	// A provider that has never heard of a key may say that there is something wrong with it.
	at = start(map[string][]string{"BEN": {"ben"}, "ANN": {"nothing that makes sense"}})
	d, _ = of(at, "ben", "BEN")
	login, url := of(strings.Replace(at, "127.0.0.1", "localhost", 1), "ann", "ANN")
	if got, err := d.Try(t.Context(), gib, nil, Theirs{"Ann", Given{URL: url, Login: login, Terms: terms}}); err != nil || !got.Passed() {
		t.Errorf("with a key of another provider's: %v, it says:\n%s", err, told(got))
	}
	// One bucket can have several addresses.
	at = start(map[string][]string{"BEN": {"ann"}})
	d, _ = of(strings.Replace(at, "127.0.0.1", "localhost", 1), "ann", "BEN")
	_, url = of(at, "ann", "ANN")
	if got, err := d.Try(t.Context(), gib, nil, Theirs{"Ann", Given{URL: url, Terms: terms}}); err != nil ||
		!strings.Contains(told(got), "STOP This is the folder that Ann has already, by another address.") {
		t.Errorf("hers by another address: %v, it says:\n%s", err, told(got))
	}
}

// region is one of a provider's, as a key that may do anything sees it. All of the
// buckets are in its list. Of those that are not here it says only that they are
// somewhere else, as Amazon does, and says is what it answers to anything else that
// a test wants another answer to.
type region struct {
	all, here []string
	files     map[string]string // what is there, by "/bucket/name"
	says      func(bucket string, r *http.Request) (status int, body string)
}

func (p region) start(t *testing.T) (endpoint string) {
	t.Helper()
	var mu sync.Mutex
	has := map[string]string{}
	maps.Copy(has, p.files)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		bucket, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		no := func(status int, code string) {
			w.WriteHeader(status)
			fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
		}
		if p.says != nil {
			if status, body := p.says(bucket, r); status != 0 {
				w.WriteHeader(status)
				fmt.Fprint(w, body)
				return
			}
		}
		switch {
		case bucket == "":
			fmt.Fprint(w, "<ListAllMyBucketsResult><Buckets>")
			for _, n := range p.all {
				fmt.Fprintf(w, "<Bucket><Name>%s</Name></Bucket>", n)
			}
			fmt.Fprint(w, "</Buckets></ListAllMyBucketsResult>")
		case !slices.Contains(p.here, bucket):
			w.Header().Set("X-Amz-Bucket-Region", "eu-central-1")
			no(http.StatusMovedPermanently, "PermanentRedirect")
		case name == "" && r.URL.Query().Has("versions"):
			fmt.Fprint(w, "<ListVersionsResult></ListVersionsResult>")
		case name == "":
			fmt.Fprint(w, "<ListBucketResult></ListBucketResult>")
		case r.Method == http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			has[r.URL.Path] = string(data)
		case r.Method == http.MethodDelete:
			delete(has, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			data, ok := has[r.URL.Path]
			if !ok {
				no(http.StatusNotFound, "NoSuchKey")
				return
			}
			fmt.Fprint(w, data)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

// A provider can have an address for each of its regions, and one key open all of
// them. What cannot be told about a bucket is not taken for a no.
func TestAKeyInOtherPlaces(t *testing.T) {
	newProfile(t)
	names := []string{"theirs", "mine"}
	here := region{all: names, here: []string{"theirs"}}.start(t)
	there := region{all: names, here: []string{"mine"}, files: map[string]string{"/mine/spareshelf/config": "x"}}.start(t)
	// It opens there, and has no list for this key: only the file itself says so.
	quiet := region{here: []string{"mine"}, files: map[string]string{"/mine/spareshelf/config": "x"},
		says: func(_ string, r *http.Request) (int, string) {
			if r.URL.Path == "/" || r.URL.Path == "/mine" {
				return http.StatusForbidden, "<Error><Code>AccessDenied</Code></Error>"
			}
			return 0, ""
		}}.start(t)
	broken := region{says: func(string, *http.Request) (int, string) {
		return http.StatusForbidden, "<Error><Code>SignatureDoesNotMatch</Code><Message>What you signed is not what I got.</Message></Error>"
	}}.start(t)
	alone := region{all: []string{"theirs"}, here: []string{"theirs"}}.start(t)
	older := region{all: []string{"theirs"}, here: []string{"theirs"}, says: func(bucket string, r *http.Request) (int, string) {
		if !r.URL.Query().Has("versions") {
			return 0, ""
		}
		return http.StatusOK, "<ListVersionsResult><Version><Key>spareshelf/" + testFile + "0a</Key></Version><Version><Key>spareshelf/" +
			TermsFile + "</Key></Version><DeleteMarker><Key>2024/tax return.pdf</Key></DeleteMarker>" +
			"<Version><Key>2024/tax return.pdf</Key></Version></ListVersionsResult>"
	}}.start(t)
	// Two that have kept them, and one of those has stopped. Of what is deleted since then it only
	// marks that it was.
	keeps := func(as string) string {
		stored := ""
		return region{all: []string{"theirs"}, here: []string{"theirs"}, says: func(bucket string, r *http.Request) (int, string) {
			switch _, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); {
			case r.Method == http.MethodPut:
				stored = name
			case r.URL.Query().Has("versions") && stored != "":
				return http.StatusOK, fmt.Sprintf("<ListVersionsResult><%s><Key>%s</Key></%[1]s></ListVersionsResult>", as, stored)
			}
			return 0, ""
		}}.start(t)
	}
	keeping, stopped := keeps("Version"), keeps("DeleteMarker")
	var many []string
	for i := range 1100 {
		many = append(many, fmt.Sprintf("bucket-%d", i))
	}
	crowd := region{all: append(many, "theirs"), here: []string{"theirs"}, says: func(bucket string, _ *http.Request) (int, string) {
		if strings.HasPrefix(bucket, "bucket-") {
			return http.StatusForbidden, "<Error><Code>AccessDenied</Code></Error>"
		}
		return 0, ""
	}}.start(t)
	at := func(endpoint, key, secret string) *restic.Repo {
		return ownRepo("s3:"+endpoint+"/mine/spareshelf", key, secret)
	}

	for name, c := range map[string]struct {
		endpoint string
		mine     []Own
		stop     string // what stops it, or nothing
		note     string // what is said besides, or nothing
	}{
		"nothing but theirs":                    {endpoint: alone},
		"the owner's own key, in another place": {here, []Own{{"Mine", at(there, "KEYID", "SECRETKEY")}}, "This is your own access key", ""},
		"one that opens it there as well":       {here, []Own{{"Mine", at(there, "MINE", "x")}}, "This key opens other buckets too: mine.", "whether this key also opens mine"},
		"one that opens the file and no list":   {alone, []Own{{"Mine", at(quiet, "MINE", "x")}}, "This key gets to your own backups, in mine/spareshelf.", ""},
		"a bucket that only the list has":       {here, nil, "", "Spareshelf could not find out whether this key also opens mine: PermanentRedirect."},
		"the owner's, and no telling":           {alone, []Own{{"Mine", at(broken, "MINE", "x")}}, "whether this key gets to your own backups, in mine/spareshelf: What you signed is not what I got.", ""},
		"at another provider, and no telling": {alone, []Own{{"Mine", at(strings.Replace(broken, "127.0.0.1", "localhost", 1), "MINE", "x")}}, "",
			"whether this key gets to your own backups there: What you signed is not what I got."},
		"reached in another way":      {alone, []Own{{"B2", ownRepo("b2:mine:spareshelf", "", "")}}, "", "whether this key gets to your backups in “B2”"},
		"with older versions":         {older, nil, "still has older versions of files that are not in it any more: 2024/tax return.pdf.", ""},
		"that keeps what is deleted":  {keeping, nil, "", "The bucket theirs keeps an older version of what is deleted, and that takes up room"},
		"that has stopped doing so":   {endpoint: stopped},
		"with more than are tried":    {crowd, nil, "", "There are 1100 of them. Spareshelf tried 1000, and it opens none of those."},
		"with a drive and a server":   {alone, []Own{{"D", ownRepo(`D:\x`, "", "")}, {"S", ownRepo("sftp:nowhere:x", "", "")}}, "", ""},
		"the same address, no bucket": {alone, []Own{{"Odd", ownRepo("s3:"+alone, "MINE", "x")}}, "", "whether this key gets to your backups in “Odd”"},
	} {
		t.Run(name, func(t *testing.T) {
			d := Draft{Kind: KindS3, Endpoint: c.endpoint, Bucket: "theirs", KeyID: "KEYID", Secret: "SECRETKEY"}
			got, err := d.Try(t.Context(), 50*gib, c.mine)
			if err != nil {
				t.Fatal(err)
			}
			says, want := told(got), 0
			for _, part := range []string{c.stop, c.note} {
				if part != "" {
					want++
				}
				if !strings.Contains(says, part) {
					t.Errorf("no word of %q", part)
				}
			}
			if got.Passed() != (c.stop == "") || len(got.Findings) != want {
				t.Errorf("passed is %v, with %d findings, want %d", got.Passed(), len(got.Findings), want)
			}
			if t.Failed() {
				t.Logf("it says:\n%s", says)
			}
		})
	}
}

func TestWhereAProviderIsBesides(t *testing.T) {
	for at, want := range map[string]string{
		"https://fsn1.your-objectstorage.com":      "https://nbg1.your-objectstorage.com https://hel1.your-objectstorage.com",
		"https://0a.eu.r2.cloudflarestorage.com":   "https://0a.r2.cloudflarestorage.com https://0a.us.r2.cloudflarestorage.com https://0a.fedramp.r2.cloudflarestorage.com",
		"https://s3.eu-central-1.amazonaws.com":    "", // which has all of them in one list
		"http://127.0.0.1:9000":                    "",
		"https://your-objectstorage.com.example":   "",
		"https://s3.us-west-004.backblazeb2.com":   "",
		"https://s3.example.your-objectstorage.co": "",
	} {
		if got := strings.Join(addresses(at), " "); got != want {
			t.Errorf("besides %s: %q, want %q", at, got, want)
		}
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://s3.eu-central-1.amazonaws.com", "https://s3.us-east-1.amazonaws.com", true},
		{"https://s3.amazonaws.com", "https://S3.us-east-1.amazonaws.com", true},
		{"https://fsn1.your-objectstorage.com", "https://hel1.your-objectstorage.com", true},
		{"http://192.168.1.20:9000", "http://192.168.1.20:9001", true},
		{"http://192.168.1.20:9000", "http://10.0.1.20:9000", false},
		{"http://nas.local:9000", "http://pi.local:9000", false},
		{"https://s3.eu-central-1.amazonaws.com", "https://s3.eu-central-1.wasabisys.com", false},
	} {
		if got := provider(c.a) == provider(c.b); got != c.same {
			t.Errorf("%s and %s at the same provider: %v", c.a, c.b, got)
		}
	}
}
