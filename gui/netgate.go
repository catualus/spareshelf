package main

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/storage"
)

// A PC that wakes in the night can run for hours with no network: Windows
// brings the machine up for maintenance and leaves Wi-Fi off. Every backup the
// scheduler started then failed with "could not resolve hostname", each
// failure counted towards "failed twice in a row", and the first heartbeat to
// get through once the network came back told the monitor that they were
// all failing, minutes before their retries succeeded.
//
// A backup is not failing because the PC is offline, nor because the USB drive
// it goes to is in a drawer. The scheduler waits until the storage's name
// resolves, or its drive is there, before starting one, and the heartbeat never
// counts a failure that only says the storage could not be reached.

// What a reason to hold a backup for its storage begins or ends with, which is
// how the scheduler tells it apart from a refusal: see held.
const (
	waitingForNetwork = "waiting for the network: "
	toBePluggedIn     = " to be plugged in"
)

// held reports a reason that only says the storage is not there right now.
func held(why string) bool {
	return strings.HasPrefix(why, waitingForNetwork) || strings.HasSuffix(why, toBePluggedIn)
}

// lookupHost is net's resolver, replaceable in tests.
var lookupHost = func(ctx context.Context, host string) error {
	_, err := net.DefaultResolver.LookupHost(ctx, host)
	return err
}

// askShare asks whether a computer that shares folders is there, replaceable
// in tests. Its name alone does not say: most NAS are known by an address that
// never changes, and are switched off at night. Windows itself takes most of a
// minute to find that out, for every file it is asked about.
var askShare = func(ctx context.Context, server string) error {
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(server, "445"))
	if err != nil {
		return err
	}
	return c.Close()
}

// deviceOf is what storage is on: a server, another computer in the network, or a
// drive. What happens to it happens to all the storage there, which shares the way
// to it as well. Nothing is asked for it, so one that goes by two names is two.
func deviceOf(r config.Repo) string {
	folder := r.Folder()
	host, _ := storage.Server(r)
	switch {
	case storage.SharedBy(r) != "":
		host = storage.SharedBy(r)
	case r.Drive != nil:
		return "drive " + r.Drive.Serial
	case folder != "":
		return "drive " + strings.ToUpper(filepath.VolumeName(folder))
	}
	return cmp.Or(strings.ToLower(host), r.URL)
}

// theInternet is the way to all the storage out there, while the settings say how much may
// go to it at most. It is no name that a server can have.
const theInternet = "the internet"

// wayTo is what backups to a storage share with others, and what they queue for: see
// queued.device.
func wayTo(cfg *config.Config, r config.Repo) string {
	if storage.UploadLimit(cfg, r) > 0 {
		return theInternet
	}
	return deviceOf(r)
}

// reroute has the queue go by what the settings say by now about the way to each storage.
func (a *App) reroute() {
	cfg, err := a.cfg()
	if err != nil {
		return
	}
	ways := map[string]string{}
	for _, r := range cfg.Repos {
		ways[r.Name] = wayTo(cfg, r)
	}
	runner.reroute(ways)
}

// BeingSent is the folders that go to storage over the internet at this moment. They keep to
// the limit for uploads that there was when that began: see restic.Repo.Upload.
func (a *App) BeingSent() []string {
	names := []string{}
	cfg, err := a.cfg()
	if err != nil {
		return names
	}
	for _, l := range runner.snapshot().Lanes {
		src, _ := cfg.Source(l.TargetID)
		var to []string
		switch {
		case !l.Running:
		case l.Kind == "backup":
			to = []string{l.Repo}
		case l.Kind == "archive":
			to = src.Storages()
		}
		name := cmp.Or(src.Name, l.Target)
		if !slices.Contains(names, name) && slices.ContainsFunc(to, func(name string) bool {
			r, _ := cfg.Repo(name)
			return storage.OverInternet(r)
		}) {
			names = append(names, name)
		}
	}
	return names
}

// offline remembers since when each host or drive has been out of reach, so an
// outage is logged once rather than every minute. Each has its own: one that is
// never found would otherwise be the end of every outage and the start of the
// next.
var offline = struct {
	sync.Mutex
	since map[string]time.Time
}{since: map[string]time.Time{}}

// reachable reports whether a repository's storage is there to be asked, and
// what a backup waits for if it is not. It says nothing about whether the
// storage will let anyone in: only whether this PC has the drive, or a network
// to ask on, which is the question after a wake.
func reachable(cfg *config.Config, repoName string) (bool, string) {
	r, ok := cfg.Repo(repoName)
	if !ok {
		return true, "" // StartBackup reports an unknown repository itself
	}
	what, why := awaited(r)

	offline.Lock()
	defer offline.Unlock()
	since, wasOut := offline.since[what]
	if why != "" {
		if !wasOut {
			offline.since[what] = time.Now()
			log.Printf("scheduler: backups to %s are %s", r.Name, why)
		}
		return false, why
	}
	if wasOut {
		log.Printf("scheduler: %s is there again after %s", what, time.Since(since).Round(time.Second))
		delete(offline.since, what)
	}
	return true, ""
}

// silent is the storage in the network that gave no answer when something in it was last
// needed. Nothing is asked for it here.
func silent(cfg *config.Config) map[string]bool {
	offline.Lock()
	defer offline.Unlock()
	out := map[string]bool{}
	for _, r := range cfg.Repos {
		if _, gone := offline.since[needs(r)]; gone && storage.OverNetwork(r) {
			out[r.Name] = true
		}
	}
	return out
}

// needs is the drive or the host that a repository can't be reached without.
func needs(r config.Repo) string {
	host, _ := storage.Server(r)
	switch folder := r.Folder(); {
	case folder == "":
		return host
	case storage.SharedBy(r) != "":
		return storage.SharedBy(r)
	case r.Drive != nil:
		return "drive " + r.Drive.Serial
	default:
		return folder
	}
}

// awaited is what a repository needs, and why a backup into it has to wait for
// that, or "" when it is there.
func awaited(r config.Repo) (what, why string) {
	what = needs(r)
	if !storage.OverNetwork(r) {
		var absent *storage.AbsentError
		if _, err := storage.Find(r); errors.As(err, &absent) {
			return what, "waiting for " + absent.Drive + toBePluggedIn
		}
		return what, ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if server := storage.SharedBy(r); server != "" {
		if err := askShare(ctx, server); err != nil {
			return what, waitingForNetwork + server + " gives no answer"
		}
		return what, ""
	}
	name := what
	if _, overSSH := storage.Server(r); overSSH && name != "" {
		name = storage.SSHHost(name)
	}
	if name == "" {
		return what, ""
	}
	if err := lookupHost(ctx, name); err != nil {
		return what, waitingForNetwork + what + " cannot be looked up"
	}
	return what, ""
}
