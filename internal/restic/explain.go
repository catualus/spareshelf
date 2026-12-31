package restic

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Explain turns a restic failure into a sentence that says what happened and
// what to do about it.
//
// The untranslated version of this reached the user as:
//
//	restic: C:\Users\...\Old Project does not exist, skipping
//	{"message_type":"exit_error","code":1,"message":"Fatal: all source
//	directories/files do not exist"}: exit status 1
//
// Three renderings of one fact, one of them a raw JSON object, and no
// indication of what to do. Someone reading that has to know restic to work out
// that their folder is missing — and a backup tool whose error messages require
// knowing the tool underneath it is not finished.
//
// Anything not recognised is returned cleaned but otherwise intact. Inventing a
// friendly explanation for an error nobody anticipated would be worse than the
// raw text, because the raw text is at least searchable.
//
// What restic asked for a second time it may have been given then. So that is only
// the reason where there is no other.
func Explain(msg string) string {
	msg = english(msg)
	for _, m := range []string{retryNotice.ReplaceAllString(msg, ""), msg} {
		if why := explain(m); why != "" {
			return why
		}
	}
	return Clean(msg)
}

// explain is Explain, or "" for what is not recognised.
func explain(msg string) string {
	low := strings.ToLower(Clean(msg))

	switch {
	case Damaged(msg) && beforeAll.MatchString(low):
		more := "“Check” in Settings has Spareshelf's log say what it is"
		if strings.Contains(low, "repository contains errors") {
			more = "Spareshelf's log has what was found" // by a check, which this is what came of
		}
		if !noRepair.MatchString(low) {
			more += ", and how restic repairs it"
		}
		return "What is read first of all in the storage is damaged, so nothing can be stored there or come back from it " +
			"until that is repaired. " + more + "."

	case Damaged(msg):
		return "Some of what is stored there is damaged, and the files it belongs to may not come back. " +
			"Spareshelf's log has what was found, and Settings what can be done about it."

	case strings.Contains(low, "all source directories/files do not exist"),
		strings.Contains(low, "does not exist, skipping"):
		return "The folder is not there any more. If it was archived, restore it " +
			"first; if it was moved, add it where it is now; if it was deleted, stop backing it up."

	case NoSuchBackup(msg):
		return "That backup is no longer in storage."

	case writeProtected(low) && putThere.MatchString(low):
		return "The storage is write-protected, so nothing can be stored or deleted there. What is in it can still be " +
			"restored. " + aSwitch

	case writeProtected(low):
		return "The drive that this was to be written to is write-protected. " + aSwitch

	// The lock is the first that restic writes there. The storage has opened by then, so it is
	// not the sign-in.
	case atLock.MatchString(low) && OnlyReads(low):
		return "This PC may read what is in the storage, but not write there, so nothing can be stored or deleted. " +
			"What is in it can still be restored. To store more, the account that this PC gets in with needs the right " +
			"to write there."
	}

	// Before the words restic puts around them: it could not open the
	// repository in any of these cases, and this is why.
	if why := refusedByStorage(low); why != "" {
		return why
	}

	switch {
	// An upload refused as an overwrite: a session dropped while a file was
	// on its way, the far end kept what had arrived, and append-only will not
	// let it be written again under that name.
	case strings.Contains(low, "save(") && strings.Contains(low, "http response (403)"):
		return "A connection to the storage dropped during an upload, and the storage " +
			"kept part of that file, which append-only will not let it replace. Nothing " +
			"stored before is affected; the next run stores this data under a new name, " +
			"and the next cleanup clears the partial file."

	// Whatever restic was at when the connection went, it says that it could not
	// open, lock or find something.
	case LetGo(msg) && strings.Contains(low, ".your-storagebox.de"):
		return "The Storage Box took the sign-in and then hung up. It does that while “External reachability” is " +
			"switched off for a login. Whoever the box belongs to can switch it on at Hetzner. If it is on, " +
			triedAgain

	case LetGo(msg):
		return "The server took the sign-in and then hung up. Its own log says why; " + triedAgain

	case Dropped(msg):
		return "The connection to the storage broke off. This is usually the network, or the other end " +
			"being restarted; " + triedAgain

	case strings.Contains(low, errWentAway.Error()):
		return "The storage was gone before all of it had been looked at, so this says nothing about what is on it. " +
			"If it is a drive, plug it in again; " + triedAgain

	case busy(msg):
		return "The storage has more to do than it can manage at the moment, or a fault of its own; " + triedAgain

	case strings.Contains(low, "unable to open config file"),
		strings.Contains(low, "is there a repository at the following location"):
		return "The backups there could not be opened. The storage may be " +
			"unreachable, or its address may be wrong."

	case strings.Contains(low, "wrong password"),
		strings.Contains(low, "invalid password"):
		return "The password of this storage was rejected. If you changed it on another PC, set the new one on its row in " +
			"Settings. If nobody changed it, other backups are there now than this PC made."

	// Not just any lock that could not be made: on a full disk none can be.
	case locked(low):
		return "Something else is at work in this storage, maybe on another PC, and has it locked. If nothing is running " +
			"there, an interrupted run left the lock behind, and Spareshelf clears it once it is half an hour old."

	case strings.Contains(low, "append-only"), strings.Contains(low, "read-only"):
		return "This storage only lets this PC add to it, so that was refused. " +
			"Deleting there takes the maintenance key, which is set in Settings."

	case ownDrive(low) != "":
		return "This PC's drive " + ownDrive(low) + " is full, and Spareshelf needs some room there while it works. " +
			"Make some, then try again."

	case full(low):
		return "The storage is full. Free space there, or clean it up in Settings, which deletes old backups."

	case strings.Contains(low, noOther):
		return "The storage took nothing for half an hour, or this PC was asleep, so this was given up; " + triedAgain

	case Offline(low):
		return offlineNote + " This PC may be offline, or the storage may be switched off; " + triedAgain

	case onlyOnline(low):
		return "Some of what is needed is not on this PC but only online, in OneDrive or a service like it, and could " +
			"not be fetched. Look whether that is running, and this PC online; " + triedAgain

	case unanswered(low) && EndedEarly(low):
		return "The server hung up before anyone could sign in. It may have as many connections as it takes, " +
			"or only just be starting; " + triedAgain

	case unanswered(low):
		return "The storage could not be reached. This is usually the network, " +
			"or the other end being down; " + triedAgain

	case HungUp(low) && strings.Contains(low, ".your-storagebox.de"):
		return "The Storage Box hung up before anything could be done there. At Hetzner, “External reachability” " +
			"may be switched off for this login, or its password may have changed; " + triedAgain

	case HungUp(low):
		return "The server hung up before anything could be done there. It may be switched off, or no longer " +
			"take the key or password this PC has; " + triedAgain

	// Windows' own words for it are the ones below. These are a server's.
	case strings.Contains(low, "permission denied"):
		return notInThere

	case strings.Contains(low, "access is denied"):
		return "Windows refused access to a file. It may be open in another " +
			"program, or owned by another account."

	case strings.Contains(low, "context canceled"):
		return "The operation was cancelled before it finished."

	case strings.Contains(low, "context deadline"):
		return "The storage took too long to answer, so Spareshelf stopped waiting."
	}
	return ""
}

// triedAgain ends what is said of storage that may be back in a while. It is as true of
// an archive or a restore, which nothing starts again, as of a backup.
const triedAgain = "a scheduled run tries again by itself."

// SaidError is a failure with a sentence of its own that has to be told as well as the
// reason, such as that nothing was deleted. Explain would have only the reason.
type SaidError struct {
	Says string // in lower case, and without an end
	Err  error
}

func (e *SaidError) Error() string { return e.Says + ": " + e.Err.Error() }

func (e *SaidError) Unwrap() error { return e.Err }

// NotAllowed reports whether Windows does not let this user read a file.
func NotAllowed(msg string) bool { return strings.Contains(english(msg), "Access is denied") }

// InUse reports whether a file could not be read because another program has it open for
// itself, or a part of it.
func InUse(msg string) bool {
	return saysAny(strings.ToLower(english(msg)), "being used by another process", "another process has locked")
}

// offlineNote begins what Explain says of storage no way was found to.
const offlineNote = "The storage could not be found on the network."

// Offline reports whether a failure says only that no way to the storage was
// found from here, which is the state of the network and not of anything that
// was being backed up. It knows such a failure as restic puts it and as
// Explain does: what is recorded is the sentence, and the sentence was once
// not recognised, so a night without Wi-Fi counted as a folder failing.
func Offline(msg string) bool {
	return saysAny(strings.ToLower(english(msg)),
		"could not resolve hostname",
		"no such host",
		"name or service not known",
		"temporary failure in name resolution",
		"network is unreachable",
		"no route to host",
		"connection timed out",
		"network path was not found",
		// Windows' own words for some of these.
		"unreachable network",
		"unreachable host",
		"temporary error during hostname resolution",
		strings.ToLower(offlineNote))
}

// Unanswered reports whether a failure says that nothing answered where the
// storage should be: no way was found to it, or there was nobody at the end.
func Unanswered(msg string) bool { return unanswered(lasting(msg)) }

func unanswered(low string) bool {
	return Offline(low) || timedOut(low) || onlyOnline(low) || EndedEarly(low) && !strings.Contains(low, "permission denied") || saysAny(low,
		"connection refused",
		"connection reset",
		"i/o timeout",
		"handshake timeout",
		"timeout awaiting response headers",
		"request timeout",
		"client connection lost",
		// Windows' own words for the same.
		"actively refused it",
		"forcibly closed by the remote host",
		"did not properly respond",
		"connection was aborted",
		"refused the network connection",
		"network name cannot be found",
		"network name is no longer available",
		"cannot find the network path",
		"network location cannot be reached",
		"network resource or device is no longer available",
		"network is not present or not started",
		"network is busy",
		"unexpected network error",
		errNoAnswer.Error())
}

// onlyOnline reports whether Windows could not get at a file that is not on this PC, although
// its folder is. OneDrive and others like it take files off a PC to save space and fetch each
// one when it is opened, unless they are not running, or not online, or are told not to.
func onlyOnline(low string) bool {
	return saysAny(low, "cloud file provider", "cloud sync provider", "the cloud operation was", "access to the cloud file is denied")
}

// timedOut reports whether Windows waited in vain for another computer. It says the same of
// a drive in this PC, and that is a drive that is failing.
func timedOut(low string) bool {
	m := waited.FindStringSubmatch(low)
	return m != nil && (m[1] == "" || OnNetwork(m[1]))
}

// waited finds that, and the drive's letter if it is said of a file that is on one.
var waited = regexp.MustCompile(`(?:([a-z]:)\\[^:\n]*)?: the semaphore timeout period has expired`)

// EndedEarly reports whether ssh says that the connection ended before anyone was signed
// in. What answered was no SSH server, or one that has had enough for now.
func EndedEarly(msg string) bool { return endedEarly.MatchString(strings.ToLower(msg)) }

var endedEarly = regexp.MustCompile(`connection closed by .* port \d|kex_exchange_identification|banner exchange|bad packet length`)

// HungUp reports whether all a failure says is that the connection to an SSH
// server ended before anything was asked of the repository. ssh has said why,
// but restic is sometimes gone before it has passed that on.
func HungUp(msg string) bool {
	low := newServer.ReplaceAllString(strings.ToLower(msg), "")
	return strings.Contains(low, "unable to start the sftp session") && !strings.Contains(low, "subprocess ssh:")
}

// newServer is ssh on a server it meets for the first time, which is no reason for
// anything. It says that first, so it can be all that restic has passed on. The other is
// where it could not write that down.
var newServer = regexp.MustCompile(`subprocess ssh: (warning: permanently added \S+ \([^)]*\) to the list of known hosts` +
	`|failed to add the host to the list of known hosts \([^)]*\))\.?`)

// Dropped reports whether a failure says that a connection to a server was there and
// then ended. ssh, restic and Streams each have words of their own for that.
//
// restic does not make another one, so from there on every file it asks for is one it
// cannot get.
func Dropped(msg string) bool { return dropped.MatchString(lasting(msg)) }

// lasting is a failure in English and lower case, without what restic was told and asked for
// again: that may have gone well. Where it did not, restic says so on its own.
func lasting(msg string) string {
	return strings.ToLower(retryNotice.ReplaceAllString(english(msg), ""))
}

var (
	// signedOut is ssh on a connection that ended after the sign-in. It says
	// something else of one that ends before that.
	signedOut = regexp.MustCompile(`connection to \S+ closed by remote host`)
	// cutOff is that, or ssh when the network went. Of a server that hangs up it says any
	// of these, by whether it was reading or writing just then.
	cutOff  = regexp.MustCompile(signedOut.String() + `|client_loop: (send )?disconnect|read from remote host \S+:`)
	dropped = regexp.MustCompile(`(?m)` + cutOff.String() +
		// ssh, when nobody answers any more
		`|timeout, server \S+ not responding` +
		// restic, over SFTP and with an rclone at the other end
		`|ssh command exited|: connection lost(;|:|$)|rclone stdio connection already closed` +
		// a server that nobody behind it answers, like Streams without a session left
		`|http response \(50[234]\)|50[24] (bad gateway|gateway time-?out)`)
)

// LetGo reports whether a failure is a server that took the sign-in and then ended
// the connection, before anything had been asked of it as far as is known. Where restic,
// or Spareshelf itself, had no answer yet, it is that in any of ssh's words.
func LetGo(msg string) bool {
	low := lasting(msg)
	over := signedOut
	if saysAny(low, "unable to start the sftp session", "error talking http to rclone", "before the first answer") {
		over = cutOff
	}
	rest := over.ReplaceAllString(low, "")
	return rest != low && !dropped.MatchString(rest)
}

// busy reports whether a failure is storage that is there and cannot do it now. Providers
// with a great many customers say so now and then, and a PC that shares a folder with
// more others than it can.
//
// A MinIO server says it of what a broken drive has lost, too, which no waiting brings
// back.
func busy(msg string) bool {
	return saysAny(brokenDrive.ReplaceAllString(lasting(msg), ""), "service unavailable", "reduce your request rate",
		"encountered an internal error", "no more connections can be made to this remote computer")
}

var brokenDrive = regexp.MustCompile(`resource requested is un(read|writ)able, please reduce your request rate`)

// stays reports whether a failure is one that is still true a minute later: what was to be
// written to is write-protected or full.
func stays(msg string) bool {
	low := strings.ToLower(english(msg))
	return writeProtected(low) || full(low)
}

// OnlyReads reports whether a failure to store something is that this PC may only read what is
// in the storage, or that nobody can write to it.
func OnlyReads(msg string) bool {
	low := lasting(msg)
	return writeProtected(low) || noRight.MatchString(low) && !strings.Contains(low, "permission denied (")
}

func full(low string) bool {
	return saysAny(low, "no space left", "not enough space on the disk") || overQuota.MatchString(low)
}

func writeProtected(low string) bool { return saysAny(low, "write protected", "read-only file system") }

// aSwitch is what there is to do about a drive that is write-protected.
const aSwitch = "Memory cards and some USB sticks have a small switch for that. A drive without one may be failing: " +
	"copy what is on it to another."

var (
	// atLock is restic making a lock in storage, or taking one away, and putThere that or
	// anything else that it writes or deletes there.
	atLock   = regexp.MustCompile(`\b(save|remove)\(<lock/|` + noLock + `|` + errStuck.Error() + `|[\\/]locks[\\/][0-9a-f]+`)
	putThere = regexp.MustCompile(`\b(save|remove)\(<|` + atLock.String())
	// noRight is that whoever wants something may not have it.
	noRight = regexp.MustCompile(`access (is )?denied|permission[ _]denied|http response \(403\)`)
)

// Damaged reports whether a check found something wrong with what is stored.
// Any other failure of one means that it could not look.
//
// A connection that breaks in the middle leaves the check with files it could
// not read, and it counts them as damage too. One that was back at the second try
// is no such excuse: over the internet there is one in nearly every long check, and
// what was damaged would never have been said to be. What the check had found by the
// time the connection broke is as true as before.
func Damaged(msg string) bool {
	low := lasting(msg)
	if !saysAny(low, "repository contains errors", " is damaged: ") {
		return readFirst.MatchString(low)
	}
	before, _, _ := strings.Cut(low, " failed: ")
	return missing.MatchString(before) || wrong.MatchString(low) ||
		!unanswered(low) && !Dropped(low) && !busy(low) && refusedByStorage(low) == ""
}

var (
	// missing is a file that is not among those there. A check has all of them listed
	// first, and everything that it was not told of then is missing, so it only counts
	// where nothing had failed before.
	missing = regexp.MustCompile(`pack [0-9a-f]+: does not exist`)
	// wrong is one that is there, and is not what was stored.
	wrong = regexp.MustCompile(`unexpected file size|unexpected pack id|ciphertext verification failed|` + readFirst.String())
	// readFirst is that of a file which restic needs before it can do anything at all. Nor
	// does it get as far as summing up then. A lock is none of them: it is cleared away.
	readFirst = regexp.MustCompile(`<(index|snapshot|key)/[0-9a-f]+>\): invalid data returned`)
	// noRepair is what opens the storage, which restic cannot make anew out of the rest.
	noRepair = regexp.MustCompile(`<key/[0-9a-f]+>\): invalid data returned|config or key [0-9a-f]+ is damaged`)
	// beforeAll is everything that nothing at all goes without.
	beforeAll = regexp.MustCompile(readFirst.String() + `|` + noRepair.String())
)

// Unsound reports whether something did not come back from storage because of what is
// stored of it: that is not what was put there, or it is gone, or the disk it is on cannot
// read it. restic names what it was reading then. Otherwise it is this PC that could not
// write the file, or the storage as a whole; see OutOfReach.
//
// A backup that is not there at all has been removed, and says nothing of the others.
func Unsound(msg string) bool {
	return ofStored.MatchString(msg) && !OutOfReach(msg) && !NoSuchBackup(msg)
}

// Unopened reports whether the disk cannot read the file that says what the storage is. That
// one has no name of its own that Unsound could go by, and nothing opens without it.
func Unopened(msg string) bool {
	low := strings.ToLower(english(msg))
	return saysAny(low, "config file", "<config/", `\config: `) &&
		saysAny(low, "cyclic redundancy check", "i/o device error", "corrupted and unreadable")
}

// OfStorage reports whether a failure names something in storage that restic was at. Of a file
// here that it could not write it does not.
func OfStorage(msg string) bool { return ofStored.MatchString(msg) }

// OutOfReach reports whether a failure is one of the storage as a whole and not of one file
// in it: nobody answers, the connection broke off, it has too much to do, or it does not take
// the sign-in. The next file fails at that as well, and later all of them may come back.
func OutOfReach(msg string) bool {
	return away(msg) || busy(msg) || refusedByStorage(lasting(msg)) != ""
}

var (
	// ofStored is something in storage as restic names it, or something that its lists do
	// not have.
	ofStored = regexp.MustCompile(`<(data|tree|index|snapshot|key)/[0-9a-f]+>|config or key [0-9a-f]+ is damaged|` +
		`id [0-9a-f]+ not found in repository|Unknown blob [0-9a-f]+`)
	// packOf is the file in storage that restic was reading, or the beginning of its name.
	packOf = regexp.MustCompile(`from pack ([0-9a-f]{2})|<data/([0-9a-f]{2})[0-9a-f]*>\)`)
)

// PartOf is the part of what is stored that a check reads the file with which a failure is
// about, one of so many counted from one, or 0 where it names none.
//
// Which part a file is in goes by the first byte of its name. A block that did not come out
// right is not named after its file, but restic says from which it is.
func PartOf(msg string, parts int) int {
	m := packOf.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	first, err := strconv.ParseUint(m[1]+m[2], 16, 8)
	if err != nil {
		return 0
	}
	return int(first)%parts + 1
}

// FullHere reports whether restic had no room for a file that it was restoring. That is on
// the disk that the file goes to, whatever else the same words are said of.
func FullHere(msg string) bool {
	return !ofStored.MatchString(msg) &&
		saysAny(strings.ToLower(english(msg)), "not enough space on the disk", "no space left on device")
}

// ownDrive is the letter of the drive of this PC that had no room for something restic or
// Spareshelf needed there itself, or "" where it is no such thing that did not fit. restic puts
// each piece of what it stores together in the folder for temporary files before it sends it,
// and storage was called full, with room to spare, when C: was.
func ownDrive(low string) string {
	for _, m := range noRoomFor.FindAllStringSubmatch(low, -1) {
		if ownFile.MatchString(m[2]) || strings.HasPrefix(m[1]+m[2], strings.ToLower(os.TempDir())+`\`) {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

var (
	// noRoomFor finds a file that there was no room for, by the letter of its drive.
	noRoomFor = regexp.MustCompile(`\b([a-z]:)(\\[^:\n]*): (?:there is not enough space on the disk|no space left on device)`)
	ownFile   = regexp.MustCompile(`\\(restic-temp-|restic-check-cache-|\.?(spareshelf|filesync)-(restore|archive)-)`)
	// overQuota is storage saying that somebody has used up what they may have there. The word
	// alone can be in the name of a file.
	overQuota = regexp.MustCompile(`quota[^:;\n]{0,30}(exceeded|reached|full)|exceed[^:;\n]{0,30} quota|\bover (your |the |its )?quota`)
)

// NoSuchBackup reports whether storage has answered, and does not have the backup it was
// asked for.
func NoSuchBackup(msg string) bool { return noSuch.MatchString(english(msg)) && !OutOfReach(msg) }

// NotThere reports whether a failure says that something is not in storage, or not any more. It
// may be damage, and it is also how what a cleanup is just deleting looks from another PC.
func NotThere(msg string) bool { return notThere.MatchString(english(msg)) }

var (
	// noFile is what each kind of storage says of a file that it does not have.
	noFile = `(does not exist|doesn't exist|cannot find the file|no such file|object not found)`
	// noSuch is restic on a backup that was asked for by the beginning of its name, which is
	// none of those listed, or by all of it. Then restic goes straight for its file.
	noSuch   = regexp.MustCompile(`(?i)no matching id found|failed to load snapshot [0-9a-f]+: .*` + noFile)
	notThere = regexp.MustCompile(`(?i)` + noFile + `|not found in repository|unknown blob`)
)

func saysAny(low string, any ...string) bool {
	return slices.ContainsFunc(any, func(s string) bool { return strings.Contains(low, s) })
}

// Refused reports whether a failure is storage that does not take the login it was given,
// or not any more. A folder that a login may not go into is another matter.
func Refused(msg string) bool {
	return saysAny(strings.ToLower(msg), "permission denied (", "request signature we calculated does not match",
		"signature validation failed", "access key id you provided does not exist", "malformed access key id", "access denied")
}

// refusedByStorage says what storage has against being signed in to, from what
// it answered, in lower case, or "" when it said nothing of the kind.
//
// All of these used to come out as "Windows refused access to a file" or as
// the server's own words, and none said which of the things that were typed is
// the one to look at.
func refusedByStorage(low string) string {
	says := func(any ...string) bool { return saysAny(low, any...) }
	switch {
	case says(`exec: "ssh"`):
		return "Windows has no SSH here, which is how this storage is reached. Search for “Optional features” in " +
			"Windows' settings and add “OpenSSH Client” there. That takes an administrator."

	case says("remote host identification has changed", "host key verification failed"):
		return "The server that answers is not the one this PC knows by that name, so nothing was sent to it. " +
			"If it was replaced or set up again, take its old entry out of the file known_hosts in your .ssh " +
			"folder, then try again."

	// ssh then signs in without it, and the server refuses that.
	case says("unprotected private key file", "bad permissions"):
		return "Other accounts on this PC can read the key file, so ssh doesn't sign in with it. Copy it into the " +
			".ssh folder in your own user folder and use it from there, or have Spareshelf make a key."

	case says("permission denied ("):
		return "The server refused the sign-in. Check the user name and the password, or, where you sign in " +
			"with a key, that the key has been added on the server."

	case says("subsystem request failed"):
		return "The server let you in, but SFTP is turned off there. Turn it on in the server's own settings."

	case says("ssh_fx_permission_denied"):
		return notInThere

	case says("request signature we calculated does not match", "signature validation failed"):
		return "The storage refused the secret access key. Copy it again, all of it, or make a new key."

	case says("access key id you provided does not exist", "malformed access key id"):
		return "The storage does not know that access key ID. Check that it was copied whole, and that it " +
			"belongs to this provider."

	case says("specified bucket does not exist"):
		return "The storage has no bucket by that name. Check the name, or make the bucket on your provider's " +
			"own site first."

	case otherRegion.MatchString(low):
		return "The bucket is in another region: " + otherRegion.FindStringSubmatch(low)[1] + "."

	case says("must be addressed using the specified endpoint"):
		return "The bucket is not at this address. Copy the address your provider shows for the bucket itself."

	// This is all S3 says to most of what restic asks first, whatever is wrong.
	// Windows, about a file, says "Access is denied".
	case says("access denied"):
		return "The storage refused the key. Check the access key ID and the secret, the bucket's name, and that " +
			"this key may read and write in it."

	case says("gave http response to https client"):
		return "The server answers without encryption. If that is how you set it up, on your own network, write " +
			"http:// in front of its address."

	case says("certificate signed by unknown authority", "certificate is not valid", "certificate has expired",
		"certificate is valid for"):
		return "The server's certificate is not one this PC trusts, so nothing was sent to it."
	}
	return ""
}

const notInThere = "The server let you in, but not into that folder. Check the folder, and that this account may " +
	"write there."

// otherRegion is S3 naming the region it wants, in lower case.
var otherRegion = regexp.MustCompile(`region '[^']*' is wrong; expecting '([^']+)'`)

// exitErrorLine matches the JSON object restic writes to stderr on a fatal.
var exitErrorLine = regexp.MustCompile(`\{"message_type":"exit_error".*?\}`)

// Clean strips restic's machine output out of a human-readable message.
//
// restic writes its fatal as a JSON object on stderr, alongside the plain
// warnings. Both end up in the same string, so without this the interface shows
// a sentence with an object stapled to the end of it.
func Clean(msg string) string {
	// The object's own message is usually the better sentence, so keep it
	// rather than dropping the whole thing.
	msg = exitErrorLine.ReplaceAllStringFunc(msg, func(m string) string {
		what, _ := lastWords(m)
		return what
	})

	// restic repeats itself: the warning and the fatal often say the same thing
	// in different words. Collapse the duplication rather than showing both.
	msg = strings.ReplaceAll(msg, ": exit status 1", "")
	msg = strings.TrimPrefix(msg, "restic: ")
	msg = strings.Join(strings.Fields(msg), " ")
	return strings.TrimSpace(strings.Trim(msg, ":; "))
}

// lastWords is what the object has to say that restic ends with when it gives up, and ok
// whether line is one.
func lastWords(line string) (what string, ok bool) {
	var w wire
	if json.Unmarshal([]byte(line), &w) != nil || w.MessageType != "exit_error" {
		return "", false
	}
	// With what it did not expect, it adds where in restic that was.
	what, _, _ = strings.Cut(w.Message, "\ngithub.com/restic/")
	return strings.TrimPrefix(what, "Fatal: "), true
}

// rcloneNotice matches the informational lines rclone writes at its default
// log level. A Hetzner Storage Box's rclone writes one on every connection —
// `Config file "/home/.config/rclone/rclone.conf" not found - using defaults`
// — and restic passes it on as its own stderr, where it read as the error.
var rcloneNotice = regexp.MustCompile(`(?m)^(?:rclone: )?[0-9/]+ [0-9:.]+ NOTICE: .*(?:\r?\n|$)`)

// stderrText is restic's stderr as it belongs in an error message: without
// rclone's notices, with what its last line says in the place of that line, and trimmed.
//
// That line is JSON, and there a "<" is "\u003c". What went wrong is told by names such as
// "<index/548424cd02>", so storage that had lost what is read first of all was never said to
// be damaged.
func stderrText(s string) string {
	lines := strings.Split(rcloneNotice.ReplaceAllString(s, ""), "\n")
	for i, l := range lines {
		if what, ok := lastWords(l); ok {
			lines[i] = what
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
