package coverage

import (
	"io/fs"
	"syscall"
)

// windowsOwn reports whether Windows made this link, which it marks as hidden and as a file
// of the system at once. Nobody does that to one of their own by accident.
func windowsOwn(info fs.FileInfo) bool {
	const both = syscall.FILE_ATTRIBUTE_HIDDEN | syscall.FILE_ATTRIBUTE_SYSTEM
	attributes, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && attributes.FileAttributes&both == both
}
