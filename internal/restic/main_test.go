package restic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeArgsTo names a file for this program to write its own arguments into,
// when a test has restic start it in place of rclone or ssh.
const writeArgsTo = "SPARESHELF_TEST_WRITE_ARGS"

func TestMain(m *testing.M) {
	if AnswerSSH() {
		return
	}
	if out := os.Getenv(writeArgsTo); out != "" {
		args, _ := json.Marshal(os.Args[1:])
		_ = os.WriteFile(out, args, 0o600)
		os.Exit(1)
	}
	if n, _ := strconv.ParseInt(os.Getenv(breakOffAfter), 10, 64); n > 0 {
		brokenSSH(n)
	}
	if rate, _ := strconv.ParseInt(os.Getenv(slowLine), 10, 64); rate > 0 {
		slowSSH(rate)
	}
	if drive := os.Getenv(pullsOut); drive != "" {
		pulledOut(drive)
	}
	if at := os.Getenv(locksIn); at != "" {
		onlyLocks(at)
	}
	if why := os.Getenv(refusesLocks); why != "" {
		askForALock(why)
	}
	if told := os.Getenv(endsWellWith); told != "" {
		_, _ = os.Stderr.WriteString(told)
		_, _ = os.Stdout.WriteString("[]\n")
		return
	}
	os.Exit(m.Run())
}

// resticAt is where the restic on this PC is, if there is one.
func resticAt() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
}

// resticHere is the restic on this PC, for a test that needs a real one.
func resticHere(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat(resticAt()); err != nil {
		t.Skip("restic not installed")
	}
	return resticAt()
}
