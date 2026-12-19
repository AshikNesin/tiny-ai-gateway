package llm

import (
	"bytes"
	"errors"
	"io"
)

// SSEMaxLine is the longest line Reader accepts (1 MiB).
const SSEMaxLine = 1 << 20

// ErrSSELineTooLong is returned when a line exceeds the reader's cap.
var ErrSSELineTooLong = errors.New("sse: line too long")

// Event is one dispatched event. Its slices are owned by the Reader and
// stay valid only until the next call to Next.
type SSEEvent struct {
	Type []byte // the "event" field; empty means the default "message"
	Data []byte // all "data" lines joined with \n
	ID   []byte
}

// Reader pulls events from an io.Reader.
type SSEReader struct {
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
// maxLine (SSEMaxLine if maxLine <= 0).
func NewSSEReader(r io.Reader, maxLine int) *SSEReader {
	if maxLine <= 0 {
		maxLine = SSEMaxLine
	}
	return &SSEReader{r: r, buf: make([]byte, min(4096, maxLine)), maxLine: maxLine}
}

// Next returns the next event. At the end of input it returns io.EOF; an
// event that was not terminated by a blank line is discarded, as the SSE
// specification requires. Callers decide whether that means truncation.
func (r *SSEReader) Next() (SSEEvent, error) {
	r.typ, r.data, r.id, r.hasData = r.typ[:0], r.data[:0], r.id[:0], false
	for {
		line, err := r.readLine()
		if err != nil {
			return SSEEvent{}, err
		}
		if len(line) == 0 { // blank line: dispatch
			if r.hasData {
				return SSEEvent{Type: r.typ, Data: r.data, ID: r.id}, nil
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
func (r *SSEReader) readLine() ([]byte, error) {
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
				return nil, ErrSSELineTooLong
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
func AppendSSE(dst []byte, typ string, data []byte) []byte {
	if typ != "" {
		dst = append(dst, "event: "...)
		dst = append(dst, typ...)
		dst = append(dst, '\n')
	}
	for {
		i := bytes.IndexByte(data, '\n')
		dst = append(dst, "data: "...)
		if i < 0 {
			dst = append(dst, data...)
			break
		}
		dst = append(dst, data[:i]...)
		dst = append(dst, '\n')
		data = data[i+1:]
	}
	return append(dst, '\n', '\n')
}
