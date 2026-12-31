package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Streams spreads one restic run over several SSH sessions to the server.
//
// The rclone backend talks to the far end over a single SSH session, and over
// the internet one TCP stream can carry a fraction of what the line can. From
// one home connection to a Storage Box, six streams carried more than four times
// as much up as one did, and four carried twice as much down. restic itself is
// happy to keep many requests in flight; it is the one pipe they all share that
// holds it back.
//
// So restic is pointed at a REST server on loopback instead, and each request
// it makes is passed to whichever of several `rclone serve restic --stdio`
// sessions is least busy. Each session is the same SSH command restic would
// have run, with the same key and so the same forced command on the far end:
// a session opened with the append-only key can still only append. Nothing
// about what the key allows changes — only how many pipes there are.
type Streams struct {
	srv  *http.Server
	ln   net.Listener
	url  string
	argv []string
	ctx  context.Context

	mu     sync.Mutex
	pipes  []*pipe
	spares int // replacement sessions still allowed
	closed bool
}

// pipe is one SSH session speaking HTTP/2 over its stdin and stdout, which is
// how restic's own rclone backend talks to it.
type pipe struct {
	cmd      *exec.Cmd
	cc       *http.ClientConn
	conn     *stdioConn
	inflight atomic.Int32
	dead     atomic.Bool
	stderr   *capped
}

// StartStreams opens n sessions with program, args and remote — restic's
// rclone.program, rclone.args and the part of the repository URL after
// "rclone:" — and serves them on loopback. restic passes remote even when it
// is empty, and so does this: a session is started exactly as restic would
// start it.
func StartStreams(ctx context.Context, program, args, remote string, n int) (*Streams, error) {
	argv, err := Words(program)
	if err != nil {
		return nil, fmt.Errorf("rclone.program %q cannot be read: %w", program, err)
	}
	more, err := Words(args)
	if err != nil {
		return nil, fmt.Errorf("rclone.args %q cannot be read: %w", args, err)
	}
	argv = append(append(argv, more...), remote)

	// A session that dies is replaced, but not without end: a far end that
	// keeps dropping them is not one to keep dialling.
	s := &Streams{argv: argv, ctx: ctx, spares: 2 * n}
	type opened struct {
		p   *pipe
		err error
	}
	results := make(chan opened, n)
	for i := 0; i < n; i++ {
		go func() {
			p, err := openPipe(ctx, argv)
			results <- opened{p, err}
		}()
	}
	var firstErr error
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		s.pipes = append(s.pipes, r.p)
	}
	// Fewer sessions than asked for is slower, not wrong. None is wrong.
	if len(s.pipes) == 0 {
		return nil, fmt.Errorf("no session to the storage could be opened: %w", firstErr)
	}
	if firstErr != nil {
		log.Printf("streams: %d of %d sessions opened: %v", len(s.pipes), n, firstErr)
	}

	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		s.Close()
		return nil, err
	}
	prefix := "/" + hex.EncodeToString(token)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Close()
		return nil, err
	}
	s.ln = ln
	// The path carries a random token: anything else on this machine that
	// finds the port still cannot use the sessions behind it.
	s.url = "http://" + ln.Addr().String() + prefix + "/"
	s.srv = &http.Server{Handler: s.handler(prefix), ReadHeaderTimeout: time.Minute}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// URL is the repository URL to give restic, without the "rest:" prefix.
func (s *Streams) URL() string { return s.url }

// Sessions is how many sessions are open.
func (s *Streams) Sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pipes)
}

// Close shuts the server and every session.
func (s *Streams) Close() {
	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.srv.Shutdown(ctx)
		cancel()
	}
	s.mu.Lock()
	s.closed = true
	pipes := s.pipes
	s.pipes = nil
	s.mu.Unlock()
	for _, p := range pipes {
		p.close()
	}
}

// lost retires a session that has died and, while the run lasts and the
// budget allows, opens another in its place. Without that, a run that loses
// every session fails every request after, though the far end is fine.
func (s *Streams) lost(p *pipe, err error) {
	if p.dead.Swap(true) {
		return
	}
	if why := stderrText(p.stderr.String()); why != "" {
		log.Printf("streams: a session closed: %v (%s)", err, why)
	} else {
		log.Printf("streams: a session closed: %v", err)
	}

	s.mu.Lock()
	for i, q := range s.pipes {
		if q == p {
			s.pipes = append(s.pipes[:i:i], s.pipes[i+1:]...)
			break
		}
	}
	replace := !s.closed && s.spares > 0 && s.ctx.Err() == nil
	if replace {
		s.spares--
	}
	s.mu.Unlock()
	go p.close()
	if !replace {
		return
	}
	go func() {
		np, err := openPipe(s.ctx, s.argv)
		if err != nil {
			log.Printf("streams: could not replace a session: %v", err)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			go np.close()
			return
		}
		s.pipes = append(s.pipes, np)
	}()
}

func openPipe(ctx context.Context, argv []string) (*pipe, error) {
	// Not CommandContext: the session must outlive the call that opened it,
	// and is closed with the Streams.
	c := exec.Command(argv[0], argv[1:]...)
	hideConsole(c)
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &pipe{cmd: c, stderr: &capped{max: 8 << 10}}
	c.Stderr = p.stderr
	if err := c.Start(); err != nil {
		return nil, err
	}
	p.conn = &stdioConn{r: stdout, w: stdin, close: func() { _ = c.Process.Kill() }}

	cc, err := speak(ctx, p.conn)
	if err != nil {
		p.close()
		return nil, err
	}
	p.cc = cc

	// A session that cannot answer a trivial request is not one to send data
	// down. rclone answers the repository root with a listing or an error
	// status; either proves the pipe works, and a dead SSH session fails here.
	req, _ := http.NewRequestWithContext(ctx, http.MethodHead, "http://localhost/config", nil)
	pctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	resp, err := cc.RoundTrip(req.WithContext(pctx))
	if err != nil {
		p.close()
		msg := strings.TrimSpace(p.stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w (%s)", err, msg)
		}
		return nil, err
	}
	resp.Body.Close()
	return p, nil
}

// speak is HTTP/2 over conn from the first byte, and without TLS: SSH encrypts
// what goes through a session already.
func speak(ctx context.Context, conn net.Conn) (*http.ClientConn, error) {
	var h2 http.Protocols
	h2.SetUnencryptedHTTP2(true)
	t := &http.Transport{
		Protocols:   &h2,
		DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}
	return t.NewClientConn(ctx, "http", "localhost:80")
}

// closed reports a session whose connection has ended, or takes nothing more
// and has nothing under way. A busy session that only has no room for another
// request is not closed.
func (p *pipe) closed() bool {
	return p.cc.Err() != nil || p.cc.Available() == 0 && p.cc.InFlight() == 0
}

func (p *pipe) close() {
	p.dead.Store(true)
	if p.cc != nil {
		_ = p.cc.Close()
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
}

// pick is the live session with the fewest requests in flight.
// A session found closed between requests is retired here, so it is logged
// and replaced as one that died under a request is.
func (s *Streams) pick(skip map[*pipe]bool) *pipe {
	var gone []*pipe
	defer func() {
		for _, p := range gone {
			s.lost(p, io.ErrUnexpectedEOF)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *pipe
	for _, p := range s.pipes {
		if p.dead.Load() || skip[p] {
			continue
		}
		if p.closed() {
			gone = append(gone, p)
			continue
		}
		if best == nil || p.inflight.Load() < best.inflight.Load() {
			best = p
		}
	}
	return best
}

// maxResend is the largest upload kept in memory so it can be sent again
// down another session. restic's packs are 16 MiB unless told otherwise, and
// the largest it allows is 128 MiB.
const maxResend = 128 << 20

func (s *Streams) handler(prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, prefix)

		// Of an upload that passes through, a copy is kept, so a session that
		// dies under it does not lose it: it goes again down another. The far
		// end could keep what arrived while restic saw only an error, and an
		// append-only far end refuses restic's own retry as an overwrite —
		// which ended a whole backup over one dropped session.
		var body *upload
		if r.ContentLength > 0 && r.ContentLength <= maxResend {
			body = newUpload(r.Body, r.ContentLength)
		}
		resendable := body != nil || r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody

		resp, p, err := s.send(r, path, body, resendable)
		if err == nil {
			defer p.inflight.Add(-1)
			defer resp.Body.Close()
		}
		var whole []byte
		if body != nil {
			// An answer can come before all of it is through, and restic does not
			// listen while it still sends.
			var broke error
			if whole, broke = body.all(); broke != nil {
				http.Error(w, broke.Error(), http.StatusBadRequest)
				return
			}
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}

		// The far end refuses to write over a file it already holds. When
		// what it holds is exactly this upload, an earlier attempt landed and
		// only its answer was lost, so the upload is done.
		if resp.StatusCode == http.StatusForbidden && r.Method == http.MethodPost && whole != nil {
			if s.holds(r, path, whole) {
				log.Printf("streams: %s was already stored by an earlier attempt", path)
				w.WriteHeader(http.StatusOK)
				return
			}
			log.Printf("streams: the storage refused %s", path)
		}

		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}

// send passes r to the least busy session, and on to the next when a session
// fails under a request that can be sent again. The caller decrements the
// returned session's in-flight count once it has read the response.
func (s *Streams) send(r *http.Request, path string, body *upload, resendable bool) (*http.Response, *pipe, error) {
	tried := map[*pipe]bool{}
	for {
		p := s.pick(tried)
		if p == nil {
			return nil, nil, fmt.Errorf("no session to the storage is available")
		}
		tried[p] = true

		out := r.Clone(r.Context())
		out.URL.Scheme, out.URL.Host, out.URL.Path, out.URL.RawPath = "http", "localhost", path, ""
		out.Host = "localhost"
		out.RequestURI = ""
		switch {
		case body != nil:
			out.Body = body.reader()
			out.GetBody = func() (io.ReadCloser, error) { return body.reader(), nil }
		case resendable:
			out.Body = nil
		}

		p.inflight.Add(1)
		resp, err := p.cc.RoundTrip(out)
		if err == nil {
			return resp, p, nil
		}
		p.inflight.Add(-1)
		if r.Context().Err() != nil || body.broken() {
			return nil, nil, err
		}
		if p.closed() {
			s.lost(p, err)
		}
		if !resendable {
			return nil, nil, err
		}
	}
}

// holds reports whether the far end has exactly body at path.
func (s *Streams) holds(r *http.Request, path string, body []byte) bool {
	get, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		return false
	}
	if a := r.Header.Get("Accept"); a != "" {
		get.Header.Set("Accept", a)
	}
	resp, p, err := s.send(get, path, nil, true)
	if err != nil {
		return false
	}
	defer p.inflight.Add(-1)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	got, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(body))+1))
	return err == nil && bytes.Equal(got, body)
}

// stdioConn is a session's stdin and stdout as a net.Conn, which is what the
// HTTP/2 client wants to run over.
type stdioConn struct {
	r     io.Reader
	w     io.WriteCloser
	close func()
	once  sync.Once
}

func (c *stdioConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c *stdioConn) Write(b []byte) (int, error) { return c.w.Write(b) }
func (c *stdioConn) Close() error {
	c.once.Do(func() {
		_ = c.w.Close()
		c.close()
	})
	return nil
}
func (c *stdioConn) LocalAddr() net.Addr              { return stdioAddr{} }
func (c *stdioConn) RemoteAddr() net.Addr             { return stdioAddr{} }
func (c *stdioConn) SetDeadline(time.Time) error      { return nil }
func (c *stdioConn) SetReadDeadline(time.Time) error  { return nil }
func (c *stdioConn) SetWriteDeadline(time.Time) error { return nil }

type stdioAddr struct{}

func (stdioAddr) Network() string { return "stdio" }
func (stdioAddr) String() string  { return "stdio" }

// capped keeps the last max bytes written to it, so a chatty session cannot
// grow memory without bound, and what is kept includes why it ended.
type capped struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *capped) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(b)
	if n > c.max {
		b = b[n-c.max:]
	}
	if over := c.buf.Len() + len(b) - c.max; over > 0 {
		c.buf.Next(over)
	}
	c.buf.Write(b)
	return n, nil
}

// rcloneArgs is what restic appends to rclone.program when it is not told
// otherwise. A forced command on the far end ignores it; it is passed anyway
// so a session here is started exactly as restic would start it.
const rcloneArgs = "serve restic --stdio --b2-hard-delete"

// withStreams is r pointed at Streams sessions for one long transfer, and the
// function that closes them. A repository that is not reached through
// rclone, or a run where no extra session could be opened, gets r itself:
// slower, never broken.
func (r *Repo) withStreams(ctx context.Context) (*Repo, func()) {
	if r.Streams < 2 || r.backend() != "rclone" {
		return r, func() {}
	}
	program, args := "", rcloneArgs
	var rest []string
	for _, o := range r.Options {
		switch {
		case strings.HasPrefix(o, "rclone.program="):
			program = strings.TrimPrefix(o, "rclone.program=")
		case strings.HasPrefix(o, "rclone.args="):
			args = strings.TrimPrefix(o, "rclone.args=")
		case strings.HasPrefix(o, "rclone."):
		default:
			rest = append(rest, o)
		}
	}
	if program == "" {
		return r, func() {}
	}
	s, err := StartStreams(ctx, program, args, strings.TrimPrefix(r.URL, "rclone:"), r.Streams)
	if err != nil {
		log.Printf("streams: %v; using a single session", err)
		return r, func() {}
	}
	m := *r
	m.URL, m.Backend, m.Options = "rest:"+s.URL(), "rest", rest
	// Two requests in flight per session keeps each pipe busy while the
	// other request's reply is still on its way.
	m.Connections = 2 * s.Sessions()
	return &m, s.Close
}
