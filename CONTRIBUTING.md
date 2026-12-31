# Contributing

How to build, run, test and change tiny-ai-gateway. The rules for what a
finished change looks like are in [AGENTS.md](AGENTS.md); they apply to
people too.

## Set up

You need Go 1.26 or newer, Node 22 and pnpm (`corepack enable`).

```bash
make build      # admin UI into web/dist, then every binary into bin/
make test       # go vet and go test ./...
pnpm --dir web typecheck   # after a UI change
```

## Run it without real API keys

```bash
make lab
```

This runs the mock provider (`bin/mockllm`, on :9999) and a gateway on
:8080 configured by [examples/lab.yaml](examples/lab.yaml), with its database
in `data/lab.db`. The lab file is imported on the first run only; to start
over after editing it, remove `data/lab.db`. In another terminal:

```bash
export TINY_AIGW_KEY=$(./bin/tiny-ai-gateway keys create -db data/lab.db -name lab | grep tgw_ | tr -d ' ')
curl -s localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINY_AIGW_KEY" \
  -d '{"model":"mock/mock_tokens5","messages":[{"role":"user","content":"hi"}]}'
```

The admin page is at http://localhost:8080/backstage/. The mock's behaviour is
chosen by the model name: `mock/mock_fail503` always fails,
`mock/mock_err3_tokens10` breaks a stream after three tokens, and so on
(`internal/mockllm/mockllm.go` lists them all). For UI work, keep the lab
running and run `make web-dev` for live reload on :5173.

## Where things live

The Go code is four packages (ADR-0048): `internal/llm` (wire formats and
provider adapters), `internal/store` (SQLite), `internal/gateway` (everything
the gateway decides) and `internal/tailnet` (the optional tailnet node).

A request enters at `internal/gateway/server.go` (the one route table) and
runs through `call.go` (one request's lifecycle: auth, limits, logging) and
`run.go` (retries and fallback). From there:

| To change | Look in |
| --- | --- |
| The OpenAI- or Anthropic-shaped unified API | `internal/gateway/unified.go`, `internal/llm/openai_request.go`, `openai_response.go`, `messages.go` (client wire formats) |
| How a provider is called or translated | `internal/llm/` (`openai.go`, `anthropic.go`, `gemini.go`) |
| Passthrough (`/anthropic/...`, `/openai/...`) | `internal/gateway/passthrough.go`, `internal/llm/tap.go` |
| Errors the gateway itself returns | `internal/llm/errors.go` (one function per wire format) |
| What the config may contain and how it is checked | `internal/gateway/config.go`, `snapshot.go` (`buildSnapshot`) |
| Reading, checking or importing the stored config | `internal/gateway/config_store.go` (`LoadConfig`, `CompileSnapshot`, `ImportConfig`) |
| Live config reloads and admin edits | `internal/gateway/state.go` |
| Virtual keys | `internal/gateway/keys.go`, `keys_create.go`, `internal/store/keys.go` |
| Retries, pausing failing deployments and keys, backoff | `internal/gateway/run.go`, `health.go` |
| Rate limits and budgets | `internal/gateway/limits.go` |
| Usage, cost and the request log | `internal/gateway/recorder.go`, `internal/pricing/`, `internal/store/requests.go` |
| Keyless calls from the tailnet | `internal/gateway/tailnet.go`, `internal/tailnet/node.go` |
| The admin API | `internal/gateway/admin.go`, `adminconfig.go`, `tailnet.go` |
| The admin UI | `web/src/` (`pages/`, `lib/api.ts`) |
| The vendored groot UI, groot-go's `groot/` packages, `groot.mk` | Not here: they are synced from groot-go (`make groot-sync`; send fixes back with `make groot-upstream`; [docs/groot/sync.md](docs/groot/sync.md), ADR-0049) |
| CLI commands and flags | `cmd/tiny-ai-gateway/main.go` (wiring only) |
| Database tables | `internal/store/migrations/NNN-name.sql` (add a new file; never edit an old one) |

[docs/DESIGN.md](docs/DESIGN.md) section 15 has the full map, and
[learn/](learn/README.md) explains each concept from scratch.

## Rules of thumb

- A rule that two callers need goes in the package that owns the concept,
  not in `main` or the HTTP layer (ADR-0037).
- Standard library first; a new dependency needs an ADR (ADR-0013).
- Nothing on the request path waits on SQLite or logging (ADR-0011).
- Errors say what would work (ADR-0023).
- A decision with a real alternative gets an ADR in `docs/adr/`; a new
  concept gets a section in `learn/`; every session gets an entry in
  `learn/journal.md`.
