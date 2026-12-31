package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
)

// Any number of kicks while a step runs is one more step, and kicking never
// waits: a settings save must not hang on the scheduler.
func TestKicksCoalesceWithoutBlocking(t *testing.T) {
	s := &scheduler{kicks: make(chan struct{}, 1)}
	for i := 0; i < 5; i++ {
		s.kick()
	}
	if n := len(s.kicks); n != 1 {
		t.Fatalf("%d kicks waiting, want 1", n)
	}
}

// A walk stopped by its context says the figures are partial, rather than
// passing off a fraction of the folder as all of it.
func TestAnalyseDiskWalkStopsAndSaysSo(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "f.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := config.Source{Paths: []string{dir}}
	putFile(t, dir, `.filesync-restore-desk-1-1\C\b.txt`, 5) // which a restore has fetched for now

	_, files, _, partial := diskCounts(context.Background(), src)
	if files != 1 || partial {
		t.Fatalf("full walk: %d files, partial %v; want 1, false", files, partial)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, files, _, partial = diskCounts(ctx, src)
	if !partial || files != 0 {
		t.Fatalf("cancelled walk: %d files, partial %v; want 0, true", files, partial)
	}
}
