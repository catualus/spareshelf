package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/catualus/spareshelf/internal/home"
)

// setupLog sends the log to a file.
//
// Built with -H windowsgui there is no console, so without this every
// log.Printf in this program goes nowhere, and an autostart that fails leaves
// no evidence from inside the process. The first line written is who started,
// how and from where, which is the question every startup problem begins with.
//
// Rotated by size rather than by date, so there are never more than two files
// and neither grows past maxLogSize by much. Not only at startup: the
// application runs in the tray for days on end, and a message repeated every
// minute grows a file quickly.
func setupLog() (string, error) {
	logTo(io.Discard) // for when there can't be a file
	path, err := home.Log()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := openRotating(path, maxLogSize)
	if err != nil {
		return "", err
	}
	logTo(f)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	exe, _ := os.Executable()
	log.Printf("---- Spareshelf %s starting: pid %d, args %q, exe %s",
		buildVersion, os.Getpid(), strings.Join(os.Args[1:], " "), exe)
	return path, nil
}

// logTo sends the log to file, to stderr and past lastWords.
//
// Best effort, both: a MultiWriter stops at the first writer that fails. In a
// GUI build stderr is not a valid handle, and on a full drive the file can't be
// written, which is when lastWords is needed.
func logTo(file io.Writer) {
	log.SetOutput(io.MultiWriter(bestEffort{file}, bestEffort{os.Stderr}, lastWords{}))
}

// bestEffort writes to w and ignores failure, so that it cannot keep the line
// from the writers after it.
type bestEffort struct{ w io.Writer }

func (b bestEffort) Write(p []byte) (int, error) {
	_, _ = b.w.Write(p)
	return len(p), nil
}

// maxLogSize is the size at which the log is moved aside to spareshelf.log.1.
const maxLogSize = 2 << 20

// rotatingLog is the log file, moved aside to <path>.1 — replacing the one
// there — whenever the next write would take it past max.
//
// Windows will not rename a file that is open, so the file is closed, renamed
// and opened afresh. If the rename still fails, because another instance has
// the file open for a moment — a second launch logs who started it before
// handing over to this one — writing carries on in the same file and the
// rename is tried again once it has grown by another max, rather than on every
// line.
type rotatingLog struct {
	mu    sync.Mutex
	path  string
	max   int64
	f     *os.File
	size  int64
	limit int64
}

func openRotating(path string, max int64) (*rotatingLog, error) {
	r := &rotatingLog{path: path, max: max, limit: max}
	if fi, err := os.Stat(path); err == nil && fi.Size() > max {
		_ = os.Rename(path, path+".1")
	}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingLog) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	r.f, r.size = f, 0
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}
	if r.limit < r.size {
		r.limit = r.size + r.max
	}
	return nil
}

func (r *rotatingLog) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil && r.size > 0 && r.size+int64(len(p)) > r.limit {
		r.rotate()
	}
	if r.f == nil {
		// A reopen that failed last time; the line is worth another try.
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate moves the file aside and starts a new one. On failure the file is
// reopened as it was, and limit put a further max away.
func (r *rotatingLog) rotate() {
	_ = r.f.Close()
	r.f = nil
	renamed := os.Rename(r.path, r.path+".1") == nil
	if renamed {
		r.limit = r.max
	}
	if err := r.open(); err != nil {
		return
	}
	if !renamed {
		r.limit = r.size + r.max
	}
}
