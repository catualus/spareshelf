// Package remote gets at the files on storage directly, without restic: to count
// what lies there, and to find out how far a login reaches.
//
// restic knows storage as one repository. How much lies in the folder that no
// backup refers to, or what else somebody could open with the same login, it
// cannot say.
package remote

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Entry is something in a folder.
type Entry struct {
	Name string
	Dir  bool
	Size int64
	// Changed is when it was last written to, by the storage's own clock, or zero
	// where that is not known.
	Changed time.Time
}

// The part of SFTP that is used here. It is version 3, the one OpenSSH speaks
// and everybody else with it.
const (
	fxInit     = 1
	fxVersion  = 2
	fxOpen     = 3
	fxClose    = 4
	fxRead     = 5
	fxWrite    = 6
	fxOpendir  = 11
	fxSetstat  = 9
	fxFsetstat = 10
	fxReaddir  = 12
	fxRemove   = 13
	fxMkdir    = 14
	fxRmdir    = 15
	fxRealpath = 16
	fxStat     = 17
	fxStatus   = 101
	fxHandle   = 102
	fxData     = 103
	fxName     = 104
	fxAttrs    = 105
	fxExtended = 200
	fxReply    = 201

	statusOK, statusEOF, statusNoFile, statusDenied = 0, 1, 2, 3

	openRead, openWrite, openCreate, openTruncate = 0x01, 0x02, 0x08, 0x10
)

const (
	// maxPacket is more than a server sends at once. A length beyond it is not
	// SFTP: a greeting that the server's shell prints is read as one.
	maxPacket = 1 << 20
	// chunk is how much of a file goes into one request. Every server takes it.
	chunk = 32 << 10
	// sideBySide is how many folders are read at once. One at a time, a
	// repository's 256 are as many waits for an answer from far away.
	sideBySide = 16
	// maxEntries is far more than any folder of a repository has, and maxNames
	// more than their names come to. Somebody else's server that never came to
	// the end of one would fill this PC's memory.
	maxEntries = 1 << 20
	maxNames   = 64 << 20
	// maxCounted and maxFolders are the same for all of a repository, which has
	// fewer than three hundred folders. longestPath is what servers open.
	maxCounted  = 8 << 20
	maxFolders  = 1 << 14
	longestPath = 4 << 10
	// nothingNew is how many answers in a row may say that a list goes on, and
	// have nothing of it in them.
	nothingNew = 10
	// afterwards is how long a server is given to say what it has opened, once nobody
	// waits for that any more.
	afterwards = 3 * time.Second

	statvfs = "statvfs@openssh.com"
)

// packet is an answer, without its length and the number it came under.
type packet struct {
	kind byte
	body []byte
}

// SFTP is a session with the files on a server.
type SFTP struct {
	out io.WriteCloser
	// hangUp ends what the session runs over, and says why it had ended if it
	// had already.
	hangUp func() error

	writing sync.Mutex // one request at a time goes out

	mu      sync.Mutex // guards the two below
	waiting map[uint32]chan packet
	id      uint32

	ended chan struct{} // closed once no answer will come any more
	why   error         // what ended it; read only after ended is closed

	extras map[string]bool
}

// openSFTP begins a session with a server at the other end of in and out.
func openSFTP(ctx context.Context, in io.Reader, out io.WriteCloser, hangUp func() error) (*SFTP, error) {
	s := &SFTP{out: out, hangUp: hangUp, waiting: map[uint32]chan packet{}, ended: make(chan struct{}),
		extras: map[string]bool{}}
	hello := make(chan packet, 1)
	go s.read(in, hello)
	if err := s.send(fxInit, message{}.u32(3)); err != nil {
		return nil, s.lost(err)
	}
	select {
	case p := <-hello:
		b := body{rest: p.body}
		if p.kind != fxVersion || b.u32() < 3 {
			return nil, errNotSFTP
		}
		for len(b.rest) > 0 && !b.short {
			name := b.str()
			b.str()
			s.extras[name] = true
		}
		return s, nil
	case <-s.ended:
		return nil, s.lost(nil)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Close ends the session.
func (s *SFTP) Close() error {
	s.out.Close()
	return s.hangUp()
}

// read hands every answer to the request it belongs to.
func (s *SFTP) read(in io.Reader, hello chan<- packet) {
	greeted := false
	err := func() error {
		for {
			var head [4]byte
			if _, err := io.ReadFull(in, head[:]); err != nil {
				return err
			}
			n := binary.BigEndian.Uint32(head[:])
			if n < 1 || n > maxPacket {
				return fmt.Errorf("%w: it says %q", errNotSFTP, head[:])
			}
			data := make([]byte, n)
			if _, err := io.ReadFull(in, data); err != nil {
				return err
			}
			p := packet{kind: data[0], body: data[1:]}
			if !greeted {
				greeted = true
				hello <- p
				continue
			}
			b := body{rest: p.body}
			id := b.u32()
			s.mu.Lock()
			to := s.waiting[id]
			delete(s.waiting, id)
			s.mu.Unlock()
			if to == nil || b.short {
				continue // nobody waits for it any more
			}
			p.body = b.rest
			to <- p
		}
	}()
	s.why = err
	close(s.ended)
}

// errNotSFTP is something other than SFTP at the other end.
var errNotSFTP = errors.New("what answers there is not SFTP as Spareshelf knows it")

// lost says why a session is over. What the connection itself said counts: that
// nothing more comes from it is only how it is noticed here.
func (s *SFTP) lost(err error) error {
	why := s.hangUp()
	select {
	case <-s.ended:
		if errors.Is(s.why, errNotSFTP) {
			return s.why
		}
	default:
	}
	return cmp.Or(why, err, errors.New("the server ended the connection"))
}

func (s *SFTP) send(kind byte, m message) error {
	data := binary.BigEndian.AppendUint32(nil, uint32(1+len(m)))
	data = append(append(data, kind), m...)
	s.writing.Lock()
	defer s.writing.Unlock()
	_, err := s.out.Write(data)
	return err
}

// ask sends a request and waits for its answer.
func (s *SFTP) ask(ctx context.Context, kind byte, m message) (packet, error) {
	opens := kind == fxOpen || kind == fxOpendir
	if opens && ctx.Err() != nil {
		return packet{}, context.Cause(ctx)
	}
	answer := make(chan packet, 1)
	s.mu.Lock()
	s.id++
	id := s.id
	s.waiting[id] = answer
	s.mu.Unlock()
	if err := s.send(kind, append(message{}.u32(id), m...)); err != nil {
		return packet{}, s.lost(err)
	}
	select {
	case p := <-answer:
		return p, nil
	case <-ctx.Done():
		if opens {
			s.letGo(ctx, answer)
		}
		return packet{}, context.Cause(ctx)
	case <-s.ended:
		select {
		case p := <-answer: // it was the last thing the server said
			return p, nil
		default:
			return packet{}, s.lost(nil)
		}
	}
}

// letGo closes what a server is just opening for somebody who does not wait for it any more.
// It would stay open until the session ends, and a server on Windows deletes nothing that is:
// the file that a trial of new storage makes there for a moment was there to stay.
func (s *SFTP) letGo(ctx context.Context, answer <-chan packet) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), afterwards)
	defer stop()
	select {
	case p := <-answer:
		if b := (body{rest: p.body}); p.kind == fxHandle {
			_ = s.shut(ctx, b.str())
		}
	case <-ctx.Done():
	case <-s.ended:
	}
}

// want is ask for a request that is answered with one kind of packet, or else
// with a status that says why not.
func (s *SFTP) want(ctx context.Context, answer, kind byte, m message, about string) (body, error) {
	p, err := s.ask(ctx, kind, m)
	if err != nil {
		return body{}, err
	}
	b := body{rest: p.body}
	switch p.kind {
	case answer:
		if answer == fxStatus {
			return body{}, status(b, about)
		}
		return b, nil
	case fxStatus:
		if err := status(b, about); err != nil {
			return body{}, err
		}
	}
	return body{}, fmt.Errorf("%s: the server gave an answer that does not belong to the question", about)
}

// StatusError is a server's no.
type StatusError struct {
	Path string
	Code uint32
	Msg  string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %s", brief(e.Path), cmp.Or(e.Msg, fmt.Sprintf("status %d", e.Code)))
}

// Is lets a server's no be asked about like one of this PC's own.
func (e *StatusError) Is(target error) bool {
	return e.Code == statusNoFile && target == fs.ErrNotExist ||
		e.Code == statusDenied && target == fs.ErrPermission ||
		e.Code == statusEOF && target == io.EOF
}

func status(b body, about string) error {
	code, msg := b.u32(), b.str()
	if code == statusOK {
		return nil
	}
	return &StatusError{Path: about, Code: code, Msg: brief(msg)}
}

// brief is what storage says, as much of it as goes into a message. It is shown
// to people and kept in files, and whoever has the storage may have it say
// anything, at any length.
func brief(said string) string {
	const most = 300
	said = strings.TrimSpace(strings.Map(func(c rune) rune {
		switch {
		case unicode.IsSpace(c):
			return ' '
		case !unicode.IsPrint(c):
			return -1
		}
		return c
	}, said))
	if r := []rune(said); len(r) > most {
		return string(r[:most]) + "…"
	}
	return said
}

// Start is the folder the login starts out in, written out from the top.
func (s *SFTP) Start(ctx context.Context) (string, error) { return s.RealPath(ctx, ".") }

// RealPath is a path written out from the top, as the server sees it.
func (s *SFTP) RealPath(ctx context.Context, name string) (string, error) {
	b, err := s.want(ctx, fxName, fxRealpath, message{}.str(name), name)
	if err != nil {
		return "", err
	}
	if n, full := b.u32(), b.str(); n == 1 && !b.short {
		return full, nil
	}
	return "", fmt.Errorf("%s: the server does not say where that is", name)
}

// Stat is what is at a path. A link counts as what it leads to.
func (s *SFTP) Stat(ctx context.Context, name string) (Entry, error) {
	b, err := s.want(ctx, fxAttrs, fxStat, message{}.str(name), name)
	if err != nil {
		return Entry{}, err
	}
	e, _ := b.attrs()
	e.Name = path.Base(name)
	return e, nil
}

// List is what is in a folder. A link in it counts as a small file, wherever it
// leads.
func (s *SFTP) List(ctx context.Context, dir string) ([]Entry, error) {
	var out []Entry
	names := 0
	err := s.each(ctx, dir, func(e Entry) error {
		out = append(out, e)
		if names += len(e.Name); len(out) > maxEntries || names > maxNames {
			return tooMuch(dir)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

var errTooMuch = errors.New("there is too much in it to count")

func tooMuch(dir string) error { return fmt.Errorf("%s: %w", dir, errTooMuch) }

// each goes through what is in a folder, as the server tells of it, and ends with
// the first error of do.
func (s *SFTP) each(ctx context.Context, dir string, do func(Entry) error) error {
	b, err := s.want(ctx, fxHandle, fxOpendir, message{}.str(dir), dir)
	if err != nil {
		return err
	}
	handle := b.str()
	defer s.shut(ctx, handle)
	for empty := 0; empty < nothingNew; empty++ {
		b, err := s.want(ctx, fxName, fxReaddir, message{}.str(handle), dir)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for range b.u32() {
			name, long := b.str(), b.str()
			e, typed := b.attrs()
			if b.short {
				return fmt.Errorf("%s: the server's list breaks off", brief(dir))
			}
			if name == "." || name == ".." {
				continue
			}
			empty = -1
			// A server need not say what kind of thing it is. The line it would
			// print for a person then does, as "ls -l" does.
			if !typed {
				e.Dir = strings.HasPrefix(long, "d")
			}
			e.Name = name
			if err := do(e); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("%s: the server's list goes on, and there is nothing in it", brief(dir))
}

// shut lets go of a file or a folder. A server that is not told keeps it open
// until the session ends, and allows only so many.
func (s *SFTP) shut(ctx context.Context, handle string) error {
	_, err := s.want(ctx, fxStatus, fxClose, message{}.str(handle), "close")
	return err
}

// Each goes through every file in a folder, however deep it lies, and through none
// when there is no such folder. do is told of one at a time, by its path from there.
func (s *SFTP) Each(ctx context.Context, dir string, do func(name string, e Entry)) error {
	return s.walk(ctx, dir, do, nil)
}

// Count is Each that goes on past what it is not let into, as Folder has it.
func (s *SFTP) Count(ctx context.Context, dir string, do func(name string, e Entry), missed func(name string)) error {
	return s.walk(ctx, dir, do, missed)
}

func (s *SFTP) walk(ctx context.Context, dir string, do func(name string, e Entry), missed func(name string)) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	type found struct {
		in      string
		folders []string
		err     error
	}
	var things, folders atomic.Int64 // in all of it
	var one sync.Mutex
	past := func(name string) bool { // whether to go on without it
		if missed == nil {
			return false
		}
		one.Lock()
		defer one.Unlock()
		missed(name)
		return true
	}
	look := func(in string) (f found) {
		f.in = in
		f.err = s.each(ctx, path.Join(dir, in), func(e Entry) error {
			name := path.Join(in, e.Name)
			switch {
			case things.Add(1) > maxCounted:
				return tooMuch(dir)
			case !e.Dir: // and none of them is kept here, for there could be any number
				one.Lock()
				defer one.Unlock()
				do(name, e)
			case folders.Add(1) > maxFolders, len(dir)+len(name) > longestPath:
				if !past(name) {
					return tooMuch(dir)
				}
			default:
				f.folders = append(f.folders, name)
			}
			return nil
		})
		return f
	}
	ask, answer := make(chan string), make(chan found)
	defer close(ask)
	for range sideBySide {
		go func() {
			for in := range ask {
				answer <- look(in)
			}
		}()
	}

	var failed error
	todo, asked := []string{""}, 0
	for len(todo) > 0 || asked > 0 {
		var free chan string // nil, and so never ready, with nothing left to ask
		var next string
		if len(todo) > 0 {
			free, next = ask, todo[len(todo)-1]
		}
		select {
		case free <- next:
			todo, asked = todo[:len(todo)-1], asked+1
		case f := <-answer:
			asked--
			var no *StatusError
			switch gone := errors.Is(f.err, fs.ErrNotExist); { // since the list was made, or never made yet
			case failed != nil:
			case f.err == nil, gone, errors.As(f.err, &no) && f.in != "" && past(f.in):
				todo = append(todo, f.folders...)
			default:
				failed, todo = f.err, nil
				stop(failed)
			}
		}
	}
	if errors.Is(failed, errTooMuch) && past("") {
		return nil
	}
	return failed
}

// Read is a whole file, which may be no larger than most.
func (s *SFTP) Read(ctx context.Context, name string, most int64) ([]byte, error) {
	b, err := s.want(ctx, fxHandle, fxOpen, message{}.str(name).u32(openRead).u32(0), name)
	if err != nil {
		return nil, err
	}
	handle := b.str()
	defer s.shut(ctx, handle)
	var out []byte
	for {
		b, err := s.want(ctx, fxData, fxRead, message{}.str(handle).u64(uint64(len(out))).u32(chunk), name)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		got := b.str()
		if got == "" {
			return nil, fmt.Errorf("%s: the server gave none of it, and does not say that it ends", name)
		}
		if out = append(out, got...); int64(len(out)) > most {
			return nil, fmt.Errorf("%s: %w", name, ErrTooLarge)
		}
	}
}

// ErrTooLarge is a file with more in it than whoever reads it has use for.
var ErrTooLarge = errors.New("the file is larger than it should be")

// Write puts data into a file, in place of what was in it.
func (s *SFTP) Write(ctx context.Context, name string, data []byte) error {
	return s.write(ctx, name, data, 0)
}

// mayBe is a message with who may do what with a file or folder, as chmod has it.
func (m message) mayBe(mode uint32) message { return m.u32(4).u32(mode) }

// write is Write with mode for the file, or with what the server gives to any for 0.
func (s *SFTP) write(ctx context.Context, name string, data []byte, mode uint32) error {
	b, err := s.want(ctx, fxHandle, fxOpen,
		message{}.str(name).u32(openWrite|openCreate|openTruncate).u32(0), name)
	if err != nil {
		return err
	}
	handle := b.str()
	if mode != 0 { // while there is nothing in it yet
		if err := s.allow(ctx, fxFsetstat, handle, mode, name); err != nil {
			s.shut(ctx, handle)
			return err
		}
	}
	for at := 0; at < len(data); at += chunk {
		part := data[at:min(at+chunk, len(data))]
		m := message{}.str(handle).u64(uint64(at)).str(string(part))
		if _, err := s.want(ctx, fxStatus, fxWrite, m, name); err != nil {
			s.shut(ctx, handle)
			return err
		}
	}
	// Some servers only find out here that there was no room for it.
	return s.shut(ctx, handle)
}

// Remove deletes a file.
func (s *SFTP) Remove(ctx context.Context, name string) error {
	_, err := s.want(ctx, fxStatus, fxRemove, message{}.str(name), name)
	return err
}

// Mkdir makes a folder, in one that is there.
func (s *SFTP) Mkdir(ctx context.Context, dir string) error {
	_, err := s.want(ctx, fxStatus, fxMkdir, message{}.str(dir).u32(0), dir)
	return err
}

// allow has a server say who may do what with a file or folder. One that knows nothing of
// that, or lets nobody change it, is as it is.
func (s *SFTP) allow(ctx context.Context, kind byte, what string, mode uint32, about string) error {
	_, err := s.want(ctx, fxStatus, kind, message{}.str(what).mayBe(mode), about)
	if _, no := errors.AsType[*StatusError](err); no {
		return nil
	}
	return err
}

// MkdirAll makes a folder and those above it, as far as they are not there.
func (s *SFTP) MkdirAll(ctx context.Context, dir string) error { return s.mkdirAll(ctx, dir, 0) }

// mkdirAll is MkdirAll with mode for those it makes, or with what the server gives to any
// for 0.
func (s *SFTP) mkdirAll(ctx context.Context, dir string, mode uint32) error {
	if e, err := s.Stat(ctx, dir); err == nil {
		if !e.Dir {
			return fmt.Errorf("%s: it is a file, and not a folder", dir)
		}
		return nil
	}
	if up := path.Dir(dir); up != "." && up != dir {
		if err := s.mkdirAll(ctx, up, mode); err != nil {
			return err
		}
	}
	err := s.Mkdir(ctx, dir)
	if err == nil && mode != 0 {
		return s.allow(ctx, fxSetstat, dir, mode, dir)
	}
	if err != nil {
		// Somebody else may have made it just now.
		if e, serr := s.Stat(ctx, dir); serr == nil && e.Dir {
			return nil
		}
	}
	return err
}

// Rmdir deletes a folder with nothing in it.
func (s *SFTP) Rmdir(ctx context.Context, dir string) error {
	_, err := s.want(ctx, fxStatus, fxRmdir, message{}.str(dir), dir)
	return err
}

// Space is how much this login may still store where a folder is, and how much
// there is room for altogether. Not every server says: errors.ErrUnsupported is
// one that does not.
func (s *SFTP) Space(ctx context.Context, dir string) (free, total int64, err error) {
	if !s.extras[statvfs] {
		return 0, 0, errors.ErrUnsupported
	}
	b, err := s.want(ctx, fxReply, fxExtended, message{}.str(statvfs).str(dir), dir)
	if err != nil {
		return 0, 0, err
	}
	b.u64() // the size of a block as it is best read
	unit, all, _, mine := b.u64(), b.u64(), b.u64(), b.u64()
	const most = 1 << 62
	if b.short || unit == 0 || all > most/unit || mine > all {
		return 0, 0, fmt.Errorf("%s: the server does not say how much room there is", dir)
	}
	return int64(mine * unit), int64(all * unit), nil
}

// message is a request in the making.
type message []byte

func (m message) u32(v uint32) message { return binary.BigEndian.AppendUint32(m, v) }
func (m message) u64(v uint64) message { return binary.BigEndian.AppendUint64(m, v) }
func (m message) str(v string) message { return append(m.u32(uint32(len(v))), v...) }

// body is an answer being read. One that is over too soon reads as zeroes from
// there, and says so.
type body struct {
	rest  []byte
	short bool
}

func (b *body) take(n int) []byte {
	if n < 0 || n > len(b.rest) {
		b.rest, b.short = nil, true
		return nil
	}
	got := b.rest[:n]
	b.rest = b.rest[n:]
	return got
}

func (b *body) u32() uint32 {
	if v := b.take(4); v != nil {
		return binary.BigEndian.Uint32(v)
	}
	return 0
}

func (b *body) u64() uint64 {
	if v := b.take(8); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

func (b *body) str() string { return string(b.take(int(b.u32()))) }

// What a file is, in its mode as Unix has it.
const (
	modeType = 0o170000
	modeDir  = 0o040000
)

// attrs is what a server says of something, but for its name. typed is that it says
// what kind of thing it is.
func (b *body) attrs() (e Entry, typed bool) {
	flags := b.u32()
	if flags&1 != 0 {
		e.Size = int64(min(b.u64(), 1<<62))
	}
	if flags&2 != 0 {
		b.u64() // whose it is
	}
	if flags&4 != 0 {
		mode := b.u32()
		e.Dir, typed = mode&modeType == modeDir, mode&modeType != 0
	}
	if flags&8 != 0 {
		b.u32() // when it was last read
		if at := b.u32(); at != 0 {
			e.Changed = time.Unix(int64(at), 0)
		}
	}
	if flags&0x80000000 != 0 {
		for range b.u32() {
			b.str()
			b.str()
			if b.short {
				break
			}
		}
	}
	return e, typed
}
