# 13. Testing

*Status: built. Golden-file and SDK conformance suites are still to come.*

## The problem

A gateway's bugs are quiet. A tool-call argument is escaped wrongly. A stream
loses its last chunk when the network splits it at an unlucky byte. An error
arrives in a shape the SDK does not recognise, so the app sees a generic
failure. Ordinary unit tests rarely catch these. Five kinds of test, each
aimed at one way a gateway breaks, do.

## The idea

### 1. Golden files: "this input must produce exactly this output"

Translation is a function from bytes to bytes. So record real examples and
compare exactly.

One test case is a folder:

```
internal/llm/testdata/anthropic/testdata/tool_call_streaming/
  in.openai.json        what the client sent
  want.upstream.json    exactly what we must send to Anthropic
  upstream.sse          what Anthropic really answered (recorded)
  want.client.sse       exactly what we must send back to the client
  want.usage.json       the usage we must extract
```

The test runs the adapter and compares its output with the `want` files. When
you change the adapter on purpose, run the tests with `-update` to rewrite the
`want` files, then **read the diff**. The diff shows precisely what your
change did to real traffic. That review is the point.

The recorded files come from real providers, captured once with keys removed.
Tests replay them through a fake transport: fast, free, and the same every
time.

### 2. Fuzzing: "no input may break the parser"

The SSE parser reads bytes from the network. It must never crash, hang or
grow without bound, whatever arrives. **Fuzzing** means letting the computer
invent millions of inputs to try to break it. Go has it built in:

```go
func FuzzSSE(f *testing.F) {
    f.Add([]byte("data: hi\n\n"))            // seed with real examples
    f.Fuzz(func(t *testing.T, input []byte) {
        whole := parseAll(input)             // feed it in one piece
        split := parseInPieces(input, randomCuts(input))  // feed it in random pieces
        if !equal(whole, split) { t.Fatal("chunking changed the result") }
    })
}
```

The property being tested: **how the bytes are cut up must not matter**. The
same stream delivered in one read, or one byte at a time, or split inside a
`\r\n`, must yield the same events. This one property finds most streaming
bugs.

### 3. SDK conformance: "the real client library works"

The gateway's promise is "any OpenAI SDK works". So run the real SDKs against
it: a small Python and Node suite that does chat, streaming, tools, streaming
tools, JSON mode, images, and errors.

The error cases matter most. The SDK must raise its `RateLimitError` for our
429 and `BadRequestError` for our 400, and must raise something sensible when
an error arrives in the middle of a stream. If the shape is slightly off, the
SDK raises a generic error and apps cannot react properly.

### 4. Chaos: "each failure is handled as designed"

`mockllm` can misbehave on command: slow first token, a stall mid-stream, a
cut-off stream, `429` with `Retry-After`, `529`, a connection reset. For each,
a test asserts what chapter 07 says should happen: which timeout fires,
whether a retry occurs, what the client receives, what the log says.

### 5. Load and soak: "the numbers hold, and keep holding"

- **Load**: overhead, added TTFT and memory at 1,000 streams stay within the
  targets (chapter 11). A regression beyond a threshold fails the build.
- **Soak**: hours of moderate traffic with random cancellations and failures.
  Two things are watched: memory must not creep, and the goroutine count must
  return to its baseline. A goroutine count that only goes up is a leak:
  somewhere a goroutine is waiting for something that will never come.

### Small tests still matter

GCRA, pausing and backoff are pure logic with numbers in and decisions
out. Table-driven unit tests with a fake clock cover them completely. Write
the table from the worked example in the chapter before writing the code.

## In this codebase

| Test | Where |
| --- | --- |
| Unit tests per package | `internal/*/..._test.go`, `internal/store/store_test.go` |
| Fuzz: the chunking property | `FuzzChunking` in `internal/llm/sse_test.go` |
| Adapter translation, both directions | `internal/llm/provider_test.go` |
| End to end: real server, real HTTP, mock provider | `internal/gateway/server_test.go` |
| Chaos: 503, 429, stalls, cut streams, client cancels | the same file, using `internal/mockllm` |
| Load | `cmd/loadgen` against `cmd/mockllm` |
| Not yet: golden files from recorded provider traffic, official SDK suites | |

## Try it

Run `go test -fuzz=FuzzChunking ./internal/llm` for ten minutes. If it finds
a failing input, Go saves it under `testdata/fuzz`, and that file becomes a
permanent regression test.

Then run `go test -race ./...`. The race detector finds two goroutines
touching the same memory without coordination, the bug a gateway is most
likely to have.

## Check yourself

1. Why compare translation output byte for byte instead of field by field?
2. What should you do right after running golden tests with `-update`?
3. State the chunking property in one sentence.
4. Why test with the official SDKs when the JSON already looks right?
5. In a soak test, what does a steadily rising goroutine count mean?

## Go deeper

Research document, section 18.
