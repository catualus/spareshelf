package archive

import (
	"encoding/binary"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// lookAt asks Windows what it knows of a file. That takes no right to read the file, so it
// works for one that another program has open for itself alone.
func lookAt(path string) (l look) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return l
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return l
	}
	defer windows.CloseHandle(h)

	var standard struct {
		allocated, end int64
		names          uint32
		going, folder  bool
	}
	if windows.GetFileInformationByHandleEx(h, windows.FileStandardInfo, (*byte)(unsafe.Pointer(&standard)),
		uint32(unsafe.Sizeof(standard))) == nil {
		l.names = standard.names
	}
	if l.names > 1 {
		var id fileID
		if windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, (*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id))) == nil {
			l.id = id
		}
	}

	// The number comes first, since it is what tells a drive that keeps such things from
	// one that does not. FAT has none, nor has a NAS as a rule, and a time that one of those
	// makes up may be another one whenever it is asked for.
	const readFileUsnData = 0x000900eb // FSCTL_READ_FILE_USN_DATA
	// Windows refuses to read the question anywhere but on a boundary of four bytes, and to write
	// the answer anywhere but on one of eight. As two numbers of two bytes the question was on one
	// by luck, and without an answer a file that is used meanwhile passes for one that is not.
	versions := uint32(2 | 3<<16) // of the answer that are understood here, from and to
	var room [128]uint64
	answer := (*[1024]byte)(unsafe.Pointer(&room))
	var n uint32
	if err := windows.DeviceIoControl(h, readFileUsnData, (*byte)(unsafe.Pointer(&versions)), uint32(unsafe.Sizeof(versions)),
		&answer[0], uint32(len(answer)), &n, nil); err != nil {
		return l
	}
	at := 24 // after two file IDs of eight bytes each
	if binary.LittleEndian.Uint16(answer[4:]) == 3 {
		at = 40 // they are twice as long there
	}
	var times struct {
		created, read, written, changed int64
		attributes                      uint32
	}
	if err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&times)),
		uint32(unsafe.Sizeof(times))); err != nil {
		return l
	}
	l.mark = mark{number: int64(binary.LittleEndian.Uint64(answer[at:])), changed: times.changed, online: times.attributes&elsewhere != 0}
	return l
}

// elsewhere is what Windows says of a file whose contents are not on this PC. OneDrive's have
// the last of the three.
const elsewhere = windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS

// isOpen reports whether a file could not be deleted because some program has it open.
func isOpen(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }
