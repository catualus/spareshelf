package restore

import (
	"errors"

	"golang.org/x/sys/windows"
)

// transientRenameError is a rename refused because something has a file in
// the tree open right now: antivirus, the search indexer, a thumbnail cache.
func transientRenameError(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

// whyNot is why the file at p could not be replaced, which ended with err. Windows says that
// access is denied also where a program has it open, and closing that is all there is to do.
func whyNot(p string, err error) error {
	name, nerr := windows.UTF16PtrFromString(p)
	if nerr != nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	h, oerr := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if oerr == nil {
		_ = windows.CloseHandle(h)
	} else if errors.Is(oerr, windows.ERROR_SHARING_VIOLATION) {
		return oerr
	}
	return err
}
