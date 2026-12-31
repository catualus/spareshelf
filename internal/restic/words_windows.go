package restic

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

// Windows says why something failed in its own language, and restic passes that on as it is:
// "Das System kann die angegebene Datei nicht finden." What a failure comes to is told here by
// English words. So on a PC like that, storage counted as damaged when a backup had been
// deleted from it, or when the server that it is on was off.

// inEnglish is what Windows says that anything here goes by.
var inEnglish = map[syscall.Errno]string{
	windows.ERROR_FILE_NOT_FOUND:    "The system cannot find the file specified.",
	windows.ERROR_ACCESS_DENIED:     "Access is denied.",
	windows.ERROR_WRITE_PROTECT:     "The media is write protected.",
	windows.ERROR_NOT_READY:         "The device is not ready.",
	windows.ERROR_REM_NOT_LIST:      "Windows cannot find the network path.",
	windows.ERROR_BAD_NETPATH:       "The network path was not found.",
	windows.ERROR_NETWORK_BUSY:      "The network is busy.",
	windows.ERROR_DEV_NOT_EXIST:     "The specified network resource or device is no longer available.",
	windows.ERROR_UNEXP_NET_ERR:     "An unexpected network error occurred.",
	windows.ERROR_NETNAME_DELETED:   "The specified network name is no longer available.",
	windows.ERROR_BAD_NET_NAME:      "The network name cannot be found.",
	windows.ERROR_REQ_NOT_ACCEP:     "No more connections can be made to this remote computer at this time.",
	windows.ERROR_DISK_FULL:         "There is not enough space on the disk.",
	windows.ERROR_SEM_TIMEOUT:       "The semaphore timeout period has expired.",
	windows.ERROR_SHARING_VIOLATION: "The process cannot access the file because it is being used by another process.",
	windows.ERROR_LOCK_VIOLATION:    "The process cannot access the file because another process has locked a portion of the file.",

	windows.ERROR_CLOUD_FILE_PROVIDER_NOT_RUNNING:  "The cloud file provider is not running.",
	windows.ERROR_CLOUD_FILE_VALIDATION_FAILED:     "The cloud sync provider failed to validate the downloaded data.",
	windows.ERROR_CLOUD_FILE_AUTHENTICATION_FAILED: "The cloud sync provider failed user authentication.",
	windows.ERROR_CLOUD_FILE_INSUFFICIENT_RESOURCES: "The cloud sync provider failed to perform the operation due to low " +
		"system resources.",
	windows.ERROR_CLOUD_FILE_NETWORK_UNAVAILABLE: "The cloud sync provider failed to perform the operation due to network " +
		"being unavailable.",
	windows.ERROR_CLOUD_FILE_UNSUCCESSFUL:        "The cloud operation was unsuccessful.",
	windows.ERROR_CLOUD_FILE_REQUEST_ABORTED:     "The cloud operation was aborted.",
	windows.ERROR_CLOUD_FILE_ACCESS_DENIED:       "Access to the cloud file is denied.",
	windows.ERROR_CLOUD_FILE_REQUEST_CANCELED:    "The cloud operation was canceled by user.",
	windows.ERROR_CLOUD_FILE_PROVIDER_TERMINATED: "The cloud file provider exited unexpectedly.",
	windows.ERROR_CLOUD_FILE_REQUEST_TIMEOUT:     "The cloud operation was not completed before the time-out period expired.",

	windows.ERROR_NO_SUCH_DEVICE:       "A device which does not exist was specified.",
	windows.ERROR_DEVICE_NOT_CONNECTED: "The device is not connected.",
	windows.ERROR_NO_NETWORK:           "The network is not present or not started.",
	windows.ERROR_CONNECTION_REFUSED:   "The remote computer refused the network connection.",
	windows.ERROR_NETWORK_UNREACHABLE:  "The network location cannot be reached.",
	windows.ERROR_HOST_UNREACHABLE:     "The network location cannot be reached.",
	windows.ERROR_PROTOCOL_UNREACHABLE: "The network location cannot be reached.",
	windows.ERROR_CONNECTION_ABORTED:   "The network connection was aborted by the local system.",
	windows.ERROR_DISK_QUOTA_EXCEEDED:  "The requested file operation failed because the storage quota was exceeded.",

	windows.WSAENETUNREACH:  "A socket operation was attempted to an unreachable network.",
	windows.WSAECONNABORTED: "An established connection was aborted by the software in your host machine.",
	windows.WSAECONNRESET:   "An existing connection was forcibly closed by the remote host.",
	windows.WSAETIMEDOUT: "A connection attempt failed because the connected party did not properly respond after a period " +
		"of time, or established connection failed because connected host has failed to respond.",
	windows.WSAECONNREFUSED:   "No connection could be made because the target machine actively refused it.",
	windows.WSAEHOSTUNREACH:   "A socket operation was attempted to an unreachable host.",
	windows.WSAHOST_NOT_FOUND: "No such host is known.",
	windows.WSATRY_AGAIN:      "This is usually a temporary error during hostname resolution.",
}

// words has them in the place of what this Windows says instead.
var words = sync.OnceValue(func() *strings.Replacer { return translated(syscall.Errno.Error) })

func translated(says func(syscall.Errno) string) *strings.Replacer {
	var pairs []string
	for _, n := range slices.Sorted(maps.Keys(inEnglish)) {
		// Of some it says more after that, about what to look at next.
		if here := says(n); !strings.HasPrefix(here, strings.TrimSuffix(inEnglish[n], ".")) {
			pairs = append(pairs, here, inEnglish[n])
		}
	}
	return strings.NewReplacer(pairs...)
}

// english is a failure in the words that it is told by, whatever language Windows speaks here.
func english(msg string) string { return words().Replace(msg) }
