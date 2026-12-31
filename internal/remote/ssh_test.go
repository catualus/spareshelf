package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

func TestMain(m *testing.M) {
	if restic.AnswerSSH() {
		return
	}
	storagetest.WindowsSSH()
	os.Exit(m.Run())
}

// signIn is how the real ssh of this PC signs in to a server of a test's own.
func signIn(t *testing.T, port, user, password string) SSH {
	t.Helper()
	env, err := restic.Account{Name: user, Secret: password}.Env("sftp")
	if err != nil {
		t.Fatal(err)
	}
	return SSH{Env: env, Args: []string{"127.0.0.1", "-p", port, "-l", user,
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + filepath.ToSlash(filepath.Join(t.TempDir(), "known_hosts")),
		"-o", "PubkeyAuthentication=no", "-o", "PreferredAuthentications=password", "-o", "NumberOfPasswordPrompts=1"}}
}

func TestSigningInToAServer(t *testing.T) {
	root := t.TempDir()
	want := layout(t, filepath.Join(root, "home", "ann", "spareshelf"))
	put(t, filepath.Join(root, "home", "bob", "letter.txt"), 10)
	put(t, filepath.Join(root, ".zfs", "snapshot", "monday", "x"), 1)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "ann's own", Root: root, Start: "/home/ann", Hidden: []string{"/.zfs"},
			Closed: []string{"/home/bob"}, Free: 60 << 30, Total: 100 << 30},
	})
	ctx := t.Context()

	s, err := signIn(t, port, "ann", "ann's own").Files(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if start, err := s.Start(ctx); start != "/home/ann" || err != nil {
		t.Errorf("it starts in %q, %v", start, err)
	}
	if n, err := Size(ctx, s.In("spareshelf")); n != want || err != nil {
		t.Errorf("%d bytes count as %d, %v", want, n, err)
	}
	if free, total, err := s.Space(ctx, "spareshelf"); free != 60<<30 || total != 100<<30 || err != nil {
		t.Errorf("%d free of %d, %v", free, total, err)
	}
	if in, err := s.List(ctx, "/"); err != nil || len(in) != 1 || in[0].Name != "home" {
		t.Errorf("at the top: %v, %v", in, err)
	}
	if in, err := s.List(ctx, "/.zfs/snapshot"); err != nil || len(in) != 1 {
		t.Errorf("a folder that no list has in it: %v, %v", in, err)
	}
	if _, err := s.List(ctx, "/home/bob"); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("a closed folder: %v", err)
	}
	if e, err := s.Stat(ctx, "/home/bob/letter.txt"); err != nil || e.Size != 10 {
		t.Errorf("a file in a closed folder: %+v, %v", e, err)
	}

	_, err = signIn(t, port, "ann", "a guess").Files(ctx)
	if err == nil || !strings.Contains(restic.Explain(err.Error()), "refused the sign-in") {
		t.Errorf("with another password: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, nobody, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	if _, err = signIn(t, nobody, "ann", "x").Files(ctx); err == nil || !restic.Unanswered(err.Error()) {
		t.Errorf("where nobody is: %v", err)
	}
}

func TestWhatElseASignInIsGoodFor(t *testing.T) {
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"files":  {Password: "x", Root: root},
		"shell":  {Password: "x", Root: root, Shell: true},
		"tunnel": {Password: "x", Root: root, Tunnel: true},
	})
	ctx := t.Context()
	for user, want := range map[string]struct{ shell, tunnel bool }{
		"files": {}, "shell": {shell: true}, "tunnel": {tunnel: true},
	} {
		s := signIn(t, port, user, "x")
		if got, err := s.Shell(ctx); got != want.shell || err != nil {
			t.Errorf("%s: runs programs: %v, %v", user, got, err)
		}
		if got, err := s.Tunnel(ctx, "127.0.0.1", port); got != want.tunnel || err != nil {
			t.Errorf("%s: passes a connection on: %v, %v", user, got, err)
		}
		// That nobody is there is only known to a server that went to see.
		if got, err := s.Tunnel(ctx, "127.0.0.1", "1"); got != want.tunnel || err != nil {
			t.Errorf("%s: passes one on to where nobody is: %v, %v", user, got, err)
		}
	}
	stranger := signIn(t, port, "files", "a guess")
	if _, err := stranger.Tunnel(ctx, "127.0.0.1", port); err == nil {
		t.Error("a tunnel for somebody who was not let in is no error")
	}
	if _, err := stranger.Shell(ctx); err == nil {
		t.Error("a shell for somebody who was not let in is no error")
	}
}

// Two addresses that look nothing alike can be one and the same server.
func TestWhereSSHWouldGo(t *testing.T) {
	names := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(names, []byte("Host box\n  HostName 127.0.0.1\n  Port 2022\n  User bob\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args             []string
		host, port, user string
	}{
		{[]string{"127.0.0.1", "-p", "2222", "-l", "ann"}, "127.0.0.1", "2222", "ann"},
		{[]string{"-F", names, "box"}, "127.0.0.1", "2022", "bob"},
		{[]string{"-F", names, "box", "-l", "ann"}, "127.0.0.1", "2022", "ann"},
	} {
		host, port, user, err := SSH{Args: c.args}.Settled(t.Context())
		if err != nil || host != c.host || port != c.port || user != c.user {
			t.Errorf("%v: %s, port %s, as %s, %v", c.args, host, port, user, err)
		}
	}
	if _, _, _, err := (SSH{Args: []string{"-F", names + ".gone", "box"}}).Settled(t.Context()); err == nil {
		t.Error("settings that cannot be read are no error")
	}
}

func TestSigningInCanBeStopped(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // answers, and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	ctx, stop := context.WithTimeoutCause(t.Context(), time.Second, errors.New("enough"))
	defer stop()
	began := time.Now()
	if _, err := signIn(t, port, "ann", "x").Files(ctx); err == nil || err.Error() != "enough" {
		t.Errorf("stopped from this side: %v", err)
	}
	// Nobody stops this one, and ssh would wait for good.
	defer func(was time.Duration) { welcome = was }(welcome)
	welcome = time.Second
	if _, err := signIn(t, port, "ann", "x").Files(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a server that says nothing: %v", err)
	}
	if took := time.Since(began); took > 12*time.Second {
		t.Errorf("it took %s to stop", took)
	}
}

// The ssh that comes with Windows can stop for good when a server goes just as it should have
// answered, and whoever had asked never heard of it. Now they do. One that is well is left
// alone, however long nobody asks it for anything.
func TestAServerThatGoesInTheMiddle(t *testing.T) {
	root := t.TempDir()
	put(t, filepath.Join(root, "file"), 1)
	people := map[string]storagetest.Login{"well": {Password: "x", Root: root, Start: "/"}}
	var left [10]atomic.Int64
	for i := range left {
		people[fmt.Sprintf("u%d", i)] = storagetest.Login{Password: "x", Root: root, Start: "/",
			Cut: func() bool { return left[i].Add(-1) < 0 }, OnlyFiles: i%2 == 1}
	}
	port := storagetest.SSHServer(t, people)
	well, err := signIn(t, port, "well", "x").Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer well.Close()

	var all sync.WaitGroup
	for i := range left {
		server := signIn(t, port, fmt.Sprintf("u%d", i), "x")
		all.Go(func() {
			for n := range 12 {
				left[i].Store(int64(n % 4)) // so many answers, and then none
				ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
				files, err := server.Files(ctx)
				for err == nil {
					_, err = files.Stat(ctx, "/file")
				}
				if ctx.Err() != nil {
					t.Errorf("nobody was told that u%d has no server any more", i)
				}
				if files != nil {
					_ = files.Close()
				}
				stop()
			}
		})
	}
	all.Wait()
	if _, err := well.Stat(t.Context(), "/file"); err != nil {
		t.Errorf("one that was well: %v", err)
	}
}
