// Package policykey reads and writes policy keys, which are P-256 signing keys, in
// a password-protected form that other tools open too:
//
//	-----BEGIN ENCRYPTED PRIVATE KEY-----
//	PKCS#8 EncryptedPrivateKeyInfo, PBES2:
//	  PBKDF2 with HMAC-SHA256, 600,000 rounds, a 16-byte salt
//	  AES-256-CBC, a 16-byte IV
//	around a PKCS#8 P-256 private key
//
// which is .NET's ExportEncryptedPkcs8PrivateKeyPem with
// PbeParameters(Aes256Cbc, SHA256, 600000). Tests prove that this package and
// .NET read each other's files.
package policykey

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
)

// Iterations is PBKDF2's round count, what OWASP recommends for HMAC-SHA256.
const Iterations = 600000

// MinPassword is the shortest password a key may get, in characters.
const MinPassword = 12

const (
	pemPlain     = "PRIVATE KEY"
	pemProtected = "ENCRYPTED PRIVATE KEY"
)

var (
	oidPBES2      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidHMACSHA1   = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 7}
	oidHMACSHA256 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 9}
	oidHMACSHA384 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 10}
	oidHMACSHA512 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 11}
	oidAES128CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 2}
	oidAES192CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 22}
	oidAES256CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
)

type encryptedPrivateKeyInfo struct {
	Algo pkix.AlgorithmIdentifier
	Data []byte
}

type pbes2Params struct {
	KDF pkix.AlgorithmIdentifier
	Enc pkix.AlgorithmIdentifier
}

type pbkdf2Params struct {
	Salt   []byte
	Iter   int
	KeyLen int                      `asn1:"optional"`
	PRF    pkix.AlgorithmIdentifier `asn1:"optional"`
}

var (
	// ErrWrongPassword is a password that does not open the file — or a file
	// damaged in a way that cannot be told apart from one.
	ErrWrongPassword = errors.New("the password is wrong, or the file is damaged")
	// ErrNotAKey is a file that is not a PKCS#8 P-256 private key in PEM.
	ErrNotAKey = errors.New("not a P-256 private key in PKCS#8 PEM form")
	// ErrProtected is a file that already has a password.
	ErrProtected = errors.New("it already has a password")
)

// State is what a key file looks like from outside.
type State int

const (
	NotAKey State = iota
	Plain
	Protected
)

// Inspect says whether data is a policy key file, and whether it has a
// password. It reads the PEM label only; nothing is decrypted.
func Inspect(data []byte) State {
	block, _ := pem.Decode(data)
	switch {
	case block == nil:
		return NotAKey
	case block.Type == pemProtected:
		return Protected
	case block.Type == pemPlain:
		return Plain
	}
	return NotAKey
}

// IsProtected reports a file with the protected label, from its first bytes.
// Used where only the start of a file is at hand.
func IsProtected(head []byte) bool {
	return bytes.Contains(head, []byte("-----BEGIN "+pemProtected+"-----"))
}

// parsePlain returns the PKCS#8 bytes of an unprotected P-256 key, unchanged,
// and the key they hold.
func parsePlain(data []byte) ([]byte, *ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, nil, ErrNotAKey
	}
	if block.Type == pemProtected {
		return nil, nil, ErrProtected
	}
	if block.Type != pemPlain {
		return nil, nil, ErrNotAKey
	}
	k, err := p256(block.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return block.Bytes, k, nil
}

func p256(der []byte) (*ecdsa.PrivateKey, error) {
	any, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, ErrNotAKey
	}
	k, ok := any.(*ecdsa.PrivateKey)
	if !ok || k.Curve != elliptic.P256() {
		return nil, ErrNotAKey
	}
	return k, nil
}

// CheckPassword refuses a password that is too short.
func CheckPassword(password string) error {
	if len([]rune(password)) < MinPassword {
		return fmt.Errorf("the password must be at least %d characters", MinPassword)
	}
	return nil
}

// Protect puts a password on an unprotected key file and returns the new
// file. The key's own PKCS#8 bytes are encrypted exactly as they are, not
// re-encoded, and the result is opened again with the password and compared
// before it is returned: a file that would not open is never handed back.
func Protect(plain []byte, password string) ([]byte, error) {
	if err := CheckPassword(password); err != nil {
		return nil, err
	}
	der, key, err := parsePlain(plain)
	if err != nil {
		return nil, err
	}
	out, err := encrypt(der, password)
	if err != nil {
		return nil, err
	}
	back, err := Open(out, password)
	if err != nil {
		return nil, fmt.Errorf("the protected file did not open again: %w", err)
	}
	if !Same(key, back) {
		return nil, errors.New("the protected file does not hold the same key")
	}
	return out, nil
}

func encrypt(der []byte, password string) ([]byte, error) {
	salt := make([]byte, 16)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, Iterations, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(dk)
	if err != nil {
		return nil, err
	}
	pad := aes.BlockSize - len(der)%aes.BlockSize
	buf := append(append([]byte(nil), der...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)

	kdf, err := asn1.Marshal(pbkdf2Params{Salt: salt, Iter: Iterations,
		PRF: pkix.AlgorithmIdentifier{Algorithm: oidHMACSHA256, Parameters: asn1.NullRawValue}})
	if err != nil {
		return nil, err
	}
	ivDER, err := asn1.Marshal(iv)
	if err != nil {
		return nil, err
	}
	params, err := asn1.Marshal(pbes2Params{
		KDF: pkix.AlgorithmIdentifier{Algorithm: oidPBKDF2, Parameters: asn1.RawValue{FullBytes: kdf}},
		Enc: pkix.AlgorithmIdentifier{Algorithm: oidAES256CBC, Parameters: asn1.RawValue{FullBytes: ivDER}},
	})
	if err != nil {
		return nil, err
	}
	info, err := asn1.Marshal(encryptedPrivateKeyInfo{
		Algo: pkix.AlgorithmIdentifier{Algorithm: oidPBES2, Parameters: asn1.RawValue{FullBytes: params}},
		Data: buf,
	})
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemProtected, Bytes: info}), nil
}

// Open decrypts a protected key file and returns the key.
func Open(protected []byte, password string) (*ecdsa.PrivateKey, error) {
	der, err := decrypt(protected, password)
	if err != nil {
		return nil, err
	}
	return p256(der)
}

// maxIterations bounds the work a hostile or damaged file can ask for.
const maxIterations = 10_000_000

func decrypt(data []byte, password string) ([]byte, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != pemProtected {
		return nil, ErrNotAKey
	}
	var info encryptedPrivateKeyInfo
	if rest, err := asn1.Unmarshal(block.Bytes, &info); err != nil || len(rest) != 0 {
		return nil, ErrNotAKey
	}
	if !info.Algo.Algorithm.Equal(oidPBES2) {
		return nil, fmt.Errorf("unsupported encryption %v", info.Algo.Algorithm)
	}
	var p pbes2Params
	if _, err := asn1.Unmarshal(info.Algo.Parameters.FullBytes, &p); err != nil {
		return nil, ErrNotAKey
	}
	if !p.KDF.Algorithm.Equal(oidPBKDF2) {
		return nil, fmt.Errorf("unsupported key derivation %v", p.KDF.Algorithm)
	}
	var kp pbkdf2Params
	if _, err := asn1.Unmarshal(p.KDF.Parameters.FullBytes, &kp); err != nil {
		return nil, ErrNotAKey
	}
	if kp.Iter < 1 || kp.Iter > maxIterations {
		return nil, fmt.Errorf("implausible round count %d", kp.Iter)
	}
	prf := sha1.New // the standard's default when none is named
	if len(kp.PRF.Algorithm) > 0 {
		switch {
		case kp.PRF.Algorithm.Equal(oidHMACSHA1):
		case kp.PRF.Algorithm.Equal(oidHMACSHA256):
			prf = sha256.New
		case kp.PRF.Algorithm.Equal(oidHMACSHA384):
			prf = sha512.New384
		case kp.PRF.Algorithm.Equal(oidHMACSHA512):
			prf = sha512.New
		default:
			return nil, fmt.Errorf("unsupported PRF %v", kp.PRF.Algorithm)
		}
	}
	var keyLen int
	switch {
	case p.Enc.Algorithm.Equal(oidAES128CBC):
		keyLen = 16
	case p.Enc.Algorithm.Equal(oidAES192CBC):
		keyLen = 24
	case p.Enc.Algorithm.Equal(oidAES256CBC):
		keyLen = 32
	default:
		return nil, fmt.Errorf("unsupported cipher %v", p.Enc.Algorithm)
	}
	var iv []byte
	if _, err := asn1.Unmarshal(p.Enc.Parameters.FullBytes, &iv); err != nil || len(iv) != aes.BlockSize {
		return nil, ErrNotAKey
	}
	if len(info.Data) == 0 || len(info.Data)%aes.BlockSize != 0 {
		return nil, ErrNotAKey
	}
	dk, err := pbkdf2.Key(func() hash.Hash { return prf() }, password, kp.Salt, kp.Iter, keyLen)
	if err != nil {
		return nil, err
	}
	c, err := aes.NewCipher(dk)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(info.Data))
	cipher.NewCBCDecrypter(c, iv).CryptBlocks(out, info.Data)
	// PKCS#7 padding. A wrong password almost always breaks it; when it does
	// not, the PKCS#8 parse that follows does.
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(out) {
		return nil, ErrWrongPassword
	}
	want := bytes.Repeat([]byte{byte(pad)}, pad)
	if !hmac.Equal(out[len(out)-pad:], want) {
		return nil, ErrWrongPassword
	}
	der := out[:len(out)-pad]
	if _, err := x509.ParsePKCS8PrivateKey(der); err != nil {
		return nil, ErrWrongPassword
	}
	return der, nil
}

// PlainKey returns the key in an unprotected file.
func PlainKey(plain []byte) (*ecdsa.PrivateKey, error) {
	_, k, err := parsePlain(plain)
	return k, err
}

// Same reports whether two keys are the same key, by their public halves.
func Same(a, b *ecdsa.PrivateKey) bool {
	if a == nil || b == nil {
		return false
	}
	pa, err1 := a.PublicKey.ECDH()
	pb, err2 := b.PublicKey.ECDH()
	return err1 == nil && err2 == nil && pa.Equal(pb)
}
