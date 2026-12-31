package catalog

import (
	"compress/gzip"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/home"
)

// formatVersion changes whenever the stored layout does. An index written in
// an older layout is rebuilt rather than misread.
const formatVersion = 2

// hollow reports an index that has nothing for one of its folders. The first version looked for
// some of them where restic does not have them, see NewLayout, so it is not known of one of its
// indexes whether that folder is empty. All the others of that version are as good as new.
func (s *stored) hollow() bool {
	if s.Flat {
		return len(s.Name) < 2
	}
	return slices.ContainsFunc(s.RootNames, func(name string) bool {
		for i, n := range s.Name {
			if n == name && s.Parent[i] == 0 {
				return false
			}
		}
		return true
	})
}

// stored is what goes to disk: the entries, never the derived tables, which are
// cheaper to recompute on load than to read.
type stored struct {
	Format     int
	SnapshotID string
	Built      time.Time
	Roots      []string
	RootNames  []string
	Flat       bool
	Name       []string
	Parent     []int32
	Size       []int64
	MTime      []int64
	Kind       []Kind
}

// CacheDir is where indexes are kept: machine-local, and never in the roaming
// profile, since an index describes this machine's repository and is rebuilt
// from it at will.
func CacheDir() (string, error) { return home.Local("catalog") }

func fileFor(dir, snapshotID string) string {
	return filepath.Join(dir, snapshotID+".idx.gz")
}

// Save writes the index under its snapshot ID. Written to a temporary name and
// renamed, so a crash part-way through leaves the previous state rather than a
// truncated file that would fail to load.
func Save(dir string, x *Index) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	final := fileFor(dir, x.SnapshotID)
	tmp := final + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	err = gob.NewEncoder(zw).Encode(stored{
		Format: formatVersion, SnapshotID: x.SnapshotID, Built: x.Built,
		Roots: x.Roots, RootNames: x.RootNames, Flat: x.Flat,
		Name: x.Name, Parent: x.Parent, Size: x.Size, MTime: x.MTime, Kind: x.Kind,
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("save index %s: %w", x.SnapshotID, err)
	}
	return os.Rename(tmp, final)
}

// Has reports whether an index for the snapshot is on disk.
func Has(dir, snapshotID string) bool {
	_, err := os.Stat(fileFor(dir, snapshotID))
	return err == nil
}

// Load reads an index back.
func Load(dir, snapshotID string) (*Index, error) {
	f, err := os.Open(fileFor(dir, snapshotID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("index %s is damaged: %w", snapshotID, err)
	}
	var s stored
	if err := gob.NewDecoder(zr).Decode(&s); err != nil {
		return nil, fmt.Errorf("index %s is damaged: %w", snapshotID, err)
	}
	n := len(s.Name)
	if n == 0 || len(s.Parent) != n || len(s.Size) != n || len(s.MTime) != n || len(s.Kind) != n {
		return nil, fmt.Errorf("index %s is inconsistent", snapshotID)
	}
	if s.Format != formatVersion && (s.Format != 1 || s.hollow()) {
		return nil, fmt.Errorf("index %s is in an older format", snapshotID)
	}

	// gob gives every string its own allocation; the builder shared repeated
	// names, and a folder of node_modules repeats little else. Share them
	// again.
	intern := make(map[string]string, n/4)
	for i, name := range s.Name {
		if v, ok := intern[name]; ok {
			s.Name[i] = v
		} else {
			intern[name] = name
		}
	}

	x := &Index{
		SnapshotID: s.SnapshotID, Built: s.Built, Roots: s.Roots, RootNames: s.RootNames, Flat: s.Flat,
		Name: s.Name, Parent: s.Parent, Size: s.Size, MTime: s.MTime, Kind: s.Kind,
	}
	for i := 1; i < n; i++ {
		if p := x.Parent[i]; p < 0 || int(p) >= i {
			return nil, fmt.Errorf("index %s is inconsistent", snapshotID)
		}
	}
	x.derive()
	return x, nil
}

// Discard deletes one stored index, so a damaged one is rebuilt rather than
// failing to load every time it is asked for.
func Discard(dir, snapshotID string) {
	os.Remove(fileFor(dir, snapshotID))
}

// Prune deletes stored indexes for snapshots not in keep, so each new backup
// does not leave its predecessor's index behind for ever.
//
// Temporary files are removed only once they are an hour old: a young one is
// most likely an index being written right now, and deleting it would make
// that save fail for no reason.
func Prune(dir string, keep map[string]bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".idx.gz")
		if !ok {
			if strings.HasSuffix(name, ".tmp") {
				if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
					os.Remove(filepath.Join(dir, name))
				}
			}
			continue
		}
		if !keep[id] {
			os.Remove(filepath.Join(dir, name))
		}
	}
}
