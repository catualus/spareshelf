package storagetest

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// NamesNobody checks the file of a key in a repository, which anyone can read who gets at the
// storage: neither this PC nor its user is in it.
func NamesNobody(t testing.TB, key []byte) {
	t.Helper()
	var says map[string]any
	if err := json.Unmarshal(key, &says); err != nil {
		t.Fatal(err)
	}
	if says["hostname"] != "pc" || says["username"] != "me" {
		t.Errorf("the key says it was made on %v by %v", says["hostname"], says["username"])
	}
	// These two are random, and a short name may well be somewhere in them.
	delete(says, "data")
	delete(says, "salt")
	rest, err := json.Marshal(says)
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{pc, me.Username, filepath.Base(me.HomeDir)} {
		if strings.Contains(strings.ToLower(string(rest)), strings.ToLower(name)) {
			t.Errorf("the key names %s", name)
		}
	}
}
