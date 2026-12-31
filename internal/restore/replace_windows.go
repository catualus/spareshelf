package restore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// replace puts the file src where have is, at dst, unless that is not as it was any more.
//
// It was looked at and then replaced, and what a program saved between the two was gone. So the
// file is opened first in a way that nobody else can write to it, or put another in its place.
// Then it is looked at, and moved aside for the new one. Whatever is at dst by then is somebody
// else's, and stays.
func replace(src, dst string, have fs.FileInfo) error {
	put, err := grab(src, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return replaceUnheld(src, dst, have)
	}
	if err != nil {
		return err
	}
	defer put.close()
	meanwhile("before it is held", dst)
	old, err := grab(dst, windows.FILE_SHARE_READ)
	if errors.Is(err, fs.ErrNotExist) {
		return put.moveTo(dst)
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return replaceUnheld(src, dst, have)
	}
	if err != nil {
		return err
	}
	defer old.close()
	if old.size != have.Size() || old.written != written(have) {
		return errChanged
	}
	meanwhile("while it is held", dst)
	if put.folder || old.folder { // a link to one, and Windows says why that can't be
		old.close()
		return replaceUnheld(src, dst, have)
	}

	since, aside := arrived(dst), dst+oldSuffix
	for n := 2; ; n++ {
		if err = old.moveTo(aside); !errors.Is(err, errChanged) || n > 9 {
			break
		}
		aside = fmt.Sprintf("%s%s-%d", dst, oldSuffix, n) // from when it was cut off
	}
	switch {
	case transientRenameError(err):
		return err
	case err != nil:
		// It can't have that name there, being too long for instance.
		old.close()
		return replaceUnheld(src, dst, have)
	}
	closed := have.Mode().Perm()&0o200 == 0
	if closed {
		// A read-only file refuses to be deleted. Being asked to replace it is permission
		// enough to clear the flag.
		_ = os.Chmod(aside, have.Mode().Perm()|0o200)
	}
	meanwhile("once it is aside", dst)
	err = put.moveTo(dst)
	if err == nil {
		// Windows gives a file that takes a name which was free for a moment only the date on
		// which the one before had been made.
		setTimes(dst, basicInfo{created: put.created})
		if err = old.delete(); err == nil {
			return nil
		}
		// Such as a program that is running, which can be moved and not deleted.
		if berr := put.moveTo(src); berr != nil {
			return fmt.Errorf("what was there before is now %s: %v, %v", aside, err, berr)
		}
	}
	switch berr := old.moveTo(dst); {
	case errors.Is(berr, errChanged):
		// There is a newer one at dst, and this was to be replaced.
		if old.delete() != nil {
			return leftAside(aside)
		}
		return errChanged
	case berr != nil:
		return fmt.Errorf("what was there before is now %s: %v, %v", aside, err, berr)
	}
	if closed {
		_ = os.Chmod(dst, have.Mode().Perm())
	}
	setTimes(dst, basicInfo{created: old.created, changed: filetime(since)})
	return err
}

// replaceUnheld is replace for what can't be held, and is only looked at right before. That is
// where the folder lets somebody delete a file which itself doesn't let them do anything.
func replaceUnheld(src, dst string, have fs.FileInfo) error {
	if now, err := os.Lstat(dst); err == nil && (now.Size() != have.Size() || written(now) != written(have)) {
		return errChanged
	}
	if have.Mode().Perm()&0o200 != 0 {
		return os.Rename(src, dst)
	}
	since := arrived(dst)
	_ = os.Chmod(dst, have.Mode().Perm()|0o200)
	err := os.Rename(src, dst)
	if err != nil {
		closeAgain(dst, have.Mode().Perm(), since)
	}
	return err
}

// written is when a file was last written to, as Windows has it: as a number of nanoseconds, a
// date in 1601 or 2300 is another one.
func written(info fs.FileInfo) windows.Filetime {
	if d, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return windows.Filetime(d.LastWriteTime)
	}
	return windows.NsecToFiletime(info.ModTime().UnixNano())
}

// moveNew moves src to dst, where nothing is. If something is by then, that stays.
func moveNew(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	meanwhile("where nothing is", dst)
	if err = windows.MoveFileEx(from, to, 0); taken(err) {
		return errChanged
	}
	return err
}

func taken(err error) bool {
	return errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS)
}

// grabbed is a file that is open to be moved or deleted.
type grabbed struct {
	h                windows.Handle
	size             int64
	written, created windows.Filetime
	folder           bool
}

// grab opens the file at p, or the link, for as long as others do no more with it than share says.
func grab(p string, share uint32) (*grabbed, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.DELETE|windows.FILE_READ_ATTRIBUTES, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, &fs.PathError{Op: "look at", Path: p, Err: err}
	}
	return &grabbed{h: h, size: int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow), written: info.LastWriteTime,
		created: info.CreationTime, folder: info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0}, nil
}

func (g *grabbed) close() {
	if g.h != 0 {
		_ = windows.CloseHandle(g.h)
		g.h = 0
	}
}

// moveTo gives it another name, and ends with errChanged where something has that one.
func (g *grabbed) moveTo(p string) error {
	name, err := windows.UTF16FromString(p)
	if err != nil {
		return err
	}
	// FILE_RENAME_INFO, which has the name right after it.
	type renameInfo struct {
		replace uint32
		root    windows.Handle
		length  uint32
		name    [1]uint16
	}
	at := unsafe.Offsetof(renameInfo{}.name)
	buf := make([]uint64, (int(at)+2*len(name)+7)/8)
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.length = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice((*uint16)(unsafe.Add(unsafe.Pointer(&buf[0]), at)), len(name)), name)
	err = windows.SetFileInformationByHandle(g.h, windows.FileRenameInfo, (*byte)(unsafe.Pointer(&buf[0])), uint32(int(at)+2*len(name)))
	if taken(err) {
		return errChanged
	}
	if err != nil {
		return &fs.PathError{Op: "move to", Path: p, Err: err}
	}
	return nil
}

// delete has it gone as soon as nobody has it open.
func (g *grabbed) delete() error {
	yes := byte(1)
	err := windows.SetFileInformationByHandle(g.h, windows.FileDispositionInfo, &yes, 1)
	if err == nil {
		g.close()
	}
	return err
}
