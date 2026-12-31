package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckMonitorURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"":                        true,
		"https://hc-ping.com/abc": true,
		" https://hc-ping.com/abc/slug?create=1 ": true,
		"http://hc-ping.com/abc":                  false,
		"hc-ping.com/abc":                         false,
		"not a url":                               false,
	} {
		if got := checkMonitorURL(u) == ""; got != ok {
			t.Errorf("checkMonitorURL(%q) accepted = %v, want %v", u, got, ok)
		}
	}
}

func TestLogTailStartsOnAWholeLine(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	p := filepath.Join(dir, "Spareshelf", "logs", "spareshelf.log")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	line := strings.Repeat("x", 99) + "\n"
	if err := os.WriteFile(p, []byte("FIRST-LINE-CUT\n"+strings.Repeat(line, logTailBytes/100+50)+"newest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := (&App{}).LogTail()
	if v.Error != "" {
		t.Fatal(v.Error)
	}
	if strings.Contains(v.Text, "FIRST-LINE-CUT") || !strings.HasPrefix(v.Text, strings.Repeat("x", 99)) {
		t.Fatalf("tail does not start on a whole line: %q", v.Text[:40])
	}
	if !strings.HasSuffix(v.Text, "newest\n") || len(v.Text) > logTailBytes {
		t.Fatal("tail lost the newest line or read too much")
	}
}
