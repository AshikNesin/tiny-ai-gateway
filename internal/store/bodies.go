package store

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
)

// Stored bodies are gzip-compressed (ADR-0034). Agent prompts are JSON
// and code, and shrink about 3x; a streamed reply repeats the same JSON
// wrapper around every chunk, and shrinks 20x or more. Compression happens
// in WriteBatch, on the background writer, never on the request path
// (ADR-0011). Reading decompresses, so callers only ever see text.

const encodingGzip = "gzip"

// maxBodyText bounds what one stored body may expand to when read: more
// than any body the gateway writes (a request is capped by the key's
// max_body_bytes, a response at 32 MiB), so a damaged or hostile row
// cannot make a read allocate without limit.
const maxBodyText = 64 << 20

// compress returns s gzip-compressed.
func compress(s string) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf) // default level: 3x on prompts in ~3 ms per 450 KB
	io.WriteString(w, s)      // writes to a bytes.Buffer do not fail
	w.Close()
	return buf.Bytes()
}

// decompress reverses compress for a row stored with encoding gzip, and
// returns a plain row's text as it is.
func decompress(b []byte, encoding string) (string, error) {
	if encoding != encodingGzip {
		return string(b), nil
	}
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return "", fmt.Errorf("stored body: %w", err)
	}
	out, err := io.ReadAll(io.LimitReader(r, maxBodyText+1))
	if err != nil {
		return "", fmt.Errorf("stored body: %w", err)
	}
	if len(out) > maxBodyText {
		return "", fmt.Errorf("stored body: larger than %d bytes", maxBodyText)
	}
	return string(out), nil
}
