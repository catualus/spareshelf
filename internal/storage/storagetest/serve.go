// Package storagetest gives tests the kinds of storage that are on a server.
package storagetest

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Serve starts one of rclone's own servers on this PC, with nobody's settings,
// and returns the port it is on. The test is skipped where there is no rclone.
//
// It remembers what is in a folder for less than any request takes, because
// tests change files behind its back. With a time of 0 it can keep two
// processors busy for as long as it runs.
func Serve(t testing.TB, kind string, args ...string) (port string) {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := l.Addr().String()
	l.Close()
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(bin, append([]string{"serve", kind, "--config", conf, "--addr", at, "--dir-cache-time", "200us"}, args...)...)
	var said strings.Builder
	c.Stderr = &said
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait()
		if t.Failed() {
			t.Logf("rclone said:\n%s", said.String())
		}
	})
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if conn, err := net.Dial("tcp", at); err == nil {
			conn.Close()
			_, port, _ = net.SplitHostPort(at)
			return port
		}
		if time.Now().After(end) {
			t.Fatalf("rclone serve %s never answered", kind)
		}
	}
}

// InFront stands in front of rclone's S3 server, which lets its one key do
// everything, and says no as a provider would: with the status that says has for a
// request, or not at all where that is 0. name is the file it is about in bucket.
func InFront(t testing.TB, port string, says func(r *http.Request, bucket, name string) (status int)) (endpoint string) {
	t.Helper()
	to, err := url.Parse("http://127.0.0.1:" + port)
	if err != nil {
		t.Fatal(err)
	}
	pass := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		r.Out.Host = r.In.Host // which is signed
	}}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucket, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if status := says(r, bucket, name); status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL
}
