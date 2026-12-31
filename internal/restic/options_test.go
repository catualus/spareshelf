package restic

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// Spareshelf reads the host and the key out of a command that restic runs, so it
// has to take that command apart as restic does. Here restic starts this very
// program with each command and it writes down what it was given.
func TestWordsAgreesWithRestic(t *testing.T) {
	bin := resticHere(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		`serve restic --stdio`,
		`-p23 -i C:/Users/ann/.ssh/key u1@box.example rclone serve restic --stdio`,
		`-i "C:/Users/Ann Smith/.ssh/key" u1@box.example`,
		`-i 'C:/Users/Ann Smith/.ssh/key' u1@box.example`,
		`-i "C:\Users\Ann Smith\.ssh\key" u1@box.example`,
		`-i C:\Users\ann\key u1@box.example`,
		`"it's" one`,
		`-o"UserKnownHostsFile \"C:/a b/hosts\"" two`,
		`a"b c"d e`,
		"tabs\tand  two   spaces ",
		`with,a comma "and, one"`,
		`"" empty`,
		`"never closed`,
		`it's never closed`,
	} {
		wrote := filepath.Join(t.TempDir(), "args.json")
		c := exec.Command(bin, "-r", "rclone:where", "-o", optionArg("rclone.program="+Quoted(self)),
			"-o", optionArg("rclone.args="+command), "cat", "config", "--no-lock")
		c.Env = append(os.Environ(), "RESTIC_PASSWORD=x", writeArgsTo+"="+wrote)
		out, _ := c.CombinedOutput() // it always fails: this program is no rclone

		want, werr := Words(command)
		data, err := os.ReadFile(wrote)
		if errors.Is(err, fs.ErrNotExist) {
			if werr == nil {
				t.Errorf("%s: restic would not run it, and Words reads %q\n%s", command, want, out)
			}
			continue
		}
		var got []string
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if werr != nil || !slices.Equal(got, append(want, "where")) {
			t.Errorf("%s:\n restic ran %q\n Words says %q, %v", command, got, want, werr)
		}
	}
}

func TestAQuotedPathIsOneWord(t *testing.T) {
	for _, path := range []string{`C:\Users\ann\.ssh\key`, `C:\Users\Ann Smith\.ssh\key`, `C:\Users\O'Neill\key`} {
		words, err := Words("-i " + Quoted(path) + " box")
		if err != nil || len(words) != 3 || filepath.FromSlash(words[1]) != path {
			t.Errorf("%s came back as %q, %v", path, words, err)
		}
	}
}

// Settings that already work are passed on exactly as they were written.
func TestAnOrdinarySettingIsLeftAlone(t *testing.T) {
	for _, o := range []string{
		"rclone.program=ssh -p23 -i C:/Users/ann/.ssh/key u1@box.example",
		"s3.region=eu-central-1",
		`"rclone.program=ssh -i ""C:/a b/key"" box"`, // CSV already, by hand
	} {
		if got := optionArg(o); got != o {
			t.Errorf("%s became %s", o, got)
		}
	}
}
