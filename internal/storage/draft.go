package storage

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// The kinds of storage that can be added.
const (
	KindFolder  = "folder"  // on a drive, or on another computer in the network
	KindHetzner = "hetzner" // a Hetzner Storage Box
	KindSFTP    = "sftp"    // any server that is signed in to over SSH
	KindS3      = "s3"      // Amazon S3 and the many that speak its language
)

// Draft is storage as someone describes it, before it is Spareshelf's. Which of
// the fields count depends on Kind.
type Draft struct {
	Kind string `json:"kind"`

	// Path is a folder, on a drive or on another computer: "E:\", "\\nas\me".
	Path string `json:"path,omitempty"`

	// Host, Port and User are a server's. A Storage Box needs only the user,
	// which its address is made from. With ByKey the sign-in is with the key in
	// KeyFile, and otherwise with the password in Secret.
	Host    string `json:"host,omitempty"`
	Port    string `json:"port,omitempty"`
	User    string `json:"user,omitempty"`
	ByKey   bool   `json:"byKey,omitempty"`
	KeyFile string `json:"keyFile,omitempty"`

	// Endpoint, Bucket and Region are S3's, and KeyID the half of the access
	// key that is no secret.
	Endpoint string `json:"endpoint,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Region   string `json:"region,omitempty"`
	KeyID    string `json:"keyId,omitempty"`

	// Folder is where in the server's own folder, or in the bucket.
	Folder string `json:"folder,omitempty"`

	// Secret is what goes with the user or the key ID.
	Secret string `json:"secret,omitempty"`

	// Passed is a login that one person has made for another. It works without
	// what ssh is told on this PC: a server of somebody else's gets nothing of
	// that, and what whoever gives it away has set up there, the other one has not.
	Passed bool `json:"-"`
}

// Problem is what stands in the way of storage that someone is adding, in the
// words the page shows them.
type Problem struct {
	// Field is the thing they typed in that it is about, by its name in Draft,
	// or "" when it is about none in particular.
	Field string
	Msg   string
}

func (p *Problem) Error() string { return p.Msg }

func wrong(field, format string, args ...any) error {
	return &Problem{Field: field, Msg: fmt.Sprintf(format, args...)}
}

// Problems are all the ones an error has in it. Someone who left four fields
// empty is told so once, rather than of one field at a time.
func Problems(err error) []*Problem {
	if several, ok := err.(interface{ Unwrap() []error }); ok {
		var out []*Problem
		for _, e := range several.Unwrap() {
			out = append(out, Problems(e)...)
		}
		return out
	}
	var p *Problem
	if errors.As(err, &p) {
		return []*Problem{p}
	}
	return nil
}

// defaultFolder is where a repository goes on a server or in a bucket when
// nobody says otherwise.
const defaultFolder = "spareshelf"

// folderBefore is where it went while Spareshelf was called FileSync.
const folderBefore = "filesync"

// anywhere reports whether nobody has said in which folder of a server or a bucket. For a bucket
// that can stand behind its name, and behind the address, see s3.
func (d Draft) anywhere() bool {
	folder := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(d.Folder), `\`, "/"), "~/")
	if strings.Trim(folder, " ./") != "" || strings.Contains(folder, "..") { // which remoteFolder refuses
		return false
	}
	switch d.Kind {
	case KindHetzner, KindSFTP:
		return true
	case KindS3:
		if folder != "" {
			return true
		}
		bucket := strings.Trim(strings.TrimSpace(d.Bucket), "/")
		if bucket == "" {
			_, at, plain := strings.Cut(strings.TrimSpace(d.Endpoint), "://")
			if !plain {
				at = strings.TrimSpace(d.Endpoint)
			}
			_, bucket, _ = strings.Cut(at, "/")
		}
		return !strings.Contains(strings.Trim(bucket, "/"), "/")
	}
	return false
}

// Spelled is a draft that leads to the same place and says so by itself, for one that is kept or
// sent to somebody else. A version of this program with another defaultFolder takes it as it is meant.
func (d Draft) Spelled() Draft {
	if d.anywhere() {
		d.Folder = defaultFolder
	}
	return d
}

// Before is where a draft led that says nothing of a folder, as FileSync took it.
func (d Draft) Before() (Draft, bool) {
	if !d.anywhere() {
		return d, false
	}
	d.Folder = folderBefore
	return d, true
}

// Repo is the repository a draft describes: its address, the options restic
// needs to reach it, and who this PC is to it. It has no name yet, and holds
// nothing secret. Only what was typed is looked at, except for a folder, where
// what is in it decides where exactly the repository goes.
func (d Draft) Repo() (config.Repo, error) {
	var r config.Repo
	var err error
	switch d.Kind {
	case KindFolder:
		r, err = d.folder()
	case KindHetzner:
		r, err = d.hetzner()
	case KindSFTP:
		r, err = d.sftp()
	case KindS3:
		r, err = d.s3()
	default:
		return r, fmt.Errorf("there is no kind of storage called %q", d.Kind)
	}
	if err != nil {
		return config.Repo{}, err
	}
	r.Backend = config.BackendOf(r.URL)
	return r, nil
}

func (d Draft) secret() string { return typed(d.Secret, d.Kind == KindS3) }

// SameLogin reports whether whoever has the one login gets in with the other as well: it is
// the same name, or key, with the same secret. The address does not count, since a server can
// have several.
func (d Draft) SameLogin(o Draft) bool {
	if d.Kind == KindFolder || o.Kind == KindFolder { // which Windows opens
		return false
	}
	one, err := d.Repo()
	if err != nil {
		return false
	}
	other, err := o.Repo()
	return err == nil && one.Account != "" && one.Account == other.Account && d.secret() == o.secret()
}

// Typed is what was typed for the secret that goes with a repository's account.
func Typed(r config.Repo, secret string) string {
	return typed(secret, config.BackendOf(r.URL) == "s3")
}

// typed is a secret without what comes along with a paste. A server's password
// may have a space at its end, and an S3 key has none.
func typed(secret string, s3 bool) string {
	if s3 {
		return strings.TrimSpace(secret)
	}
	return strings.Trim(secret, "\r\n")
}

// boxHost is what a Storage Box's user name is followed by in its address.
const boxHost = ".your-storagebox.de"

// boxUser is the name of a Storage Box or of one of its sub-accounts.
var boxUser = regexp.MustCompile(`^u\d+(-sub\d+)?$`)

func (d Draft) hetzner() (config.Repo, error) {
	user := strings.ToLower(strings.TrimSpace(d.User))
	if _, host, ok := strings.Cut(user, "@"); ok {
		user = host
	}
	user = strings.TrimSuffix(user, boxHost) // the address will do as well
	if !boxUser.MatchString(user) {
		return config.Repo{}, wrong("user", "A Storage Box's user name is a u and a number, such as u123456, "+
			"or u123456-sub1 for a sub-account. Hetzner shows it beside the box.")
	}
	// 22 and not 23, where Hetzner has its fuller SSH: that one is off until
	// someone finds the setting, and this one never is.
	d.User, d.Host, d.Port = user, user+boxHost, "22"
	return d.sftp()
}

// sshOptions are what every connection ssh makes for a repository is told.
//
// A server is taken for what it says it is the first time and has to be the
// same one from then on. What follows is so that ssh gives up, rather than waits,
// when the other end is gone: nobody sits in front of a backup. The last ones turn
// off what someone may have on for every server there is. A backup needs none of
// it, and it would let that server use this PC's keys, or its network.
//
// There is no ConnectTimeout among them. With one, the ssh that Windows brings takes
// an address that refuses it for one it is connected to, and never tries the next. A
// server at home often has two, and lets people in by the older kind alone. Windows
// itself gives up on an address that does not answer, after half a minute. That
// leaves a server that takes the connection and never says a word: package remote has
// a limit for it, and the app stops a backup that gets nowhere.
//
// Replaceable, because a test must not add its servers to the ones this PC
// knows.
var sshOptions = "-o StrictHostKeyChecking=accept-new " +
	"-o ServerAliveInterval=30 -o ServerAliveCountMax=6 " +
	"-o ForwardAgent=no -o ForwardX11=no -o ClearAllForwardings=yes -o PermitLocalCommand=no"

// hostName is an address in the letters that addresses have. In others there can
// be one that looks the same as a server someone knows.
var hostName = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]+$`)

func (d Draft) sftp() (config.Repo, error) {
	host, port, user := strings.TrimSpace(d.Host), strings.TrimSpace(d.Port), strings.TrimSpace(d.User)
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	host = strings.TrimRight(host, "/")
	if u, h, ok := strings.Cut(host, "@"); ok {
		host = h
		if user == "" {
			user = u
		}
	}
	other := "" // the port that goes with the address, where Port has one that is not it
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		switch {
		case p == "", p == port:
		case port == "", port == "22": // which stands there before anybody has typed
			port = p
		default:
			other = p
		}
	}
	host = strings.Trim(host, "[]")

	var bad []error
	switch {
	case host == "":
		bad = append(bad, wrong("host", "Type the server's address, such as nas.local or 192.168.1.20."))
	case !hostName.MatchString(host), strings.HasPrefix(host, "-"):
		bad = append(bad, wrong("host", "That is not a server's address. It looks like nas.local or 192.168.1.20."))
	}
	if port == "" {
		port = "22"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		bad = append(bad, wrong("port", "A port is a number from 1 to 65535. It is 22 unless the server was set up otherwise."))
	} else if other != "" {
		bad = append(bad, wrong("port", "The address has another port in it, %s. Take the wrong one of the two out.", other))
	}
	switch {
	case user == "":
		bad = append(bad, wrong("user", "Type the user name you sign in to the server with."))
	case strings.HasPrefix(user, "-"):
		bad = append(bad, wrong("user", "A user name cannot begin with a dash."))
	}

	args := sshOptions
	if d.Passed {
		args = "-F none " + args
	}
	r := config.Repo{}
	if d.ByKey {
		key := strings.Trim(strings.TrimSpace(d.KeyFile), `"`)
		bad = append(bad, checkKey(key))
		// No other key, even one ssh would try by itself: what works while
		// someone is looking has to be what works in the night.
		args += " -o BatchMode=yes -o IdentitiesOnly=yes -i " + restic.Quoted(key)
	} else {
		if d.secret() == "" {
			bad = append(bad, wrong("secret", "Type the password that goes with %s.", cmp.Or(user, "that name")))
		}
		r.Account = user
		args += " -o PubkeyAuthentication=no -o PreferredAuthentications=password,keyboard-interactive " +
			"-o NumberOfPasswordPrompts=1"
	}
	folder, err := remoteFolder(d.Folder)
	if err := errors.Join(append(bad, err)...); err != nil {
		return config.Repo{}, err
	}
	// restic takes one slash after the server for the folder the user starts
	// in, and a second for the top of the server.
	at := url.URL{Scheme: "sftp", User: url.User(user), Host: net.JoinHostPort(host, port), Path: "/" + folder}
	r.URL, r.Options = at.String(), []string{"sftp.args=" + args}
	return r, nil
}

// remoteFolder is a folder on a server as restic takes it.
func remoteFolder(folder string) (string, error) {
	folder = strings.TrimSpace(strings.ReplaceAll(folder, `\`, "/"))
	folder = strings.TrimPrefix(folder, "~/") // the user's own folder is where it starts out
	top := strings.HasPrefix(folder, "/")
	var parts []string
	for part := range strings.SplitSeq(folder, "/") {
		switch part {
		case "", ".":
		case "..", "~":
			return "", wrong("folder", "Write the folder out in full, without %q.", part)
		default:
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return defaultFolder, nil
	}
	folder = strings.Join(parts, "/")
	if top {
		folder = "/" + folder
	}
	return folder, nil
}

var (
	// bucketName is what restic takes for one. It asks for any other over and
	// over, as if the storage had refused it.
	bucketName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,61}[A-Za-z0-9]$`)
	regionName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,60}$`)
	// accessKey is either half of one. Providers make them of these.
	accessKey = regexp.MustCompile(`^[!-~]+$`)
)

func (d Draft) s3() (config.Repo, error) {
	endpoint, bucket := strings.TrimSpace(d.Endpoint), strings.Trim(strings.TrimSpace(d.Bucket), "/")
	scheme := "https://"
	if s, rest, ok := strings.Cut(endpoint, "://"); ok {
		endpoint = rest
		if strings.EqualFold(s, "http") {
			scheme = "http://"
		}
	}
	// Some providers show the address with the bucket at the end.
	endpoint, path, _ := strings.Cut(endpoint, "/")
	if path = strings.Trim(path, "/"); bucket == "" {
		bucket = path
	}
	folder := d.Folder
	if b, rest, ok := strings.Cut(bucket, "/"); ok {
		bucket = b
		if strings.TrimSpace(folder) == "" {
			folder = rest
		}
	}
	key := strings.TrimSpace(d.KeyID)

	var bad []error
	switch {
	case endpoint == "":
		bad = append(bad, wrong("endpoint", "Type the address your provider gives for S3, such as s3.eu-central-1.amazonaws.com."))
	case !hostName.MatchString(endpoint) || !strings.ContainsAny(endpoint, ".:") && endpoint != "localhost":
		bad = append(bad, wrong("endpoint", "That is not an address. It looks like s3.eu-central-1.amazonaws.com."))
	}
	switch {
	case bucket == "":
		bad = append(bad, wrong("bucket", "Type the name of the bucket the backups go into."))
	case !bucketName.MatchString(bucket):
		bad = append(bad, wrong("bucket", "A bucket's name is 3 to 63 letters, digits, dots and hyphens. Copy it as your provider shows it."))
	}
	switch {
	case key == "":
		bad = append(bad, wrong("keyId", "Type the access key's ID, the shorter of its two halves."))
	case !accessKey.MatchString(key):
		bad = append(bad, wrong("keyId", "An access key's ID has only plain letters, digits and signs in it, and no spaces. Copy it again."))
	}
	switch {
	case d.secret() == "":
		bad = append(bad, wrong("secret", "Type the secret access key. Providers show it once, when the key is made."))
	case !accessKey.MatchString(d.secret()):
		bad = append(bad, wrong("secret", "A secret access key has only plain letters, digits and signs in it, and no spaces. Copy it again."))
	}
	region := strings.TrimSpace(d.Region)
	if region != "" && !regionName.MatchString(region) {
		bad = append(bad, wrong("region", "A region is one word, such as eu-central-1. Leave this empty if your provider names none."))
	}
	folder, err := remoteFolder(folder)
	if err := errors.Join(append(bad, err)...); err != nil {
		return config.Repo{}, err
	}
	r := config.Repo{
		URL:     "s3:" + scheme + strings.ToLower(endpoint) + "/" + bucket + "/" + strings.TrimPrefix(folder, "/"),
		Account: key,
	}
	if region != "" {
		r.Options = []string{"s3.region=" + region}
	}
	return r, nil
}
