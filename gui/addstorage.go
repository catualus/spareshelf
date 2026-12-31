package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/vault"
)

// Adding storage used to be three steps outside the window: make a folder, run
// restic init on it, and write its address into config.json. Nobody who had not
// built Spareshelf got past that, and without storage it does nothing at all. The
// page that does it now asks for what only a person can know, and finds out the
// rest.

const (
	// lookTimeout is for finding out what is at an address, with someone waiting
	// in front of it.
	lookTimeout = 90 * time.Second
	// makeTimeout is for making a repository there. That is a few dozen small
	// files, and not to be cut short when half of them are written.
	makeTimeout = 5 * time.Minute
	// littleSpace is how much free space is worth a word before anything is
	// stored in it.
	littleSpace = 10 << 30
	// maxStorageName keeps a name to what fits in a row.
	maxStorageName = 40
)

// withWindows is storage.WithWindows, replaceable so a test can say which disk
// that is.
var withWindows = storage.WithWindows

// StoragePlace is a drive that backups can go to.
type StoragePlace struct {
	Root       string `json:"root"` // "E:\"
	Name       string `json:"name"` // "BACKUP (E:)"
	FreeBytes  int64  `json:"freeBytes"`
	TotalBytes int64  `json:"totalBytes"`
	// Inside is a second disk in this PC, which is lost with it.
	Inside bool `json:"inside"`
}

// StoragePlaces is the drives to offer, those that can be carried away first.
// The disk with Windows on it is what most of the backups are of, so it is not
// among them. A folder on it can still be picked, and the check says what that
// is worth.
func (a *App) StoragePlaces() []StoragePlace {
	places := []StoragePlace{}
	for _, d := range listDrives() {
		free, total := storage.Space(d.Root)
		places = append(places, StoragePlace{Root: d.Root, Name: d.Name(), FreeBytes: free, TotalBytes: total})
	}
	for _, d := range localDisks(&config.Config{}) {
		if d.System || vault.OnSystemDisk(d.Root) {
			continue
		}
		places = append(places, StoragePlace{Root: d.Root, Name: d.Name, FreeBytes: d.FreeBytes,
			TotalBytes: d.TotalBytes, Inside: true})
	}
	return places
}

// Picked is what was chosen in a picker, or nothing when it was closed.
type Picked struct {
	Path  string `json:"path"`
	Error string `json:"error,omitempty"`
}

func picked(path string, err error) Picked {
	if err != nil {
		return Picked{Error: err.Error()}
	}
	return Picked{Path: path}
}

// PickStorageFolder asks for the folder to keep backups in.
func (a *App) PickStorageFolder() Picked {
	return picked(choose(openDialog().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		SetTitle("Choose where to keep the backups")))
}

// PickSSHKey asks for the key to sign in to a server with, beginning where ssh
// keeps them.
func (a *App) PickSSHKey() Picked {
	d := openDialog().CanChooseFiles(true).CanChooseDirectories(false).ShowHiddenFiles(true).
		SetTitle("Choose the private key")
	if home, err := os.UserHomeDir(); err == nil {
		// The picker will not open at all on a folder that is not there.
		if info, err := os.Stat(filepath.Join(home, ".ssh")); err == nil && info.IsDir() {
			d.SetDirectory(filepath.Join(home, ".ssh"))
		}
	}
	return picked(choose(d))
}

// SSHKey is the key this PC signs in to servers with, and the line that goes on
// a server for that.
type SSHKey struct {
	storage.Key
	Error string `json:"error,omitempty"`
}

// MakeSSHKey is that key, made the first time. It has the PC's own name, and not the one its
// backups go by, which can have the name of a Windows account in it.
func (a *App) MakeSSHKey(ctx context.Context) SSHKey {
	k, err := storage.MakeKey(ctx, config.ThisPC())
	if err != nil {
		return SSHKey{Error: err.Error()}
	}
	return SSHKey{Key: k}
}

// StorageCheck is what is at the place someone wants the backups to go.
type StorageCheck struct {
	// Error is what stands in the way, and Wrong what is wrong with the things
	// they typed, by their names in storage.Draft.
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// Found is backups that are there already, this PC's or another's. Their own
	// password opens them, and nothing new is made. Unused is storage that was made
	// there and that nothing was ever stored in.
	Found  bool `json:"found"`
	Unused bool `json:"unused,omitempty"`
	// Password opens what is there, where this PC began it itself and got no further. As
	// long as nothing is stored in it, that is new storage, and goes on being made.
	Password string `json:"password,omitempty"`
	// Moved is storage of the settings, where it is that which is there: see MoveStorage.
	Moved *Moved `json:"moved,omitempty"`
	// Folder is where the backups turned out to be, on a server or in a bucket where nobody
	// said which folder. The draft leads there only with that in it.
	Folder string `json:"folder,omitempty"`
	// Where is the exact place, and Name what it could be called.
	Where      string   `json:"where"`
	Name       string   `json:"name"`
	FreeBytes  int64    `json:"freeBytes"`
	TotalBytes int64    `json:"totalBytes"`
	Cautions   []string `json:"cautions"`
}

// told is an error for the page: what to say under each field that is wrong, and
// what is left of it, which is about none of them.
func told(err error) (msg string, wrong map[string]string) {
	found := storage.Problems(err)
	if len(found) == 0 {
		return err.Error(), nil
	}
	wrong = map[string]string{}
	for _, p := range found {
		if p.Field == "" {
			msg = p.Msg
		} else {
			wrong[p.Field] = p.Msg
		}
	}
	return msg, wrong
}

// CheckStorage finds out what is there, and leaves it as it is.
func (a *App) CheckStorage(ctx context.Context, d storage.Draft) StorageCheck {
	fail := func(err error) StorageCheck {
		msg, wrong := told(err)
		return StorageCheck{Error: msg, Wrong: wrong}
	}
	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	if _, err := restic.BinaryVersion(ctx, cfg.ResticBinary); err != nil {
		return fail(errNoRestic)
	}
	r, err := d.Repo()
	if err != nil {
		return fail(err)
	}
	if err := fits(cfg, r); err != nil {
		return fail(err)
	}
	l, err := d.Look(ctx, cfg.ResticBinary)
	was, err := asBefore(ctx, cfg.ResticBinary, d, l, err)
	if err != nil {
		return fail(err)
	}
	folder := ""
	if was != nil {
		d, l, folder = was.draft, was.look, was.draft.Folder
		if err := fits(cfg, l.Repo); err != nil {
			return fail(err)
		}
	}
	found, password := l.Found != restic.FoundNothing, ""
	if found {
		if password, err = begunWith(l.Repo); err != nil {
			return fail(err)
		}
	}
	if password != "" {
		switch in, err := d.Inside(ctx, cfg.ResticBinary, password); {
		case err != nil:
			return fail(err)
		case in == nil:
			password = ""
		default:
			found = len(in.Stored) > 0
		}
	}
	var moved *Moved
	if found && password == "" {
		moved = recognised(ctx, cfg, d)
	}
	out := StorageCheck{
		Found: found, Unused: found && l.Unused && l.Terms == nil, Password: password, Moved: moved, Folder: folder,
		Where: storage.Place(l.Repo), Name: suggestedName(cfg, storage.Name(l.Repo), !found),
		FreeBytes: l.Free, TotalBytes: l.Total, Cautions: append(l.Cautions, besides(cfg, l)...),
	}
	if l.Terms != nil {
		out.Cautions = append(lentCautions(*l.Terms, found, moved != nil), out.Cautions...)
	}
	// Whoever has a part of this PC's storage may have a key that opens all there is.
	others, err := d.OpenTo(ctx, allGiven(cfg)...)
	if err != nil {
		return fail(err)
	}
	for _, f := range others {
		out.Cautions = append([]string{f.What + " " + f.Do}, out.Cautions...)
	}
	return out
}

// looked is what was found where a draft leads.
type looked struct {
	draft storage.Draft
	look  storage.Look
}

// asBefore looks where FileSync put the backups of somebody who left the folder open, if there is
// nothing where Spareshelf would put them. Otherwise it would begin anew right beside them, on a
// PC that is set up again, and say that there are no backups yet. It is nil where there is nothing
// either, and an error where nobody can say: whoever knows that there is nothing names the folder.
//
// l and failed are what came of looking where Spareshelf would put them. That fails with a key
// for S3 storage that opens the other folder and nothing else.
func asBefore(ctx context.Context, bin string, d storage.Draft, l storage.Look, failed error) (*looked, error) {
	was, ok := d.Before()
	if !ok || l.Terms != nil || failed != nil && d.Kind != storage.KindS3 || failed == nil && l.Found != restic.FoundNothing {
		return nil, failed
	}
	there, err := was.Look(ctx, bin)
	switch empty := there.Found == restic.FoundNothing && there.Terms == nil; {
	case err != nil && there.Terms != nil: // it is a space that its owner has closed, and err says so
		return nil, err
	case failed != nil && (err != nil || empty):
		return nil, failed
	case err != nil:
		// Not wrapped, or the page has nothing but the reason to say.
		return nil, fmt.Errorf("Spareshelf could not find out whether there are backups in the folder %s, where it put them "+
			"while it was called FileSync. Check again, or type %s as the folder if you know that there are none. The reason: %v",
			was.Folder, d.Spelled().Folder, err)
	case empty:
		return nil, nil
	}
	return &looked{was, there}, nil
}

var errNoRestic = errors.New("Restic, the program that does the storing, is missing or does not run. " +
	"Install Spareshelf again, which brings it.")

// fits says why storage cannot be added beside what the settings have, or nil.
func fits(cfg *config.Config, r config.Repo) error {
	for _, has := range cfg.Repos {
		switch same := storage.Same(has, r); {
		case same && has.TakenBack != nil:
			return givenAgain(has)
		case same:
			return fmt.Errorf("That is set up here already, as “%s”.", has.Name)
		case r.ID != "" && r.ID == has.ID:
			return anotherWay(has)
		}
	}
	folder := r.Folder()
	if folder == "" {
		return nil
	}
	for _, s := range cfg.Sources {
		// Backups of a folder that are in that folder would be their own contents.
		if slices.ContainsFunc(s.Paths, func(p string) bool { return config.Covers(folder, p) }) {
			return &storage.Problem{Field: "path", Msg: fmt.Sprintf("“%s” is backed up from there. "+
				"Pick another folder to keep the backups in.", s.Name)}
		}
	}
	return nil
}

// identified is the settings with the ID of every repository that answers. One
// that was not added here has none written down, and is asked for it.
func identified(ctx context.Context, cfg *config.Config) *config.Config {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out := *cfg
	out.Repos = slices.Clone(cfg.Repos)
	var wg sync.WaitGroup
	for i, r := range out.Repos {
		if r.ID != "" {
			continue
		}
		wg.Go(func() {
			if repo, err := openRepo(cfg, r.Name); err == nil {
				out.Repos[i].ID, _ = repo.ID(ctx)
			}
		})
	}
	wg.Wait()
	return &out
}

// besides is what the settings add to what there is to know about a place: the
// folders that would be lost along with their backups, and one around it.
func besides(cfg *config.Config, l storage.Look) []string {
	var out []string
	if l.Total > 0 && l.Free < littleSpace {
		out = append(out, fmt.Sprintf("Only %s is free there.", humanBytes(l.Free)))
	}
	folder := l.Repo.Folder()
	if folder == "" {
		return out
	}
	there := placed(folder)
	var around, same []string
	for _, s := range cfg.Sources {
		if s.Archived {
			continue
		}
		if slices.ContainsFunc(s.Paths, func(p string) bool { return config.Covers(p, folder) }) {
			around = append(around, "“"+s.Name+"”")
		}
		if slices.ContainsFunc(s.Paths, func(p string) bool { return placed(p) == there }) {
			same = append(same, "“"+s.Name+"”")
		}
	}
	if len(around) > 0 {
		out = append(out, fmt.Sprintf("It is inside %s, which is backed up. That backup leaves the storage itself out.",
			someOf(around)))
	}
	// Of the disk with Windows on it, the look has said so already.
	if len(same) > 0 && !withWindows(folder) {
		out = append(out, fmt.Sprintf("%s %s on the same %s. If it breaks or gets lost, the files and their "+
			"backups go together.", someOf(same), plural(len(same), "is", "are"), kindOf(folder)))
	}
	return out
}

// suggestedName is want, or something like it that can be a name here.
func suggestedName(cfg *config.Config, want string, create bool) string {
	want = strings.Map(func(r rune) rune {
		if unnamable(r) {
			return '-'
		}
		return r
	}, want)
	if r := []rune(want); len(r) > maxStorageName-3 {
		want = string(r[:maxStorageName-3])
	}
	if want = strings.TrimSpace(want); want == "" {
		want = "Storage"
	}
	name := want
	for n := 2; n < 100; n++ {
		if _, err := storageName(cfg, name, create); err == nil {
			return name
		}
		name = fmt.Sprintf("%s %d", want, n)
	}
	return ""
}

// unnamable is what a storage's name cannot have in it: a "/" is where its name
// ends in the key of everything that is listed under Files.
func unnamable(r rune) bool { return r == '/' || r == '\\' || unicode.IsControl(r) }

// storageName is a name as the settings have it, or why it cannot be one.
//
// create is for storage that is new. Everything Spareshelf remembers of storage
// goes by the name, so a new one called what an earlier one was called had been
// checked and cleaned up before anything was in it.
func storageName(cfg *config.Config, name string, create bool) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	wrong := func(format string, args ...any) (string, error) {
		return "", &storage.Problem{Field: "name", Msg: fmt.Sprintf(format, args...)}
	}
	switch {
	case name == "":
		return wrong("Give it a name to tell it by, such as BACKUP or NAS.")
	case utf8.RuneCountInString(name) > maxStorageName:
		return wrong("That name is too long. Use up to %d characters.", maxStorageName)
	case strings.ContainsFunc(name, unnamable):
		return wrong("A name cannot have a slash in it.")
	}
	for _, r := range cfg.Repos {
		if strings.EqualFold(r.Name, name) {
			return wrong("There is storage called “%s” already.", r.Name)
		}
	}
	if !create {
		return name, nil
	}
	log, err := history.Default()
	if err != nil {
		return "", err
	}
	earlier, err := log.FirstByRepo()
	if err != nil {
		return "", err
	}
	for was := range earlier {
		if strings.EqualFold(was, name) {
			return wrong("There was other storage called “%s” here before. Give this one a name of its own.", was)
		}
	}
	return name, nil
}

// SuggestPassword is a password for new storage.
func (a *App) SuggestPassword() string { return storage.NewPassword() }

// AddedStorage is what came of adding storage: its name, or what stood in the
// way as in StorageCheck, where "name" and "password" can be wrong as well.
type AddedStorage struct {
	Name  string            `json:"name"`
	Error string            `json:"error,omitempty"`
	Wrong map[string]string `json:"wrong,omitempty"`
	// Ask is what has to be answered first, about the backups that are there already.
	// Nothing was added then, and the answer comes along with the next try.
	Ask *WhichPC `json:"ask,omitempty"`
	// Moved is storage of the settings, where that is what the password opened. Nothing was
	// added then either, and MoveStorage goes on with it there.
	Moved *Moved `json:"moved,omitempty"`
}

// adding storage is one at a time. A second press of the button would find the
// first one's repository half made.
var addingStorage sync.Mutex

// AddStorage makes storage where a draft leads, or opens what is there already,
// and puts it in the settings with everything that opens it. which is what this
// PC is to those that have backups there, once that was asked (see WhichPC).
//
// It takes no context of the page's: leaving the page while a repository is
// being made would leave one that nobody has the password of.
func (a *App) AddStorage(d storage.Draft, name, password string, create bool, which string) AddedStorage {
	fail := func(err error) AddedStorage {
		msg, wrong := told(err)
		return AddedStorage{Error: msg, Wrong: wrong}
	}
	if !addingStorage.TryLock() {
		return AddedStorage{Error: "Storage is being added right now. Wait until that is done."}
	}
	defer addingStorage.Unlock()

	cfg, err := a.cfg()
	if err != nil {
		return fail(err)
	}
	// Trimmed as SetRepoPassword does, or the same password typed there later
	// would be another one.
	password = strings.TrimSpace(password)
	var weak error
	switch {
	case password == "":
		weak = &storage.Problem{Field: "password", Msg: "Type the password."}
	case create && utf8.RuneCountInString(password) < minVaultPassword:
		weak = &storage.Problem{Field: "password", Msg: fmt.Sprintf("Use at least %d characters. It is all that keeps "+
			"others out of the backups.", minVaultPassword)}
	}
	name, err = storageName(cfg, name, create)
	if err := errors.Join(err, weak); err != nil {
		return fail(err)
	}
	r, err := d.Repo()
	if err != nil {
		return fail(err)
	}
	if err := fits(cfg, r); err != nil {
		return fail(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), makeTimeout)
	defer cancel()
	var stored []restic.Snapshot
	if create {
		r, err = makeStorage(ctx, cfg.ResticBinary, d, password)
	} else if r, stored, err = d.Join(ctx, cfg.ResticBinary, password); err == nil {
		var has *Moved
		if has, err = hereAlready(ctx, cfg, r, stored); has != nil {
			return AddedStorage{Moved: has}
		}
	}
	if err != nil {
		return fail(err)
	}
	var ask *WhichPC
	if r.PC, ask = nameThere(cfg, stored, which); ask != nil {
		return AddedStorage{Ask: ask}
	}
	r.Name = name
	// Whoever opens backups that are there already has their password from
	// somewhere. A new one is nowhere but here.
	r.SheetDue = create
	if err := a.saveStorage(r, password, d.Account(r)); err != nil {
		return fail(fmt.Errorf("The storage is ready, but Spareshelf could not save it in its settings: %w. Try again.", err))
	}
	forgetBegun(r)

	// What is in it already shows under Files, and the folders that were waiting
	// for somewhere to go are backed up.
	files.added(name, create)
	storageChanged()
	return AddedStorage{Name: name}
}

// saveStorage puts a repository in the settings, and what opens it beside the
// other passwords. Either both are kept or neither.
func (a *App) saveStorage(r config.Repo, password string, account restic.Account) error {
	store, err := secrets.DefaultStore()
	if err != nil {
		return err
	}
	err = a.updateCfg(func(c *config.Config) error {
		if err := fits(c, r); err != nil {
			return err
		}
		// Not one that the store has either: storage that was removed left its
		// password there, which may be the only copy of it.
		r.Secret = config.Unused(config.NewID("repo", r.Name), func(s string) bool {
			return store.Has(s) || slices.ContainsFunc(c.Repos, func(o config.Repo) bool { return o.Secret == s })
		})
		if err := store.Set(r.Secret, password); err != nil {
			return err
		}
		if r.Account != "" {
			if err := store.Set(r.AccountSecret(), account.Secret); err != nil {
				return err
			}
		}
		c.Repos = append(c.Repos, r)
		// What has nowhere to go goes here, and so does what went to storage that its
		// owner has taken back, and to no other.
		homeless := func(first string, also []string) bool {
			return !slices.ContainsFunc(append([]string{first}, also...), func(name string) bool {
				at, _ := c.Repo(name)
				return name != "" && at.TakenBack == nil
			})
		}
		for i := range c.Categories {
			if cat := &c.Categories[i]; homeless(cat.Repo, cat.Also) {
				cat.Repo, cat.Also = r.Name, nil
			}
		}
		for i := range c.Sources {
			if s := &c.Sources[i]; homeless(s.Repo, s.Also) {
				s.Repo, s.Also = "", nil
			}
		}
		return nil
	})
	if err != nil && r.Secret != "" {
		_ = store.Delete(r.Secret)
		_ = store.Delete(r.AccountSecret())
	}
	return err
}

// storageGone is what there is to say about a storage that was removed while
// something was being asked about it.
func storageGone(name string) error {
	return fmt.Errorf("There is no storage called “%s” any more.", name)
}

// Sheet is a storage's recovery sheet, or why there is none.
type Sheet struct {
	Text string `json:"text"`
	// Amiss is what is wrong with the one that was kept, see config.Repo, and Note that in
	// words.
	Amiss string `json:"amiss,omitempty"`
	Note  string `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
}

const (
	sheetOnlyHere = "It is only on this PC, and it is for when this PC is gone. Print it, or copy it to a USB stick or your phone."
	sheetOutdated = "The one you kept is out of date: where the storage is, or what opens it, has changed since. " +
		"Save it again, and throw the old one away."
)

// StorageSheet is what it takes to open the backups in a storage without this
// PC, to be read on the screen. It is made when it is asked for and kept
// nowhere.
func (a *App) StorageSheet(name string) Sheet {
	text, r, err := a.sheet(name)
	if err != nil {
		return Sheet{Error: err.Error()}
	}
	return Sheet{Text: string(text), Amiss: r.SheetAmiss,
		Note: map[string]string{config.SheetHere: sheetOnlyHere, config.SheetOld: sheetOutdated}[r.SheetAmiss]}
}

func (a *App) sheet(name string) ([]byte, config.Repo, error) {
	cfg, err := a.cfg()
	if err != nil {
		return nil, config.Repo{}, err
	}
	r, ok := cfg.Repo(name)
	if !ok {
		return nil, r, storageGone(name)
	}
	if missingSecret(r) != "" {
		return nil, r, errors.New(passwordMissing(r))
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		return nil, r, err
	}
	password, err := store.Get(r.Secret)
	if err != nil {
		return nil, r, err
	}
	account := restic.Account{Name: r.Account}
	if r.Account != "" {
		if account.Secret, err = store.Get(r.AccountSecret()); err != nil {
			return nil, r, err
		}
	}
	return storage.Sheet(r, password, account, cfg.NameIn(name), time.Now()), r, nil
}

// SavedSheet is where a recovery sheet was saved, or nothing when the picker
// was closed.
type SavedSheet struct {
	Path string `json:"path"`
	// Note is what is wrong with keeping it there, and Amiss what is still wrong with the
	// storage's sheet after that, which Home goes on about.
	Note  string `json:"note,omitempty"`
	Amiss string `json:"amiss,omitempty"`
	Error string `json:"error,omitempty"`
}

// SaveStorageSheet saves a storage's recovery sheet to a file that is asked for.
func (a *App) SaveStorageSheet(name string) SavedSheet {
	text, r, err := a.sheet(name)
	if err != nil {
		return SavedSheet{Error: err.Error()}
	}
	path, err := chosen(saveDialog("Save the recovery sheet", sheetFile(r.Name), "Text", "*.txt").PromptForSingleSelection())
	switch {
	case err != nil:
		return SavedSheet{Error: err.Error()}
	case path == "":
		return SavedSheet{}
	}
	return a.saveSheet(r, text, path)
}

func (a *App) saveSheet(r config.Repo, text []byte, path string) SavedSheet {
	if err := writeSheet(path, text); err != nil {
		return SavedSheet{Error: "The sheet could not be saved: " + err.Error()}
	}
	out := SavedSheet{Path: path}
	var here bool
	var err error
	out.Note, here = sheetNote(r, path)
	if out.Amiss, err = a.sheetKept(r.Name, here); err != nil {
		out.Error = "The sheet is saved, but Spareshelf could not write that down and will ask for it again: " + err.Error()
	}
	return out
}

// StorageSheetKept is told that a storage's recovery sheet was copied to be kept
// somewhere, or that there is one elsewhere, say on paper, and Home stops asking for it.
func (a *App) StorageSheetKept(name string) string {
	_, err := a.sheetKept(name, false)
	return errText(err)
}

// sheetKept writes down that a storage has a recovery sheet, or one that is here, on this PC
// alone, and says what is still wrong with it. Folders that go to somebody else's storage
// were waiting for either, and are backed up now.
func (a *App) sheetKept(name string, here bool) (amiss string, err error) {
	cfg, err := a.cfg()
	if err != nil {
		return "", err
	}
	r, ok := cfg.Repo(name)
	if here {
		amiss = config.SheetHere
	}
	// One more on this PC takes nothing away from the one that is somewhere else.
	if !ok || !r.SheetDue && (r.SheetAmiss == "" || r.SheetAmiss == amiss) {
		return r.SheetAmiss, nil
	}
	if err := a.updateCfg(func(c *config.Config) error {
		if i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == name }); i >= 0 {
			c.Repos[i].SheetDue, c.Repos[i].SheetAmiss = false, amiss
		}
		return nil
	}); err != nil {
		return "", err
	}
	if r.NeedsSheet() {
		storageChanged()
	}
	return amiss, nil
}

// sheetFile is what to call the file with a storage's recovery sheet.
func sheetFile(name string) string { return asFile("Spareshelf recovery sheet - "+name) + ".txt" }

// asFile is a name without what the name of a file cannot have in it.
func asFile(name string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, name)
}

// writeSheet begins the file with the mark that tells Windows which characters
// are in it. Without one, some of its programs take them for those of thirty
// years ago, and a password copied from there would not be the password.
func writeSheet(path string, text []byte) error {
	return os.WriteFile(path, append([]byte("\ufeff"), text...), 0o600)
}

// inThisPC reports a disk that is built in. A test has its own.
var inThisPC = vault.Internal

// sheetNote is what is wrong with a recovery sheet being only where it was
// saved, or "". here is that it is on this PC, and that is all there is of it.
func sheetNote(r config.Repo, path string) (note string, here bool) {
	if at, err := storage.Find(r); err == nil {
		r.URL = at
	}
	switch at := placed(path); {
	case r.Folder() != "" && at == placed(r.Folder()):
		return fmt.Sprintf("It is on the same %s as the backups. Whoever gets hold of that can read them, and if it breaks, "+
			"the sheet is gone too. Keep a copy somewhere else.", kindOf(path)), false
	case storage.InOneDrive(path):
		return "", false
	case withWindows(path) || inThisPC(at+`\`):
		return sheetOnlyHere, true
	}
	return "", false
}

// SetStorageAccount stores what a storage is signed in to with, after proving
// that it gets in. id is the access key's own name, which S3 storage gives out
// anew with every secret. "" keeps the one there is, and so does a server,
// where the user name is part of the address.
func (a *App) SetStorageAccount(name, id, secret string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	r, ok := cfg.Repo(name)
	switch {
	case !ok:
		return storageGone(name).Error()
	case r.Account == "":
		return name + " is reached without signing in."
	}
	if secret = storage.Typed(r, secret); secret == "" {
		return "Nothing was typed."
	}
	if id = strings.TrimSpace(id); id != "" && r.Backend == "s3" {
		r.Account = id
	}
	repo, err := storage.Open(cfg, r)
	if err != nil {
		return err.Error()
	}
	repo.Account = func() (restic.Account, error) { return restic.Account{Name: r.Account, Secret: secret}, nil }
	store, err := secrets.DefaultStore()
	if err != nil {
		return err.Error()
	}
	if store.Lacks(r.Secret) {
		// Signing in comes before opening the backups, and being refused there
		// is far enough to know.
		repo.Password = restic.StaticPassword(storage.NobodysPassword)
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookTimeout)
	defer cancel()
	found, err := repo.Look(ctx)
	if err != nil {
		return "Not stored. " + restic.Explain(err.Error())
	}
	var gone error
	if found == restic.FoundNothing {
		// Whoever took a space back and changed its login has said so in there, where the login
		// from before did not get to. The new one is kept then, for that to be found out.
		gone = storage.WhyGone(ctx, r, repo, fmt.Errorf("Not stored. It gets in, but there are no backups at %s.", storage.Place(r)))
		if _, ok := errors.AsType[*storage.ClosedError](gone); !ok {
			return gone.Error()
		}
	}

	was, _ := store.Get(r.AccountSecret())
	err = a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Repos, func(o config.Repo) bool { return o.Name == name })
		if i < 0 {
			return storageGone(name)
		}
		// Which is on the recovery sheet. A PC that did not have it yet has only caught up.
		if c.Repos[i].Account != r.Account || was != "" && was != secret {
			c.Repos[i].OutdateSheet()
		}
		c.Repos[i].Account = r.Account
		return store.Set(r.AccountSecret(), secret)
	})
	if err != nil {
		if was != "" {
			_ = store.Set(r.AccountSecret(), was) // the settings still have the ID it goes with
		}
		return err.Error()
	}
	defer storageChanged()
	if gone != nil {
		a.tookBack(name)
		return gone.Error()
	}
	return ""
}

// storageChanged has every screen, the list of what is stored and the
// scheduler look again at the storage there is.
func storageChanged() {
	invalidateViews()
	go files.relist()
	sched.retry()
}

// SetCategoryStorage has a category's folders go to these storages from their
// next backup on. What is stored already stays where it is. An archived folder
// goes on being looked for there, since that may be its only copy.
func (a *App) SetCategoryStorage(id string, names []string) string {
	return a.send(names, unlessArchiving(
		func(s config.Source) bool { return s.Category == id && s.Repo == "" },
		func(cfg *config.Config) error { return cfg.SendCategory(id, names) }))
}

// SetSourceStorage has one folder go to these storages, whatever its category does. If
// they are the ones that its category has, it goes along with that from then on.
func (a *App) SetSourceStorage(id string, names []string) string {
	return a.send(names, unlessArchiving(func(s config.Source) bool { return s.ID == id }, sending(id, names)))
}

// unlessArchiving is to, unless a folder that it sends elsewhere is being archived. Where that
// one has gone is written down on it at the end, over what was chosen meanwhile, and after a
// restore it was backed up where it had been before.
func unlessArchiving(sends func(config.Source) bool, to func(*config.Config) error) func(*config.Config) error {
	return func(cfg *config.Config) error {
		for _, s := range cfg.Sources {
			if sends(s) && runner.holds("archive", s.ID) {
				return fmt.Errorf("%s is being archived. Change where it goes once that has finished.", s.Name)
			}
		}
		return to(cfg)
	}
}

// sending has one folder go to these storages, or along with its category where that goes
// to the same.
func sending(id string, names []string) func(*config.Config) error {
	return func(cfg *config.Config) error {
		switch {
		case len(names) == 0:
			return config.ErrNoChoice
		case cfg.Usual(id, names):
			return cfg.SendSource(id, nil)
		}
		return cfg.SendSource(id, names)
	}
}

// send does what sends folders to names, if all of them can be backed up to.
func (a *App) send(names []string, to func(*config.Config) error) string {
	return a.changed(func(cfg *config.Config) error {
		if err := canGoTo(cfg, names); err != nil {
			return err
		}
		return to(cfg)
	})
}

// canGoTo says which of names nothing can be backed up to, if there is one.
func canGoTo(cfg *config.Config, names []string) error {
	for _, name := range names {
		switch r, ok := cfg.Repo(name); {
		case !ok || r.External:
			return fmt.Errorf("There is no storage called “%s” to back up to.", name)
		case r.TakenBack != nil:
			return fmt.Errorf("%s, so nothing can be backed up to it.", takenBack(r))
		}
	}
	return nil
}

// StorageUse is what goes with a storage that is taken out of the settings.
type StorageUse struct {
	// Blocker is why it has to stay for now.
	Blocker string `json:"blocker,omitempty"`
	// Text is what removing it does, for the question.
	Text string `json:"text"`
	// Sheet is whether there is a recovery sheet to save first.
	Sheet bool `json:"sheet"`
}

// StorageUse says what removing a storage would do.
func (a *App) StorageUse(name string) StorageUse {
	cfg, err := a.cfg()
	if err != nil {
		return StorageUse{Blocker: err.Error()}
	}
	r, ok := cfg.Repo(name)
	if !ok {
		return StorageUse{Blocker: storageGone(name).Error()}
	}
	if why := keepsStorage(cfg, name); why != "" {
		return StorageUse{Blocker: why}
	}

	// Where each folder goes instead: what the settings would say without it.
	without := *cfg
	without.Repos, without.Sources, without.Categories, without.Spaces =
		slices.Clone(cfg.Repos), slices.Clone(cfg.Sources), slices.Clone(cfg.Categories), slices.Clone(cfg.Spaces)
	dropStorage(&without, name)
	type then struct{ one, many string } // what becomes of a folder, and of several
	var next []then
	folders := map[then][]string{}
	var hurt []string // of the storage that they are left with
	damaged, lost := unsound(cfg), lostArchives(cfg)
	for i, s := range cfg.Sources {
		rs := cfg.Resolve(s)
		if !rs.GoesTo(name) || rs.Archived && rs.ArchiveIn(name) == "" {
			continue
		}
		rest := without.Resolve(without.Sources[i])
		left := without.Usable(rest.Storages())
		if rs.Archived { // where somebody had the archive deleted, it doesn't stay
			left = without.Usable(rest.ArchiveKept())
		}
		older := false // is all that these have of an archived one
		if l := lostOf(lost, rs.ID); rs.Archived && l.ID != "" {
			has := l.In
			if older = !slices.ContainsFunc(has, func(in string) bool { return in != name }); older {
				has = l.older()
			}
			left = slices.DeleteFunc(left, func(in string) bool { return !slices.Contains(has, in) })
		}
		to := named(left)
		what := then{"goes to " + to + " from the next backup on", "go to " + to + " from the next backup on"}
		switch {
		case rs.Archived && len(left) == 0:
			what = then{"has no archive or older backup left that it could come back from", "have no archive or older backup left that they could come back from"}
		case older:
			const one = "then comes back only from an older backup in "
			what = then{one + to, "then come back only from older backups in " + to}
		case rs.Archived:
			what = then{"is archived in " + to + " as well, and stays archived there", "are archived in " + to + " as well, and stay archived there"}
		case len(left) == 0:
			const none = "then backed up nowhere, until you add other storage"
			what = then{"is " + none, "are " + none}
		case rs.GoesTo(left[0]): // and so to all of them
			what = then{"is then backed up to " + to + " only", "are then backed up to " + to + " only"}
		}
		if folders[what] == nil {
			next = append(next, what)
		}
		folders[what] = append(folders[what], s.Name)
		for _, in := range left {
			if damaged[in] && !slices.Contains(hurt, in) {
				hurt = append(hurt, in)
			}
		}
	}
	text := fmt.Sprintf("Spareshelf forgets this storage. The backups in it stay at %s, and nothing there is deleted. "+
		"To use them again, choose Add storage and give the same place and password.", storage.Place(r))
	if r.TakenBack != nil {
		text = fmt.Sprintf("Spareshelf forgets this storage. %s, and the backups that were in it are deleted.", takenBack(r))
	}
	for _, what := range next {
		text += fmt.Sprintf(" %s %s.", named(folders[what]), plural(len(folders[what]), what.one, what.many))
	}
	// Which can make what is given up here the only sound copy.
	if len(hurt) > 0 {
		text += fmt.Sprintf(" Some of what is stored in %s is damaged, so not everything may come back from there.", named(hurt))
	}
	// Nobody chose where they go instead, so nobody is asked about the backups that they
	// left there once; see PreviewSourceStorage.
	p := a.previewPrune("", func(cfg *config.Config) error { dropStorage(cfg, name); return nil })
	old := fmt.Sprintf(" %s has backups of %s from before, and the next cleanup then deletes", named(p.From), named(p.Fewer))
	switch {
	case p.Removes > 0:
		text += fmt.Sprintf("%s %d of them that it would have left.", old, p.Removes)
	case !p.Known && len(p.Fewer) > 0:
		text += fmt.Sprintf("%s those past the history that %s.", old, plural(len(p.Fewer), "it keeps", "each of them keeps"))
	}
	var others []string
	for _, s := range cfg.Given(name) {
		others = append(others, s.To)
	}
	if n := len(others); n > 0 {
		text += fmt.Sprintf(" %s %s the space you gave them there, and Spareshelf no longer lists it.",
			someOf(others), plural(n, "keeps", "keep"))
	}
	sheet := missingSecret(r) == "" && r.TakenBack == nil
	switch {
	case !sheet:
	case r.SheetDue:
		text += " You haven't kept its recovery sheet yet, and without that password nobody opens the backups again."
	case r.SheetAmiss == config.SheetOld:
		text += " The recovery sheet that you kept is out of date, so save it again first."
	case r.SheetAmiss == config.SheetHere:
		text += " Its recovery sheet is only on this PC."
	}
	return StorageUse{Text: text, Sheet: sheet}
}

// keepsStorage is why a storage cannot be removed now, or "".
func keepsStorage(cfg *config.Config, name string) string {
	var archived, unsure []string // unsure is other storage that may have one of them still
	for _, s := range onlyThere(cfg, lostArchives(cfg), name) {
		archived = append(archived, s.Name)
		for _, in := range s.ArchivedIn() {
			if in != name && s.ArchiveLeaves(in) && !slices.Contains(unsure, in) {
				unsure = append(unsure, in)
			}
		}
	}
	switch {
	case len(archived) > 0:
		alone := "nowhere else"
		if len(unsure) > 0 {
			alone += " for sure: a deletion in " + named(unsure) + " was cut off, and Spareshelf has not seen since what is left there"
		}
		why := fmt.Sprintf("%s %s archived in it, and %s. Restore %s to this PC first.", named(archived),
			plural(len(archived), "is", "are"), alone, plural(len(archived), "it", "them"))
		if r, _ := cfg.Repo(name); movable(r) {
			why += " If the storage is only somewhere else now, leave it on the list and choose its new place under Add storage."
		}
		return why
	case runner.busy():
		return somethingRuns
	}
	return ""
}

// dropStorage takes a storage out of the settings, and sends what went nowhere
// else to what is left.
func dropStorage(cfg *config.Config, name string) {
	// Of these there is nothing left, or keepsStorage would not have let it go. Archived still,
	// they were looked for in other storage, which never had them.
	for _, s := range cfg.ArchivedOnlyIn(name) {
		_ = cfg.SetArchived(s.ID) // which only fails for one that isn't on the list
		if i := slices.IndexFunc(cfg.Sources, func(c config.Source) bool { return c.ID == s.ID }); foldersMissing(s.Paths) {
			cfg.Sources[i].Enabled = false // or it would be called late for good
		}
	}
	cfg.Leave(name)
	cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r config.Repo) bool { return r.Name == name })
	cfg.Spaces = slices.DeleteFunc(cfg.Spaces, func(s config.Space) bool { return s.Repo == name })
	// Which is what still has it in its list, first or after storage that was taken back.
	for i := range cfg.Sources {
		if s := &cfg.Sources[i]; s.Repo == name || slices.Contains(s.Also, name) {
			s.Repo, s.Also = "", nil
		}
	}
	for i := range cfg.Categories {
		if cat := &cfg.Categories[i]; cat.Repo == name || slices.Contains(cat.Also, name) {
			cat.Repo, cat.Also = cfg.FirstBackupRepo(), nil
		}
	}
}

// RemoveStorage takes a storage out of the settings. Nothing in it is deleted,
// and its passwords stay among this PC's, where they may be the only ones left.
func (a *App) RemoveStorage(name string) string {
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	// The spaces in it that others were given go off the list with it. One that is being
	// changed right now would come back in part.
	given := slices.DeleteFunc(slices.Clone(cfg.Spaces), func(s config.Space) bool { return s.Repo != name })
	for _, s := range given {
		done, err := workOnNow(spaceID(s.URL))
		if err != nil {
			return fmt.Sprintf("Something about %s is being changed right now. Try again when that is done.", theirSpace(s))
		}
		defer done()
	}
	err = a.updateCfg(func(cfg *config.Config) error {
		if _, ok := cfg.Repo(name); !ok {
			return storageGone(name)
		}
		if why := keepsStorage(cfg, name); why != "" {
			return errors.New(why)
		}
		dropStorage(cfg, name)
		return nil
	})
	if err != nil {
		return err.Error()
	}
	for _, s := range given {
		forgetSpace(s.URL) // the logins are others', and made anew where they were made
	}
	storageChanged()
	return ""
}
