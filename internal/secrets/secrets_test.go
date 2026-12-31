package secrets

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	s := &Store{Dir: t.TempDir()}

	// A realistic repo password: 40 Crockford base32 chars grouped in fives.
	const pw = "K3M7Q-9XZAT-24VWH-P8RNY-5BCDF-GJ6KM-NQ7ST-VWX92"

	if err := s.Set("docs-archive", pw); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !s.Has("docs-archive") {
		t.Error("Has returned false after Set")
	}
	got, err := s.Get("docs-archive")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != pw {
		t.Errorf("round trip mismatch: got %d chars, want %d", len(got), len(pw))
	}
}

func TestOverwriteReplaces(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.Set("k", "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("k", "second"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("k")
	if err != nil {
		t.Fatal(err)
	}
	if got != "second" {
		t.Errorf("got %q, want second", got)
	}
}

func TestMissingIsErrNotFound(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	_, err := s.Get("nope")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
	if s.Has("nope") {
		t.Error("Has returned true for a missing secret")
	}
	// Storage that nobody has given a password yet has no name for one either.
	for _, name := range []string{"nope", ""} {
		if _, err := s.Modified(name); !errors.Is(err, ErrNotFound) || !s.Lacks(name) {
			t.Errorf("%q: %v, and the store lacks it: %v", name, err, s.Lacks(name))
		}
	}
}

// Secret names become filenames, so traversal and separators must be refused
// rather than silently writing outside the store.
func TestRejectsUnsafeNames(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	for _, name := range []string{"", ".", "..", "../escape", `a\b`, "a/b", "a:b", "a*b", `a"b`} {
		if err := s.Set(name, "x"); err == nil {
			t.Errorf("Set(%q) was accepted; want rejection", name)
		}
	}
}

// A blob that is not a valid DPAPI structure must fail loudly, not return junk.
func TestCorruptBlobFails(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.Set("k", "value"); err != nil {
		t.Fatal(err)
	}
	p, err := s.path("k")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not a dpapi blob"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("k"); err == nil {
		t.Error("corrupt blob was accepted")
	} else if !strings.Contains(err.Error(), "unwrap") {
		t.Errorf("unhelpful error for corrupt blob: %v", err)
	}
	// It is told from one that was never there, and another can take its place.
	if _, err := s.Get("k"); !errors.Is(err, ErrSealed) || errors.Is(err, ErrNotFound) || !s.Lacks("k") {
		t.Errorf("%v, and the store lacks it: %v", err, s.Lacks("k"))
	}
	if err := s.Set("k", "typed again"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get("k"); err != nil || got != "typed again" || s.Lacks("k") {
		t.Errorf("typed again it is %q: %v", got, err)
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("k"); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	if err := s.Delete("k"); err != nil {
		t.Fatalf("second delete should be a no-op: %v", err)
	}
}

// Wrapping must actually encrypt — the plaintext must not be findable on disk.
func TestStoredBlobDoesNotContainPlaintext(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	const pw = "SUPERSECRETVALUE12345"
	if err := s.Set("k", pw); err != nil {
		t.Fatal(err)
	}
	p, _ := s.path("k")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), pw) {
		t.Error("plaintext found in the stored blob")
	}
}
