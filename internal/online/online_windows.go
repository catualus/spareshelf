package online

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/windows"
)

// Only reports whether a file is only online, by what a listing of its folder has about it. To
// ask fetches nothing.
//
// Windows has other marks for a file that is not here, for tape archives and the like. This is
// the one that restic goes by when it leaves such files out (--exclude-cloud-files), and
// the two have to agree on what is in a backup.
func Only(info fs.FileInfo) bool {
	if info == nil || info.IsDir() {
		return false
	}
	has, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && has.FileAttributes&windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS != 0
}
