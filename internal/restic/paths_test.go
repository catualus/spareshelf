package restic

import (
	"path/filepath"
	"testing"
)

func TestSnapshotPath(t *testing.T) {
	cases := []struct{ in, want string }{
		// As a real snapshot has them.
		{`C:\Program Files (x86)\App\userdata`, "/C/Program Files (x86)/App/userdata"},
		{`C:\Program Files (x86)\App\data\workshop`, "/C/Program Files (x86)/App/data/workshop"},

		{`D:\Games`, "/D/Games"},
		{`c:\lower\drive`, "/C/lower/drive"},
		{`C:\`, "/C"},
		{`C:\trailing\`, "/C/trailing"},
		{`C:\double\\sep`, "/C/double/sep"},
		{`relative\path`, "relative/path"},
		{"/C/already/converted", "/C/already/converted"},
		{"", ""},

		// To restic the name of a share is one name, with its backslashes.
		{`\\nas\photos\2024\a.jpg`, `/\\nas\photos/2024/a.jpg`},
		{`\\nas\photos`, `/\\nas\photos`},
		{`\\nas\photos\`, `/\\nas\photos`},
		{`\\nas\photos\2024\`, `/\\nas\photos/2024`},
		{`\\nas\photos\\2024`, `/\\nas\photos/2024`},
		{`//nas/photos/2024`, `/\\nas\photos/2024`},
		{`\\nas\C$\Users`, `/\\nas\C$/Users`},
		{`/\\nas\photos/2024/a.jpg`, `/\\nas\photos/2024/a.jpg`},
		{`/\\nas\photos`, `/\\nas\photos`},
		{`/\\nas\photos/`, `/\\nas\photos`},
		{`/\\nas\photos/../2024`, `/\\nas\photos/2024`},
	}
	for _, c := range cases {
		if got := SnapshotPath(c.in); got != c.want {
			t.Errorf("SnapshotPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A Windows path passed straight to --include matches nothing, and restic
// reports success having restored zero files. Guard the distinction explicitly.
func TestSnapshotPathIsNotTheWindowsPath(t *testing.T) {
	const win = `C:\Program Files (x86)\App\userdata`
	if got := SnapshotPath(win); got == win {
		t.Fatal("SnapshotPath returned its input; --include would match nothing")
	}
}

func TestIsMetadataError(t *testing.T) {
	metadata := []string{
		`failed to restore timestamp of "C:\\x": Access is denied.`,
		"Failed To Restore Metadata for something",
		"failed to set permissions on dir",
	}
	for _, m := range metadata {
		if !IsMetadataError(m) {
			t.Errorf("IsMetadataError(%q) = false, want true", m)
		}
	}

	data := []string{
		"failed to restore file contents",
		"pack 1234 is damaged",
		"ciphertext verification failed",
		"",
	}
	for _, m := range data {
		if IsMetadataError(m) {
			t.Errorf("IsMetadataError(%q) = true — a real failure would be hidden", m)
		}
	}
}

// A name containing glob syntax must match only itself. Unescaped, restic
// restored "a x.txt" when asked for "a [x].txt".
func TestLiteralPatternMatchesOnlyThatPath(t *testing.T) {
	cases := map[string]string{
		"/C/Users/x/a [x].txt":    "/C/Users/x/a [[]x].txt",
		"/C/Users/x/plain.txt":    "/C/Users/x/plain.txt",
		"/C/Users/x/[a]/b].txt":   "/C/Users/x/[[]a]/b].txt",
		"/srv/what?/all*":         "/srv/what[?]/all[*]",
		"/C/Users/x/Überblick[1]": "/C/Users/x/Überblick[[]1]",
	}
	for in, want := range cases {
		if got := LiteralPattern(in); got != want {
			t.Errorf("LiteralPattern(%q) = %q, want %q", in, got, want)
		}
		// And the pattern really does match the path, under the matcher
		// restic uses on Windows.
		if ok, err := filepath.Match(LiteralPattern(in), in); err != nil || !ok {
			t.Errorf("pattern for %q does not match it (err %v)", in, err)
		}
	}
	if ok, _ := filepath.Match(LiteralPattern("/C/a [x].txt"), "/C/a x.txt"); ok {
		t.Error("the escaped pattern still matches a different file")
	}
}

// The names a key leaves beside it, which every backup leaves out, are known
// where files are compared or deleted too — and nothing else is.
func TestWhatIsLeftBesideAKeyIsKnownByName(t *testing.T) {
	guards := []string{`c:\keys\ops.key`, `c:\keys\ssh`}
	repo := &Repo{Never: []string{`C:\Keys\ops.key`}, Aside: []string{`C:\Keys\ops.key`, `C:\Keys\SSH\`}}
	guarded := repo.Guarded([]string{`C:\Keys`})
	for p, want := range map[string]struct{ beside, guarded bool }{
		`c:\keys\ops.key.unprotected-20261201`:  {true, true},
		`c:\keys\ops.key.protecting-1`:          {true, true},
		`c:\keys\ops.key.before-restore`:        {true, true},
		`c:\keys\ops.key.restore-3`:             {true, true},
		`c:\keys\ops.key.removing-1`:            {true, true},
		`c:\keys\ssh.removing-1\id_ed25519`:     {true, true},
		`c:\keys\ssh\id_ed25519.before-restore`: {true, true},
		`c:\keys\ssh\sub\id.restore-1`:          {true, true},
		`c:\keys\ops.key`:                       {false, true}, // the key itself
		`c:\keys\ssh\id_ed25519`:                {false, true},
		`c:\keys\ops.key.bak`:                   {false, false},
		`c:\keys\ops.keyring.unprotected-1`:     {false, false},
		`c:\keys\notes.before-restore`:          {false, false},
		`c:\keys\sshd\config`:                   {false, false},
	} {
		if got := LeftBesideKey(p, guards); got != want.beside {
			t.Errorf("LeftBesideKey(%s) = %v, want %v", p, got, want.beside)
		}
		if got := guarded(p); got != want.guarded {
			t.Errorf("Guarded(%s) = %v, want %v", p, got, want.guarded)
		}
	}
	if (&Repo{}).Guarded([]string{`C:\Keys`})(`C:\Keys\ops.key`) {
		t.Error("without a key vault, a file counts as a key")
	}
}
