package server

import (
	"net/http"

	"github.com/ashiknesin/tiny-ai-gateway/db"
)

// maxStoredBody is the most of each body (request, response) kept for a
// key that stores bodies (ADR-0028). The rest is cut off and the row is
// marked truncated. It also bounds the extra memory a stored request
// costs while it is in flight.
const maxStoredBody = 256 << 10

// bodyCapture is an http.ResponseWriter that passes everything through to
// the client and keeps a copy of the first maxStoredBody bytes. It sees
// exactly what the client sees: a passthrough response byte for byte, a
// unified response after translation, a stream event by event, an error
// body the gateway wrote itself.
type bodyCapture struct {
	http.ResponseWriter
	buf       []byte
	truncated bool
}

func (b *bodyCapture) Write(p []byte) (int, error) {
	if room := maxStoredBody - len(b.buf); room > 0 {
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
// them. The request is copied, so the row does not hold the whole body in
// memory while it waits in the queue.
func (c *call) bodyRow() *db.BodyRow {
	if c.capture == nil {
		return nil
	}
	req := c.reqBody
	reqCut := len(req) > maxStoredBody
	if reqCut {
		req = req[:maxStoredBody]
	}
	return &db.BodyRow{RequestID: c.row.ID, TS: c.row.TS, KeyID: c.row.KeyID,
		Request: string(req), Response: string(c.capture.buf),
		RequestTruncated: reqCut, ResponseTruncated: c.capture.truncated}
}
