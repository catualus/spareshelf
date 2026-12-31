package storage

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
)

// Terms is what somebody who gave a part of their storage away says about it.
//
// It is in a file beside the backups, and that one counts. The owner can then
// change the size without another invitation, and whoever has only their recovery
// sheet left still finds out how much room they have, and from whom.
type Terms struct {
	Version int `json:"version"`
	// ID is what the owner knows this space again by. Its address is no help there: a
	// login that was deleted can be made once more, for somebody else.
	ID         string `json:"id,omitempty"`
	Owner      string `json:"owner"`
	LimitBytes int64  `json:"limitBytes"`
	// Stopped is that nothing more may be stored in it, and TakenBack that what was in it
	// is deleted.
	Stopped   bool `json:"stopped,omitempty"`
	TakenBack bool `json:"takenBack,omitempty"`
}

const (
	// TermsFile is what the file is called. restic looks at nothing by that name. It is from when
	// Spareshelf was called FileSync, which may still be what the other side has.
	TermsFile    = "filesync-space.json"
	termsVersion = 1
	termsMost    = 4 << 10
)

// NewTerms is what an owner says of a space they give away.
func NewTerms(owner string, limit int64) (Terms, error) {
	t := Terms{Version: termsVersion, ID: newID(), Owner: strings.TrimSpace(owner), LimitBytes: limit}
	if err := t.check(); err != nil {
		return Terms{}, err
	}
	return t, nil
}

func newID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// check is what is wrong with terms, for whoever is making them.
func (t Terms) check() error {
	var bad []error
	if !ShownName(t.Owner) {
		bad = append(bad, wrong("owner", "Type your name, so that they know whose storage it is. Up to %d characters.", longestName))
	}
	if t.LimitBytes < MinSpace || t.LimitBytes > MaxSpace {
		bad = append(bad, wrong("limit", "Type how much room they get, from 1 GiB up."))
	}
	return errors.Join(bad...)
}

// ClosedError is somebody else's storage where nothing more may be stored, because its
// owner says so. It is no failure of the storage, and trying again helps nobody.
type ClosedError struct {
	Owner string
	// TakenBack is that they deleted what was in it as well.
	TakenBack bool
}

func (e *ClosedError) Error() string {
	if e.TakenBack {
		return fmt.Sprintf("%s has taken back the space they gave you, and the backups in it are deleted. Add other storage, "+
			"and back up there.", e.Owner)
	}
	return fmt.Sprintf("%s has stopped the space they gave you, so nothing more can be stored in it. What is in it already "+
		"can still be restored. Ask them about it, or back up to other storage.", e.Owner)
}

// closed is why nothing may be stored under these terms, or nil.
func (t Terms) closed() error {
	if t.Stopped || t.TakenBack {
		return &ClosedError{Owner: t.Owner, TakenBack: t.TakenBack}
	}
	return nil
}

// shut is why no backups can be begun under these terms, for whoever wants to, or nil.
func (t Terms) shut() error {
	switch {
	case t.TakenBack:
		return wrong("", "%s has taken this space back. Ask them for another one.", t.Owner)
	case t.Stopped:
		return wrong("", "%s has stopped this space, so nothing can be stored in it. Ask them about it.", t.Owner)
	}
	return nil
}

// MinSpace and MaxSpace are how small and how large a space can be made. What
// Spareshelf itself keeps beside the backups would fill a smaller one.
const (
	MinSpace = 1 << 30
	MaxSpace = 1 << 50
)

// ShownName reports whether a name that came from somebody else can be put in a
// sentence as it is. Letters that turn the direction of writing around could make
// the rest of it read as something else.
func ShownName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= longestName &&
		!strings.ContainsFunc(name, func(c rune) bool { return !unicode.IsPrint(c) })
}

const longestName = 60

// readTerms are the terms in a folder, or nil without any that can be used.
func readTerms(ctx context.Context, f remote.Folder) (*Terms, error) {
	data, err := f.Read(ctx, TermsFile, termsMost)
	switch {
	case errors.Is(err, remote.ErrTooLarge):
		return nil, nil
	case err != nil:
		// Asked for something that is not there, S3 storage may say that it is not
		// allowed. And whoever can write there can have put a folder in its place.
		return nil, refusal(err)
	}
	var t Terms
	if json.Unmarshal(data, &t) != nil || t.Version != termsVersion || len(t.ID) > 64 || t.check() != nil {
		return nil, nil
	}
	return &t, nil
}

func (t Terms) write(ctx context.Context, f remote.Folder) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return f.Write(ctx, TermsFile, data)
}

// Held is how much of their storage somebody else's repository takes up, and how
// much of it there may be. Everything in its folder counts, and not only what
// restic knows of: a backup that was cut off leaves a part behind that is in no
// snapshot, and it takes up room like any other.
func Held(ctx context.Context, r config.Repo, repo *restic.Repo) (held int64, terms Terms, err error) {
	f, terms, err := lentFiles(ctx, r, repo)
	if err != nil {
		return 0, Terms{}, err
	}
	defer f.Close()
	if held, err = remote.Size(ctx, f); err != nil {
		return 0, Terms{}, err
	}
	return held, terms, nil
}

// WhyGone is err, or that the owner of the storage has taken it back, where that is what
// they say there. restic only finds that there is no repository.
func WhyGone(ctx context.Context, r config.Repo, repo *restic.Repo, err error) error {
	if closed, ok := errors.AsType[*ClosedError](err); ok && closed.TakenBack {
		return closed // it has been asked already
	}
	if err == nil || r.LentBy == "" || restic.Unanswered(err.Error()) {
		return err
	}
	if terms, terr := lentTerms(ctx, r, repo); terr == nil && terms.TakenBack {
		return terms.closed()
	}
	return err
}

// Lost reports whether the backups in somebody else's storage are gone because its owner
// took it back. They say so before anything is deleted, and as long as the backups open,
// they are still backups.
func Lost(ctx context.Context, r config.Repo, repo *restic.Repo) bool {
	if terms, err := lentTerms(ctx, r, repo); err != nil || !terms.TakenBack {
		return false
	}
	found, err := repo.Look(ctx)
	return err == nil && found != restic.FoundOpen
}

// lentFiles opens the folder of a repository in somebody else's storage, and reads what
// they say of it. Where that is gone, it is as the settings have it.
func lentFiles(ctx context.Context, r config.Repo, repo *restic.Repo) (remote.Folder, Terms, error) {
	f, err := filesOf(ctx, repo)
	if err != nil {
		return nil, Terms{}, err
	}
	said, err := readTerms(ctx, f)
	switch {
	case err != nil:
	case said == nil:
		said = &Terms{Version: termsVersion, Owner: r.LentBy, LimitBytes: r.LimitBytes}
	case said.ID != "" && r.LentID != "" && said.ID != r.LentID:
		// The place was given away once more, to this person or somebody else, and it has
		// to be empty for that. Whoever wasn't here in between was never told.
		var found restic.Found
		if found, err = repo.Look(ctx); err == nil && found != restic.FoundOpen {
			said = &Terms{Version: termsVersion, Owner: r.LentBy, LimitBytes: r.LimitBytes, TakenBack: true}
		}
	}
	if err != nil {
		f.Close()
		return nil, Terms{}, err
	}
	return f, *said, nil
}

func lentTerms(ctx context.Context, r config.Repo, repo *restic.Repo) (Terms, error) {
	f, terms, err := lentFiles(ctx, r, repo)
	if err != nil {
		return Terms{}, err
	}
	f.Close()
	return terms, nil
}

// room is what restic.Repo asks before each backup into somebody else's storage.
//
// It looks at every file there, so what was left half sent goes on the way. A large
// backup takes many evenings, and with what each of them leaves behind there would
// in the end be no room for the rest of it.
func room(r config.Repo, repo *restic.Repo) restic.RoomFunc {
	return func(ctx context.Context) (limit, held int64, err error) {
		f, terms, err := lentFiles(ctx, r, repo)
		if err != nil {
			return 0, 0, err
		}
		defer f.Close()
		if err := terms.closed(); err != nil {
			return 0, 0, err
		}
		held, err = sweep(ctx, f)
		return terms.LimitBytes, held, err
	}
}

// lender is what restic.Repo asks while something is being stored there.
func lender(r config.Repo, repo *restic.Repo) restic.LentFunc {
	return func(ctx context.Context) (restic.Word, error) {
		terms, err := Said(ctx, r, repo)
		if err != nil {
			return restic.Word{}, err
		}
		return restic.Word{Closed: terms.closed(), Over: terms.TakenBack, Limit: terms.LimitBytes}, nil
	}
}

// Said is what whoever lent this PC a storage says of it now. It reads their note and counts
// nothing, so it can be asked often.
func Said(ctx context.Context, r config.Repo, repo *restic.Repo) (Terms, error) {
	ctx, done := context.WithTimeoutCause(ctx, lenderWait, errors.New("the storage took too long to answer"))
	defer done()
	terms, err := within(ctx, func() (Terms, error) { return lentTerms(ctx, r, repo) })
	if err != nil {
		return Terms{}, cmp.Or(context.Cause(ctx), err)
	}
	return terms, nil
}

// lenderWait is how long an answer to that may take. It is replaceable, so that a test
// needs no minute.
var lenderWait = time.Minute

// within is what do comes to, or that ctx is over. Windows goes on waiting for a NAS that
// went away, whatever ctx says, and whoever stops a backup would have to wait with it.
func within[T any](ctx context.Context, do func() (T, error)) (T, error) {
	type result struct {
		is  T
		err error
	}
	came := make(chan result, 1)
	go func() {
		is, err := do()
		came <- result{is, err}
	}()
	select {
	case r := <-came:
		return r.is, r.err
	case <-ctx.Done():
		var none T
		return none, context.Cause(ctx)
	}
}

// filesOf opens the folder that a repository is in, without restic.
func filesOf(ctx context.Context, repo *restic.Repo) (remote.Folder, error) {
	switch kind := config.BackendOf(repo.URL); kind {
	case "local":
		return remote.Here(config.Repo{URL: repo.URL}.Folder()), nil
	case "sftp":
		at, err := sshTo(repo)
		if err != nil {
			return nil, err
		}
		s, err := at.SSH.Files(ctx)
		if err != nil {
			return nil, err
		}
		return s.In(at.dir), nil
	case "s3":
		at, err := s3To(repo)
		if err != nil {
			return nil, err
		}
		return at.In(at.bucket, at.dir), nil
	default:
		return nil, fmt.Errorf("Spareshelf has no way to count what is in storage of the kind %q", kind)
	}
}

// onSSH is a repository on a server, as restic would get at it.
type onSSH struct {
	remote.SSH
	host, port, user, dir string
	name                  string // what its owner calls it, where that matters
}

// sshTo is how restic reaches a repository on a server. It has to be the same
// server, login and settings: what counts and what is tested is what restic uses.
func sshTo(repo *restic.Repo) (onSSH, error) {
	var at onSSH
	if rest, ok := strings.CutPrefix(repo.URL, "sftp://"); ok {
		u, err := url.Parse("sftp://" + rest)
		if err != nil {
			return at, fmt.Errorf("the address %s cannot be read", repo.URL)
		}
		at.host, at.port, at.user = u.Hostname(), u.Port(), u.User.Username()
		at.dir = strings.TrimPrefix(u.Path, "/") // one slash for where the login starts, two for the top
	} else {
		who, dir, _ := strings.Cut(strings.TrimPrefix(repo.URL, "sftp:"), ":")
		at.host, at.dir = who, dir
		if n := strings.LastIndex(who, "@"); n >= 0 {
			at.user, at.host = who[:n], who[n+1:]
		}
	}
	if at.host == "" || at.dir == "" {
		return at, fmt.Errorf("the address %s names no server or no folder", repo.URL)
	}
	at.dir = path.Clean(at.dir)
	at.Args = []string{at.host}
	if at.port != "" {
		at.Args = append(at.Args, "-p", at.port)
	}
	if at.user != "" {
		at.Args = append(at.Args, "-l", at.user)
	}
	for _, o := range repo.Options {
		name, value, _ := strings.Cut(o, "=")
		switch name {
		case "sftp.args":
			more, err := restic.Words(value)
			if err != nil {
				return at, fmt.Errorf("the option sftp.args of this storage cannot be used: %w", err)
			}
			at.Args = append(at.Args, more...)
		case "sftp.command":
			return at, errors.New("this storage is reached with a command of its own, which Spareshelf cannot take apart")
		}
	}
	if repo.Account == nil {
		return at, nil
	}
	who, err := repo.Account()
	if err != nil {
		return at, err
	}
	at.Env, err = who.Env("sftp")
	return at, err
}

// onS3 is a repository in a bucket.
type onS3 struct {
	*remote.S3
	bucket, dir string
}

// same reports whether two of them are in the same place, whatever key each has.
func (at onS3) same(o onS3) bool {
	return strings.EqualFold(at.Endpoint, o.Endpoint) && at.bucket == o.bucket && at.dir == o.dir
}

func s3To(repo *restic.Repo) (onS3, error) {
	at := onS3{S3: &remote.S3{}}
	rest := strings.TrimPrefix(strings.TrimPrefix(repo.URL, "s3:"), "//")
	scheme := "https"
	if s, r, ok := strings.Cut(rest, "://"); ok {
		scheme, rest = s, r
	}
	host, rest, _ := strings.Cut(rest, "/")
	at.bucket, at.dir, _ = strings.Cut(rest, "/")
	if host == "" || at.bucket == "" {
		return at, fmt.Errorf("the address %s names no bucket", repo.URL)
	}
	at.Endpoint = scheme + "://" + host
	for _, o := range repo.Options {
		if v, ok := strings.CutPrefix(o, "s3.region="); ok {
			at.Region = v
		}
	}
	if repo.Account == nil {
		return at, errors.New("this storage was set up by hand, without an access key that Spareshelf knows of")
	}
	who, err := repo.Account()
	if err != nil {
		return at, err
	}
	at.Key, at.Secret = who.Name, who.Secret
	return at, nil
}

// begin is restic's init without the names of this PC and its user, which it writes
// into the key's file in the clear, for whoever owns the storage or finds the drive
// to read. Storage that keeps older versions would keep that file even once it was
// replaced. So the repository is made here first, and what goes out is a config and
// a key that names nobody.
//
// lent is storage of somebody else's, who has to be able to see how much is in it.
//
// There are S3 providers that restic knows how to talk to and Spareshelf does not. One's own
// storage there is made by restic after all, names and all.
func begin(ctx context.Context, repo *restic.Repo, lent bool) error {
	tmp, err := os.MkdirTemp("", "spareshelf-new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	at := filepath.Join(tmp, "space")
	here := &restic.Repo{Binary: repo.Binary, URL: at, Backend: "local", Password: repo.Password,
		CacheDir: filepath.Join(tmp, "cache")}
	if err := here.Init(ctx); err != nil {
		return err
	}
	named, err := os.ReadDir(filepath.Join(at, "keys"))
	if err != nil {
		return err
	}
	if err := here.AddKey(ctx, "pc", "me"); err != nil {
		return err
	}
	keys, err := os.ReadDir(filepath.Join(at, "keys"))
	if err != nil {
		return err
	}
	keys = slices.DeleteFunc(keys, func(k fs.DirEntry) bool {
		return slices.ContainsFunc(named, func(n fs.DirEntry) bool { return n.Name() == k.Name() })
	})
	if len(keys) != 1 {
		return errors.New("restic did not make the key it was asked for")
	}

	to, err := filesOf(ctx, repo)
	if err != nil {
		return err
	}
	defer to.Close()
	if lent {
		return putThere(ctx, to, at, keys[0].Name())
	}
	err = putThere(ctx, remote.Private(to), at, keys[0].Name())
	if _, no := errors.AsType[*remote.S3Error](err); !no || refusal(err) != nil || errors.Is(err, fs.ErrNotExist) {
		return err
	}
	log.Printf("storage: only restic can set this one up, and the PC's name will be in it: %v", err)
	if err := clearKeys(ctx, to); err != nil && !errors.As(err, new(*remote.S3Error)) {
		return err
	}
	return repo.Init(ctx)
}

// putThere writes the config and one key of the repository at here to storage that has none.
func putThere(ctx context.Context, to remote.Folder, here, key string) error {
	// Another PC with the same invitation may have been quicker.
	if made, used, err := begun(ctx, to); err != nil {
		return err
	} else if made {
		return ErrTaken
	} else if used {
		return errNoConfig
	}
	// A try that was cut off has left its key, and restic would open that one.
	if err := clearKeys(ctx, to); err != nil {
		return err
	}
	for _, folder := range []string{"data", "index", "keys", "locks", "snapshots"} {
		if err := to.Mkdir(ctx, folder); err != nil {
			return err
		}
	}
	for _, name := range []string{"keys/" + key, "config"} { // with the config, there is a repository
		data, err := os.ReadFile(filepath.Join(here, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		if err := to.Write(ctx, name, data); err != nil {
			return err
		}
	}
	return nil
}

// begun is what is in the folder of a repository: made is that there is one, by
// the file that restic goes by, and used that there are backups, with that file or
// without it. Where it is missing, their keys are all that could still open them.
func begun(ctx context.Context, f remote.Folder) (made, used bool, err error) {
	list := func(name string) []remote.Entry {
		in, e := f.List(ctx, name)
		if e != nil && !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
		return in
	}
	for _, e := range list("") {
		made = made || e.Name == "config" && !e.Dir && e.Size > 0
	}
	// Somebody's own folder may be called that too.
	used = slices.ContainsFunc(append(list("snapshots"), list("index")...), resticMade)
	return made, used, err
}

// unused reports a repository that nothing was ever stored in, and nothing is being stored in
// right now: a first backup is in no list until its end. One that does not say is in use.
func unused(ctx context.Context, f remote.Folder) bool {
	if made, used, err := begun(ctx, f); !made || used || err != nil {
		return false
	}
	locks, err := f.List(ctx, "locks")
	return len(locks) == 0 && (err == nil || errors.Is(err, fs.ErrNotExist))
}

const noConfig = "There are backups there, and the file that goes with them is missing. Nothing was changed. "

var (
	errNoConfig     = wrong("", noConfig+"Choose another folder for new ones.")
	errNoConfigLent = wrong("", noConfig+"Ask whoever gave you the space for another one.")
)

// noConfigYet is what restic says of a config that cutOff is about.
const noConfigYet = "config file has zero size"

// cutOff reports a config with nothing in it, which is what a try leaves that
// ended while it was being written. To restic it is a damaged one, and nothing
// could ever be made there again. So clear takes it away, and first the key that was
// written before it, next to which restic makes nothing either.
func cutOff(ctx context.Context, repo *restic.Repo, clear bool) bool {
	f, err := filesOf(ctx, repo)
	if err != nil {
		return false
	}
	defer f.Close()
	in, err := f.List(ctx, "")
	if err != nil || !slices.ContainsFunc(in, func(e remote.Entry) bool {
		return e.Name == "config" && !e.Dir && e.Size == 0
	}) {
		return false
	}
	if made, used, err := begun(ctx, f); made || used || err != nil {
		return false
	}
	if !clear {
		return true
	}
	return clearKeys(ctx, f) == nil && f.Remove(ctx, "config") == nil
}

var resticName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// resticMade reports a file called as restic calls its keys, its lists and its backups.
func resticMade(e remote.Entry) bool { return !e.Dir && resticName.MatchString(e.Name) }

// clearKeys takes away the keys that a try has left which was cut off. Nothing else goes: on
// a drive of somebody's own, a folder called keys can have anything in it. Nor does a key go
// that there is data for, which nothing else would ever open.
func clearKeys(ctx context.Context, f remote.Folder) error {
	old, err := f.List(ctx, "keys")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	old = slices.DeleteFunc(old, func(e remote.Entry) bool { return !resticMade(e) })
	if len(old) == 0 {
		return nil
	}
	var data bool
	if err := f.Each(ctx, func(name string, _ remote.Entry) {
		data = data || strings.HasPrefix(name, "data/")
	}); err != nil {
		return err
	}
	if data {
		return errNoConfig
	}
	for _, k := range old {
		if err := f.Remove(ctx, "keys/"+k.Name); err != nil {
			return err
		}
	}
	return nil
}

// Give puts the terms where a draft leads, for whoever will use it.
func (d Draft) Give(ctx context.Context, t Terms) error {
	d.Passed = true
	r, err := d.Repo()
	if err != nil {
		return err
	}
	f, err := filesOf(ctx, d.open("", r, NobodysPassword))
	if err != nil {
		return d.explain(r, err)
	}
	defer f.Close()
	if err := f.Mkdir(ctx, ""); err != nil {
		return d.explain(r, err)
	}
	if err := t.write(ctx, f); err != nil {
		return d.explain(r, err)
	}
	if said, err := readTerms(ctx, f); err != nil {
		return d.explain(r, err)
	} else if said == nil || *said != t {
		return wrong("", "The storage took a file, but does not give it back as it was. Do not use it for backups.")
	}
	return nil
}
