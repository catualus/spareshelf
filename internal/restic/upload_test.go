package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// slowLine has this program stand in for the ssh that restic reaches an rclone through, over a
// line that carries so many bytes a second to it.
const slowLine = "SPARESHELF_TEST_SLOW_LINE"

// slowSSH is that. rclone is here and not at the other end of anything.
func slowSSH(rate int64) {
	c := exec.Command("rclone", os.Args[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	to, err := c.StdinPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Time in which there was nothing to carry isn't made up for, but for the little that it
	// sleeps too long. Where restic is slow to begin, most of it all went through at once.
	const slack = 100 * time.Millisecond
	free := time.Now()
	for {
		n, err := io.CopyN(to, os.Stdin, 16<<10)
		if err != nil {
			break
		}
		if least := time.Now().Add(-slack); free.Before(least) {
			free = least
		}
		free = free.Add(time.Duration(n) * time.Second / time.Duration(rate))
		time.Sleep(time.Until(free))
	}
	_ = to.Close()
	_ = c.Wait()
	os.Exit(0)
}

// Restic takes a request for stuck that is not answered soon after it was sent, and sends it
// again. Over a slow line it was done with sending a pack that had hardly set out, and did so
// again and again, until it gave the backup up.
func TestALineThatIsSlow(t *testing.T) {
	repo, tmp := rcloneRepo(t, "")
	ctx := t.Context()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src.bin")
	noise(t, src, 40<<20)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(slowLine, strconv.Itoa(4<<20)) // each of them, so that a pack takes four seconds
	s, err := StartStreams(ctx, Quoted(self), "serve restic --stdio", strings.TrimPrefix(repo.URL, "rclone:"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	within, cancel := context.WithTimeout(ctx, 2*time.Minute) // restic itself goes on trying for longer
	defer cancel()
	c := exec.CommandContext(within, repo.Binary, "-r", "rest:"+s.URL(), "--cache-dir", repo.CacheDir, "--stuck-request-timeout", "2s",
		"-o", "rest.connections=4", "backup", src)
	c.Env = append(os.Environ(), "RESTIC_PASSWORD=test")
	began := time.Now()
	out, err := c.CombinedOutput()
	if err != nil || strings.Contains(string(out), "retrying") {
		t.Errorf("after %s: %v\n%s", time.Since(began), err, out)
	}
	if took := time.Since(began); took < 4*time.Second {
		t.Errorf("40 MiB took %s over two slow lines, which are none", took)
	}

	was, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	got := &bytes.Buffer{}
	c = exec.CommandContext(ctx, repo.Binary, "-r", filepath.Join(tmp, "repo"), "--cache-dir", repo.CacheDir, "dump", "latest", SnapshotPath(src))
	c.Env, c.Stdout = append(os.Environ(), "RESTIC_PASSWORD=test"), got
	if err := c.Run(); err != nil || !bytes.Equal(got.Bytes(), was) {
		t.Errorf("%d bytes came back, and not what was sent: %v", got.Len(), err)
	}
}

// However it is sent, a backup keeps to the limit there is for uploads, and a restore has
// nothing to do with it.
func TestALimitForUploads(t *testing.T) {
	repo, tmp := rcloneRepo(t, "")
	ctx := t.Context()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	repo.Connections, repo.Streams = 6, 4
	folder := *repo
	folder.URL, folder.Backend, folder.Options = filepath.Join(tmp, "repo"), "local", nil
	var id string
	for _, x := range []struct {
		name     string
		r        Repo
		upload   int64
		sessions int
	}{
		{"one session", *repo, 4 << 20, 1},
		{"two sessions", *repo, 7 << 20, 2},
		{"a folder", folder, 4 << 20, 1}, // as on a share at a friend's
	} {
		src := filepath.Join(tmp, x.name+".bin")
		size := 6 * x.upload // six seconds of it, one of which goes out at once
		noise(t, src, int(size))
		x.r.Upload = x.upload

		over, stop := x.r.sending().withStreams(ctx)
		if several := strings.HasPrefix(over.URL, "rest:"); several != (x.sessions > 1) || several && over.Connections != 2*x.sessions {
			t.Errorf("%s: it goes through %s, with %d connections", x.name, over.URL, over.Connections)
		}
		stop()

		began := time.Now()
		sum, err := x.r.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {})
		if err != nil {
			t.Fatalf("%s: %v", x.name, err)
		}
		if took := time.Since(began); took < 5*time.Second {
			t.Errorf("%s: %d MiB took %s, at %d MiB a second", x.name, size>>20, took, x.upload>>20)
		}
		id = sum.SnapshotID
	}

	// At this rate they would take four minutes to send.
	repo.Upload = 100_000
	dest, err := os.MkdirTemp("", "limited-restore-") // not under tmp, as in TestStreamsBackupAndRestore
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = exec.Command("icacls", dest, "/reset", "/T", "/C", "/Q").Run()
		_ = os.RemoveAll(dest)
	}()
	began := time.Now()
	if done, err := repo.Restore(ctx, id, dest, RestoreOptions{}, func(Event) {}); done == nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("getting 24 MiB back took %s: the limit slows that down as well", took)
	}
}

// No more is on its way at once than the limit is enough for. Six packs that share a slow line
// take as long to arrive as all six of them together, and until then none counts.
func TestHowMuchIsOnItsWayAtOnce(t *testing.T) {
	const mbit = 1_000_000 / 8
	for _, c := range []struct {
		upload               int64
		connections, streams int
	}{
		{0, 6, 4},
		{mbit / 2, 1, 1},
		{2 * mbit, 1, 1},
		{4 * mbit, 2, 1},
		{12 * mbit, 6, 1},
		{40 * mbit, 6, 1},
		{41 * mbit, 6, 2},
		{100 * mbit, 6, 3},
		{1000 * mbit, 6, 4},
	} {
		r := &Repo{Connections: 6, Streams: 4, Upload: c.upload}
		s := r.sending()
		if s.Connections != c.connections || s.Streams != c.streams || s.Upload != c.upload {
			t.Errorf("at %.1f Mbit/s: %d connections, %d sessions, want %d and %d", float64(c.upload)/mbit,
				s.Connections, s.Streams, c.connections, c.streams)
		}
		if r.Connections != 6 || r.Streams != 4 {
			t.Error("whoever restores with it has fewer as well")
		}
	}

	// What restic is asked for in the end. Whatever only fetches takes as much as there is.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrote := filepath.Join(t.TempDir(), "args.json")
	t.Setenv(writeArgsTo, wrote)
	hear := func(Event) {}
	for _, c := range []struct {
		upload      int64
		do          func(*Repo) error
		limit       string
		connections string
	}{
		{0, func(r *Repo) error {
			_, err := r.Backup(t.Context(), []string{self}, BackupOptions{}, hear)
			return err
		}, "", "6"},
		{1, func(r *Repo) error {
			_, err := r.Backup(t.Context(), []string{self}, BackupOptions{}, hear)
			return err
		}, "1", "1"},
		{4 * mbit, func(r *Repo) error {
			_, err := r.Backup(t.Context(), []string{self}, BackupOptions{}, hear)
			return err
		}, "488", "2"},
		{4 * mbit, func(r *Repo) error { _, err := r.BackupStdin(t.Context(), "a", []byte("b"), nil); return err }, "488", "2"},
		{4 * mbit, func(r *Repo) error {
			_, err := r.Restore(t.Context(), "abc", t.TempDir(), RestoreOptions{}, hear)
			return err
		}, "488", "6"},
		{4 * mbit, func(r *Repo) error { return r.Check(t.Context(), "", hear) }, "488", "6"},
	} {
		_ = os.Remove(wrote)
		r := &Repo{Binary: self, URL: "sftp:me@127.0.0.1:x", Backend: "sftp", Password: StaticPassword("p"), CacheDir: t.TempDir(),
			Connections: 6, Upload: c.upload}
		if err := c.do(r); err == nil {
			t.Error("this program did what only restic can do")
		}
		var args []string
		data, err := os.ReadFile(wrote)
		if err == nil {
			err = json.Unmarshal(data, &args)
		}
		if err != nil {
			t.Fatal(err)
		}
		limit := ""
		if i := slices.Index(args, "--limit-upload"); i >= 0 {
			limit = args[i+1]
		}
		if limit != c.limit || !slices.Contains(args, "sftp.connections="+c.connections) {
			t.Errorf("at %.1f Mbit/s restic is asked for %q, want a limit of %q and %s connections", float64(c.upload)/mbit, args,
				c.limit, c.connections)
		}
	}
}

// session is one with a server in this program, which does far with what it is asked for. hangUp
// ends the connection.
func session(t *testing.T, far http.HandlerFunc) (p *pipe, hangUp func()) {
	t.Helper()
	var h2 http.Protocols
	h2.SetUnencryptedHTTP2(true)
	srv := &http.Server{Protocols: &h2, Handler: far}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cc, err := speak(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close(); _ = srv.Close() })
	return &pipe{cc: cc, cmd: &exec.Cmd{}, stderr: &capped{max: 1 << 10}}, func() { _ = srv.Close() }
}

// A session dies when half of a pack has gone through it, and restic has not even sent the rest
// yet. All of the pack goes through another one, and restic hears nothing of it.
func TestASessionThatDiesUnderAnUpload(t *testing.T) {
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)
	dead := make(chan struct{})
	var hangUp func()
	dies, hangUp := session(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, 300_000)
		go func() { hangUp(); close(dead) }()
		<-r.Context().Done()
	})
	var got []byte
	lives, _ := session(t, func(_ http.ResponseWriter, r *http.Request) { got, _ = io.ReadAll(r.Body) })
	s := &Streams{ctx: t.Context(), pipes: []*pipe{dies, lives}}
	srv := httptest.NewServer(s.handler("/x"))
	defer srv.Close()

	from, to := io.Pipe()
	go func() {
		_, _ = to.Write(data[:len(data)/2])
		<-dead
		_, _ = to.Write(data[len(data)/2:])
		_ = to.Close()
	}()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/x/data/a", from)
	req.ContentLength = int64(len(data))
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, data) {
		t.Errorf("restic hears %s, and %d of %d bytes arrived as they were sent", resp.Status, len(got), len(data))
	}
	if s.Sessions() != 1 {
		t.Errorf("%d sessions are left", s.Sessions())
	}
}

// Restic is stopped in the middle of a pack. What there is of it is not sent once more through
// every other session. The upload can break off before the request is known to have ended.
func TestAnUploadThatResticBreaksOff(t *testing.T) {
	var asked atomic.Int32
	begun := make(chan struct{}, 3)
	s := &Streams{ctx: t.Context()}
	for range cap(begun) {
		p, _ := session(t, func(_ http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			begun <- struct{}{}
			_, _ = io.Copy(io.Discard, r.Body)
		})
		s.pipes = append(s.pipes, p)
	}
	from, to := io.Pipe()
	go func() {
		_, _ = to.Write(make([]byte, 100_000))
		<-begun
		_ = to.CloseWithError(io.ErrUnexpectedEOF)
	}()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x/data/a", from)
	req.ContentLength = 1_000_000
	says := httptest.NewRecorder()
	s.handler("/x").ServeHTTP(says, req)
	time.Sleep(300 * time.Millisecond) // a session hears of a request a moment after it was sent
	if says.Code < 400 {
		t.Errorf("it passes for stored, with %d", says.Code)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("%d sessions were sent what there was of it", n)
	}
	if s.Sessions() != 3 {
		t.Errorf("%d sessions are left", s.Sessions())
	}
}

// The storage has a file by that name already, and says so before all of the new one has come.
// Whether they are the same can only be said after that.
func TestAnAnswerThatComesEarly(t *testing.T) {
	repo, _ := rcloneRepo(t, "")
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := StartStreams(t.Context(), "rclone", "serve restic --stdio --append-only", strings.TrimPrefix(repo.URL, "rclone:"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	data := make([]byte, 3<<20)
	_, _ = rand.Read(data)
	other := append(bytes.Clone(data[:len(data)-1]), data[len(data)-1]^1)
	for _, c := range []struct {
		what string
		data []byte
		says int
	}{
		{"it is new", data, http.StatusOK},
		{"it is there", data, http.StatusOK},
		{"another one is there", other, http.StatusForbidden},
	} {
		from, to := io.Pipe()
		go func() {
			_, _ = to.Write(c.data[:1<<20])
			time.Sleep(300 * time.Millisecond)
			_, _ = to.Write(c.data[1<<20:])
			_ = to.Close()
		}()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, s.URL()+"data/"+strings.Repeat("ab", 32), from)
		req.ContentLength = int64(len(c.data))
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.says {
			t.Errorf("%s: restic hears %s, want %d", c.what, resp.Status, c.says)
		}
	}
}

// All of an upload comes out of every reader, whichever of them it came through first. That it
// broke off is known to all of them.
func TestAnUploadIsReadMoreThanOnce(t *testing.T) {
	data := make([]byte, 100_000)
	_, _ = rand.Read(data)
	for name, from := range map[string]io.Reader{
		"at once":                  bytes.NewReader(data),
		"byte by byte":             iotest.OneByteReader(bytes.NewReader(data)),
		"with the end in the last": iotest.DataErrReader(bytes.NewReader(data)),
		"more than was announced":  io.MultiReader(bytes.NewReader(data), strings.NewReader("and more")),
	} {
		u := newUpload(from, int64(len(data)))
		first := u.reader()
		half := make([]byte, 40_000)
		if _, err := io.ReadFull(first, half); err != nil || !bytes.Equal(half, data[:len(half)]) {
			t.Fatalf("%s: the first session got something else: %v", name, err)
		}
		second, err := io.ReadAll(u.reader())
		if err != nil || !bytes.Equal(second, data) {
			t.Errorf("%s: the second session got %d bytes, not what was sent: %v", name, len(second), err)
		}
		rest, err := io.ReadAll(first)
		if err != nil || !bytes.Equal(rest, data[len(half):]) {
			t.Errorf("%s: the first session got %d bytes after that, not the rest: %v", name, len(rest), err)
		}
		if whole, err := u.all(); err != nil || !bytes.Equal(whole, data) || u.broken() {
			t.Errorf("%s: %d bytes in all, broken: %v, %v", name, len(whole), u.broken(), err)
		}
	}

	gone := errors.New("gone")
	for name, c := range map[string]struct {
		from io.Reader
		err  error
	}{
		"broken off":        {io.MultiReader(bytes.NewReader(data[:500]), iotest.ErrReader(gone)), gone},
		"less than it said": {bytes.NewReader(data[:500]), io.ErrUnexpectedEOF},
	} {
		u := newUpload(c.from, int64(len(data)))
		for range 2 {
			if got, err := io.ReadAll(u.reader()); !errors.Is(err, c.err) || !bytes.Equal(got, data[:500]) {
				t.Errorf("%s: %d bytes, and then %v", name, len(got), err)
			}
		}
		if whole, err := u.all(); whole != nil || !errors.Is(err, c.err) || !u.broken() {
			t.Errorf("%s: %d bytes in all, broken: %v, %v", name, len(whole), u.broken(), err)
		}
	}
}
