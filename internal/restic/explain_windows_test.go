package restic

import (
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// A NAS or a drive that goes away in the middle of a check says so in Windows' words, and
// there are a great many. None of them is about what is stored.
func TestStorageThatGoesAwayInWindowsWords(t *testing.T) {
	for _, gone := range []windows.Errno{
		windows.ERROR_REM_NOT_LIST, windows.ERROR_BAD_NETPATH, windows.ERROR_NETWORK_BUSY, windows.ERROR_DEV_NOT_EXIST,
		windows.ERROR_UNEXP_NET_ERR, windows.ERROR_NETNAME_DELETED, windows.ERROR_BAD_NET_NAME, windows.ERROR_REQ_NOT_ACCEP,
		windows.ERROR_SEM_TIMEOUT, windows.ERROR_NO_NETWORK, windows.ERROR_CONNECTION_REFUSED, windows.ERROR_NETWORK_UNREACHABLE,
		windows.ERROR_HOST_UNREACHABLE, windows.ERROR_PROTOCOL_UNREACHABLE, windows.ERROR_CONNECTION_ABORTED, windows.WSAECONNABORTED,
		windows.WSAECONNRESET, windows.WSAETIMEDOUT, windows.WSAECONNREFUSED,
		// A folder of OneDrive's, or of another service like it.
		windows.ERROR_CLOUD_FILE_PROVIDER_NOT_RUNNING, windows.ERROR_CLOUD_FILE_PROVIDER_TERMINATED,
		windows.ERROR_CLOUD_FILE_NETWORK_UNAVAILABLE, windows.ERROR_CLOUD_FILE_AUTHENTICATION_FAILED,
		windows.ERROR_CLOUD_FILE_INSUFFICIENT_RESOURCES, windows.ERROR_CLOUD_FILE_VALIDATION_FAILED,
		windows.ERROR_CLOUD_FILE_UNSUCCESSFUL, windows.ERROR_CLOUD_FILE_REQUEST_ABORTED,
		windows.ERROR_CLOUD_FILE_REQUEST_CANCELED, windows.ERROR_CLOUD_FILE_REQUEST_TIMEOUT,
		windows.ERROR_CLOUD_FILE_ACCESS_DENIED,
	} {
		if msg := unread(gone); Damaged(msg) {
			t.Errorf("%d counts as damage: %s", gone, msg)
		}
	}
	// With these it is a drive, and what it says could also be its last words.
	for _, gone := range []windows.Errno{windows.ERROR_NOT_READY, windows.ERROR_DEVICE_NOT_CONNECTED, windows.ERROR_NO_SUCH_DEVICE} {
		if !away(gone.Error()) {
			t.Errorf("%d is a drive that is still there: %s", gone, gone)
		}
	}
	for _, broken := range []windows.Errno{windows.ERROR_CRC, windows.ERROR_IO_DEVICE, windows.ERROR_FILE_CORRUPT, windows.ERROR_DISK_CORRUPT} {
		if msg := unread(broken); !Damaged(msg) || away(broken.Error()) {
			t.Errorf("%d is a drive that is breaking: %s", broken, msg)
		}
	}
}

// What a failure is comes from what Windows calls it in English. Where it speaks another
// language, that is put in the place of its words first.
func TestWindowsInAnotherLanguage(t *testing.T) {
	german := map[syscall.Errno]string{
		windows.ERROR_FILE_NOT_FOUND:    "Das System kann die angegebene Datei nicht finden.",
		windows.ERROR_BAD_NETPATH:       "Der Netzwerkpfad wurde nicht gefunden.",
		windows.ERROR_DISK_FULL:         "Es steht nicht genug Speicherplatz auf dem Datenträger zur Verfügung.",
		windows.WSAECONNREFUSED:         "Es konnte keine Verbindung hergestellt werden, da der Zielcomputer die Verbindung verweigerte.",
		windows.ERROR_NOT_READY:         "Das Gerät ist nicht bereit.",
		windows.ERROR_ACCESS_DENIED:     "Zugriff verweigert",
		windows.ERROR_NETNAME_DELETED:   "Der angegebene Netzwerkname ist nicht mehr verfügbar.",
		windows.ERROR_SHARING_VIOLATION: "Der Prozess kann nicht auf die Datei zugreifen, da sie von einem anderen Prozess verwendet wird.",
	}
	was := words
	t.Cleanup(func() { words = was })
	speaks := translated(func(n syscall.Errno) string {
		if says, ok := german[n]; ok {
			return says
		}
		return inEnglish[n]
	})
	words = func() *strings.Replacer { return speaks }

	gone := `Fatal: failed to find snapshot: failed to load snapshot 21e3a10b: open D:\Backups\snapshots\21e3: ` +
		german[windows.ERROR_FILE_NOT_FOUND]
	if Unsound("Load(<snapshot/21e3a10bd0>, 0, 0) failed\n"+gone) || !NoSuchBackup(gone) {
		t.Error("a backup that is not there any more counts as damage to what is stored")
	}
	off := "Load(<data/b6f6a49614>, 0, 0) failed: read tcp 10.0.0.2:50000->10.0.0.3:9000: connectex: " +
		german[windows.WSAECONNREFUSED] + "; Fatal: repository contains errors"
	if Damaged(off) || !Unanswered(off) || !strings.Contains(Explain(off), "could not be reached") {
		t.Errorf("a server that is off: Damaged %v, Unanswered %v, and %q", Damaged(off), Unanswered(off), Explain(off))
	}
	if nas := `mkdir \\nas\backups: ` + german[windows.ERROR_BAD_NETPATH]; !Offline(nas) || !Offline(Explain(nas)) {
		t.Errorf("a NAS that is off: %q", Explain(nas))
	}
	if unplugged := `ReadFull(<data/d2b0c2b385>): open E:\Backups\data\d2\d2b0: ` + german[windows.ERROR_NOT_READY]; Unsound(unplugged) || !OutOfReach(unplugged) {
		t.Error("a drive that was pulled out counts as damage to what is stored")
	}
	if !FullHere(`write D:\Films\film.bin: ` + german[windows.ERROR_DISK_FULL]) {
		t.Error("a disk that is full is not seen to be")
	}
	if got := Explain(`open C:\x\y.docx: ` + german[windows.ERROR_ACCESS_DENIED]); !strings.Contains(got, "refused access") {
		t.Errorf("a file that may not be read: %q", got)
	}
	inUse, refused := `read C:\x\y.docx: `+german[windows.ERROR_SHARING_VIOLATION], `open C:\x\y.docx: `+german[windows.ERROR_ACCESS_DENIED]
	if !InUse(inUse) || InUse(refused) || !NotAllowed(refused) || NotAllowed(inUse) {
		t.Error("a file that is open, and one that may not be read, are not told apart")
	}
	if got := english("nothing to do with Windows"); got != "nothing to do with Windows" {
		t.Errorf("it made %q of that", got)
	}
}

// The English words have to be those that Windows uses, or nothing is known by them anywhere.
func TestTheEnglishWordsAreThoseOfWindows(t *testing.T) {
	if says := windows.ERROR_FILE_NOT_FOUND.Error(); says != inEnglish[windows.ERROR_FILE_NOT_FOUND] {
		t.Skipf("Windows speaks another language here: %s", says)
	}
	for n, want := range inEnglish {
		if got := n.Error(); !strings.HasPrefix(got, strings.TrimSuffix(want, ".")) {
			t.Errorf("%d is %q, and not %q", n, got, want)
		}
	}
	if msg := "Access is denied."; english(msg) != msg {
		t.Errorf("it made %q of that", english(msg))
	}
}

// unread is what a check says when Windows has that to say of a file.
func unread(why windows.Errno) string {
	return `Load(<data/b6f6a49614>, 100, 0) failed: open \\nas\Backups\data\b6\b6f6a49614: ` + why.Error() + "; Fatal: repository contains errors"
}
