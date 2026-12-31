package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"golang.org/x/sys/windows"
)

// A source added under the 8.3 short name of a USB-only key's folder covers
// the key all the same, so a backup of it is found as a leak.
func TestASourceUnderAnotherSpellingStillCoversTheKey(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "Signing Keys Folder")
	key := filepath.Join(keys, "recovery.key")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("DUMMY"), 0o600); err != nil {
		t.Fatal(err)
	}
	long, _ := windows.UTF16PtrFromString(keys)
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	short := windows.UTF16ToString(buf[:n])
	if err != nil || strings.EqualFold(short, keys) {
		t.Skip("this volume makes no 8.3 names")
	}
	cfg := &config.Config{
		Sources: []config.Source{{ID: "keys", Name: "Keys", Paths: []string{short}}},
		Keys:    &config.KeyVault{Items: []config.KeyItem{{ID: "recovery", Path: key, USBOnly: true}}},
	}
	if got := coveringSources(cfg, cfg.Keys.Items[0]); len(got) != 1 {
		t.Errorf("a source at %s does not cover %s", short, key)
	}
}
