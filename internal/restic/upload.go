package restic

import (
	"io"
	"sync"
)

// What Repo.Upload is enough for, in bytes a second. A connection of restic's sends one pack of
// 17 MB after another, which takes it a minute at the first, and one session over SSH fills a
// line of about the second: see StartStreams.
const (
	fillsConnection = 2_000_000 / 8
	fillsSession    = 40_000_000 / 8
)

// sending is r for a run that mostly sends, with no more on its way at once than its limit is
// enough for.
//
// What is on its way counts as done only once all of a pack is there, and what has arrived in
// part is lost when the run is cut off. Six of them sharing a slow line had the backup stand
// still for as long as all six took together.
func (r *Repo) sending() *Repo {
	if r.Upload <= 0 {
		return r
	}
	m := *r
	m.Connections = min(r.conns(), int(max(1, r.Upload/fillsConnection)))
	m.Streams = min(r.Streams, int((r.Upload+fillsSession-1)/fillsSession))
	return &m
}

// upload is what one of restic's requests brings along, on its way to a session, and a copy of
// what has come of it so far: should that session die under it, another one gets all of it.
//
// It was read in full first, and then sent. Restic takes a request for stuck, and sends it again,
// that is not answered within five minutes of having been sent in full. Over a slow line, which
// eight packs shared, none was ever answered in time, and no first backup was ever done.
type upload struct {
	size int

	mu   sync.Mutex // held while more of it is awaited, too
	from io.Reader
	got  []byte
	err  error // why no more of it comes
}

func newUpload(from io.Reader, size int64) *upload {
	return &upload{size: int(size), from: from, got: make([]byte, 0, size)}
}

// at copies what comes after the first n bytes into b, and waits where that is still to come.
func (u *upload) at(b []byte, n int) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if n == len(u.got) && u.err == nil {
		switch {
		case n == u.size:
			u.err = io.EOF
		default:
			var more int
			more, u.err = u.from.Read(u.got[n:min(n+len(b), u.size)])
			u.got = u.got[:n+more]
			if u.err == io.EOF && len(u.got) < u.size {
				u.err = io.ErrUnexpectedEOF
			}
		}
	}
	if m := copy(b, u.got[n:]); m > 0 {
		return m, nil
	}
	return 0, u.err
}

// broken reports whether restic's end broke off in the middle of it, which no other session
// helps against.
func (u *upload) broken() bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.err != nil && u.err != io.EOF
}

// all is the whole of it, once it has come.
func (u *upload) all() ([]byte, error) {
	if _, err := io.Copy(io.Discard, u.reader()); err != nil {
		return nil, err
	}
	return u.got, nil
}

// reader reads it from the beginning, however much of it another one has read.
func (u *upload) reader() io.ReadCloser { return io.NopCloser(&uploadReader{of: u}) }

type uploadReader struct {
	of *upload
	n  int // how much of it was read
}

func (r *uploadReader) Read(b []byte) (int, error) {
	n, err := r.of.at(b, r.n)
	r.n += n
	return n, err
}
