package policykey

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every key here is made by the test. Nothing reads a real key.

const pw = "correct horse battery staple"

func dummyPlain(t *testing.T) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), k
}

func spki(t *testing.T, k *ecdsa.PrivateKey) string {
	t.Helper()
	b, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestProtectOpensWithItsPasswordAndNoOther(t *testing.T) {
	plain, key := dummyPlain(t)
	if Inspect(plain) != Plain {
		t.Fatal("a plain key does not read as plain")
	}
	prot, err := Protect(plain, pw)
	if err != nil {
		t.Fatal(err)
	}
	if Inspect(prot) != Protected || !IsProtected(prot[:60]) {
		t.Fatal("the protected file does not read as protected")
	}
	if strings.Contains(string(prot), string(plain[28:60])) {
		t.Error("the protected file carries the plain key's text")
	}
	back, err := Open(prot, pw)
	if err != nil || !Same(key, back) {
		t.Fatalf("open: %v, same=%v", err, Same(key, back))
	}
	if _, err := Open(prot, pw+"x"); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := Protect(prot, pw); !errors.Is(err, ErrProtected) {
		t.Errorf("protecting twice: %v", err)
	}
	if _, err := Protect(plain, "short"); err == nil {
		t.Error("a short password was accepted")
	}
	if _, err := Protect([]byte("not a key"), pw); !errors.Is(err, ErrNotAKey) {
		t.Errorf("not a key: %v", err)
	}
	// A different curve is not a policy key.
	k384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k384)
	if _, err := Protect(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), pw); !errors.Is(err, ErrNotAKey) {
		t.Errorf("a P-384 key: %v", err)
	}
	// Each protection is salted afresh.
	again, _ := Protect(plain, pw)
	if string(again) == string(prot) {
		t.Error("two protections of one key came out identical")
	}
}

func pwsh(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	return p
}

// runPS runs a PowerShell script with the dummy password and a file path in
// its environment, never on its command line.
func runPS(t *testing.T, script, file string) string {
	t.Helper()
	c := exec.Command(pwsh(t), "-NoProfile", "-NonInteractive", "-Command", script)
	c.Env = append(os.Environ(), "FS_TEST_PW="+pw, "FS_TEST_FILE="+file)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("pwsh: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// What Spareshelf writes, .NET reads.
func TestDotNetOpensWhatSpareshelfWrites(t *testing.T) {
	plain, key := dummyPlain(t)
	prot, err := Protect(plain, pw)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "ops.key")
	if err := os.WriteFile(f, prot, 0o600); err != nil {
		t.Fatal(err)
	}
	got := runPS(t, `$k = [System.Security.Cryptography.ECDsa]::Create()
$k.ImportFromEncryptedPem([System.IO.File]::ReadAllText($env:FS_TEST_FILE), $env:FS_TEST_PW)
[Convert]::ToBase64String($k.ExportSubjectPublicKeyInfo())`, f)
	if got != spki(t, key) {
		t.Errorf(".NET opened a different key:\n got %s\nwant %s", got, spki(t, key))
	}
}

// What .NET writes with the same parameters, Spareshelf reads.
func TestSpareshelfOpensWhatDotNetWrites(t *testing.T) {
	f := filepath.Join(t.TempDir(), "ops.key")
	pub := runPS(t, `$k = [System.Security.Cryptography.ECDsa]::Create([System.Security.Cryptography.ECCurve+NamedCurves]::nistP256)
$pbe = [System.Security.Cryptography.PbeParameters]::new(
	[System.Security.Cryptography.PbeEncryptionAlgorithm]::Aes256Cbc,
	[System.Security.Cryptography.HashAlgorithmName]::SHA256, 600000)
[System.IO.File]::WriteAllText($env:FS_TEST_FILE, $k.ExportEncryptedPkcs8PrivateKeyPem($env:FS_TEST_PW, $pbe))
[Convert]::ToBase64String($k.ExportSubjectPublicKeyInfo())`, f)
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if Inspect(data) != Protected {
		t.Fatal(".NET's file does not read as protected")
	}
	k, err := Open(data, pw)
	if err != nil {
		t.Fatal(err)
	}
	if spki(t, k) != pub {
		t.Error("Spareshelf opened a different key from .NET's file")
	}
	if _, err := Open(data, "not the password at all"); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("a wrong password on .NET's file: %v", err)
	}
}
