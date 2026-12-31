package restic

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// GetFinalPathNameByHandle's flags: the normalised name, with a drive letter.
const (
	fileNameNormalized = 0x0
	volumeNameDOS      = 0x0
)

// finalPath asks Windows what an existing file or folder is really called:
// every 8.3 short name expanded, a subst letter and a junction or symbolic
// link along the way followed to what they point at, and each name in its
// true case.
func finalPath(p string) (string, bool) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	// No access asked for, only the handle: enough for the query, and it
	// neither reads a key nor stands in the way of anyone else's use of it.
	// Backup semantics are what lets a folder be opened at all.
	h, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)),
			fileNameNormalized|volumeNameDOS)
		if err != nil {
			return "", false
		}
		if int(n) < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]uint16, n+1)
	}
	s := windows.UTF16ToString(buf)
	switch {
	case strings.HasPrefix(s, `\\?\UNC\`):
		s = `\\` + s[len(`\\?\UNC\`):]
	case strings.HasPrefix(s, `\\?\`):
		s = s[len(`\\?\`):]
	}
	return filepath.Clean(s), true
}

// OnNetwork reports whether p is on a network share: a UNC path, or a drive
// letter mapped to one. Asking Windows about a file there waits on the share,
// for as long as Windows takes to give up when it is offline.
func OnNetwork(p string) bool {
	if strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`) {
		return true
	}
	vol := filepath.VolumeName(filepath.Clean(p))
	if len(vol) != 2 || vol[1] != ':' {
		return false
	}
	root, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return false
	}
	return windows.GetDriveType(root) == windows.DRIVE_REMOTE
}
