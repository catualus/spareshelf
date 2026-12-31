package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The log is rotated while the application runs, not only when it starts:
// it stays near its limit however long the process lives, with one older file
// beside it. While another process holds it open and it cannot be renamed,
// lines still arrive, and the rename is tried again later.
func TestTheLogRotatesWhileRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spareshelf.log")
	const max = 1000
	w, err := openRotating(path, max)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 99) + "\n")
	size := func(p string) int64 {
		fi, err := os.Stat(p)
		if err != nil {
			return -1
		}
		return fi.Size()
	}
	for i := 0; i < 100; i++ {
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
		if s := size(path); s > max {
			t.Fatalf("after %d lines the log is %d bytes", i+1, s)
		}
	}
	if s := size(path + ".1"); s <= 0 || s > max {
		t.Errorf("the older log is %d bytes", s)
	}

	// Another process has it open: Windows refuses the rename.
	other, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before := size(path)
	for i := 0; i < 20; i++ {
		if _, err := w.Write(line); err != nil {
			t.Fatalf("a line was lost while the log could not be renamed: %v", err)
		}
	}
	if got := size(path); got != before+20*int64(len(line)) {
		t.Errorf("the log grew from %d to %d bytes, want every line", before, got)
	}
	other.Close()
	for i := 0; i < 20; i++ {
		_, _ = w.Write(line)
	}
	if s := size(path); s > max {
		t.Errorf("once released, the log was not rotated: %d bytes", s)
	}
	w.mu.Lock()
	w.f.Close()
	w.mu.Unlock()
}
