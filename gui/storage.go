package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/catualus/spareshelf/internal/home"
	"github.com/catualus/spareshelf/internal/report"
)

// The storage figures the dashboard read last, kept between runs.
//
// Reading them can take a minute and more: restic walks every snapshot to size
// a repository, and there can be hundreds. Until that read lands, the
// dashboard opens on these, marked as remembered, rather than on a skeleton.
// And a repository that does not answer keeps its last size rather than
// reading as 0 B, which looked like backups gone.
var storageMemory struct {
	mu     sync.Mutex
	loaded bool
	last   report.Storage
}

// storagePath is machine-local: the figures describe what this machine last
// saw in its storage.
func storagePath() (string, error) { return home.Local("storage.json") }

// lastStorage is the remembered figures, read from disk on first use.
func lastStorage() *report.Storage {
	storageMemory.mu.Lock()
	defer storageMemory.mu.Unlock()
	if !storageMemory.loaded {
		storageMemory.loaded = true
		if p, err := storagePath(); err == nil {
			if data, err := os.ReadFile(p); err == nil {
				_ = json.Unmarshal(data, &storageMemory.last)
			}
		}
	}
	s := storageMemory.last
	s.Repos = append([]report.RepoUsage(nil), s.Repos...)
	return &s
}

// rememberStorage keeps what d measured fresh. A repository or host that did
// not answer keeps its previous figure, so one bad read does not erase the
// last good one.
func rememberStorage(d report.Dashboard) {
	last := lastStorage()
	changed := false
	if d.Host.Available && !d.Host.Remembered {
		last.Host, changed = d.Host, true
	}
	for _, u := range d.Repos {
		if !u.Reachable {
			continue
		}
		u.Error, changed = "", true
		found := false
		for i := range last.Repos {
			if last.Repos[i].Name == u.Name {
				last.Repos[i], found = u, true
			}
		}
		if !found {
			last.Repos = append(last.Repos, u)
		}
	}
	if !changed {
		return
	}

	storageMemory.mu.Lock()
	storageMemory.last = *last
	storageMemory.mu.Unlock()

	if p, err := storagePath(); err == nil {
		writeFigures(p, last)
	}
}

// writeFigures keeps what was read from storage for the next start, where it can.
func writeFigures(path string, figures any) {
	data, err := json.MarshalIndent(figures, "", "  ")
	if err != nil {
		return
	}
	// Written aside and renamed, so a crash mid-write leaves the previous
	// figures rather than half a file.
	tmp := path + ".tmp"
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil && writeSynced(tmp, data) == nil {
		if os.Rename(tmp, path) != nil {
			_ = os.Remove(tmp)
		}
	}
}

// writeSynced is os.WriteFile for what has to be there after the PC lost its power, too.
func writeSynced(path string, data []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Sync(), f.Close())
}
