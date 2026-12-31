package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rcloneRepo(t *testing.T, extra string) (*Repo, string) {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone not installed")
	}
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "repo")
	return &Repo{Binary: bin, URL: "rclone:" + filepath.ToSlash(dir), Backend: "rclone", CacheDir: filepath.Join(tmp, "cache"),
		Password: StaticPassword("test"),
		Options:  []string{"rclone.program=rclone", "rclone.args=serve restic --stdio " + extra}}, tmp
}

// A backup and a restore through four sessions produce exactly what one
// session would.
func TestStreamsBackupAndRestore(t *testing.T) {
	repo, tmp := rcloneRepo(t, "")
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	want := map[string][]byte{}
	for i := 0; i < 12; i++ {
		b := make([]byte, 3<<20)
		_, _ = rand.Read(b)
		name := filepath.Join(src, "f"+string(rune('a'+i)))
		want[name] = b
		if err := os.WriteFile(name, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	repo.Streams = 4
	sum, err := repo.Backup(ctx, []string{src}, BackupOptions{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	// Not under tmp: restic gives the folders above the source the
	// permissions they have on disk, and those of C:\Users do not let the
	// test's cleanup delete them.
	dest, err := os.MkdirTemp("", "streams-restore-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = exec.Command("icacls", dest, "/reset", "/T", "/C", "/Q").Run()
		_ = os.RemoveAll(dest)
	}()
	var wrong []string
	hear := func(ev Event) {
		if e, ok := ev.(ErrorEvent); ok && !IsMetadataError(e.Message) {
			wrong = append(wrong, e.Message)
		}
	}
	if done, err := repo.Restore(ctx, sum.SnapshotID, dest, RestoreOptions{}, hear); done == nil || wrong != nil {
		t.Fatal(err, wrong)
	}
	if other, done, err := repo.Compare(ctx, sum.SnapshotID, dest, nil, hear); done == nil || wrong != nil || len(other) > 0 {
		t.Fatal(err, wrong, other)
	}
	for name, b := range want {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(SnapshotPath(name))))
		if err != nil || !bytes.Equal(got, b) {
			t.Errorf("%s differs after the round trip: %v", name, err)
		}
	}

	// And a single session reads what four wrote.
	repo.Streams = 0
	snaps, err := repo.Snapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].ID != sum.SnapshotID {
		t.Errorf("snapshots %v %v", snaps, err)
	}
}

// What the key allows does not change: sessions started append-only refuse a
// delete just as a single one does.
func TestStreamsKeepAppendOnly(t *testing.T) {
	repo, _ := rcloneRepo(t, "--append-only ")
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := StartStreams(ctx, "rclone", "serve restic --stdio --append-only", strings.TrimPrefix(repo.URL, "rclone:"), 3)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Sessions() != 3 {
		t.Errorf("%d sessions", s.Sessions())
	}
	req, _ := http.NewRequest(http.MethodDelete, s.URL()+"config", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("a delete through append-only sessions got %s", resp.Status)
	}
	if _, err := os.Stat(filepath.Dir(repo.CacheDir) + `\repo\config`); err != nil {
		t.Error("the config was deleted")
	}

	// An upload sent again after its first attempt landed is done, not
	// refused as an overwrite; a different file by the same name still is.
	post := func(body []byte) int {
		resp, err := http.Post(s.URL()+"data/"+strings.Repeat("ab", 32), "application/octet-stream", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	first := bytes.Repeat([]byte("pack"), 1<<18)
	if code := post(first); code != http.StatusOK {
		t.Fatalf("first upload got %d", code)
	}
	if code := post(first); code != http.StatusOK {
		t.Errorf("the same upload again got %d", code)
	}
	if code := post(append([]byte("x"), first[1:]...)); code != http.StatusForbidden {
		t.Errorf("a different file by that name got %d", code)
	}

	// Without the token the sessions are not reachable at all.
	resp, err = http.Get("http://" + s.ln.Addr().String() + "/config")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a request without the token got %s", resp.Status)
	}
}

// capped keeps the end of what was written, where a session's last words are.
func TestCappedKeepsTail(t *testing.T) {
	c := &capped{max: 8}
	_, _ = c.Write([]byte("0123456"))
	_, _ = c.Write([]byte("789"))
	if got := c.String(); got != "23456789" {
		t.Errorf("got %q", got)
	}
	_, _ = c.Write([]byte("abcdefghijk"))
	if got := c.String(); got != "defghijk" {
		t.Errorf("got %q", got)
	}
}

// A far end that is about to hang up takes nothing more, but answers what it
// has begun. Only then is the session closed, and not while that is under way.
func TestASessionThatIsAboutToEnd(t *testing.T) {
	var h2 http.Protocols
	h2.SetUnencryptedHTTP2(true)
	begun, let := make(chan struct{}), make(chan struct{})
	srv := &http.Server{Protocols: &h2, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(begun)
			<-let
		}
		_, _ = io.WriteString(w, "whole")
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go func() { _ = srv.Serve(ln) }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cc, err := speak(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	p := &pipe{cc: cc}
	ask := func(path string) string {
		req, _ := http.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		resp, err := cc.RoundTrip(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("still waiting until ", what)
			}
		}
	}

	if got := ask("/"); got != "whole" || p.closed() {
		t.Fatalf("got %q, closed: %v", got, p.closed())
	}
	slow := make(chan string, 1)
	go func() { slow <- ask("/slow") }()
	<-begun
	go func() { _ = srv.Shutdown(context.Background()) }()
	until("the session takes nothing more", func() bool { return cc.Available() == 0 })
	if got := ask("/"); got == "whole" {
		t.Error("a far end that is about to hang up was given something new")
	}
	if p.closed() {
		t.Error("the session counts as closed while an answer is still to come")
	}
	close(let)
	if got := <-slow; got != "whole" {
		t.Errorf("what was under way got %q", got)
	}
	until("the session is closed", p.closed)
}

// A session that dies loses no upload, and is replaced.
func TestStreamsSurviveADeadSession(t *testing.T) {
	repo, _ := rcloneRepo(t, "")
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := StartStreams(ctx, "rclone", "serve restic --stdio --append-only", strings.TrimPrefix(repo.URL, "rclone:"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.mu.Lock()
	victim := s.pipes[0]
	s.mu.Unlock()
	_ = victim.cmd.Process.Kill()

	for i := 0; i < 6; i++ {
		body := bytes.Repeat([]byte{byte(i)}, 1<<20)
		resp, err := http.Post(s.URL()+"data/"+strings.Repeat(string(rune('a'+i)), 64), "application/octet-stream", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("upload %d got %s", i, resp.Status)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for s.Sessions() < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := s.Sessions(); n != 2 {
		t.Errorf("%d sessions after one died; want it replaced", n)
	}
	s.mu.Lock()
	for _, p := range s.pipes {
		if p == victim {
			t.Error("the dead session is still in use")
		}
	}
	s.mu.Unlock()
}
