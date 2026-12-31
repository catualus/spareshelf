package restore

import (
	"errors"
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/windows"
)

type folderLock = windows.Handle

const noLock = windows.InvalidHandle

// lockFolder has dir be this restore's for as long as a file in it is open. Windows closes that
// when the program ends, whatever it ended by, and a server does once the PC is gone. The ID of
// a program says less: after a restart of the PC another one has it.
//
// held is that some other restore has it. Without made, the file has to be there already.
func lockFolder(dir string, made bool) (l folderLock, held bool, err error) {
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, lockName))
	if err != nil {
		return noLock, false, err
	}
	how := uint32(windows.OPEN_EXISTING)
	if made {
		how = windows.OPEN_ALWAYS
	}
	// Others may read it, as a virus scanner does, but not open it the way that this does.
	l, err = windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil,
		how, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return noLock, errors.Is(err, windows.ERROR_SHARING_VIOLATION), err
	}
	return l, false, nil
}

func (u *using) release(l folderLock) {
	if l != noLock {
		_ = windows.CloseHandle(l)
	}
}

// lockedBy says of a folder with a note whether a restore has it right now, and known whether
// that can be told: some servers know no such thing.
func lockedBy(dir string) (held, known bool) {
	l, held, err := lockFolder(dir, false)
	inUse.release(l)
	return held, held || err == nil || missing(err)
}

// missing reports whether err says that there is no such file. To Go it is that as well when a
// server does not answer.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) && !errors.Is(err, windows.ERROR_BAD_NETPATH)
}
