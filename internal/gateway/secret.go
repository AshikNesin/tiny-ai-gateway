// Provider keys are held in a type that refuses to print itself.
//
// A provider key wrapped in Secret prints as "***" through fmt, slog and
// encoding/json, so logging a config struct by accident leaks nothing.
// Code that really needs the value calls Reveal, which is easy to grep for.
// See learn/05-config-and-snapshots.md.

package gateway

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Secret is an opaque credential.
type Secret struct{ v string }

// New wraps a value.
func newSecret(v string) Secret { return Secret{v: v} }

// Reveal returns the raw value. Call it only where the value leaves the
// process for its intended destination (an outbound auth header).
func (s Secret) Reveal() string { return s.v }

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool { return s.v == "" }

func (s Secret) String() string               { return "***" }
func (s Secret) GoString() string             { return "Secret{***}" }
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"***"`), nil }
func (s Secret) MarshalText() ([]byte, error) { return []byte("***"), nil }

// errBadRef is returned for a reference in an unknown form.
var errBadRef = errors.New("secret: reference must start with env:, file:, enc: or value:")

// Resolve turns a stored reference into a Secret.
//
//	env:NAME      the environment variable NAME (must be set and non-empty)
//	file:/path    the file's contents, trailing whitespace trimmed
//	enc:DATA      a key pasted into the admin page, encrypted (sealed.go)
//	value:TEXT    TEXT itself; for local development and tests only
//
// Plain text without a prefix is refused, so a real key pasted into an
// imported file is an error instead of a silent leak.
func resolveSecret(ref string) (Secret, error) {
	kind, rest, ok := strings.Cut(ref, ":")
	if !ok {
		return Secret{}, errBadRef
	}
	switch kind {
	case "env":
		v := os.Getenv(rest)
		if v == "" {
			return Secret{}, fmt.Errorf("secret: environment variable %s is not set", rest)
		}
		return newSecret(v), nil
	case "file":
		b, err := os.ReadFile(rest)
		if err != nil {
			return Secret{}, fmt.Errorf("secret: %w", err)
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return Secret{}, fmt.Errorf("secret: file %s is empty", rest)
		}
		return newSecret(v), nil
	case "enc":
		v, err := unseal(rest)
		return newSecret(v), err
	case "value":
		return newSecret(rest), nil
	}
	return Secret{}, errBadRef
}
