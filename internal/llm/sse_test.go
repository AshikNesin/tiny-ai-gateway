package llm

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

type got struct{ typ, data, id string }

func readAll(t testing.TB, r io.Reader) ([]got, error) {
	t.Helper()
	sr := NewSSEReader(r, 64)
	var out []got
	for {
		ev, err := sr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		out = append(out, got{string(ev.Type), string(ev.Data), string(ev.ID)})
	}
}

func TestSSEReader(t *testing.T) {
	in := ": ping\n\n" +
		"event: content_block_delta\ndata: {\"a\":1}\n\n" +
		"data: line1\r\ndata: line2\r\n\r\n" +
		"data:nospace\rid: 7\r\r" +
		"event: ignored-no-data\n\n" +
		"data: [DONE]\n\n" +
		"data: unterminated"
	want := []got{
		{"content_block_delta", `{"a":1}`, ""},
		{"", "line1\nline2", ""},
		{"", "nospace", "7"},
		{"", "[DONE]", ""},
	}
	evs, err := readAll(t, strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != len(want) {
		t.Fatalf("got %d events %+v, want %d", len(evs), evs, len(want))
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], want[i])
		}
	}
	// The same bytes delivered one at a time must give the same events.
	evs2, err := readAll(t, iotest.OneByteReader(strings.NewReader(in)))
	if err != nil || len(evs2) != len(want) {
		t.Fatalf("one-byte reads: %v %+v", err, evs2)
	}
}

func TestLineTooLong(t *testing.T) {
	_, err := readAll(t, strings.NewReader("data: "+strings.Repeat("x", 200)+"\n\n"))
	if !errors.Is(err, ErrSSELineTooLong) {
		t.Fatalf("err = %v, want ErrSSELineTooLong", err)
	}
}

func TestAppendEvent(t *testing.T) {
	b := AppendSSE(nil, "x", []byte("a\nb"))
	if string(b) != "event: x\ndata: a\ndata: b\n\n" {
		t.Fatalf("%q", b)
	}
	evs, _ := readAll(t, strings.NewReader(string(b)))
	if len(evs) != 1 || evs[0].data != "a\nb" {
		t.Fatalf("round trip: %+v", evs)
	}
}

// chunked delivers its input in pieces of the given sizes.
type chunked struct {
	b     []byte
	sizes []byte
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.b) == 0 {
		return 0, io.EOF
	}
	n := len(c.b)
	if len(c.sizes) > 0 {
		n = int(c.sizes[0])%len(c.b) + 1
		c.sizes = c.sizes[1:]
	}
	n = copy(p, c.b[:min(n, len(p))])
	c.b = c.b[n:]
	return n, nil
}

// FuzzChunking checks the property that matters most for a streaming
// parser: how the bytes are cut into reads must not change the events.
func FuzzChunking(f *testing.F) {
	f.Add([]byte("data: hi\n\n"), []byte{1, 2, 3})
	f.Add([]byte("event: a\r\ndata: x\r\n\r\n: c\n\ndata: y\rdata: z\r\r"), []byte{0, 0, 5})
	f.Add([]byte("data: {\"text\":\"héllo\"}\n\ndata: [DONE]\n\n"), []byte{7})
	f.Fuzz(func(t *testing.T, in, sizes []byte) {
		whole, err1 := readAll(t, &chunked{b: in})
		split, err2 := readAll(t, &chunked{b: in, sizes: sizes})
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("errors differ: %v vs %v", err1, err2)
		}
		if len(whole) != len(split) {
			t.Fatalf("event count differs: %d vs %d", len(whole), len(split))
		}
		for i := range whole {
			if whole[i] != split[i] {
				t.Fatalf("event %d differs: %+v vs %+v", i, whole[i], split[i])
			}
		}
	})
}

func BenchmarkReader(b *testing.B) {
	ev := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n"
	in := strings.Repeat(ev, 1000)
	b.SetBytes(int64(len(in)))
	b.ReportAllocs()
	for b.Loop() {
		r := NewSSEReader(strings.NewReader(in), 0)
		for {
			if _, err := r.Next(); err != nil {
				break
			}
		}
	}
}
