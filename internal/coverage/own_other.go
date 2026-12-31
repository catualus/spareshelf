//go:build !windows

package coverage

import "io/fs"

func windowsOwn(fs.FileInfo) bool { return false }
