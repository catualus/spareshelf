package config

import (
	"os"
	"strings"
	"testing"
)

// The name a PC's backups are stored under is written down once and kept.
// Worked out afresh each time, it would change with the computer's name, and
// every backup made before that would stop being this PC's.
func TestThePCsNameIsWrittenDownOnce(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	if c := Default("restic"); c.PC == "" || c.PC != ThisPC() {
		t.Fatalf("a new install stores its backups as %q, want this computer's name %q", c.PC, ThisPC())
	}

	// Settings from before the name was kept in them: the backups they already
	// made are under the computer's name, as restic does by itself.
	c := Default("restic")
	c.PC = ""
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil || got.PC != ThisPC() {
		t.Fatalf("PC = %q, want %q: %v", got.PC, ThisPC(), err)
	}
	p, _ := Path()
	if data, err := os.ReadFile(p); err != nil || !strings.Contains(string(data), `"pc": "`+ThisPC()+`"`) {
		t.Errorf("the name was not written to the settings file: %v", err)
	}

	// The computer has another name now. Its backups keep theirs.
	if err := Update(func(c *Config) error { c.PC = "Old-Name"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, err = Load(); err != nil || got.PC != "Old-Name" {
		t.Errorf("PC = %q after the computer was renamed, want the name it was set up under: %v", got.PC, err)
	}
	if !got.Mine("box", "OLD-NAME") || got.Mine("box", ThisPC()) {
		t.Error("backups are told apart by something other than the name in the settings")
	}
}

// Settings read off a key stick are another PC's. Whatever they say about its
// name is kept, and nothing is made up where they say nothing.
func TestAnotherPCsSettingsAreNotGivenThisOnesName(t *testing.T) {
	for data, want := range map[string]string{
		`{"version":2,"pc":"DESK","categories":[{"id":"x","name":"X"}]}`: "DESK",
		`{"version":2,"categories":[{"id":"x","name":"X"}]}`:             "",
		legacyJSON: "",
	} {
		if c, err := Parse([]byte(data)); err != nil || c.PC != want {
			t.Errorf("PC = %q, want %q: %v", c.PC, want, err)
		}
	}
}
