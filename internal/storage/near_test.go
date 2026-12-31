package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// Which steps somebody is shown for making a login goes by where their own backups
// are.
func TestWhereALoginForSomebodyElseWouldBe(t *testing.T) {
	newProfile(t)
	of := func(d Draft) config.Repo {
		t.Helper()
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for name, c := range map[string]struct {
		r    config.Repo
		want Near
	}{
		"a drive":         {config.Repo{URL: `Q:\Spareshelf backups`}, Near{Kind: KindFolder}},
		"a shared folder": {config.Repo{URL: `\\127.0.0.1\backups\Spareshelf backups`}, Near{Kind: KindNAS}},
		"a server": {of(Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: "2222", User: "ann", Secret: "x"}),
			Near{Kind: KindSFTP, Host: "127.0.0.1", Port: "2222"}},
		"a bucket": {of(Draft{Kind: KindS3, Endpoint: "s3.example.invalid", Bucket: "mine", Region: "eu-1", KeyID: "K", Secret: "x"}),
			Near{Kind: KindS3, Endpoint: "s3.example.invalid", Region: "eu-1"}},
		"by way of ssh":           {config.Repo{URL: "rclone:", Host: "127.0.0.1"}, Near{Kind: KindSFTP, Host: "127.0.0.1", Port: "22"}},
		"in a way of its own":     {config.Repo{URL: "rclone:somewhere"}, Near{}},
		"by a command of its own": {config.Repo{URL: "sftp:ann@127.0.0.1:x", Options: []string{"sftp.command=true"}}, Near{}},
	} {
		if got := NearTo(t.Context(), c.r); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	// By its name alone: asking ssh about this one is for whoever has one.
	if got := onServerAt("U1.Your-Storagebox.de", "23"); got != (Near{Kind: KindHetzner}) {
		t.Errorf("a Storage Box: %+v", got)
	}
}

// Its server is Hetzner's, so what is to be done about anything is done there. The
// one here only answers for it.
func TestASubAccountOfABox(t *testing.T) {
	newProfile(t)
	empty, used, whole := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, filepath.Join(used, "holiday.jpg"), "x")
	put(t, filepath.Join(whole, "mine", "config"), "x")
	if err := os.MkdirAll(filepath.Join(whole, "home", "ann"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		// What a box does for a login besides keeping files is not looked at.
		"u1-sub1": {Password: "x", Root: empty, Start: "/", Shell: true},
		"u1-sub2": {Password: "x", Root: used, Start: "/"},
		"u1-sub3": {Password: "x", Root: whole, Start: "/home/ann"},
		"u1":      {Password: "x", Root: whole, Start: "/"},
	})
	args := "sftp.args=" + sshOptions + " -o PubkeyAuthentication=no -o PreferredAuthentications=password"
	login := func(user, folder string) *restic.Repo {
		return ownRepo("sftp://"+user+"@127.0.0.1:"+port+"/"+folder, user, "x", args)
	}
	mine := []Own{{"Box", login("u1", "mine")}}
	for user, want := range map[string][]string{
		"u1-sub1": nil,
		"u1-sub2": {"something in / already: holiday.jpg."},
		"u1-sub3": {"gets out of its folder", "At Hetzner, give the sub-account a base directory of its own", "your own backups, in /mine"},
		"u1":      {"main login of the Storage Box"},
	} {
		var got Trial
		if err := got.server(t.Context(), true, login(user, "spareshelf"), mine, nil); err != nil {
			t.Fatalf("%s: %v", user, err)
		}
		says := told(got)
		if got.Passed() != (want == nil) {
			t.Errorf("%s: passed %v", user, got.Passed())
		}
		for _, w := range want {
			if !strings.Contains(says, w) {
				t.Errorf("%s: no word of %q", user, w)
			}
		}
		if t.Failed() {
			t.Logf("%s:\n%s", user, says)
		}
	}
	if left := everything(t, empty); len(left) != 1 {
		t.Errorf("trying it left something behind: %q", left)
	}
}
