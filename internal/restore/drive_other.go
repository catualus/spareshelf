//go:build !windows

package restore

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Off Windows nobody is asked about drives.
var (
	freeAt       = func(string) int64 { return 0 }
	fileSystemOf = func(string) string { return "" }
	topOf        = func(p string) string { return filepath.VolumeName(p) + string(os.PathSeparator) }
	arrived      = func(string) time.Time { return time.Time{} }
)

func closeAgain(p string, mode os.FileMode, _ time.Time) { _ = os.Chmod(p, mode) }
func otherDrive(error) bool                              { return false }

func moveAcross(from, _ string, put func(part string) error) error { return put(from) }

// Spareshelf runs on Windows, where nothing gets between the look and the replacing.
func replace(src, dst string, have fs.FileInfo) error {
	if now, err := os.Lstat(dst); err == nil && (now.Size() != have.Size() || !now.ModTime().Equal(have.ModTime())) {
		return errChanged
	}
	return os.Rename(src, dst)
}

func moveNew(src, dst string) error {
	if exists(dst) {
		return errChanged
	}
	return os.Rename(src, dst)
}
