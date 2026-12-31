package main

import (
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/report"
)

func resetStorageMemory(t *testing.T) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	storageMemory.mu.Lock()
	storageMemory.loaded, storageMemory.last = false, report.Storage{}
	storageMemory.mu.Unlock()
}

func TestRememberStorageKeepsLastGoodFigure(t *testing.T) {
	resetStorageMemory(t)
	at := time.Now().Add(-time.Hour).Round(time.Second)
	rememberStorage(report.Dashboard{
		Host:  report.HostUsage{Host: "box", Available: true, UsedBytes: 9, MeasuredAt: at},
		Repos: []report.RepoUsage{{Name: "personal", Bytes: 100, Reachable: true, MeasuredAt: at}},
	})
	// A read that timed out: no host figure, and the repository did not answer.
	rememberStorage(report.Dashboard{
		Repos: []report.RepoUsage{{Name: "personal", Error: "context deadline exceeded"}},
	})

	// Drop the in-memory copy, so this reads what was written to disk.
	storageMemory.mu.Lock()
	storageMemory.loaded = false
	storageMemory.mu.Unlock()
	got := lastStorage()

	if len(got.Repos) != 1 || got.Repos[0].Bytes != 100 || !got.Repos[0].MeasuredAt.Equal(at) {
		t.Errorf("repos = %+v, want personal's 100 bytes from %v", got.Repos, at)
	}
	if got.Repos[0].Error != "" {
		t.Errorf("remembered an error: %q", got.Repos[0].Error)
	}
	if !got.Host.Available || got.Host.UsedBytes != 9 {
		t.Errorf("host = %+v, want the earlier figure", got.Host)
	}
}

func TestRememberStorageIgnoresRememberedHost(t *testing.T) {
	resetStorageMemory(t)
	old := time.Now().Add(-2 * time.Hour).Round(time.Second)
	rememberStorage(report.Dashboard{Host: report.HostUsage{Host: "box", Available: true, MeasuredAt: old}})
	// A remembered figure served back must not be stored as a new reading.
	rememberStorage(report.Dashboard{Host: report.HostUsage{Host: "box", Available: true, Remembered: true, MeasuredAt: time.Now()}})
	if got := lastStorage().Host.MeasuredAt; !got.Equal(old) {
		t.Errorf("measured at %v, want %v", got, old)
	}
}
