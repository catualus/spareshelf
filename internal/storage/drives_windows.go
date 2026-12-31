package storage

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/vault"
)

// These ask Windows about drives by letter ("E:"). They are replaceable so
// that a test can move a drive from one letter to another.
var (
	driveThere   = hasDrive
	driveLetters = lettersInUse
	volumeAt     = readVolume
	onNetwork    = networkDrive
)

func hasDrive(letter string) bool {
	switch driveKind(letter) {
	case windows.DRIVE_NO_ROOT_DIR, windows.DRIVE_UNKNOWN:
		return false
	}
	return true
}

// networkDrive reports a letter that stands for a folder on another computer.
func networkDrive(letter string) bool { return driveKind(letter) == windows.DRIVE_REMOTE }

// SharedAs is the folder on another computer that a drive letter stands for, `\\nas\films`,
// and "" for one that stands for none. It is read from this PC's own list of its drives. So
// there is an answer at once, also while that computer is off, and nobody else is asked.
func SharedAs(letter string) string {
	p, err := windows.UTF16PtrFromString(letter)
	if err != nil {
		return ""
	}
	to := make([]uint16, windows.MAX_LONG_PATH)
	if _, err := windows.QueryDosDevice(p, &to[0], uint32(len(to))); err != nil {
		return ""
	}
	return shareIn(windows.UTF16ToString(to))
}

// shareIn is the share in what Windows has a letter stand for:
// `\Device\LanmanRedirector\;Z:00000000000a3d2e\nas\films`, with `Mup\;` before the
// redirector on some and without the last semicolon where the share is found through DFS, or
// `\??\UNC\nas\films` for a letter that subst made. The number is of whoever is signed in.
func shareIn(device string) string {
	if share, ok := strings.CutPrefix(device, `\??\UNC\`); ok {
		return `\\` + share
	}
	parts := strings.Split(device, `\`)
	for i := len(parts) - 1; i >= 0; i-- {
		if mark := strings.TrimPrefix(parts[i], ";"); len(mark) > 2 && mark[1] == ':' && len(parts) > i+2 {
			return `\\` + strings.Join(parts[i+1:], `\`)
		}
	}
	return ""
}

func driveKind(letter string) uint32 {
	p, err := windows.UTF16PtrFromString(letter + `\`)
	if err != nil {
		return windows.DRIVE_UNKNOWN
	}
	return windows.GetDriveType(p)
}

// lettersInUse is every drive that could hold a disk someone carries around.
// Those of the network are left out: they have no disk to recognise, and one
// whose computer is off takes many seconds to say so.
func lettersInUse() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var out []string
	for i := range 26 {
		letter := string(rune('A'+i)) + ":"
		if mask&(1<<uint(i)) != 0 && !networkDrive(letter) {
			out = append(out, letter)
		}
	}
	return out
}

// readVolume is the label and the serial number of the volume at a letter, both
// empty when there is none to read: no drive, a card reader without a card, a
// disk still locked.
func readVolume(letter string) (label, serial string) {
	label, serial, err := vault.VolumeOf(letter + `\`)
	if err != nil {
		return "", ""
	}
	return label, serial
}

// Space is the free and the whole space of the disk or the shared folder that
// path is on, or zeroes when Windows does not say. A wrong figure is worse than
// none where people decide by it.
func Space(path string) (free, total int64) {
	vol := filepath.VolumeName(path)
	if vol == "" {
		return 0, 0
	}
	p, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return 0, 0
	}
	var mine, all, unused uint64
	if windows.GetDiskFreeSpaceEx(p, &mine, &all, &unused) != nil {
		return 0, 0
	}
	return int64(mine), int64(all)
}

// notThere reports whether an error says that a computer has no such folder, or does not share
// it any more. fs.ErrNotExist is also what a computer is that gives no answer.
func notThere(err error) bool {
	var no syscall.Errno
	return errors.As(err, &no) && slices.Contains(
		[]syscall.Errno{windows.ERROR_BAD_NET_NAME, windows.ERROR_FILE_NOT_FOUND, windows.ERROR_PATH_NOT_FOUND}, no)
}

// shareTrouble is what to do about a shared folder that Windows cannot open.
func shareTrouble(share string, err error) string {
	server, name, _ := strings.Cut(strings.TrimPrefix(share, `\\`), `\`)
	var no syscall.Errno
	if errors.As(err, &no) {
		switch no {
		case windows.ERROR_BAD_NETPATH, windows.ERROR_NETWORK_UNREACHABLE, windows.ERROR_HOST_UNREACHABLE,
			windows.ERROR_SEM_TIMEOUT, windows.ERROR_REM_NOT_LIST:
			return fmt.Sprintf("%s gave no answer. Check that it is on and in the same network, and that its "+
				"name is right.", server)
		case windows.ERROR_BAD_NET_NAME, windows.ERROR_FILE_NOT_FOUND, windows.ERROR_PATH_NOT_FOUND:
			return fmt.Sprintf(`%s shares no folder called %s. Open \\%s in File Explorer to see what it does share.`,
				server, name, server)
		case windows.ERROR_ACCESS_DENIED, windows.ERROR_LOGON_FAILURE, windows.ERROR_INVALID_PASSWORD,
			windows.ERROR_SESSION_CREDENTIAL_CONFLICT, windows.ERROR_ACCOUNT_RESTRICTION,
			windows.ERROR_NO_SUCH_LOGON_SESSION, windows.ERROR_LOGON_TYPE_NOT_GRANTED:
			return fmt.Sprintf("Windows is not signed in to %s. Open %s in File Explorer, sign in there, and tick "+
				"“Remember my credentials”: nobody is there to type the password when a backup runs.", server, share)
		}
	}
	return fmt.Sprintf("%s could not be opened: %s.", share, plainly(err))
}
