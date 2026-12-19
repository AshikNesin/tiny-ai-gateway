package gateway

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"strings"
)

// Provider keys pasted into the admin page are stored in SQLite encrypted,
// as "enc:..." references (ADR-0022). The encryption key comes from the
// TINY_AIGW_SECRET_KEY environment variable, which the gateway requires to
// start (ADR-0025), so a copy of the database file or a backup alone does
// not reveal provider keys.
//
// The cipher is AES-256-GCM from the standard library. GCM both hides the
// text and detects tampering: a changed byte makes decryption fail instead
// of producing a wrong key. Each value gets a fresh random 12-byte nonce,
// stored in front of the ciphertext. See learn/12-security.md.

// MasterKeyEnv names the environment variable that holds the master key.
const MasterKeyEnv = "TINY_AIGW_SECRET_KEY"

// ErrNoMasterKey is returned when a key must be stored or read encrypted
// but TINY_AIGW_SECRET_KEY is not set.
var ErrNoMasterKey = errors.New("secret: set " + MasterKeyEnv + " to store provider keys in the database")

// CanSeal reports whether a master key is configured.
func canSeal() bool { return os.Getenv(MasterKeyEnv) != "" }

// RequireMasterKey is checked before the gateway starts: without the master
// key it does not start at all (ADR-0025). The message says how to make one.
func RequireMasterKey() error {
	if canSeal() {
		return nil
	}
	return errors.New(MasterKeyEnv + " is not set. The gateway needs it to encrypt the provider keys\n" +
		"you paste on the admin page. Set it to a long random secret, and keep a copy somewhere\n" +
		"safe: stored keys cannot be read without it. For example:\n\n" +
		"  export " + MasterKeyEnv + "=$(openssl rand -base64 32)")
}

// aead builds the cipher from the master key. Any length of text works:
// SHA-256 turns it into the 32 bytes AES-256 needs. It should be long and
// random (openssl rand -base64 32).
func aead() (cipher.AEAD, error) {
	mk := os.Getenv(MasterKeyEnv)
	if mk == "" {
		return nil, ErrNoMasterKey
	}
	k := sha256.Sum256([]byte(mk))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts a provider key and returns the reference to store.
func Seal(plain string) (string, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return "", errors.New("secret: empty key")
	}
	g, err := aead()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := g.Seal(nonce, nonce, []byte(plain), nil) // nonce, then ciphertext and tag
	return "enc:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// unseal decrypts the part of an "enc:" reference after the prefix.
func unseal(s string) (string, error) {
	g, err := aead()
	if errors.Is(err, ErrNoMasterKey) {
		return "", errors.New("secret: " + MasterKeyEnv + " is not set, so a stored provider key cannot be decrypted")
	}
	if err != nil {
		return "", err
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) < g.NonceSize() {
		return "", errors.New("secret: malformed enc: value")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	if err != nil {
		return "", errors.New("secret: cannot decrypt a stored provider key (was " + MasterKeyEnv + " changed?)")
	}
	return string(plain), nil
}

// Describe says what a reference is without revealing a secret, for the
// admin page: "env:ANTHROPIC_API_KEY", "file:/run/key", "stored (encrypted)".
func describeRef(ref string) string {
	kind, rest, _ := strings.Cut(ref, ":")
	switch kind {
	case "env", "file":
		return kind + ":" + rest
	case "enc":
		return "stored (encrypted)"
	case "value":
		return "stored (plain text)"
	}
	return "invalid"
}
