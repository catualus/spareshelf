//go:build !windows

package online

import "io/fs"

// Only reports whether a file is only online, which only Windows has a mark for.
func Only(fs.FileInfo) bool { return false }
