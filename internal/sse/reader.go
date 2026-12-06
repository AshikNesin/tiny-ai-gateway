// Package sse reads and writes Server-Sent Events incrementally.
//
// TCP delivers bytes, not events: one Read may hold half an event or three.
// Reader keeps the unfinished tail between reads, handles \n, \r\n and a
// lone \r as line endings, skips comment lines, joins multi-line data, and
// refuses lines longer than a cap so a peer that never sends a newline
// cannot grow memory without bound.
//
// See learn/03-streaming-and-sse.md and ADR-0008.
package sse

import (
	"bytes"
	"errors"
	"io"
)

// DefaultMaxLine is the longest line Reader accepts (1 MiB).
const DefaultMaxLine = 1 << 20

// ErrLineTooLong is returned when a line exceeds the reader's cap.
var ErrLineTooLong = errors.New("sse: line too long")

// Event is one dispatched event. Its slices are owned by the Reader and
// stay valid only until the next call to Next.
type Event struct {
	Type []byte // the "event" field; empty means the default "message"
	Data []byte // all "data" lines joined with \n
	ID   []byte
}

// Reader pulls events from an io.Reader.
type Reader struct {
	r          io.Reader
	buf        []byte
	start, end int
	maxLine    int
	skipLF     bool // last line ended in \r; a following \n belongs to it
	err        error

	typ, data, id []byte
	hasData       bool
}

// NewReader returns a Reader with a 4 KiB initial buffer that grows up to
// maxLine (DefaultMaxLine if maxLine <= 0).
func NewReader(r io.Reader, maxLine int) *Reader {
	if maxLine <= 0 {
		maxLine = DefaultMaxLine
	}
	return &Reader{r: r, buf: make([]byte, min(4096, maxLine)), maxLine: maxLine}
}

// Next returns the next event. At the end of input it returns io.EOF; an
// event that was not terminated by a blank line is discarded, as the SSE
// specification requires. Callers decide whether that means truncation.
func (r *Reader) Next() (Event, error) {
	r.typ, r.data, r.id, r.hasData = r.typ[:0], r.data[:0], r.id[:0], false
	for {
		line, err := r.readLine()
		if err != nil {
			return Event{}, err
		}
		if len(line) == 0 { // blank line: dispatch
			if r.hasData {
				return Event{Type: r.typ, Data: r.data, ID: r.id}, nil
			}
			r.typ = r.typ[:0]
			continue
		}
		if line[0] == ':' { // comment, usually a keep-alive
			continue
		}
		field, value := line, line[len(line):]
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			field, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		// Values are copied out of buf: reading the next line may move it.
		switch string(field) {
		case "data":
			if r.hasData {
				r.data = append(r.data, '\n')
			}
			r.data = append(r.data, value...)
			r.hasData = true
		case "event":
			r.typ = append(r.typ[:0], value...)
		case "id":
			r.id = append(r.id[:0], value...)
		}
	}
}

// readLine returns the next line without its terminator, as a slice into
// r.buf that is valid until the next readLine.
func (r *Reader) readLine() ([]byte, error) {
	for {
		if r.skipLF && r.start < r.end {
			if r.buf[r.start] == '\n' {
				r.start++
			}
			r.skipLF = false
		}
		if r.start < r.end {
			b := r.buf[r.start:r.end]
			for i, c := range b {
				if c == '\n' || c == '\r' {
					r.start += i + 1
					r.skipLF = c == '\r'
					return b[:i], nil
				}
			}
		}
		if r.err != nil {
			return nil, r.err
		}
		// Need more bytes: move the partial line to the front, grow if full.
		if r.start > 0 {
			r.end = copy(r.buf, r.buf[r.start:r.end])
			r.start = 0
		}
		if r.end == len(r.buf) {
			if len(r.buf) >= r.maxLine {
				return nil, ErrLineTooLong
			}
			nb := make([]byte, min(2*len(r.buf), r.maxLine))
			copy(nb, r.buf[:r.end])
			r.buf = nb
		}
		n, err := r.r.Read(r.buf[r.end:])
		r.end += n
		if err != nil {
			r.err = err
		}
	}
}
