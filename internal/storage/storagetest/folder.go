package storagetest

import (
	"os/exec"
	"os/user"
	"testing"
)

// OnlyForReading has Windows let nobody write or delete in a folder, or below it, for as long
// as a test takes.
func OnlyForReading(t testing.TB, dir string) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", dir, "/remove:d", "*"+me.Uid, "/T", "/C", "/Q").Run() })
	if out, err := exec.Command("icacls", dir, "/deny", "*"+me.Uid+":(OI)(CI)(WD,AD,DE,DC)", "/T", "/C", "/Q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
