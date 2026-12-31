package restore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// freeAt is how much room there is for what goes into a folder, or 0 where nobody can say. It
// asks about the folder and not about its drive, because another drive can be mounted there. In
// one that Windows compresses there is room for more than it says. A test has it say something
// else.
var freeAt = func(dir string) int64 {
	info, err := os.Stat(dir)
	for errors.Is(err, fs.ErrNotExist) && filepath.Dir(dir) != dir { // restic makes it
		dir = filepath.Dir(dir)
		info, err = os.Stat(dir)
	}
	if err != nil {
		return 0
	}
	if a, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && a.FileAttributes&windows.FILE_ATTRIBUTE_COMPRESSED != 0 {
		return 0
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var mine, all, free uint64
	if windows.GetDiskFreeSpaceEx(name, &mine, &all, &free) != nil {
		return 0
	}
	return int64(mine)
}

// topOf is the folder at the top of the drive that p is on or will be on. That is where to put
// what is then moved to p: Windows moves within a drive, and between two of them it copies. The
// letter that p begins with does not say which one it is, because another drive can be mounted
// in a folder, and a link can lead to one. A test has it say something else.
var topOf = func(p string) string {
	dir := restic.FinalPath(nearest(p))
	if name, err := windows.UTF16PtrFromString(dir); err == nil && !restic.OnNetwork(dir) {
		buf := make([]uint16, len(dir)+windows.MAX_PATH)
		if windows.GetVolumePathName(name, &buf[0], uint32(len(buf))) == nil {
			return windows.UTF16ToString(buf)
		}
	}
	return filepath.VolumeName(dir) + `\`
}

// fileSystemOf is what the drive that dir is on was formatted as, such as "FAT32". A test has it
// say something else.
var fileSystemOf = func(dir string) string {
	root, err := windows.UTF16PtrFromString(topOf(dir))
	if err != nil {
		return ""
	}
	var name [windows.MAX_PATH + 1]uint16
	if windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &name[0], uint32(len(name))) != nil {
		return ""
	}
	return windows.UTF16ToString(name[:])
}

// keepsPermissions reports whether the drive that dir is on has any. A folder there can be without
// a list of them all the same, which is up to whoever made it. A test has it say something else.
var keepsPermissions = func(dir string) bool {
	const persistentACLs = 0x8
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return true
	}
	buf := make([]uint16, len(dir)+windows.MAX_PATH)
	if windows.GetVolumePathName(name, &buf[0], uint32(len(buf))) != nil {
		return true
	}
	var flags uint32
	if windows.GetVolumeInformation(&buf[0], nil, 0, nil, nil, &flags, nil, 0) != nil {
		return true
	}
	return flags&persistentACLs != 0
}

// arrived is when the file at p was last changed in any way, be it only that somebody put it
// there: a copy has the date of what it was copied from. It is zero where nobody can say. A test
// has it say something else.
var arrived = func(p string) time.Time {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return time.Time{}
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return time.Time{}
	}
	defer windows.CloseHandle(h)
	var info basicInfo
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))) != nil {
		return time.Time{}
	}
	at := info.changed
	if at == (windows.Filetime{}) { // some file systems keep none
		at = info.created
	}
	if at == (windows.Filetime{}) {
		return time.Time{}
	}
	return time.Unix(0, at.Nanoseconds())
}

// basicInfo is Windows' FILE_BASIC_INFO. As something to set, a zero is left as it is.
//
// Windows refuses one that is not on a boundary of eight bytes, and Go puts it on one of four
// unless there is something in it that takes eight.
type basicInfo struct {
	_                               [0]uint64
	created, read, written, changed windows.Filetime
	attributes                      uint32
	_                               uint32
}

// closeAgain makes a file read-only again that was so until Spareshelf wanted to replace it, and
// has it count as changed when it was: another try would take that for somebody's work.
func closeAgain(p string, mode os.FileMode, changed time.Time) {
	_ = os.Chmod(p, mode)
	setTimes(p, basicInfo{changed: filetime(changed)})
}

func filetime(at time.Time) windows.Filetime {
	if at.IsZero() {
		return windows.Filetime{}
	}
	return windows.NsecToFiletime(at.UnixNano())
}

// setTimes gives a file those that are not zero. Windows has it count as changed also when it
// only gets another name.
func setTimes(p string, info basicInfo) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil || info == (basicInfo{}) {
		return
	}
	h, err := windows.CreateFile(name, windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.SetFileInformationByHandle(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
}

// carry moves a file, and copies it if that is to another drive. A test does so on one.
var carry = func(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_COPY_ALLOWED|windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// moveAcross moves a file to another drive, which is to copy it. What is at to is not there by
// its name before all of it is, and before it is closed to those that it was closed to: Windows
// gives a copy what the folder has that it goes into. put gives the copy its name, and where it
// can't, what came is back at from, for another try.
func moveAcross(from, to string, put func(part string) error) error {
	part := to + ".spareshelf-part"
	var own *windows.ACL
	alone := false
	if !restic.OnNetwork(to) && keepsPermissions(filepath.Dir(to)) {
		own, alone = ownOf(from)
	}
	if err := carry(from, part); err != nil {
		_ = os.Remove(part)
		return err
	}
	var err error
	if own != nil {
		err = give(part, own, alone)
	}
	if err == nil {
		if err = put(part); err == nil {
			return nil
		}
	}
	// It is copied once more on the way back, and has the permissions of the folder there.
	if berr := carry(part, from); berr != nil {
		if !exists(part) { // put has said where it is
			return err
		}
		return fmt.Errorf("%v, and what came of it is now %s: %v", err, part, berr)
	}
	if own != nil {
		if berr := give(from, own, alone); berr != nil {
			return fmt.Errorf("%v, and its permissions: %v", err, berr)
		}
	}
	return err
}

// otherDrive reports whether something could not be moved because it goes to another drive.
func otherDrive(err error) bool { return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE) }
