package maintenance

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// A realistic file: two unrelated keys, an SSH2-format block, and the two
// restricted keys. Rewriting must touch exactly one line of it.
const sample = `ssh-ed25519 AAAAC3NzaC1lZDI1AAAAIPERSONAL ann@example.com
---- BEGIN SSH2 PUBLIC KEY ----
Comment: "ann@example.com"
AAAAC3NzaC1lZDI1AAAAIPERSONAL
---- END SSH2 PUBLIC KEY ----
ssh-ed25519 AAAAC3NzaC1lZDI1AAAAIADMIN spareshelf-storagebox-u123456
restrict,command="rclone serve restic --stdio --append-only bulk-archive" ssh-ed25519 AAAAC3NzaC1lZDI1AAAAISTEAM spareshelf-rclone-bulk-archive
restrict,command="rclone serve restic --stdio --append-only docs-archive" ssh-ed25519 AAAAC3NzaC1lZDI1AAAAIPERS spareshelf-rclone-docs-archive
`

func personal() Window {
	return Window{Comment: "spareshelf-rclone-docs-archive"}
}

func TestOpenTouchesOnlyTheOneLine(t *testing.T) {
	got, err := personal().rewrite(sample, true)
	if err != nil {
		t.Fatal(err)
	}

	before := strings.Split(sample, "\n")
	after := strings.Split(got, "\n")
	if len(before) != len(after) {
		t.Fatalf("line count changed: %d -> %d", len(before), len(after))
	}
	changed := 0
	for i := range before {
		if before[i] != after[i] {
			changed++
		}
	}
	if changed != 1 {
		t.Errorf("want exactly one changed line, got %d", changed)
	}

	// The other repository must keep its protection.
	if !strings.Contains(got, `--append-only bulk-archive`) {
		t.Error("opening the personal window removed append-only from bulk-archive")
	}
	if strings.Contains(got, `--append-only docs-archive`) {
		t.Error("docs-archive is still append-only after opening its window")
	}
	if !strings.Contains(got, "AAAAC3NzaC1lZDI1AAAAIPERS spareshelf-rclone-docs-archive") {
		t.Error("the key material did not survive the rewrite")
	}
}

func TestCloseIsTheInverseOfOpen(t *testing.T) {
	opened, err := personal().rewrite(sample, true)
	if err != nil {
		t.Fatal(err)
	}
	closed, err := personal().rewrite(opened, false)
	if err != nil {
		t.Fatal(err)
	}
	if closed != sample {
		t.Error("open then close did not return the file to its original contents")
	}
}

func TestRewriteIsIdempotent(t *testing.T) {
	once, err := personal().rewrite(sample, false)
	if err != nil {
		t.Fatal(err)
	}
	if once != sample {
		t.Error("closing an already-closed window changed the file")
	}
}

// If the comment does not pick out exactly one line, rewriting is guesswork and
// the wrong repository could be left unprotected.
func TestAmbiguousOrMissingCommentIsRefused(t *testing.T) {
	if _, err := (Window{Comment: "spareshelf-rclone-nope"}).rewrite(sample, true); err == nil {
		t.Error("want an error when no line matches")
	}

	dup := sample + `restrict,command="rclone serve restic --stdio --append-only other" ssh-ed25519 AAAAB3 spareshelf-rclone-docs-archive` + "\n"
	if _, err := personal().rewrite(dup, true); err == nil {
		t.Error("want an error when two lines match")
	}
}

// The far end is the authority on what a key serves. A forced command we do not
// recognise must not be rebuilt from a guess.
func TestUnexpectedForcedCommandIsRefused(t *testing.T) {
	odd := `restrict,command="rm -rf /" ssh-ed25519 AAAAB3 spareshelf-rclone-docs-archive` + "\n"
	if _, err := personal().rewrite(odd, true); err == nil {
		t.Error("want an error for an unrecognised forced command")
	}
}

// Somebody wrote that line, and it can say more than Spareshelf knows of: where the key may be
// used from, until when, what else rclone is told. It was put together anew. That lost all of
// it for good, and with "ssh-" or a blank in the path no key got in any more, which counted as
// done.
func TestOnlyTheFlagChanges(t *testing.T) {
	const key = " ssh-ed25519 AAAAC3NzaC1lZDI1AAAAIPERS spareshelf-rclone-docs-archive"
	others := sample[:strings.LastIndex(strings.TrimSuffix(sample, "\n"), "\n")+1]
	for _, line := range []string{
		`restrict,command="rclone serve restic --stdio --append-only docs-archive"` + key,
		`from="10.0.0.0/8,192.168.1.0/24",restrict,command="rclone serve restic --stdio --append-only personal"` + key,
		`restrict,expiry-time="20270101",command="rclone serve restic --config /home/me/a.conf --stdio --append-only personal"` + key,
		`command="rclone serve restic --stdio --append-only personal --log-file a.log",no-pty,environment="A=b c"` + key,
		`Restrict,Command="rclone serve restic --stdio --append-only personal"` + key,
		`restrict,command="rclone serve restic --stdio --append-only ssh-backups"` + key,
		`restrict,command="rclone serve restic --stdio --append-only \"my backups\""` + key,
		`restrict,command="rclone serve restic --stdio --append-only 'my backups'"` + key,
		`restrict,command="rclone serve restic --stdio --append-only personal" sk-ssh-ed25519@openssh.com AAAAGnNr spareshelf-rclone-docs-archive`,
		"\t" + `restrict,command="rclone serve restic --stdio --append-only personal"` + "\t" + strings.TrimSpace(key) + " (--append-only)\r",
	} {
		body := others + line + "\n"
		opened, err := personal().rewrite(body, true)
		if want := others + strings.Replace(line, " --append-only", "", 1) + "\n"; err != nil || opened != want {
			t.Errorf("opened, %v:\n%s\nis\n%s", err, line, strings.TrimPrefix(opened, others))
		}
		closed, err := personal().rewrite(opened, false)
		if err != nil || closed != body {
			t.Errorf("closed again, %v:\n%s\nis\n%s", err, line, strings.TrimPrefix(closed, others))
		}
		for body, want := range map[string]bool{body: false, opened: true} {
			w := personal()
			w.remote = &fakeBox{files: map[string]string{authorizedKeys: body}}
			if open, err := w.IsOpen(t.Context()); err != nil || open != want {
				t.Errorf("open is %v, %v, for\n%s", open, err, strings.TrimPrefix(body, others))
			}
		}
	}

	// It can stand somewhere else as well. Put back, it is where the others have it.
	for _, words := range []string{"--append-only --stdio personal", "--stdio personal --append-only"} {
		body := `restrict,command="rclone serve restic ` + words + `"` + key
		opened, err := personal().rewrite(body, true)
		if want := `restrict,command="rclone serve restic --stdio personal"` + key; err != nil || opened != want {
			t.Errorf("%s: opened, %v, it is\n%s", words, err, opened)
		}
		closed, err := personal().rewrite(opened, false)
		if want := `restrict,command="rclone serve restic --stdio --append-only personal"` + key; err != nil || closed != want {
			t.Errorf("%s: closed again, %v, it is\n%s", words, err, closed)
		}
	}
}

// Where it is not plain what the far end makes of a line, nothing is written, and nothing is
// said of whether backups can be deleted.
func TestALineThatIsNotPlainIsLeftAlone(t *testing.T) {
	const key = " ssh-ed25519 AAAAC3NzaC1lZDI1AAAAIPERS spareshelf-rclone-docs-archive"
	for _, options := range []string{
		`command="rclone serve restic personal"`,
		`command="rclone serve restic --stdio-too personal"`,
		`command="rclone serve restic --stdio --append-only=true personal"`,
		`command="rclone serve restic --stdio --append-only --append-only personal"`,
		`command="rclone serve restic --stdio \"my --append-only backups\""`,
		`command="rclone serve restic --stdio my--append-only"`,
		`command="rclone serve restic \"a --stdio b\" personal"`,
		`command="rclone serve restic --stdio personal",command="rclone serve restic --stdio --append-only personal"`,
		`command="rclone serve restic --stdio personal"x`,
		`command="rclone serve restic --stdio personal\"`,
		`environment="A=command=\"rclone serve restic --stdio personal\""`,
		`command=rclone`,
		`command=""`,
	} {
		for _, open := range []bool{true, false} {
			if got, err := personal().rewrite(options+key, open); err == nil {
				t.Errorf("open %v: %s\nis %s", open, options, got)
			}
		}
		w := personal()
		w.remote = &fakeBox{files: map[string]string{authorizedKeys: options + key}}
		if open, err := w.IsOpen(t.Context()); err == nil || open {
			t.Errorf("%s: open is %v, %v", options, open, err)
		}
	}
}

func TestForRepoReadsTheRcloneProgram(t *testing.T) {
	r := config.Repo{
		Name:    "personal",
		Backend: "rclone",
		Options: []string{
			"rclone.program=ssh -p23 -i /nonexistent/key -o IdentitiesOnly=yes -o BatchMode=yes u123456@u123456.your-storagebox.de",
		},
	}
	// The key comment lookup fails because the .pub file is not there, which is
	// the right failure: it proves the host and port were parsed first.
	w, err := ForRepo(r, "")
	if err == nil {
		t.Fatal("want an error for a missing public key")
	}
	if !strings.Contains(err.Error(), "read public key") {
		t.Errorf("want the public-key error, got %v", err)
	}
	if w.Direct {
		t.Error("a window that could not be read was taken for one that is not needed")
	}
	if err := (Window{}).Validate(); err == nil {
		t.Error("a window nobody filled in was accepted")
	}
}

// A PC whose storage has no use for the maintenance key is not asked for one.
func TestOnlyStorageWithAWindowNeedsTheKey(t *testing.T) {
	box := config.Repo{Name: "box", URL: "rclone:", Options: []string{"rclone.program=ssh -p23 ann@box.example"}}
	another := box
	another.Name, another.External = "server", true // looked after here with a key of its own
	usb := config.Repo{Name: "usb", URL: `E:\Backups`}
	nas := config.Repo{Name: "nas", URL: "sftp://ann@nas:22/backups", Options: []string{"sftp.args=-o BatchMode=yes"}}
	for what, c := range map[string]struct {
		repos []config.Repo
		want  bool
	}{
		"none":              {nil, false},
		"a drive and a NAS": {[]config.Repo{usb, nas}, false},
		"another machine's": {[]config.Repo{usb, another}, false},
		"a drive and a box": {[]config.Repo{usb, box}, true},
	} {
		if got := NeedsKey(c.repos); got != c.want {
			t.Errorf("%s: %v, want %v", what, got, c.want)
		}
	}
}

// Storage of one's own is thinned out and deleted from without a key and
// without a window. It used to be refused, so a USB drive only ever filled up.
func TestStorageWithoutAWindowIsRemovedFromDirectly(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx := t.Context()
	dir, src := filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "src")
	w, err := ForRepo(config.Repo{Name: "usb", URL: dir, Backend: "local"}, "")
	if err != nil || w.Validate() != nil {
		t.Fatalf("%+v, %v, %v", w, err, w.Validate())
	}
	repo := &restic.Repo{Binary: bin, URL: dir, Backend: "local", Password: restic.StaticPassword("test"),
		CacheDir: filepath.Join(t.TempDir(), "cache")}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 4 {
		body := make([]byte, 1<<20)
		rand.Read(body)
		if err := os.WriteFile(filepath.Join(src, "file"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		ids = append(ids, sum.SnapshotID)
	}
	size := func() int64 {
		s, err := repo.Stats(ctx, "raw-data")
		if err != nil {
			t.Fatal(err)
		}
		return s.TotalSize
	}
	left := func() (out []string) {
		snaps, err := repo.Snapshots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return IDs(snaps)
	}
	full := size()

	var phases []Phase
	res := Prune(ctx, repo, w, Plan{Remove: []restic.Snapshot{{ID: ids[0]}, {ID: ids[1]}}}, "", func(p Phase) { phases = append(phases, p) })
	if res.Err() != nil || !res.Closed || !res.Began {
		t.Fatalf("%+v", res)
	}
	if got := left(); !slices.Equal(got, ids[2:]) {
		t.Errorf("after the prune there is %v, want %v", got, ids[2:])
	}
	if slices.Contains(phases, PhaseOpening) || slices.Contains(phases, PhaseClosing) {
		t.Errorf("it spoke of a window there is none of: %v", phases)
	}
	if now := size(); now > full*2/3 {
		t.Errorf("%d bytes are stored, of %d: the space was not given back", now, full)
	}
	if res := Delete(ctx, repo, w, ids[2:3], "", nil); res.Err() != nil {
		t.Fatal(res.Err())
	}
	if got := left(); !slices.Equal(got, ids[3:]) {
		t.Errorf("after the delete there is %v, want %v", got, ids[3:])
	}

	// What a backup leaves behind that is cut off: stored, and in no list. A
	// cleanup with nothing to remove used to leave it there, for as long as
	// there was nothing to remove.
	stray := filepath.Join(dir, "data", "ab", strings.Repeat("ab", 32))
	if err := errors.Join(os.MkdirAll(filepath.Dir(stray), 0o755), os.WriteFile(stray, make([]byte, 1<<20), 0o600)); err != nil {
		t.Fatal(err)
	}
	if res := Prune(ctx, repo, w, Plan{}, "5G", nil); res.Err() != nil || !res.Closed || res.Began {
		t.Errorf("a prune with nothing to remove: %+v", res)
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Errorf("what was left behind is still there: %v", err)
	}
	if got := left(); !slices.Equal(got, ids[3:]) {
		t.Errorf("after that there is %v, want %v", got, ids[3:])
	}
	if err := repo.Check(ctx, "", func(restic.Event) {}); err != nil {
		t.Errorf("and the storage is damaged: %v", err)
	}
}

// fakeBox is a storage host in memory. cut makes the next upload stop part
// way, as a timeout or a dropped connection does.
type fakeBox struct {
	files map[string]string
	cut   bool
	quiet bool              // and nobody is told of it
	at    func(step string) // comes before each command
	ran   []string
}

func (f *fakeBox) cat(_ context.Context, path string) (string, error) {
	body, ok := f.files[path]
	if !ok {
		return "", fmt.Errorf("%s: no such file", path)
	}
	return body, nil
}

func (f *fakeBox) put(_ context.Context, body, path string) error {
	if f.cut {
		f.cut = false
		f.files[path] = body[:len(body)/3]
		if f.quiet {
			return nil
		}
		return errors.New("connection lost")
	}
	f.files[path] = body
	return nil
}

func (f *fakeBox) run(ctx context.Context, command string) error {
	f.ran = append(f.ran, command)
	if f.at != nil {
		f.at(command)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fields := strings.Fields(command)
	switch fields[0] {
	case "chmod":
		return nil
	case "mv":
		body, ok := f.files[fields[1]]
		if !ok {
			return fmt.Errorf("mv: %s: no such file", fields[1])
		}
		f.files[fields[2]] = body
		delete(f.files, fields[1])
		return nil
	}
	return fmt.Errorf("%s: not supported", fields[0])
}

func boxWindow(t *testing.T, box *fakeBox) Window {
	key := filepath.Join(t.TempDir(), "maint")
	if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := personal()
	w.Host, w.Port, w.KeyFile, w.remote = "u1@box", 23, key, box
	return w
}

// An upload cut off part way used to leave authorized_keys truncated, which
// locks out every key on the box. The live file must not be touched until a
// complete copy is in place, and then only by a rename.
func TestCutUploadLeavesAuthorizedKeysWhole(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}, cut: true}
	w := boxWindow(t, box)
	if err := w.Open(context.Background()); err == nil {
		t.Fatal("a cut-off upload was reported as success")
	}
	if box.files[authorizedKeys] != sample {
		t.Fatal("authorized_keys changed after a cut-off upload")
	}
	for _, c := range box.ran {
		if strings.HasPrefix(c, "mv ") {
			t.Fatalf("renamed a partial upload into place: %v", box.ran)
		}
	}

	// The same window, the connection back: it opens, and only the one line differs.
	if err := w.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	want, _ := personal().rewrite(sample, true)
	if box.files[authorizedKeys] != want {
		t.Errorf("after opening, authorized_keys =\n%s\nwant\n%s", box.files[authorizedKeys], want)
	}
	if _, left := box.files[stagedKeys]; left {
		t.Error("the staged copy was left behind")
	}
	// A server takes no key from a list that others may write to.
	moved := slices.IndexFunc(box.ran, func(c string) bool { return strings.HasPrefix(c, "mv ") })
	if own := slices.Index(box.ran, "chmod 600 "+stagedKeys); own < 0 || own > moved {
		t.Errorf("others may write to what replaces the list of keys: %q", box.ran)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if box.files[authorizedKeys] != sample {
		t.Error("open then close did not leave authorized_keys as it was")
	}
}

// It can be cut off without a word as well, and only what is there then says so.
func TestAnUploadThatIsCutOffWithoutAWord(t *testing.T) {
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}, cut: true, quiet: true}
	if err := boxWindow(t, box).Open(t.Context()); err == nil || box.files[authorizedKeys] != sample {
		t.Errorf("%v, and the list of keys is\n%s", err, box.files[authorizedKeys])
	}
}

// Once the list of keys is being replaced, that goes on to its end whoever cancels.
func TestACancelDoesNotStopTheSwap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	box := &fakeBox{files: map[string]string{authorizedKeys: sample}, at: func(step string) {
		if strings.HasPrefix(step, "mv ") {
			cancel()
		}
	}}
	if err := boxWindow(t, box).Open(ctx); err != nil {
		t.Errorf("cancelled in the middle of it: %v", err)
	}
	if ctx.Err() == nil {
		t.Error("nothing was replaced")
	}
}
