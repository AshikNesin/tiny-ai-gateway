package gateway

import (
	"net/http"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// maxStoredResponse is the most of a response kept for a key that stores
// bodies (ADR-0032). Nothing else limits how long a response is, so this
// bounds the copy held in memory while it streams; past it the rest is cut
// and the row marked truncated. A model's reply never comes near it.
//
// The request has no limit of its own: it is already in memory, whole,
// and the key's max_body_bytes (25 MiB unless set) caps it on the way in.
const maxStoredResponse = 32 << 20

// bodyCapture is an http.ResponseWriter that passes everything through to
// the client and keeps a copy of the first maxStoredResponse bytes. It sees
// exactly what the client sees: a passthrough response byte for byte, a
// unified response after translation, a stream event by event, an error
// body the gateway wrote itself.
type bodyCapture struct {
	http.ResponseWriter
	buf       []byte
	truncated bool
}

func (b *bodyCapture) Write(p []byte) (int, error) {
	if room := maxStoredResponse - len(b.buf); room > 0 {
		b.buf = append(b.buf, p[:min(len(p), room)]...)
		if len(p) > room {
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return b.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the real writer, so flushes
// and write deadlines keep working through the capture.
func (b *bodyCapture) Unwrap() http.ResponseWriter { return b.ResponseWriter }

// captureBodies starts keeping the bodies of this request if its key opted
// in, and returns the writer the handler must use from now on. It is
// called right after authentication: before it the key is not known, and
// a request with no valid key is never stored.
func (c *call) captureBodies(w http.ResponseWriter) http.ResponseWriter {
	if c.key == nil || !c.key.LogBodies {
		return w
	}
	c.capture = &bodyCapture{ResponseWriter: w}
	return c.capture
}

// bodyRow builds the stored bodies, or nil for a key that does not store
// them. The request is stored whole; string() copies it, so the row does
// not keep the handler's buffer alive while it waits in the queue.
func (c *call) bodyRow() *store.BodyRow {
	if c.capture == nil {
		return nil
	}
	return &store.BodyRow{RequestID: c.row.ID, TS: c.row.TS, KeyID: c.row.KeyID,
		Request: string(c.reqBody), Response: string(c.capture.buf),
		ResponseTruncated: c.capture.truncated}
}
