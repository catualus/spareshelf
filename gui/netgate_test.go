package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/storage"
)

// network stands in for ssh's settings and Windows' resolver: what each
// nickname stands for, "" being a host behind another machine, and which names
// can be looked up. It returns the names that were asked for.
func network(t *testing.T, nicknames map[string]string, known ...string) *[]string {
	t.Helper()
	oldSSH, oldLookup := storage.SSHHost, lookupHost
	t.Cleanup(func() {
		storage.SSHHost, lookupHost = oldSSH, oldLookup
		clear(offline.since)
	})
	clear(offline.since)
	var asked []string
	storage.SSHHost = func(host string) string {
		if name, ok := nicknames[host]; ok {
			return name
		}
		return host
	}
	lookupHost = func(_ context.Context, name string) error {
		asked = append(asked, name)
		if !slices.Contains(known, name) {
			return errors.New("no such host")
		}
		return nil
	}
	return &asked
}

// A repository reached by a nickname from ssh's settings waited for the network
// for good, and was neither checked nor cleaned up from the day the scheduler
// began to look names up: Windows has never heard of the nickname.
func TestANicknameOnlySSHKnowsIsLookedUp(t *testing.T) {
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "server", URL: "sftp:box:server"},
		{Name: "behind", URL: "sftp:inner:data"},
		{Name: "web", URL: "rest:https://box:8000/data"},
	}}
	nicknames := map[string]string{"box": "u1.example", "inner": ""}

	asked := network(t, nicknames, "u1.example")
	if ok, why := reachable(cfg, "server"); !ok {
		t.Errorf("held although ssh knows the host by another name, and that one is found: %s", why)
	}
	if !slices.Equal(*asked, []string{"u1.example"}) {
		t.Errorf("looked up %q, want only the host ssh connects to", *asked)
	}
	if ok, why := reachable(cfg, "behind"); !ok || len(*asked) != 1 {
		t.Errorf("a host that another machine connects to is not this PC's to look up: %v %q, asked for %q", ok, why, *asked)
	}
	// ssh's settings are ssh's: what is reached another way has the name it says.
	if ok, _ := reachable(cfg, "web"); ok {
		t.Error("an address ssh has no part in was read by ssh's settings")
	}

	// With no network it still waits, by the name its owner gave it.
	network(t, nicknames)
	if ok, why := reachable(cfg, "server"); ok || why != waitingForNetwork+"box cannot be looked up" {
		t.Errorf("offline: %v %q", ok, why)
	}
}

// A drive is in a drawer for weeks, and a NAS is off at night. A backup waits
// for either as it does for the network.
func TestABackupWaitsForTheDriveOrTheNASItGoesTo(t *testing.T) {
	network(t, nil)
	on, asked := map[string]bool{"nas": true}, []string(nil)
	was := askShare
	t.Cleanup(func() { askShare = was })
	askShare = func(_ context.Context, server string) error {
		asked = append(asked, server)
		if !on[server] {
			return errors.New("i/o timeout")
		}
		return nil
	}
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "here", URL: t.TempDir()},
		{Name: "usb", URL: `E:\Backups`, Drive: &config.Volume{Serial: "no such drive", Label: "BACKUP"}},
		{Name: "unnamed", URL: `E:\Backups`, Drive: &config.Volume{Serial: "no such drive"}},
		{Name: "nas", URL: `\\nas\backups`},
		{Name: "off", URL: "//192.168.1.20/backups/mine"}, // as it may be written by hand
		{Name: "web", URL: `\\dav.example@SSL\DavWWWRoot\backups`},
	}}
	const off = waitingForNetwork + "192.168.1.20 gives no answer"
	for name, waits := range map[string]string{
		"here": "", "nas": "", "web": "",
		"usb":     "waiting for the drive BACKUP to be plugged in",
		"unnamed": "waiting for the drive that was E: to be plugged in",
		"off":     off,
	} {
		if ok, why := reachable(cfg, name); why != waits || ok != (waits == "") || held(why) != (waits != "") {
			t.Errorf("%s: %v, %q, held %v; want %q", name, ok, why, held(why), waits)
		}
	}
	if slices.Sort(asked); !slices.Equal(asked, []string{"192.168.1.20", "nas"}) {
		t.Errorf("asked %q", asked)
	}
	on["192.168.1.20"] = true
	if ok, why := reachable(cfg, "off"); !ok || len(offline.since) != 1 { // the drive, which both of its entries go by
		t.Errorf("switched on again: %v, %q; still out: %v", ok, why, offline.since)
	}
	if held("the storage “usb” has no address") {
		t.Error("a refusal was taken for storage that comes back by itself")
	}
}

// One host that is never found made every other one look like an outage that had
// just ended, and the next one like a new one.
func TestEachHostHasItsOwnOutage(t *testing.T) {
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "a", URL: "sftp:gone.example:r"},
		{Name: "b", URL: "sftp:here.example:r"},
	}}
	network(t, nil, "here.example")
	reachable(cfg, "a")
	began, ok := offline.since["gone.example"]
	if !ok {
		t.Fatal("an outage was not remembered, so it is logged every minute")
	}
	if ok, why := reachable(cfg, "b"); !ok {
		t.Fatalf("held for another repository's host: %s", why)
	}
	reachable(cfg, "a")
	if got := offline.since["gone.example"]; got != began {
		t.Error("the other host being found ended this one's outage")
	}

	network(t, nil, "gone.example")
	offline.since["gone.example"] = began
	if ok, _ := reachable(cfg, "a"); !ok || len(offline.since) != 0 {
		t.Errorf("found again, but still out: %v, %v", ok, offline.since)
	}
}

// On a PC that wakes with no network, every backup fails with "Could not resolve
// hostname". The first heartbeat to get through after that must not call all of
// its folders failing.
func TestAnOutageIsNotAFailingSource(t *testing.T) {
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.Local)
	src := config.Source{ID: "n", Name: "Clips", Schedule: "04:00"}
	dns := "rclone: ssh: Could not resolve hostname u1.your-storagebox.de: Name or service not known unable to open repository"
	var runs []history.Run
	for i := 0; i < 6; i++ {
		runs = append(runs, history.Run{SourceID: "n", Action: history.ActionBackup, Outcome: history.OutcomeFailed,
			Started: now.Add(-time.Duration(10+30*i) * time.Minute), ErrorMessage: dns})
	}
	runs = append(runs, history.Run{SourceID: "n", Action: history.ActionBackup, Outcome: history.OutcomeSuccess,
		Started: now.Add(-28 * time.Hour)})
	got, msg, _ := assessHealth([]config.Source{src}, runs, healthInput{now: now, uptime: 3 * time.Hour})
	if got != health.Success {
		t.Fatalf("an outage was reported as failing: %s", msg)
	}

	// A real failure is still one, outage or not around it.
	runs[0].ErrorMessage, runs[2].ErrorMessage = "Fatal: wrong password", "Fatal: wrong password"
	if got, msg, _ := assessHealth([]config.Source{src}, runs, healthInput{now: now, uptime: 3 * time.Hour}); got != health.Fail {
		t.Fatalf("two real failures between outages were not reported: %s", msg)
	}
}

func TestWaitingForTheNetworkIsNotARefusal(t *testing.T) {
	s := &scheduler{}
	now := time.Now()
	a := candidate{src: config.Source{ID: "a", Name: "A"}}
	b := candidate{src: config.Source{ID: "b", Name: "B"}}
	var tried []string
	d := s.dispatch([]candidate{a, b}, false, now, hooks(2, func(c candidate) string {
		tried = append(tried, c.src.ID)
		return waitingForNetwork + "box cannot be looked up"
	}))
	if d.started != 0 || len(tried) != 2 {
		t.Fatalf("started=%v tried=%v", d.started, tried)
	}
	if _, wait := s.backingOff(a.key(), now.Add(time.Minute)); wait {
		t.Error("a source held for the network was backed off, so it would not go when the network returns")
	}
}
