package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"time"
)

// Secret prefixes: what kind of secret a string is. Each secret is 32
// random bytes (base64url) behind its prefix; only its SHA-256 is stored,
// which is enough for a secret with that much entropy.
const (
	PrefixAPIKey            = "groot_" + "sk_"
	PrefixAccessToken       = "groot_" + "at_"
	PrefixRefreshToken      = "groot_" + "rt_"
	PrefixAuthorizationCode = "groot_" + "ac_"
	PrefixClientSecret      = "groot_" + "cs_"
)

// Scope is the one OAuth scope: use the MCP server's tools as the user.
const Scope = "mcp"

// ConsentPath is the SPA page an authorization request lands on.
const ConsentPath = "/connect"

// scopeDescriptions words each scope for the consent page.
var scopeDescriptions = map[string]string{
	Scope: "Use this app's MCP tools, resources and prompts as you",
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return b
}

// randomToken is prefix and 32 random bytes, base64url without padding.
func randomToken(prefix string) string {
	return prefix + base64.RawURLEncoding.EncodeToString(randomBytes(32))
}

// randomID is 16 random bytes, base64url (client ids, request ids).
func randomID() string { return base64.RawURLEncoding.EncodeToString(randomBytes(16)) }

// HashToken is the stored form of a secret: its SHA-256, hex.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// S256Challenge is the PKCE S256 challenge of a verifier:
// base64url(SHA-256(verifier)).
func S256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// isoTime formats ms like JavaScript's Date.toISOString.
func isoTime(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}

func isoTimePtr(ms *int64) *string {
	if ms == nil {
		return nil
	}
	s := isoTime(*ms)
	return &s
}

// originOf is the scheme://host of a URL (JavaScript's URL.origin).
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.TrimSuffix(raw, "/")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// sameResource reports whether a and b name the same resource: compared
// without a fragment or one trailing slash.
func sameResource(a, b string) bool {
	return normalizeResource(a) == normalizeResource(b)
}

func normalizeResource(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" {
		return v
	}
	u.Fragment, u.RawFragment = "", ""
	u.Host = strings.ToLower(u.Host)
	if u.Path == "" && u.Host != "" {
		u.Path = "/"
	}
	return strings.TrimSuffix(u.String(), "/")
}
