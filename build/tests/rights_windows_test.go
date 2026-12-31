package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The tests are to have the rights that people have, also where the runner has more.
func TestPlainRights(t *testing.T) {
	if at := os.Getenv("TEST_WRITE_TO"); at != "" { // the program that has them
		if windows.GetCurrentProcessToken().IsElevated() {
			t.Error("it still has the rights of an administrator")
		}
		if err := os.WriteFile(at, nil, 0o600); err != nil {
			t.Error(err)
		}
		// It can start others in turn, as tests do with restic, and look after them.
		c := exec.Command("cmd", "/c", "exit")
		if err := c.Run(); err != nil {
			t.Error(err)
		}
		return
	}
	token, err := plainRights()
	if err != nil {
		t.Fatal(err)
	}
	was := plain
	plain = token
	defer func() { plain = was }()

	at := filepath.Join(t.TempDir(), "made")
	c := withPlainRights(exec.Command(os.Args[0], "-test.run=^TestPlainRights$", "-test.v"))
	c.Env = append(os.Environ(), "TEST_WRITE_TO="+at)
	if said, err := c.CombinedOutput(); err != nil || !strings.Contains(string(said), "--- PASS") {
		t.Errorf("%v\n%s", err, said)
	}
	sd, err := windows.GetNamedSecurityInfo(at, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if owner, _, err := sd.Owner(); err != nil || !owner.Equals(me.User.Sid) {
		t.Errorf("what it makes belongs to %v, %v", owner, err)
	}
}
