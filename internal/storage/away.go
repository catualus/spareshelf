package storage

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Server is the host a repository is reached at, or "" for one on a local
// path, which needs no network. overSSH is whether ssh connects to it, so that
// the name may be one only ssh's settings know.
func Server(r config.Repo) (host string, overSSH bool) {
	for _, o := range r.Options {
		prog, ok := strings.CutPrefix(o, "rclone.program=")
		if !ok {
			continue
		}
		// "ssh -p23 -i key ... user@host" — the destination is the one
		// argument with an @ in it. One that restic cannot take apart either
		// is for the run itself to complain about.
		f, _ := restic.Words(prog)
		for i := len(f) - 1; i >= 0; i-- {
			if _, host, ok := strings.Cut(f[i], "@"); ok && host != "" {
				return host, true
			}
		}
	}
	u := r.URL
	for _, prefix := range []string{"rest:", "s3:", "b2:", "azure:", "gs:", "swift:"} {
		u = strings.TrimPrefix(u, prefix)
	}
	if strings.Contains(u, "://") {
		if p, err := url.Parse(u); err == nil {
			return p.Hostname(), p.Scheme == "sftp"
		}
	}
	if rest, ok := strings.CutPrefix(u, "sftp:"); ok {
		if _, after, ok := strings.Cut(rest, "@"); ok {
			rest = after
		}
		host, _, _ := strings.Cut(rest, ":")
		return host, true
	}
	return "", false
}

// SharedBy is the computer that shares the folder a repository is in, or "".
func SharedBy(r config.Repo) string {
	rest, ok := strings.CutPrefix(r.Folder(), `\\`)
	if !ok {
		return ""
	}
	server, _, _ := strings.Cut(rest, `\`)
	if server == "." || strings.ContainsAny(server, "@?") {
		return "" // one of Windows' own prefixes, or a web folder, which is not asked for this way
	}
	return server
}

// SSHHost is the name to look up for a host that ssh connects to, or "" when
// that is not this PC's to do. Replaceable in tests.
var SSHHost = func(host string) string { return askSSH(host) }

// askSSH reads what ssh's settings make of a host. `ssh -G` prints them and
// connects to nothing.
//
// The name in a repository's address can be a nickname that only those settings
// know. restic never notices, because it is ssh that connects, but Windows was
// asked for the nickname before a backup and had never heard of it: with the
// network fine, such a repository was "waiting for the network" from the day that
// was looked at, and went without a check or a cleanup until someone looked.
func askSSH(host string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "ssh", append(args, "-G", "--", host)...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	// The settings can run programs of their own, and the scheduler is waiting.
	c.WaitDelay = time.Second
	out, err := c.Output()
	if err != nil {
		return host // the run itself will say what ssh has against it
	}
	name := host
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch key {
		case "hostname":
			name = value
		case "proxyjump", "proxycommand":
			return "" // another machine makes the connection, and looks the name up
		}
	}
	return name
}

// Away reports whether storage is somewhere else than this PC, so that a fire or a burglar
// does not take both: as somebody has said, or else going by its address. One that does not
// say is taken to be at home. To be told of a copy too few costs less than to rely on one
// that burns along with the rest.
func Away(r config.Repo) bool {
	if r.Kept != "" {
		return r.Kept == config.KeptAway
	}
	host, overSSH := Server(r)
	switch config.BackendOf(r.URL) {
	case "b2", "azure", "gs", "swift":
		return true // somebody's cloud, whatever comes after it
	case "s3":
		if host == "" { // restic takes the address of a bucket without the https:// as well
			host, _, _ = strings.Cut(strings.TrimPrefix(r.URL, "s3:"), "/")
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
		}
	}
	if overSSH && !strings.ContainsAny(host, ".:") {
		host = SSHHost(host) // it may be a nickname, which only ssh's settings know
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host != "" && !nearby(host) && (r.LentBy != "" || !endsIn(host, homeLines))
}

// homeNames is what the names of computers end in that only the network at home knows, or a
// VPN, which has the same names for them wherever they are.
var homeNames = []string{"local", "localhost", "localdomain", "lan", "home", "home.arpa", "internal", "intranet",
	"fritz.box", "ts.net"}

// homeLines is what the names end in that go along with somebody's connection at home, as
// makers of NAS and routers give them out. The whole internet knows those, and the NAS is
// next to the PC all the same, unless it is somebody else's.
var homeLines = []string{"synology.me", "myds.me", "diskstation.me", "dscloud.me", "dscloud.biz", "dscloud.mobi", "i234.me",
	"quickconnect.to", "myqnapcloud.com", "myfritz.net", "asuscomm.com", "duckdns.org", "ddns.net", "no-ip.org",
	"no-ip.com", "dyndns.org", "dynu.net", "spdns.de"}

func endsIn(host string, names []string) bool {
	return slices.ContainsFunc(names, func(end string) bool { return host == end || strings.HasSuffix(host, "."+end) })
}

// handedOut are numbers that providers and VPNs give to computers, which nobody else reaches.
var handedOut = netip.MustParsePrefix("100.64.0.0/10")

// nearby reports whether an address, in small letters, is one of the network that this PC is
// in, or may be.
func nearby(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || handedOut.Contains(ip)
	}
	return !strings.Contains(host, ".") || endsIn(host, homeNames)
}

// OverNetwork reports whether storage is on another computer, be that one at home, and not on a
// drive of this PC.
func OverNetwork(r config.Repo) bool { return r.Folder() == "" || SharedBy(r) != "" }

// OverInternet reports whether what is backed up to storage leaves by the line that this PC's
// home has to the internet. On a drive it does not, wherever that is kept.
func OverInternet(r config.Repo) bool { return OverNetwork(r) && Away(r) }

// UploadLimit is how many bytes a second may go to storage at most, or 0 where there is no limit.
func UploadLimit(c *config.Config, r config.Repo) int64 {
	if c.Settings.UploadLimit < 1 || !OverInternet(r) {
		return 0
	}
	return int64(c.Settings.UploadLimit) * 1_000_000 / 8
}
