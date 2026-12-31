package vault

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Whoever gets a stick out where there is no Spareshelf has only the page on it to go by. Every
// command there is run as it stands, and all that the page says is in a copy has to come out of
// it and open. "latest" gave the passwords of whichever PC had copied last, C:\Restored-keys can
// be read by everyone on the PC, and the keys in it opened for nobody but the account they were from.
func TestTheCommandsOnThePageBringEverythingBack(t *testing.T) {
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("PowerShell 7 is not installed")
	}
	const another = "S-1-5-21-1-2-3-1001" // an account of a PC that is gone
	bin, ctx, tmp := resticBin(t), t.Context(), t.TempDir()
	t.Cleanup(func() { exec.Command("icacls", tmp, "/reset", "/T", "/C", "/Q").Run() })
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := windows.SecurityDescriptorFromString("D:(A;OICI;FA;;;" + another + ")(A;OICI;FA;;;" + me.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := theirs.DACL()
	if err != nil {
		t.Fatal(err)
	}

	stick, home := filepath.Join(tmp, "a stick"), filepath.Join(tmp, "new home")
	keys, ssh := filepath.Join(tmp, "Users", "ann", "keys [x]"), filepath.Join(tmp, "Users", "ann", ".ssh")
	old := filepath.Join(keys, "old.key")
	items := []config.KeyItem{
		{ID: "ssh", Name: "SSH keys", Path: ssh},
		{ID: "old", Name: "old key", Path: old, USBOnly: true},
		{ID: "never", Name: "key of a drive that is not here", Path: filepath.Join(tmp, "gone", "never.key")},
	}
	if err := PrepareUSB(stick, bin); err != nil {
		t.Fatal(err)
	}
	copied := func(pc string, create bool) *restic.Repo {
		t.Helper()
		repo := repoAt(t, bin, USBRepo(stick), "the vault's", nil)
		repo.Host = pc
		write(t, filepath.Join(ssh, "id_dummy"), "SSH KEY OF "+pc+"\n")
		if err := windows.SetNamedSecurityInfo(filepath.Join(tmp, "Users"), windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := Write(ctx, repo, items, WriteOptions{USB: true, Create: create,
			Passwords: []byte("the password of " + pc), Settings: []byte(`{"pc":"` + pc + `"}`)}); err != nil {
			t.Fatal(err)
		}
		return repo
	}
	write(t, old, "OLD KEY\n")
	copied("DESK", true)
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // a later copy, by restic's clock
	copied("DESK", false)
	time.Sleep(1100 * time.Millisecond)
	if err := WritePage(ctx, copied("LAPTOP", false), stick, items); err != nil {
		t.Fatal(err)
	}

	page := read(t, filepath.Join(stick, USBFolder, pageName))
	t.Log("\n" + strings.ReplaceAll(page, tmp, "<tmp>"))
	for want, times := range map[string]int{
		"SSH keys: " + ssh: 2, "old key: " + old: 1, "never.key": 0, " by DESK: copy": 4, " by LAPTOP: copy": 3, "latest": 0,
	} {
		if n := strings.Count(page, want); n != times {
			t.Errorf("%q is on the page %d times, want %d", want, n, times)
		}
	}
	commands := []string{"$ErrorActionPreference = 'Stop'", "if ($HOME -ne '" + home + "') { throw \"home is $HOME\" }"}
	for line := range strings.SplitSeq(page, "\r\n") {
		if line = strings.TrimPrefix(line, "    "); strings.HasPrefix(line, `.\`) || strings.HasPrefix(line, "icacls ") {
			commands = append(commands, line)
		}
		if len(line) > 90 && !strings.Contains(line, tmp) {
			t.Errorf("a line that Notepad cuts off or wraps: %q", line)
		}
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-Command", strings.Join(commands, "\n"))
	cmd.Dir = filepath.Join(stick, USBFolder)
	cmd.Env = append(os.Environ(), "USERPROFILE="+home, "RESTIC_PASSWORD=the vault's", "RESTIC_CACHE_DIR="+filepath.Join(tmp, "cache"))
	out, err := cmd.CombinedOutput()
	t.Logf("%d commands: %v\n%s", len(commands)-2, err, strings.ReplaceAll(string(out), tmp, "<tmp>"))
	for _, want := range []string{"the password of DESK", "the password of LAPTOP", `{"pc":"DESK"}`, `{"pc":"LAPTOP"}`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%q did not come out", want)
		}
	}

	back := map[string]string{}
	root := filepath.Join(home, "Restored-keys")
	all, err := files(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		back[read(t, p)] = p
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil || strings.Contains(sd.String(), another) {
			t.Errorf("%s is still open to the account it came from, and ssh refuses such a key (%v)", p, err)
		}
	}
	for text, was := range map[string]string{"OLD KEY\n": old, "SSH KEY OF DESK\n": filepath.Join(ssh, "id_dummy"), "SSH KEY OF LAPTOP\n": filepath.Join(ssh, "id_dummy")} {
		if p := back[text]; !strings.HasSuffix(p, strings.Replace(was, ":", "", 1)) {
			t.Errorf("%q came back as %q, and it was %s", text, p, was)
		}
	}
	if err := os.RemoveAll(root); err != nil {
		t.Errorf("it cannot be deleted afterwards: %v", err)
	}
}
