package storagetest

import (
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// files is a session of SFTP, version 3, with what this login gets to see. It
// has what restic and Spareshelf ask of a server, and one answer at a time.
func (who Login) files(c io.ReadWriter) {
	s := &session{who: who, open: map[string]*opened{}}
	defer func() {
		for _, f := range s.open {
			f.close()
		}
	}()
	for {
		var head [4]byte
		if _, err := io.ReadFull(c, head[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(head[:])
		if n == 0 || n > 1<<20 {
			return
		}
		ask := make([]byte, n)
		if _, err := io.ReadFull(c, ask); err != nil {
			return
		}
		if who.Cut != nil && who.Cut() {
			who.hangUp()
			return
		}
		say := s.answer(ask[0], &reader{ask[1:]})
		if _, err := c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(say))), say...)); err != nil {
			return
		}
	}
}

type session struct {
	who  Login
	open map[string]*opened
	next int
}

type opened struct {
	file *os.File
	left []fs.FileInfo // what of a folder is still to be told
	told bool
}

func (o *opened) close() {
	if o.file != nil {
		o.file.Close()
	}
}

// answer does what a request asks for.
func (s *session) answer(kind byte, r *reader) []byte {
	if kind == 1 { // init
		out := put32([]byte{2}, 3)
		if s.who.Total > 0 {
			out = putStr(putStr(out, "statvfs@openssh.com"), "2")
		}
		return out
	}
	id := r.u32()
	reply := func(kind byte) []byte { return put32([]byte{kind}, id) }
	status := func(err error) []byte {
		code, msg := uint32(4), "Failure"
		switch {
		case err == nil:
			code, msg = 0, "Success"
		case errors.Is(err, io.EOF):
			code, msg = 1, "End of file"
		case errors.Is(err, fs.ErrNotExist):
			code, msg = 2, "No such file"
		case errors.Is(err, fs.ErrPermission):
			code, msg = 3, "Permission denied"
		}
		return putStr(putStr(put32(reply(101), code), msg), "")
	}
	handle := func(o *opened) []byte {
		s.next++
		h := strconv.Itoa(s.next)
		s.open[h] = o
		return putStr(reply(102), h)
	}

	switch kind {
	case 3: // open
		name, flags := s.at(r.str()), r.u32()
		mode := os.O_RDONLY
		if flags&2 != 0 {
			if s.who.ReadOnly {
				return status(fs.ErrPermission)
			}
			mode = os.O_RDWR
		}
		for bit, is := range map[uint32]int{0x08: os.O_CREATE, 0x10: os.O_TRUNC, 0x20: os.O_EXCL} {
			if flags&bit != 0 {
				mode |= is
			}
		}
		f, err := os.OpenFile(s.here(name), mode, 0o600)
		if err != nil {
			return status(err)
		}
		return handle(&opened{file: f})
	case 4: // close
		h := r.str()
		if o := s.open[h]; o != nil {
			o.close()
			delete(s.open, h)
		}
		return status(nil)
	case 5, 6: // read, write
		o, at := s.open[r.str()], int64(r.u64())
		if o == nil || o.file == nil {
			return status(fs.ErrInvalid)
		}
		if kind == 6 {
			_, err := o.file.WriteAt([]byte(r.str()), at)
			return status(err)
		}
		data := make([]byte, min(r.u32(), 256<<10))
		n, err := o.file.ReadAt(data, at)
		if n == 0 {
			return status(cmp.Or(err, io.EOF))
		}
		return putStr(reply(103), string(data[:n]))
	case 7, 17: // lstat, stat
		info, err := os.Stat(s.here(s.at(r.str())))
		if err != nil {
			return status(err)
		}
		return attrs(reply(105), info)
	case 8: // fstat
		o := s.open[r.str()]
		if o == nil || o.file == nil {
			return status(fs.ErrInvalid)
		}
		info, err := o.file.Stat()
		if err != nil {
			return status(err)
		}
		return attrs(reply(105), info)
	case 9, 10: // setstat, fsetstat
		if err := s.writes(); err != nil || s.who.Allows == nil {
			return status(err)
		}
		name := r.str()
		if kind == 9 {
			name = s.at(name)
		} else if o := s.open[name]; o != nil && o.file != nil {
			in, err := filepath.Rel(s.who.Root, o.file.Name())
			if err != nil {
				return status(err)
			}
			name = "/" + filepath.ToSlash(in)
		}
		if r.u32() == 4 { // who may do what with it, and nothing else
			s.who.Allows(name, r.u32())
		}
		return status(nil)
	case 11: // opendir
		name := s.at(r.str())
		if slices.Contains(s.who.Closed, name) {
			return status(fs.ErrPermission)
		}
		in, err := os.ReadDir(s.here(name))
		if err != nil {
			return status(err)
		}
		o := &opened{}
		for _, e := range in {
			if info, err := e.Info(); err == nil && !slices.Contains(s.who.Hidden, path.Join(name, e.Name())) {
				o.left = append(o.left, info)
			}
		}
		return handle(o)
	case 12: // readdir
		o := s.open[r.str()]
		if o == nil || o.file != nil {
			return status(fs.ErrInvalid)
		}
		if o.told && len(o.left) == 0 {
			return status(io.EOF)
		}
		now := o.left[:min(len(o.left), 100)] // as OpenSSH does
		o.left = o.left[len(now):]
		names := []string{}
		if !o.told {
			names = []string{".", ".."}
		}
		o.told = true
		out := put32(reply(104), uint32(len(names)+len(now)))
		for _, name := range names {
			out = put32(putStr(putStr(out, name), "drwx------ "+name), 0)
		}
		for _, info := range now {
			out = attrs(putStr(putStr(out, info.Name()), info.Mode().String()+" "+info.Name()), info)
		}
		return out
	case 13, 15: // remove, rmdir
		name := s.at(r.str())
		if err := s.writes(); err != nil {
			return status(err)
		}
		if bin := s.who.Bin; kind == 13 && bin != "" && !strings.HasPrefix(name, bin+"/") {
			to := s.here(path.Join(bin, name))
			if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
				return status(err)
			}
			return status(os.Rename(s.here(name), to))
		}
		return status(os.Remove(s.here(name)))
	case 14: // mkdir
		name := s.here(s.at(r.str()))
		if err := s.writes(); err != nil {
			return status(err)
		}
		return status(os.Mkdir(name, 0o700))
	case 16: // realpath
		return put32(putStr(putStr(put32(reply(104), 1), s.at(r.str())), ""), 0)
	case 18: // rename
		from, to := s.here(s.at(r.str())), s.here(s.at(r.str()))
		if err := s.writes(); err != nil {
			return status(err)
		}
		return status(os.Rename(from, to))
	case 200: // extended
		if r.str() != "statvfs@openssh.com" || s.who.Total == 0 {
			return putStr(putStr(put32(reply(101), 8), "Operation unsupported"), "")
		}
		const unit = 512
		out := reply(201)
		for _, v := range []int64{4096, unit, s.who.Total / unit, s.who.Free / unit, s.who.Free / unit, 0, 0, 0, 0, 0, 255} {
			out = binary.BigEndian.AppendUint64(out, uint64(v))
		}
		return out
	}
	return putStr(putStr(put32(reply(101), 8), "Operation unsupported"), "")
}

func (s *session) writes() error {
	if s.who.ReadOnly {
		return fs.ErrPermission
	}
	return nil
}

// at is a path as the server has it, from the top.
func (s *session) at(name string) string {
	if !strings.HasPrefix(name, "/") {
		name = path.Join("/", s.who.Start, name)
	}
	return path.Clean(name)
}

// here is where that is on this PC. A path is clean by then, and so never leads
// out of the login's own top.
func (s *session) here(name string) string {
	return filepath.Join(s.who.Root, filepath.FromSlash(name))
}

func attrs(out []byte, info fs.FileInfo) []byte {
	mode := uint32(0o100600)
	if info.IsDir() {
		mode = 0o040700
	}
	when := uint32(info.ModTime().Unix())
	out = put32(out, 1|4|8)
	out = binary.BigEndian.AppendUint64(out, uint64(info.Size()))
	return put32(put32(put32(out, mode), when), when)
}

type reader struct{ rest []byte }

func (r *reader) take(n int) []byte {
	if n < 0 || n > len(r.rest) {
		r.rest = nil
		return make([]byte, min(max(n, 0), 8))
	}
	got := r.rest[:n]
	r.rest = r.rest[n:]
	return got
}

func (r *reader) u32() uint32 { return binary.BigEndian.Uint32(r.take(4)) }
func (r *reader) u64() uint64 { return binary.BigEndian.Uint64(r.take(8)) }
func (r *reader) str() string { return string(r.take(int(r.u32()))) }

func put32(b []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(b, v) }
func putStr(b []byte, s string) []byte {
	return append(put32(b, uint32(len(s))), s...)
}
