package storagetest

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/procgroup"
	"golang.org/x/crypto/ssh"
)

// Login is one person's way in to a server, as well or as badly set up as a
// test needs it.
type Login struct {
	// Password gets them in, or the key of which this is the public line.
	Password, Key string
	// Root is the folder on this PC that is the top of the server for them, and
	// Start where below it they begin: "/home/ann".
	Root, Start string
	// Hidden are folders that no list has in it, and that open for whoever knows
	// their names, as snapshots do: "/.zfs".
	Hidden []string
	// Closed are folders that cannot be listed, though what is in them opens.
	Closed []string
	// ReadOnly has every change refused.
	ReadOnly bool
	// Allows is told who may do what with a file or folder from now on, as chmod has it.
	Allows func(name string, mode uint32)
	// Bin is the folder that deleted files go to, by the way that led to them, as a NAS has
	// it: "/#recycle". What is deleted in there is gone.
	Bin string
	// Free and Total are the room this login is told it has. Without Total the
	// server does not say.
	Free, Total int64
	// Shell has the server run commands for them, and Tunnel pass their
	// connections on.
	Shell, Tunnel bool
	// HangsUp has the server end the connection as soon as they are signed in. A
	// Storage Box does that to a login that may not come from outside. Abruptly is
	// while they ask for something, which ssh has other words for.
	HangsUp, Abruptly bool
	// Cut is asked before each answer about files, and true ends the connection there. With
	// OnlyFiles that stays, as it does when what a server has for files crashes.
	Cut       func() bool
	OnlyFiles bool

	hangUp func()
}

// WindowsSSH has a package's tests use the ssh that comes with Windows, the one that
// Spareshelf finds on most PCs. The shell they are started from can bring another, which
// gets along where that one does not. It is looked after as it is in Spareshelf, only more
// often. TestMain calls it.
func WindowsSSH() {
	own := filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH")
	if _, err := os.Stat(filepath.Join(own, "ssh.exe")); err == nil {
		os.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	procgroup.LookEvery = 250 * time.Millisecond
	if err := procgroup.Init(); err != nil {
		log.Fatal(err)
	}
}

// SSHServer starts an SSH server on this PC, for nobody else, and returns the
// port it is on. It lets in the people it is given, by name.
func SSHServer(t testing.TB, people map[string]Login) (port string) {
	t.Helper()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("this Windows has no ssh")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	rules := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if who, ok := people[c.User()]; ok && who.Password != "" && who.Password == string(password) {
				return nil, nil
			}
			return nil, errors.New("no")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			who := people[c.User()]
			allowed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(who.Key))
			if err == nil && bytes.Equal(allowed.Marshal(), key.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("no")
		},
	}
	rules.AddHostKey(signer)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		sync.Mutex
		all []net.Conn
	}
	t.Cleanup(func() {
		l.Close()
		open.Lock()
		defer open.Unlock()
		for _, c := range open.all {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			open.Lock()
			open.all = append(open.all, c)
			open.Unlock()
			go func() {
				defer c.Close()
				conn, channels, asks, err := ssh.NewServerConn(c, rules)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(asks)
				who := people[conn.User()]
				if who.HangsUp {
					if who.Abruptly {
						<-channels
						_ = c.(*net.TCPConn).SetLinger(0)
					}
					return
				}
				who.hangUp = func() {
					if !who.OnlyFiles {
						c.Close()
					}
				}
				for ch := range channels {
					go who.serve(ch)
				}
			}()
		}
	}()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

func (who Login) serve(ch ssh.NewChannel) {
	switch ch.ChannelType() {
	case "session":
		who.session(ch)
	case "direct-tcpip":
		who.tunnel(ch)
	default:
		_ = ch.Reject(ssh.UnknownChannelType, "unknown channel type")
	}
}

func (who Login) session(ch ssh.NewChannel) {
	c, asks, err := ch.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	for r := range asks {
		var arg struct{ Text string }
		_ = ssh.Unmarshal(r.Payload, &arg)
		sftp := r.Type == "subsystem" && arg.Text == "sftp"
		if !sftp && (r.Type != "exec" || !who.Shell) {
			_ = r.Reply(false, nil)
			continue
		}
		_ = r.Reply(true, nil)
		if sftp {
			who.files(c)
		} else {
			// A shell that knows one command.
			_, _ = io.WriteString(c, strings.TrimPrefix(arg.Text, "echo ")+"\n")
		}
		_, _ = c.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{}))
		return
	}
}

func (who Login) tunnel(ch ssh.NewChannel) {
	var to struct {
		Host     string
		Port     uint32
		From     string
		FromPort uint32
	}
	if !who.Tunnel || ssh.Unmarshal(ch.ExtraData(), &to) != nil {
		_ = ch.Reject(ssh.Prohibited, "open failed")
		return
	}
	// To nowhere but this PC, whatever a test asks for.
	far, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", port(to.Port)))
	if err != nil {
		_ = ch.Reject(ssh.ConnectionFailed, "Connection refused")
		return
	}
	defer far.Close()
	c, asks, err := ch.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	go ssh.DiscardRequests(asks)
	go func() { _, _ = io.Copy(far, c); far.Close() }()
	_, _ = io.Copy(c, far)
}

func port(n uint32) string {
	digits := []byte{}
	for ; n > 0; n /= 10 {
		digits = append(digits, byte('0'+n%10))
	}
	slices.Reverse(digits)
	return cmp.Or(string(digits), "0")
}
