package restic

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Account is who the storage takes this PC for, where it asks before restic
// gets anywhere near the repository: the two halves of an S3 access key, or
// the name and password of an account on an SFTP server.
type Account struct{ Name, Secret string }

// AccountFunc returns the account, unwrapping its secret on demand as
// PasswordFunc does the repository's password.
type AccountFunc func() (Account, error)

// askedBySSH holds the password ssh is about to ask for, in the environment of
// the restic that starts it.
const askedBySSH = "SPARESHELF_SSH_PASSWORD"

// Env is how restic, or ssh where it runs without restic, is told of the
// account: in its environment, for the same reason as the repository's password.
func (a Account) Env(backend string) ([]string, error) {
	switch backend {
	case "s3":
		// A token left in the user's own environment belongs to other keys, and
		// sent along with these it has them refused.
		return []string{"AWS_ACCESS_KEY_ID=" + a.Name, "AWS_SECRET_ACCESS_KEY=" + a.Secret,
			"AWS_SESSION_TOKEN="}, nil
	case "sftp":
		// ssh takes a password from nobody but a person at a console, or a
		// program it is told to ask. That program is this one; see AnswerSSH.
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find this program, for ssh to ask it the password: %w", err)
		}
		// By its name alone, and the folder on the PATH. It is installed in the
		// user's own folder, and of a path with a letter in it that English has
		// not, as in "Jürgen", the ssh that comes with Windows makes another
		// one. It then asked nobody, and the server refused the sign-in.
		return []string{"SSH_ASKPASS=" + filepath.Base(self), "SSH_ASKPASS_REQUIRE=force", askedBySSH + "=" + a.Secret,
			"PATH=" + filepath.Dir(self) + string(os.PathListSeparator) + os.Getenv("PATH")}, nil
	default:
		return nil, fmt.Errorf("Spareshelf cannot sign in to %s storage with a name and a password", backend)
	}
}

// AnswerSSH answers ssh if it is what started this program, to ask for the
// password of an SFTP account, and reports whether it was. A main that can run
// restic calls it before anything else and exits when it was: ssh waits for the
// answer, and wants nothing with it.
func AnswerSSH() bool {
	password, asked := os.LookupEnv(askedBySSH)
	if !asked {
		return false
	}
	answerSSH(os.Stdout, strings.Join(os.Args[1:], " "), password)
	return true
}

// answerSSH gives the password to the question it belongs to. ssh sends its
// other ones the same way: whether to trust a server, what opens a key.
func answerSSH(w io.Writer, question, password string) {
	q := strings.ToLower(question)
	for _, other := range []string{"yes/no", "passphrase", "new password"} {
		if strings.Contains(q, other) {
			return
		}
	}
	fmt.Fprintln(w, password)
}
