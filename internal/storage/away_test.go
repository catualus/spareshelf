package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// nicknames stands in for ssh's settings: what each of them is short for, "" being a server
// behind another one.
func nicknames(t *testing.T, are map[string]string) {
	t.Helper()
	was := SSHHost
	t.Cleanup(func() { SSHHost = was })
	SSHHost = func(host string) string {
		if name, ok := are[host]; ok {
			return name
		}
		return host
	}
}

func TestServer(t *testing.T) {
	for _, c := range []struct {
		repo config.Repo
		host string
		ssh  bool
	}{
		{config.Repo{URL: "rclone:", Options: []string{
			"rclone.program=ssh -p23 -i C:/Users/x/.ssh/key -o IdentitiesOnly=yes -o BatchMode=yes u1@u1.your-storagebox.de"}},
			"u1.your-storagebox.de", true},
		{config.Repo{URL: "sftp:user@box.example:/backups"}, "box.example", true},
		{config.Repo{URL: "sftp://user@box.example:2222//backups"}, "box.example", true},
		{config.Repo{URL: "sftp:plain.example:/r"}, "plain.example", true},
		{config.Repo{URL: "sftp:nickname:r"}, "nickname", true},
		{config.Repo{URL: "rest:https://user:pw@rest.example:8000/repo"}, "rest.example", false},
		{config.Repo{URL: `D:\restic-repo`}, "", false},
	} {
		if host, ssh := Server(c.repo); host != c.host || ssh != c.ssh {
			t.Errorf("Server(%+v) = %q, %v; want %q, %v", c.repo, host, ssh, c.host, c.ssh)
		}
	}
}

// What is made of ssh's settings, asked of the real ssh.
func TestAskSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh is not installed")
	}
	settings := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(settings, []byte(`
Host box
  HostName u1.example
  User u1
Host inner
  HostName inner.example
  ProxyJump gate.example
Host tunnel
  ProxyCommand some-program %h
Host direct
  HostName direct.example
  ProxyCommand none
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"box":           "u1.example",
		"direct":        "direct.example",
		"plain.example": "plain.example",
		"inner":         "",
		"tunnel":        "",
	} {
		if got := askSSH(host, "-F", settings); got != want {
			t.Errorf("askSSH(%q) = %q, want %q", host, got, want)
		}
	}
	if got := askSSH("box", "-F", settings+".missing"); got != "box" {
		t.Errorf("with settings ssh cannot read: %q, want the name as it is written", got)
	}
}

// Whether a copy is away from home is read off the address of its storage, and where that
// does not say, it is at home: a copy too few is a bother, and one too many a fire's work.
//
// What goes over the internet is the same but for two things. A drive that is kept elsewhere
// is written to here, and a share that is kept elsewhere is not.
func TestWhatIsAwayFromHome(t *testing.T) {
	nicknames(t, map[string]string{"hetzner": "u1.example.com", "attic": "attic.local", "inner": ""})
	ssh := func(host string) config.Repo {
		return config.Repo{URL: "rclone:", Options: []string{"rclone.program=ssh -p23 -i key me@" + host}}
	}
	for _, x := range []struct {
		r    config.Repo
		away bool
	}{
		{config.Repo{URL: `E:\Backups`}, false},
		{config.Repo{URL: `\\localhost\backups`}, false},
		{config.Repo{URL: "sftp:me@box.example.com:/backups"}, true},
		{config.Repo{URL: "sftp:me@BOX.Example.com.:/backups"}, true},
		{config.Repo{URL: "sftp:me@192.168.1.20:/backups"}, false},
		{config.Repo{URL: "sftp:me@nas:/backups"}, false},
		{config.Repo{URL: "sftp:me@nas.fritz.box:/backups"}, false},
		{config.Repo{URL: "sftp:me@nas.HOME.arpa:/backups"}, false},
		{config.Repo{URL: "sftp:me@internal.example.com:/backups"}, true},
		{config.Repo{URL: "sftp://me@[fd00::20]:22//backups"}, false},
		{config.Repo{URL: "sftp://me@[2001:db8::20]//backups"}, true},
		{config.Repo{URL: "sftp:hetzner:backups"}, true},
		{config.Repo{URL: "sftp:attic:backups"}, false},
		{config.Repo{URL: "sftp:inner:backups"}, false}, // behind another machine, wherever that is
		{ssh("box.example.com"), true},
		{ssh("hetzner"), true},
		{ssh("10.0.0.5"), false},
		{config.Repo{URL: "rclone:drive:backups"}, false}, // rclone's own settings know
		{config.Repo{URL: "rest:https://me:secret@backup.example.com/me/"}, true},
		{config.Repo{URL: "rest:http://10.0.0.5:8000/"}, false},
		{config.Repo{URL: "rest:http://127.0.0.1:8000/"}, false},
		// A VPN has the same address for it wherever it is.
		{config.Repo{URL: "rest:http://100.101.102.103:8000/"}, false},
		{config.Repo{URL: "rest:https://nas.tail1234.ts.net/"}, false},
		// What a NAS at home is called on the internet, and what one at a friend's is.
		{config.Repo{URL: "rest:https://me.synology.me/"}, false},
		{config.Repo{URL: "rest:https://cat.synology.me/", LentBy: "Cat"}, true},
		{config.Repo{URL: "rest:https://nas.local/", LentBy: "Cat"}, false},
		{config.Repo{URL: "s3:https://s3.example.com/bucket"}, true},
		{config.Repo{URL: "s3:s3.example.com/bucket"}, true},
		{config.Repo{URL: "s3:192.168.1.20:9000/bucket"}, false},
		{config.Repo{URL: "s3:http://minio:9000/bucket"}, false},
		{config.Repo{URL: "b2:bucket:backups"}, true},
		{config.Repo{URL: "azure:container:/"}, true},
		// Whoever has it knows better.
		{config.Repo{URL: `E:\Backups`, Kept: config.KeptAway}, true},
		{config.Repo{URL: `\\nas\backups`, Kept: config.KeptAway}, true},
		{config.Repo{URL: "rclone:drive:backups", Kept: config.KeptAway}, true},
		{config.Repo{URL: "sftp:me@box.example.com:/backups", Kept: config.KeptHome}, false},
	} {
		if got := Away(x.r); got != x.away {
			t.Errorf("%s %s (lent by %q, kept %q): away %v", x.r.URL, x.r.Options, x.r.LentBy, x.r.Kept, got)
		}
		over := x.away && x.r.URL != `E:\Backups`
		if got := OverInternet(x.r); got != over {
			t.Errorf("%s %s (lent by %q, kept %q): over the internet %v", x.r.URL, x.r.Options, x.r.LentBy, x.r.Kept, got)
		}
		for limit, most := range map[int]int64{0: 0, -5: 0, 1: 125_000, 20: 2_500_000} {
			if !over {
				most = 0
			}
			if got := UploadLimit(&config.Config{Settings: config.Settings{UploadLimit: limit}}, x.r); got != most {
				t.Errorf("%s %s (kept %q), at %d Mbit/s: %d bytes a second, want %d", x.r.URL, x.r.Options, x.r.Kept, limit, got, most)
			}
		}
	}
}

// What is opened knows its limit, whoever opens it.
func TestStorageIsOpenedWithItsLimit(t *testing.T) {
	newProfile(t)
	cfg := &config.Config{Settings: config.Settings{UploadLimit: 20}}
	for _, x := range []struct {
		r    config.Repo
		most int64
	}{
		{config.Repo{Name: "box", URL: "sftp:me@box.example.com:/backups", Backend: "sftp"}, 2_500_000},
		{config.Repo{Name: "drive", URL: t.TempDir(), Backend: "local"}, 0},
	} {
		r, err := Open(cfg, x.r)
		if err != nil {
			t.Fatal(err)
		}
		if r.Upload != x.most {
			t.Errorf("%s: %d bytes a second, want %d", x.r.Name, r.Upload, x.most)
		}
	}
}
