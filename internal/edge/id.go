package edge

import (
	"crypto/rand"
	"encoding/base32"
	"strings"
)

var enc = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewID returns a random 20-character id for responses and request logs.
func NewID() string {
	var b [12]byte
	rand.Read(b[:])
	return strings.ToLower(enc.EncodeToString(b[:]))
}
