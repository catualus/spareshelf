package restic

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The exact string that reached the interface, verbatim from the job bar.
const reportedFailure = `restic: C:\Users\Ann\Documents\Old Project does not exist, ` +
	`skipping {"message_type":"exit_error","code":1,"message":"Fatal: all source directories/files do not exist"}: exit status 1`

func TestTheReportedFailureBecomesASentence(t *testing.T) {
	got := Explain(reportedFailure)

	for _, leak := range []string{"message_type", "exit_error", "{", "}", "exit status", "restic:"} {
		if strings.Contains(got, leak) {
			t.Errorf("machine output leaked into the message: %q contains %q", got, leak)
		}
	}
	if !strings.Contains(strings.ToLower(got), "restore") {
		t.Errorf("the message should say what to do about it, got %q", got)
	}
	t.Logf("shown to the user: %s", got)
}

func TestCleanStripsTheJSONButKeepsItsMeaning(t *testing.T) {
	got := Clean(reportedFailure)
	if strings.Contains(got, "{") || strings.Contains(got, "message_type") {
		t.Errorf("JSON survived cleaning: %q", got)
	}
	// The object's own sentence is the better one, so it is kept.
	if !strings.Contains(got, "all source directories/files do not exist") {
		t.Errorf("the fatal's own text was discarded: %q", got)
	}
	if strings.Contains(got, "Fatal: ") {
		t.Errorf("the Fatal prefix should go: %q", got)
	}
}

// What restic 0.20.0 said of connections that were cut in the middle, on 2026-12-26: of
// a backup, of one that was only about to begin, and of three checks, the last two with an
// rclone at the other end. In the last a file was missing before that.
const (
	cutBackup = "restic: subprocess ssh: Connection to 127.0.0.1 closed by remote host.\n" +
		"Save(<data/a6ce0eea05>) returned error, retrying after 535.216403ms: Write spareshelf/data/a6/a6ce0eea05be-restic-temp-4fb808f0: connection lost\n" +
		"Save(<data/a6ce0eea05>) failed: ssh command exited: exit status 0xffffffff\n" +
		"error while unlocking: ssh command exited: exit status 0xffffffff\n" +
		`{"message_type":"exit_error","code":1,"message":"Fatal: unable to save snapshot: ssh command exited: exit status 0xffffffff"}: exit status 1`
	cutLock = "restic: List(lock) returned error, retrying after 1.325311563s: Walk spareshelf/locks: connection lost\n" +
		"subprocess ssh: Connection to 127.0.0.1 closed by remote host.\n" +
		"List(lock) failed: ssh command exited: exit status 0xffffffff\n" +
		`{"message_type":"exit_error","code":1,"message":"unable to create lock in backend: ssh command exited: exit status 0xffffffff"}: exit status 1`
	cutCheck = "restic: List(data) failed: ssh command exited: exit status 0xffffffff; ssh command exited: exit status 0xffffffff; " +
		"pack 217a9ca9c14a: does not exist; pack 238605436b57: does not exist; pack 672b7819b580: does not exist; " +
		"List(data) returned error, retrying after 833.587367ms: Walk fs/data: connection lost\n" +
		"subprocess ssh: Connection to 127.0.0.1 closed by remote host.\n" +
		`{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}: exit status 1`
	cutRclone = "restic: Load(<index/c0a311a281>, 0, 0) failed: rclone stdio connection already closed; " +
		"error: error loading index c0a311a2817b: circuit breaker open for file <index/c0a311a281>; " +
		"The repository index is damaged and must be repaired. You must run `restic repair index' to correct this.; " +
		"Remove(<lock/0f9f74d517>) failed: rclone stdio connection already closed; " +
		"error while unlocking: rclone stdio connection already closed; rclone: Connection to 127.0.0.1 closed by remote host.\n" +
		"Load(<index/c0a311a281>, 0, 0) returned error, retrying after 1.434373262s: Copy: unexpected EOF\n" +
		`{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}: exit status 1`
	cutDamage = "restic: pack 758aebb1f75d: does not exist; " +
		"Load(<data/758aebb1f7>, 19307341, 0) failed: rclone stdio connection already closed; " +
		"download error: circuit breaker open for file <data/758aebb1f7>; " +
		"Load(<data/facf13bb2c>, 17092323, 0) failed: rclone stdio connection already closed; " +
		"download error: circuit breaker open for file <data/facf13bb2c>; " +
		"Load(<data/758aebb1f7>, 19307341, 0) returned error, retrying after 514.769608ms: <data/758aebb1f7> does not exist\n" +
		"rclone: Connection to 127.0.0.1 closed by remote host.\n" +
		"Load(<data/50cd902baf>, 18613934, 0) returned error, retrying after 1.270621293s: readFull: unexpected EOF\n" +
		`{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}: exit status 1`
)

func TestKnownFailuresAreTranslated(t *testing.T) {
	cases := map[string]string{
		"unable to open config file: Stat: file does not exist\nIs there a repository at the following location?": "the backups there could not be opened",
		"wrong password or no key found":                                 "password of this storage was rejected",
		"repository is already locked exclusively by PID 1234":           "lock",
		"Fatal: unable to create lock in backend: already locked":        "lock",
		"dial tcp: lookup storagebox: no such host":                      "could not be found on the network",
		"dial tcp 10.0.0.2:22: connect: connection refused":              "could not be reached",
		"write /repo/data/ab/cd: no space left on device":                "full",
		"open C:\\x\\y.docx: Access is denied.":                          "refused access",
		"/home/spareshelf/mine: Permission denied":                       "let you in, but not into that folder",
		`MkdirAll: sftp: "Permission denied" (SSH_FX_PERMISSION_DENIED)`: "let you in, but not into that folder",
		"context canceled": "cancelled",
		"Save(<data/b6f6a49614>) returned error, retrying after 1.2s: unexpected HTTP response (502): 502 Bad Gateway\n" +
			"Save(<data/b6f6a49614>) failed: unexpected HTTP response (403): 403 Forbidden\n" +
			"unable to save snapshot: error flushing repository: unexpected HTTP response (403): 403 Forbidden": "connection to the storage dropped",
		// As restic 0.20.0 passed them on from rclone's own SFTP and S3 servers
		// and from Windows' ssh, on 2026-12-26.
		"subprocess ssh: probe@127.0.0.1: Permission denied (password,publickey).\n" +
			"Fatal: unable to open repository at sftp://probe@127.0.0.1:39452/fs: unable to start the sftp session": "refused the sign-in",
		"subprocess ssh: Permissions for 'D:\\\\keys\\\\id' are too open.\nsubprocess ssh: Load key \"D:\\\\keys\\\\id\": bad permissions\n" +
			"subprocess ssh: ann@127.0.0.1: Permission denied (publickey).": "other accounts on this pc can read the key file",
		"subprocess ssh: Host key verification failed.\nFatal: unable to open repository at sftp://a@b/fs": "not the one this pc knows",
		// What storage takes nothing for. A restore does without, and never gets to say so.
		`unable to create lock in backend: open E:\Backups\locks\8380-tmp-1: The media is write protected.`: "the storage is write-protected",
		`Save(<data/a6ce0eea05>) failed: open E:\Backups\data\a6\a6ce-tmp-1: The media is write protected.`: "the storage is write-protected",
		`mkdir F:\Restored: The media is write protected.`:                                                  "the drive that this was to be written to is write-protected",
		`unable to create lock in backend: open E:\Backups\locks\8380-tmp-1: Access is denied.`:             "this pc may read what is in the storage, but not write there",
		`unable to create lock in backend: sftp: "Permission denied" (SSH_FX_PERMISSION_DENIED)`:            "this pc may read what is in the storage, but not write there",
		"unable to create lock in backend: client.PutObject: Access Denied.":                                "this pc may read what is in the storage, but not write there",
		"Save(<lock/838077d27c>) failed: unexpected HTTP response (403): 403 Forbidden":                     "this pc may read what is in the storage, but not write there",
		"unable to create lock in backend: write /repo/locks/ab: read-only file system":                     "the storage is write-protected",
		"Fatal: failed to refresh lock in time":                                                             "the storage took nothing for half an hour",
		errStuck.Error() + `: remove E:\Backups\locks\a7bc: Access is denied.`:                              "this pc may read what is in the storage, but not write there",
		"unable to open config file: Stat: The request signature we calculated does not match the signature " +
			"you provided. Check your key and signing method.": "refused the secret access key",
		"Stat: The Access Key Id you provided does not exist in our records.":                                   "does not know that access key id",
		"Stat: The specified bucket does not exist":                                                             "no bucket by that name",
		"The authorization header is malformed; the region 'us-east-1' is wrong; expecting 'eu-central-1'":      "another region: eu-central-1.",
		"Stat(<config/>) failed: Stat: Access Denied.":                                                          "check the access key id and the secret",
		`Stat: Get "https://127.0.0.1:39451/plain/?location=": http: server gave HTTP response to HTTPS client`: "without encryption",
		"subprocess ssh: ssh: Could not resolve hostname no-such-host.invalid: No such host is known.":          "could not be found on the network",
		`mkdir \\nas\backups: The network path was not found.`:                                                  "could not be found on the network",
		`mkdir \\nas\backups: The network name cannot be found.`:                                                "could not be reached",
		`write D:\Backups\data\ab: There is not enough space on the disk.`:                                      "the storage is full",
		// restic puts together on this PC what it is about to store.
		`Fatal: unable to save snapshot: write C:\Users\ann\AppData\Local\Temp\restic-temp-pack-123: There is not enough space on the disk.`: "this pc's drive c: is full",
		`mkdir D:\Temp\restic-check-cache-77: There is not enough space on the disk.`:                                                        "this pc's drive d: is full",
		"Save(<data/a6ce0eea05>) failed: Write fs/data/a6/a6ce-restic-temp-4fb8: no space left on device":                                    "the storage is full",
		"Save(<data/a6ce0eea05>) failed: Put: 507 Quota exceeded":                                                                            "the storage is full",
		// The word is in the name of a file here.
		`open C:\Users\ann\Quotations.xlsx: The process cannot access the file because it is being used by another process.` + "\n" +
			"Fatal: unable to save snapshot: dial tcp: lookup s3.example.net: no such host": "could not be found on the network",
		`ReadFull(<data/d2b0c2b385>): read C:\Users\ann\OneDrive\Backups\data\d2\d2b0: The cloud file provider is not running.`: "only online, in onedrive",
		"Fatal: unable to open repository at sftp://ann@nas/spareshelf: unable to start the sftp session, error: error " +
			"receiving version packet from server: server unexpectedly closed connection: unexpected EOF": "hung up before anything could be done",
		"pack 6094ff2a: does not exist; Fatal: repository contains errors": "is damaged",
		// A server that hangs up, and when.
		"subprocess ssh: Warning: Permanently added '[127.0.0.1]:22' (ED25519) to the list of known hosts.\n" +
			"Fatal: unable to open repository at sftp://u0@u0.your-storagebox.de:23/fs: unable to start the sftp session, error: error " +
			"receiving version packet from server: server unexpectedly closed connection: unexpected EOF": "the storage box hung up before anything could be done",
		"subprocess ssh: Connection to 127.0.0.1 closed by remote host.\nFatal: unable to open repository at sftp://ann@127.0.0.1/fs: " +
			"unable to start the sftp session, error: error receiving version packet from server: server unexpectedly " +
			"closed connection: unexpected EOF": "took the sign-in and then hung up. its own log",
		"subprocess ssh: client_loop: send disconnect: Connection aborted\nFatal: unable to open repository at " +
			"sftp://ann@127.0.0.1/fs: unable to start the sftp session, error: error receiving version packet from server: " +
			"server unexpectedly closed connection: unexpected EOF": "took the sign-in and then hung up. its own log",
		"rclone: Read from remote host 127.0.0.1: Connection reset\nFatal: unable to open repository at rclone:x: " +
			"error talking HTTP to rclone: exit status 255": "took the sign-in and then hung up. its own log",
		"subprocess ssh: Failed to add the host to the list of known hosts (C:/Users/ann/.ssh/known_hosts).\n" +
			"Fatal: unable to open repository at sftp://ann@127.0.0.1/fs: unable to start the sftp session, error: error " +
			"receiving version packet from server: server unexpectedly closed connection: unexpected EOF": "hung up before anything could be done",
		"subprocess ssh: kex_exchange_identification: read: Connection aborted\nFatal: unable to open repository at " +
			"sftp://ann@127.0.0.1/fs: unable to start the sftp session, error: error receiving version packet from server: " +
			"server unexpectedly closed connection: unexpected EOF": "hung up before anyone could sign in",
		"rclone: Connection to u0.your-storagebox.de closed by remote host.\nFatal: unable to open repository at " +
			"rclone:x: error talking HTTP to rclone: exit status 255": "external reachability",
		cutBackup: "the connection to the storage broke off",
		cutLock:   "the connection to the storage broke off",
		cutCheck:  "the connection to the storage broke off",
		cutRclone: "the connection to the storage broke off",
		"client_loop: send disconnect: Connection reset":                                                     "broke off",
		"Timeout, server 127.0.0.1 not responding.":                                                          "broke off",
		"unable to create lock in backend: write /repo/locks/ab: no space left on device":                    "full",
		"Load(<data/b6f6a49614>, 0, 0) failed: Please reduce your request rate.; repository contains errors": "more to do",
		errWentAway.Error(): "plug it in again",
		errAtWork.Error():   "something else is at work in this storage",
		`Fatal: failed to find snapshot: no matching ID found for prefix "7371a1a8"`: "no longer in storage",
		"Load(<snapshot/21e3a10bd0>, 0, 0) failed: The specified key does not exist.\n" +
			"Fatal: failed to find snapshot: failed to load snapshot 21e3a10b: The specified key does not exist.": "no longer in storage",
		"Fatal: invalid lock file: LoadRaw(<lock/6094ff2a>): invalid data returned\n\nthe `unlock --remove-all` command " +
			"can be used to remove invalid locks.": "an interrupted run left the lock behind",
		// What went well at the second try is not the reason, unless there is no other.
		"List(snapshot) returned error, retrying after 1.2s: read tcp 10.0.0.2:9000: connection reset by peer\n" +
			`Fatal: unable to open cache: mkdir D:\Cache: Access is denied.`: "refused access",
		"List(snapshot) returned error, retrying after 1.2s: read tcp 10.0.0.2:9000: connection reset by peer": "could not be reached",
	}
	for in, want := range cases {
		got := strings.ToLower(Explain(in))
		if !strings.Contains(got, want) {
			t.Errorf("Explain(%.40q)\n  got  %q\n  want it to mention %q", in, got, want)
		}
	}
}

// What is recorded of a run is Explain's sentence, so that is what tells an
// outage from a folder that is failing.
func TestAnOutageIsStillOneOnceExplained(t *testing.T) {
	for _, msg := range []string{
		"ssh: Could not resolve hostname u1.example.net: Name or service not known",
		"dial tcp: lookup s3.example.net: no such host",
		"dial tcp 10.0.0.2:443: connect: network is unreachable",
	} {
		if !Offline(msg) || !Offline(Explain(msg)) {
			t.Errorf("%q: Offline %v, and %v as it is recorded (%q)", msg, Offline(msg), Offline(Explain(msg)), Explain(msg))
		}
	}
	for _, msg := range []string{"Permission denied (publickey).", "connection refused", "wrong password or no key found"} {
		if Offline(msg) || Offline(Explain(msg)) {
			t.Errorf("%q counts as an outage", msg)
		}
	}
}

// A check that could not look has found nothing out about the backups.
func TestOnlyDamageIsDamage(t *testing.T) {
	for msg, want := range map[string]bool{
		"pack 6094ff2a: does not exist; Fatal: repository contains errors":                             true,
		"Fatal: config or key 1dc41234 is damaged: ciphertext verification failed":                     true,
		"Fatal: wrong password or no key found":                                                        false,
		"Fatal: unable to open repository at sftp://a@b/fs: unable to start the sftp session":          false,
		"Fatal: repository does not exist: unable to open config file: Stat: file does not exist":      false,
		"repository is already locked exclusively by PID 1234":                                         false,
		"download error: read tcp 10.0.0.2:9000: connection reset by peer; repository contains errors": false,
		"download error: wsarecv: An existing connection was forcibly closed by the remote host.; " +
			"Fatal: repository contains errors": false,
		cutCheck: false, cutRclone: false,
		"Load(<data/b6f6a49614>, 0, 0) failed: unexpected HTTP response (502): 502 Bad Gateway; Fatal: repository contains errors": false,
		"Load(<data/b6f6a49614>, 0, 0) failed: 502 Bad Gateway; Fatal: repository contains errors":                                 false,
		"Load(<data/b6f6a49614>, 0, 0) failed: 504 Gateway Time-out; Fatal: repository contains errors":                            false,
		"Load(<data/b6f6a49614>, 0, 0) failed: 503 Service Unavailable; Fatal: repository contains errors":                         false,
		"Load(<data/b6f6a49614>, 0, 0) failed: We encountered an internal error. Please try again.; " +
			"Fatal: repository contains errors": false,
		`Load(<data/b6f6a49614>, 0, 0) failed: Get "https://127.0.0.1/b": net/http: TLS handshake timeout; ` +
			"Fatal: repository contains errors": false,
		"Load(<data/b6f6a49614>, 0, 0) failed: net/http: timeout awaiting response headers; Fatal: repository contains errors": false,
		"Load(<data/b6f6a49614>, 0, 0) failed: http2: client connection lost; Fatal: repository contains errors":               false,
		"Load(<data/b6f6a49614>, 0, 0) failed: request timeout; Fatal: repository contains errors":                             false,
		errWentAway.Error(): false,
		// Windows says this of another computer that does not answer in time, and of a drive that is failing.
		`Load(<data/b6f6a49614>, 0, 0) failed: read \\?\UNC\nas\Backups\data\b6\b6f6a49614: The semaphore timeout period ` +
			"has expired.; Fatal: repository contains errors": false,
		"Load(<data/b6f6a49614>, 0, 0) failed: read tcp 10.0.0.2:50000->10.0.0.3:9000: wsarecv: The semaphore timeout period " +
			"has expired.; Fatal: repository contains errors": false,
		`Load(<data/b6f6a49614>, 0, 0) failed: read \\?\C:\Backups\data\b6\b6f6a49614: The semaphore timeout period ` +
			"has expired.; Fatal: repository contains errors": true,
		`Load(<data/b6f6a49614>, 0, 0) failed: read \\?\C:\Users\ann\OneDrive\Backups\data\b6\b6f6a49614: The cloud operation ` +
			"was unsuccessful.; Fatal: repository contains errors": false,
		// Here it was the damage that was left once the storage had answered after all.
		"pack 6094ff2a: does not exist; Load(<data/b6f6a49614>, 0, 0) returned error, retrying after 1.2s: " +
			"unexpected HTTP response (502): 502 Bad Gateway\nFatal: repository contains errors": true,
		"pack 6094ff2a: does not exist; Load(<data/b6f6a49614>, 0, 0) returned error, retrying after 1.2s: Please reduce your request rate.\n" +
			"List(data) returned error, retrying after 2.1s: read tcp 10.0.0.2:9000: connection reset by peer\n" +
			"Fatal: repository contains errors": true,
		// Here it had been found by the time the connection broke, or cannot come of that.
		cutDamage: true,
		"pack 6094ff2a: unexpected file size: got 100, expected 200; List(index) failed: ssh command exited: exit status 255; " +
			"Fatal: repository contains errors": true,
		"Load(<data/b6f6a49614>, 0, 0) failed: ssh command exited: exit status 255; pack 6094ff2a contains 1 errors: [blob 1abae322: " +
			"decrypting blob <data/1abae322> from 6094ff2a failed: ciphertext verification failed]; Fatal: repository contains errors": true,
		// A MinIO server says this of what a broken drive has taken with it.
		"Load(<data/b6f6a49614>, 0, 0) failed: Resource requested is unreadable, please reduce your request rate; " +
			"Fatal: repository contains errors": true,
	} {
		if got := Damaged(msg); got != want {
			t.Errorf("Damaged(%q) = %v", msg, got)
		}
		// "… is damaged, so nothing …" or "… is damaged, and the files …"
		if got := Explain(msg); strings.Contains(got, " is damaged, ") != want {
			t.Errorf("Explain(%q) = %q", msg, got)
		}
	}
}

// What restic 0.20.0 said of files that it could not restore, on 2026-12-28, and whose fault that is.
func TestWhoseFaultItIsThatAFileDidNotComeBack(t *testing.T) {
	const pack = "d2b0c2b3853fa12e6232f0c329397548f7e40ddee059fa23413b535a6c77f5e6"
	type fault struct {
		stored, away, full, gone bool
		part                     int // of eight
	}
	const none = "Fatal: failed to find snapshot: failed to load snapshot 21e3a10b: "
	for msg, want := range map[string]fault{
		// A block in it is not what was stored, a file in storage is gone, and one is cut short.
		"decrypting blob <data/a2a4863a> from pack " + pack + " failed: ciphertext verification failed":                 {stored: true, part: 3},
		`ReadFull(<data/d2b0c2b385>): open D:\Backups\data\d2\` + pack + ": The system cannot find the file specified.": {stored: true, part: 3},
		"ReadFull(<data/d2b0c2b385>): file is too short":                                                                {stored: true, part: 3},
		// The disk that it is on cannot read it.
		`ReadFull(<data/0fb0c2b385>): read D:\Backups\data\0f\0fb0: Data error (cyclic redundancy check).`: {stored: true, part: 8},
		// The disk that is full is the server's. Room made on this PC would not help.
		"ReadFull(<data/d2b0c2b385>): read /srv/backups/data/d2/d2b0: no space left on device": {stored: true, part: 3},
		// So it is with the list of a folder.
		"decrypting blob <tree/667fcbe2> from pack 15d9104b5cf547c6 failed: ciphertext verification failed": {stored: true, part: 6},
		"id 31e10cb953760748cd7d965fb3c4d5ae99d47c19d27edfd8e6bcef3bd1fabc8c not found in repository":       {stored: true},
		// What restic reads first of all.
		"LoadRaw(<index/762fb0185f>): invalid data returned":                                                                         {stored: true},
		"Unknown blob 7a393bc67ba635cba3666ebedb471ae4f59c0977ec0600eef697b3cf0756288f":                                              {stored: true},
		"Fatal: failed to find snapshot: failed to load snapshot b1243ca2: LoadRaw(<snapshot/b1243ca2b9>): invalid data returned":    {stored: true},
		"Fatal: LoadRaw(<key/0d18c197e3>): invalid data returned":                                                                    {stored: true},
		"Fatal: config or key 0d18c197e39f5a6b is damaged: ciphertext verification failed":                                           {stored: true},
		"ReadFull(<data/d2b0c2b385>): ssh command exited: exit status 255":                                                           {away: true, part: 3},
		`ReadFull(<data/d2b0c2b385>): open \\nas\Backups\data\d2\d2b0: The specified network name is no longer available.`:           {away: true, part: 3},
		`ReadFull(<data/d2b0c2b385>): open E:\Backups\data\d2\d2b0: The device is not ready.`:                                        {away: true, part: 3},
		"ReadFull(<data/d2b0c2b385>): unexpected HTTP response (502): 502 Bad Gateway":                                               {away: true, part: 3},
		"ReadFull(<data/d2b0c2b385>): Please reduce your request rate.":                                                              {away: true, part: 3},
		"Fatal: unable to open repository at sftp://ann@127.0.0.1/fs: subprocess ssh: ann@127.0.0.1: Permission denied (publickey).": {away: true},
		// OneDrive has taken the file off this PC to save space, and is not running.
		`ReadFull(<data/d2b0c2b385>): read C:\Users\ann\OneDrive\Backups\data\d2\d2b0: The cloud file provider is not running.`: {away: true, part: 3},
		// The backup itself is not there: in a folder, on a server and in a bucket, and where only
		// the beginning of its name was asked for. A NAS that is off says nothing about that.
		`Load(<snapshot/21e3a10bd0>, 0, 0) failed: open D:\Backups\snapshots\21e3: The system cannot find the file specified.` + "\n" +
			none + `open D:\Backups\snapshots\21e3: The system cannot find the file specified.`: {gone: true},
		"Load(<snapshot/21e3a10bd0>, 0, 0) failed: <snapshot/21e3a10bd0> does not exist\n" + none + "<snapshot/21e3a10bd0> does not exist": {gone: true},
		"Load(<snapshot/21e3a10bd0>, 0, 0) failed: The specified key does not exist.\n" + none + "The specified key does not exist.":       {gone: true},
		none + "Open: file does not exist":                                                                                              {gone: true},
		`Fatal: failed to find snapshot: no matching ID found for prefix "21e3a10b"`:                                                    {gone: true},
		none + `open \\nas\Backups\snapshots\21e3: The network path was not found.`:                                                     {away: true},
		none + "The specified bucket does not exist":                                                                                    {away: true},
		`write C:\.filesync-restore-ab\C\Users\ann\film.bin: There is not enough space on the disk.`:                                    {full: true},
		`open C:\.filesync-restore-ab\C\Users\ann\film.bin: Access is denied.`:                                                          {},
		`open C:\.filesync-restore-ab\C\Users\ann\tool.exe: Operation did not complete successfully because the file contains a virus.`: {},
	} {
		if got := (fault{Unsound(msg), OutOfReach(msg), FullHere(msg), NoSuchBackup(msg), PartOf(msg, 8)}); got != want {
			t.Errorf("%s\n  got  %+v\n  want %+v", msg, got, want)
		}
	}
}

// Where the lists that restic reads first are damaged, nothing works any more, and only a check
// that finds it says that the repository contains errors. A lock is no such list, however
// little is left of it. As restic 0.20.0 put it, on 2026-12-28.
func TestDamageToWhatIsReadFirst(t *testing.T) {
	const verify, found, how = "“Check” in Settings has Spareshelf's log say what it is", "Spareshelf's log has what was found", ", and how restic repairs it"
	for said, more := range map[string]string{
		`{"message_type":"exit_error","code":1,"message":"LoadRaw(\u003cindex/548424cd02\u003e): invalid data returned"}`: verify + how,
		`{"message_type":"exit_error","code":1,"message":"Error loading snapshot 3626eee6: failed to load snapshot 3626eee6: ` +
			`LoadRaw(\u003csnapshot/3626eee6e9\u003e): invalid data returned\ngithub.com/restic/restic/internal/data.go:57"}`: verify + how,
		"error: error loading index 548424cd: LoadRaw(<index/548424cd02>): invalid data returned; The repository index is damaged and " +
			"must be repaired. You must run `restic repair index' to correct this.; Fatal: repository contains errors": found + how,
		"snapshot error 3626eee6: failed to load snapshot 3626eee6: LoadRaw(<snapshot/3626eee6e9>): invalid data returned; " +
			"The repository contains damaged snapshot files.; Fatal: repository contains errors": found + how,
		// Of these there is nothing else that they could be made from.
		`{"message_type":"exit_error","code":1,"message":"Fatal: LoadRaw(\u003ckey/0d18c197e3\u003e): invalid data returned"}`:    verify,
		`{"message_type":"exit_error","code":1,"message":"Fatal: config or key 7e5e is damaged: ciphertext verification failed"}`: verify,
	} {
		msg := "restic: " + stderrText(said) + ": exit status 1"
		if !Damaged(msg) || !Unsound(msg) || !strings.HasSuffix(Explain(msg), " come back from it until that is repaired. "+more+".") {
			t.Errorf("%q: Damaged %v, Unsound %v, and %q", msg, Damaged(msg), Unsound(msg), Explain(msg))
		}
	}
	if lock := "Fatal: invalid lock file: LoadRaw(<lock/6094ff2a>): invalid data returned"; Damaged(lock) || Unsound(lock) {
		t.Error("a lock that cannot be read counts as damage to what is stored")
	}
}

// With what it did not expect restic adds where in its own code that was, line after line.
func TestWhereInResticItWasIsNotToldToAnyone(t *testing.T) {
	msg := `restic: {"message_type":"exit_error","code":1,"message":"Unknown blob 7a393bc6\ngithub.com/restic/restic/internal/` +
		`restorer.(*fileRestorer).forEachBlob\n\t/restic/internal/restorer/filerestorer.go:113\nmain.main\n\t/restic/main.go:9"}: exit status 1`
	if got := Clean(msg); got != "Unknown blob 7a393bc6" {
		t.Errorf("Clean gives %q", got)
	}
}

// A connection that was back at the second try is not why a run failed. A cleanup goes
// by that: on storage that is full it has another way, and not where nobody answers.
func TestASecondTryIsNoReason(t *testing.T) {
	const again = "restic: Save(<data/b6f6a49614>) returned error, retrying after 1.2s: read tcp 10.0.0.2:9000: connection reset by peer\n"
	full := again + "Save(<data/0c7a1b2c3d>) failed: write /repo/data/0c/0c7a: no space left on device"
	if Unanswered(full) || !strings.Contains(Explain(full), "is full") {
		t.Errorf("Unanswered %v, and %q", Unanswered(full), Explain(full))
	}
	if gone := again + "Save(<data/b6f6a49614>) failed: read tcp 10.0.0.2:9000: connection reset by peer"; !Unanswered(gone) {
		t.Error("it was not back, and that is not the reason")
	}
}

// An error nobody anticipated must come through intact. A friendly sentence
// invented for it would be worse than the raw text, which is at least
// searchable.
func TestUnrecognisedErrorsSurviveIntact(t *testing.T) {
	in := "restic: something nobody has seen before happened: exit status 1"
	got := Explain(in)
	if !strings.Contains(got, "something nobody has seen before happened") {
		t.Errorf("an unknown error lost its text: %q", got)
	}
	if strings.Contains(got, "exit status") {
		t.Errorf("the exit status is noise and should be dropped: %q", got)
	}
}

// A bad spot on a stick can be under the one file that has no name to go by.
func TestAConfigThatTheDiskCannotRead(t *testing.T) {
	for msg, want := range map[string]bool{
		`Fatal: unable to open config file: read E:\Spareshelf Keys\vault\config: Data error (cyclic redundancy check).`:                   true,
		`Load(<config/0000000000>, 0, 0) failed: read E:\vault\config: The request could not be performed because of an I/O device error.`: true,
		`Fatal: unable to open config file: open E:\vault\config: The system cannot find the file specified.`:                              false,
		`Fatal: unable to open config file: open E:\vault\config: The device is not ready.`:                                                false,
		`open C:\Users\ann\notes.txt: Data error (cyclic redundancy check).`:                                                               false,
	} {
		if Unopened(msg) != want {
			t.Errorf("%s: %v", msg, !want)
		}
	}
}

func TestExplainHandlesEmpty(t *testing.T) {
	if got := Explain(""); got != "" {
		t.Errorf("empty in, %q out", got)
	}
}

// The notice that a Storage Box's rclone prints on every connection must never
// be what an error says — it was once the entire message for a cancelled
// upload. Real errors around it stay.
func TestRcloneNoticeIsNotAnError(t *testing.T) {
	notice := `rclone: 2026/09/24 13:53:45 NOTICE: Config file "/home/.config/rclone/rclone.conf" not found - using defaults`
	if got := stderrText(notice + "\n"); got != "" {
		t.Errorf("the notice alone survived as %q", got)
	}
	mixed := notice + "\r\nFatal: unable to open repository: connection refused\n"
	if got := stderrText(mixed); got != "Fatal: unable to open repository: connection refused" {
		t.Errorf("got %q", got)
	}
	rcloneErr := `rclone: 2026/09/24 13:53:45 ERROR : pack: failed to write`
	if got := stderrText(rcloneErr); got != rcloneErr {
		t.Errorf("an rclone ERROR was dropped: %q", got)
	}
}

// A process stopped from this side reports why it was stopped, not what it
// printed as it died.
func TestStoppedReportsTheReason(t *testing.T) {
	if stopped(context.Background()) != nil {
		t.Error("a live context reported as stopped")
	}
	why := errors.New("cancelled by the user")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(why)
	if got := stopped(ctx); !errors.Is(got, why) {
		t.Errorf("got %v", got)
	}
}
