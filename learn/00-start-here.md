# 00. Start here

*Status: built. Every chapter below describes code you can read.*

## The problem

An app that calls an LLM directly does something like this:

```
app --(HTTPS, real provider key)--> api.anthropic.com
```

With one app and one provider that is fine. With many apps and several
providers, four things go wrong:

1. **Keys are everywhere.** Every app holds a real key. Rotating a key means
   finding every copy. A leaked key has no spending cap.
2. **You cannot see anything.** Which app spent what? How slow was the first
   token? Each provider shows its own dashboard, later.
3. **Every provider speaks a different dialect.** Request shape, streaming
   format, tool calls, errors and auth all differ.
4. **Providers fail.** Rate limits, overloads, stalled streams. Each app
   handles that on its own, or does not.

## The idea

Put one small server in the middle and solve those four problems once.

```
app --(virtual key)--> gateway --(real key)--> provider
```

That server is a **reverse proxy**: it accepts requests meant for someone else
and forwards them. Because every request passes through it, it can:

- hold the real keys, so apps never do;
- record every request;
- translate between dialects;
- retry, time out and fall back.

An **AI gateway** is a reverse proxy that understands LLM traffic well enough
to do those things: it knows where token counts appear in a response, what a
streaming chunk looks like, and which errors are worth retrying.

## The price of sitting in the middle

Everything the gateway does is added to every request. That sounds alarming
until you compare scales: an LLM call takes from half a second to a minute. A
well-built gateway adds under a millisecond. Average speed is not the risk.
The risks are:

- **Buffering.** If the gateway waits for the whole answer before sending any
  of it, streaming is destroyed. Chapter 03.
- **Memory that grows with concurrency.** A stream lasts tens of seconds, so
  many are open at once. Memory is concurrency times cost per stream.
  Chapter 11.
- **Stalls.** A blocked log write or a lock that delays the first token.
  Chapter 10.
- **Being a single point of failure.** If the gateway is down, everything is.
  So it must be small and boring.

## One request, end to end

This is the whole system in ten steps. Every later chapter zooms into one or
two of them.

| Step | What happens | Chapter |
| --- | --- | --- |
| 1 | The client connects and sends a request with its virtual key | 01 |
| 2 | The gateway caps the body size and assigns a request id | 12 |
| 3 | It parses the key, looks up its id in memory and compares hashes | 06 |
| 4 | It checks the model allowlist, the budget and the rate limits | 08 |
| 5 | It resolves the model name to a concrete provider deployment | 07 |
| 6 | It translates the request to that provider's format, or leaves it alone in passthrough | 02, 04 |
| 7 | It calls the provider over a pooled connection with the real key | 01 |
| 8 | It reads the provider's stream and forwards each event at once | 03 |
| 9 | It reads token usage from the end of the stream and computes cost | 09 |
| 10 | It queues a usage record without waiting | 10 |

Two ideas cut across all ten:

- The **config snapshot** (chapter 05): every step reads settings from one
  immutable object in memory. Nothing on this path reads a file or a database.
- The **commit point** (chapter 07): until step 8 sends its first byte, the
  gateway can retry on another provider and the client never knows. After
  that, it cannot.

## Two planes

You will see these two words often.

- The **data plane** is the path above: the code every request runs through.
  It must be fast and must keep working when everything else is broken.
- The **control plane** is whatever decides what the data plane should do:
  the config file, the keys table, the CLI, the admin UI. It can be slow.

In this project both live in one process, but the code keeps them apart: the
control plane builds a snapshot, the data plane only reads it.

## Where things live

The Go code is four packages under `internal/`
([ADR-0048](../docs/adr/0048-four-packages.md)), plus the binaries in
`cmd/`:

| Package | What it holds | Imports |
|---|---|---|
| `internal/llm` | The wire formats and the adapters: one OpenAI, Anthropic and Gemini request or stream into the common shape and back (chapters 02 to 04), the outbound HTTP client. | nothing of ours |
| `internal/store` | SQLite: migrations, keys, config, the request log, spend (chapter 09). | nothing of ours |
| `internal/gateway` | Everything else on the request path and the admin side: auth, routing, retries and pausing, limits, the recorder, the admin API, the tailnet caller. | `llm`, `store`, `pricing`, and `web` for the built admin UI |
| `internal/tailnet` | The optional tsnet node (chapter 12). | `gateway` |

`internal/pricing` (the models.dev price table) and `internal/mockllm` (the
fake provider for tests and the lab) sit to the side. Before 2026-12-19 the
same code was split over thirteen packages (twelve under `internal/`
plus `db/`); the chapters' "In this
codebase" bullets name the files as they are now.

## Try it

First look at the raw thing the gateway forwards. Replace the key and run:

```bash
curl -N https://api.openai.com/v1/chat/completions \
  -H "Authorization: Bearer $OPENAI_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Count to five."}]}'
```

`-N` turns off curl's buffering. Watch the `data:` lines arrive one by one.
That is Server-Sent Events, the subject of chapter 03.

Most experiments below use the same local lab: the mock provider plus the
gateway, no real API keys. Set it up once (from the repository root):

```bash
make build
export TINY_AIGW_SECRET_KEY=lab-only-not-secret   # required to start; any text for a lab
./bin/mockllm &                                   # fake provider on :9999
cat > /tmp/lab.yaml <<'EOF'
auto_providers: false
providers:
  - {name: mock, kind: openai_compatible, base_url: "http://127.0.0.1:9999/v1", allow_private: true}
EOF
./bin/tiny-ai-gateway serve -config /tmp/lab.yaml -db /tmp/lab.db &
export TINY_AIGW_KEY=$(./bin/tiny-ai-gateway keys create -db /tmp/lab.db -name lab | grep tgw_ | tr -d ' ')
```

The same lab in one command: `make lab` builds the binaries and runs the
mock and a gateway with [examples/lab.yaml](../examples/lab.yaml) and
`data/lab.db` (Ctrl-C stops both). Then make a key with
`./bin/tiny-ai-gateway keys create -db data/lab.db -name lab`.

`/tmp/lab.yaml` is imported into `/tmp/lab.db` on the first start only; after
that the config lives in the database (chapter 05). To change it, use the
admin page at http://localhost:8080/backstage/, or edit the file and load it again:

```bash
./bin/tiny-ai-gateway config import -replace -db /tmp/lab.db /tmp/lab.yaml
```

The mock's behaviour is chosen by the model name (see `internal/mockllm`):
`mock/mock_tokens20_tps5` streams 20 tokens at 5 per second,
`mock/mock_fail503` always fails, and so on.


## Check yourself

1. Name the four problems a gateway solves, and for each, the one thing the
   gateway does about it.
2. Why is added average latency not the main risk of a gateway? What are the
   real risks?
3. What is the difference between the data plane and the control plane?
   Which of the four packages holds each?
4. A gateway forwards a streaming answer, and the provider fails after ten
   tokens. Why can the gateway not quietly retry?

## Go deeper

Research document, sections 1, 4 and 5.
