// Package invite makes an invitation into a part of somebody's storage, and opens
// one that somebody was sent.
//
// It is a file, sealed with a code that is told apart from it. The file goes by
// mail or a messenger, where copies of it stay lying about, and what it holds is
// a login. Without the code nobody gets that out of it.
package invite

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/storage"
)

// Invitation is what somebody gives away, and to whom.
type Invitation struct {
	From, To string
	// LimitBytes is how much room there is.
	LimitBytes int64
	// Until is when it stops being taken.
	Until time.Time
	// Login is where the storage is and how to sign in. Nothing of it has been
	// tried yet when it comes out of a file.
	Login storage.Draft
}

const (
	// Extension is what the name of an invitation ends in.
	Extension = ".fsinvite"
	// Lasts is how long an invitation is taken.
	Lasts = 7 * 24 * time.Hour

	version = 1
	largest = 16 << 10
	groups  = 4       // of the code, 79 bits: far more than anybody can try out
	rounds  = 600_000 // for each code that is tried
)

// letter is the file. What is in it can be read by anyone, and says what to do
// with it to whoever opens it in an editor.
type letter struct {
	Spareshelf string `json:"filesync"`
	Version    int    `json:"version"`
	Note       string `json:"note"`
	Salt       []byte `json:"salt"`
	Nonce      []byte `json:"nonce"`
	Sealed     []byte `json:"sealed"`
}

const (
	kind = "invitation"
	note = "This is an invitation into a part of somebody's storage. Open it in Spareshelf: Settings, Add storage, " +
		"I have an invitation. Spareshelf asks for the code that whoever sent it will tell you."
)

// content is what is sealed. It is spelled out here, and nothing else is taken:
// what comes from another PC must not be able to say how things are done on this
// one. There is no key file in it, no setting and no command.
type content struct {
	From       string    `json:"from"`
	To         string    `json:"to"`
	LimitBytes int64     `json:"limitBytes"`
	Until      time.Time `json:"until"`

	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     string `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Region   string `json:"region,omitempty"`
	KeyID    string `json:"keyId,omitempty"`
	Folder   string `json:"folder,omitempty"`
	Secret   string `json:"secret"`
}

// The ways an invitation comes to nothing.
var (
	ErrNoInvitation = errors.New("That is not an invitation from Spareshelf.")
	ErrNewer        = errors.New("This invitation is from a newer Spareshelf. Install the newest version, then open it again.")
	ErrCode         = errors.New("That code does not open this invitation. Check it with whoever sent it to you.")
	ErrDamaged      = errors.New("This invitation opens, but what is in it makes no sense. Ask for a new one.")
)

// OverError is an invitation that is not taken any more.
type OverError struct {
	From  string
	Until time.Time
}

func (e *OverError) Error() string {
	return fmt.Sprintf("This invitation ran out on %s. Ask %s for a new one.", e.Until.Local().Format("2 January 2006"), e.From)
}

// New is an invitation as a file, and the code that opens it.
func New(i Invitation) (file []byte, code string, err error) {
	d := i.Login.Spelled()
	if err := Suits(d); err != nil {
		return nil, "", err
	}
	c := content{From: i.From, To: i.To, LimitBytes: i.LimitBytes, Until: i.Until.UTC().Truncate(time.Second),
		Kind: d.Kind, Path: strings.TrimSpace(d.Path), Host: strings.TrimSpace(d.Host), Port: strings.TrimSpace(d.Port),
		User: strings.TrimSpace(d.User), Endpoint: strings.TrimSpace(d.Endpoint), Bucket: strings.TrimSpace(d.Bucket),
		Region: strings.TrimSpace(d.Region), KeyID: strings.TrimSpace(d.KeyID), Folder: strings.TrimSpace(d.Folder),
		Secret: strings.Trim(d.Secret, "\r\n")} // a password may have a space at its end
	if err := c.check(); err != nil {
		return nil, "", err
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, "", err
	}
	l := letter{Spareshelf: kind, Version: version, Note: note, Salt: make([]byte, 16)}
	rand.Read(l.Salt)
	code = storage.MadeUp(groups)
	seal, err := cipherFor(code, l.Salt)
	if err != nil {
		return nil, "", err
	}
	l.Nonce = make([]byte, seal.NonceSize())
	rand.Read(l.Nonce)
	l.Sealed = seal.Seal(nil, l.Nonce, plain, l.outside())
	file, err = json.MarshalIndent(l, "", "  ")
	return append(file, '\n'), code, err
}

// Open is the invitation in a file. now is what time it is.
func Open(file []byte, code string, now time.Time) (Invitation, error) {
	var l letter
	if len(file) > largest || json.Unmarshal(bytes.TrimPrefix(file, []byte("\ufeff")), &l) != nil || l.Spareshelf != kind {
		return Invitation{}, ErrNoInvitation
	}
	if l.Version != version {
		return Invitation{}, ErrNewer
	}
	code, err := typed(code)
	if err != nil {
		return Invitation{}, err
	}
	if len(l.Salt) != 16 {
		return Invitation{}, ErrNoInvitation
	}
	seal, err := cipherFor(code, l.Salt)
	if err != nil {
		return Invitation{}, err
	}
	if len(l.Nonce) != seal.NonceSize() {
		return Invitation{}, ErrNoInvitation
	}
	plain, err := seal.Open(nil, l.Nonce, l.Sealed, l.outside())
	if err != nil {
		return Invitation{}, ErrCode
	}
	var c content
	strict := json.NewDecoder(bytes.NewReader(plain))
	strict.DisallowUnknownFields()
	if strict.Decode(&c) != nil || strict.Decode(new(any)) != io.EOF || c.check() != nil {
		return Invitation{}, ErrDamaged
	}
	if now.After(c.Until) {
		return Invitation{}, &OverError{From: c.From, Until: c.Until}
	}
	return Invitation{From: c.From, To: c.To, LimitBytes: c.LimitBytes, Until: c.Until, Login: c.login()}, nil
}

func (c content) login() storage.Draft {
	d := storage.Draft{Kind: c.Kind, Path: c.Path, Host: c.Host, Port: c.Port, User: c.User, Endpoint: c.Endpoint,
		Bucket: c.Bucket, Region: c.Region, KeyID: c.KeyID, Folder: c.Folder, Secret: c.Secret, Passed: true}
	d, _ = d.Before() // one without a folder is from FileSync
	return d
}

// check says why something is no invitation, whoever wrote it.
func (c content) check() error {
	if !storage.ShownName(c.From) || !storage.ShownName(c.To) {
		return errors.New("a name in it cannot be shown")
	}
	if c.LimitBytes < storage.MinSpace || c.LimitBytes > storage.MaxSpace {
		return errors.New("it gives no room that makes sense")
	}
	for _, s := range []string{c.Path, c.Host, c.Port, c.User, c.Endpoint, c.Bucket, c.Region, c.KeyID, c.Folder, c.Secret} {
		if len(s) > 1<<10 || hides(s) {
			return errors.New("something in it is no address and no login")
		}
	}
	return Suits(c.login())
}

// hides reports whether there is something in a text that nobody sees who reads it.
// It could make the rest look like something else.
func hides(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsFunc(s, func(c rune) bool { return !unicode.IsPrint(c) })
}

// userName is one that shows nothing but itself.
var userName = regexp.MustCompile(`^[\pL\pN._@+-]+$`)

// Suits says why nobody can be invited with a login, or nil. Whoever gets the
// invitation decides by what these fields look like, and then ssh, restic and a
// command on the recovery sheet get to see them.
func Suits(d storage.Draft) error {
	switch d.Kind {
	case storage.KindHetzner, storage.KindSFTP, storage.KindS3:
	default:
		return fmt.Errorf("nobody can be invited to storage of the kind %q", d.Kind)
	}
	if d.ByKey {
		return errors.New("an invitation cannot hold a key file")
	}
	r, err := d.Repo() // which looks at nothing but what is typed here
	if err != nil {
		return err
	}
	var bad []error
	wrong := func(field, msg string) { bad = append(bad, &storage.Problem{Field: field, Msg: msg}) }
	if r.Backend == "sftp" && !userName.MatchString(r.Account) {
		wrong("user", "An invitation takes a user name with letters, digits and . _ - @ + in it, and nothing else. "+
			"Make a login for them with a name like that.")
	}
	if hides(strings.TrimSpace(d.Folder)) {
		wrong("folder", "There is a character in that name that cannot be seen. Use another folder.")
	}
	if hides(strings.Trim(d.Secret, "\r\n")) {
		wrong("secret", "There is a character in that password that cannot be seen. Give them another one.")
	}
	return errors.Join(bad...)
}

// outside is what of the file is not sealed and still has to be as it was.
func (l letter) outside() []byte { return fmt.Appendf(nil, "filesync %s %d", l.Spareshelf, l.Version) }

func cipherFor(code string, salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, code, salt, rounds, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// typed is a code as it was made, however it was written down: in capitals,
// without the dashes, with spaces.
func typed(code string) (string, error) {
	var b strings.Builder
	n := 0
	for _, c := range strings.ToLower(code) {
		switch {
		case unicode.IsSpace(c), unicode.Is(unicode.Pd, c):
			continue
		case !strings.ContainsRune(storage.PasswordLetters, c):
			return "", fmt.Errorf("There is no “%c” in a code. Check it with whoever sent it to you.", c)
		}
		if n > 0 && n%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteRune(c)
		n++
	}
	if n != 4*groups {
		return "", fmt.Errorf("The code has %d letters and digits, and this is %d.", 4*groups, n)
	}
	return b.String(), nil
}
