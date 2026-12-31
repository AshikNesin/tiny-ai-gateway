# 05. Config and snapshots

*Status: built (`internal/gateway`, `internal/gateway/state.go`).*

## The problem

Every request needs settings: which keys exist, which models, which routes.
Those settings change while the gateway is running, because a key is revoked
or a route is edited. Three things must hold:

1. Reading settings must be nearly free, because every request does it.
2. A request must never see half of an old config and half of a new one.
3. A broken config must never take the gateway down.

## The idea

### What goes wrong with the obvious design

The obvious design is one config struct guarded by a mutex:

```go
mu.RLock(); route := cfg.Routes[name]; mu.RUnlock()
// ... later in the same request ...
mu.RLock(); model := cfg.Models[route.Model]; mu.RUnlock()
```

Between the two reads a reload can happen. The request then uses a route from
the old config and looks it up in the new one, where it may not exist. Holding
the lock for the whole request fixes that but blocks reloads behind
minute-long streams. And every request touches the lock.

### The snapshot

Make the whole config one **immutable** object. Immutable means: once built,
it is never changed. To change the config, build a *new* object and swap one
pointer.

```go
var current atomic.Pointer[Snapshot]

// every request, once:
snap := current.Load()

// reload:
next, err := build(file, db)   // parse, validate, compile
if err != nil { log; return }  // keep serving the old one
current.Store(next)
```

Why this solves all three problems:

1. `Load` is a single atomic read. No lock, no waiting.
2. A request holds one pointer for its whole life. A reload does not change
   the object it points to; it changes which object *new* requests get.
3. The new snapshot is fully built and checked before the swap. If it is
   invalid, the swap never happens.

Old snapshots are not freed by hand. When the last request holding one
finishes, the garbage collector reclaims it.

### Parse, validate, compile

Building a snapshot has three phases:

- **Parse**: YAML text to raw structs. Fails on syntax errors.
- **Validate**: do the pieces fit? Does every route point at a model that
  exists, every model at a provider that exists, every `env:NAME` at a
  variable that is set?
- **Compile**: turn it into what requests need. A list of keys becomes a map
  by key id. A route's model *names* become *pointers* to deployments. Header
  sets are precomputed.

After compile, the request path does no searching and no string matching
beyond map lookups.

### State that must not be in the snapshot

Some things change on every request: rate-limit buckets, failure counts and
pauses, spend totals. If they lived inside the snapshot, a reload would create fresh
empty ones. Anyone could reset their rate limit by triggering a reload.

So that state lives **outside**, in registries keyed by a stable id:

```
snapshot (replaced on reload)        registries (live for the process)
  key "7Hk2ab9Q": limit 600 rpm  ──▶   buckets["7Hk2ab9Q"]: current bucket state
  deployment "claude-sonnet#0"   ──▶   health["claude-sonnet#0"]: failures, paused until
```

The snapshot says what the *limit* is. The registry holds how much has been
*used*. A reload can change the limit without forgetting the usage.

### Where the config lives

Providers, models, prices, routes and settings live in SQLite, in a table
called `config`, and are edited on the admin page
([ADR-0021](../docs/adr/0021-config-in-sqlite.md)). Virtual keys live in
SQLite too, in their own table. A YAML file is only a way to move a config in
or out: `config export` writes one, `config import` reads one.

Each row of `config` holds one piece as JSON: its kind (`provider`, `model`,
`route` or `settings`), its name, and its body. A save rewrites every row in
one transaction, so a reader never sees half of a change.

### Validate before save

A change from the admin page goes through the same three phases as a
reload, but *before* anything is written:

1. Load the current config from SQLite into memory.
2. Apply the change to that in-memory copy.
3. Build a snapshot from it. If that fails, answer 422 with the errors and
   write nothing.
4. Save the rows, then swap in the snapshot that was just built.

So the database never holds a config that cannot be built. A broken config
cannot be saved, which means a restart can never fail because of one.

### Optimistic concurrency

Two people edit the same route in two browser tabs. Both read it, both
change it, both save. Without care, the second save silently erases the
first.

**Optimistic concurrency** solves this without locks held across a human's
think time. The config has a version number, stored in `config_meta`. Every
read returns it. Every save says which version it was based on:

```sql
UPDATE config_meta SET version = version + 1 WHERE id = 1 AND version = 7;
```

If someone else saved first, the version is already 8, the update touches no
row, and the gateway answers 409 Conflict. The admin page tells the user to
reload and try again. "Optimistic" because it assumes conflicts are rare and
only checks at the end, instead of locking at the start.

The same version number drives hot reload: every gateway process polls it
once a second, and when it changes, rebuilds the snapshot.

### Import once

Older setups have a `gateway.yaml`. On first start with an empty config
(version 0), the gateway imports that file and records where it came from.
From then on the file is not read; the log warns about that if it still
exists. One source of truth means no question about which one wins.

### Secrets by reference

The config never has to contain a provider key. A key is a reference:
`env:ANTHROPIC_API_KEY` or `file:/run/secrets/anthropic`. References are
resolved while building the snapshot. The resolved value is held in a `Secret`
type that prints as `***`, so logging a config by accident leaks nothing.

A key pasted into the admin page is stored as `enc:...`: encrypted with a
master key from `TINY_AIGW_SECRET_KEY`, which the gateway needs to start (see
[chapter 12](12-security.md) and
[ADR-0022](../docs/adr/0022-provider-keys-at-rest.md)).

### A key that cannot be read

A reference can fail to resolve: `env:GROQ_API_KEY` in a shell where that
variable is not set, or an `enc:...` value sealed with a different
`TINY_AIGW_SECRET_KEY`. Refusing to build the snapshot would let one missing
variable stop the whole gateway, and block every edit on the admin page.
Instead the provider gets a **provider problem**: a sentence saying why
(`groq is disabled: GROQ_API_KEY is not set`). Its unreadable keys are left
out; with none left, the provider is **disabled**. Everything else keeps
working. The admin page shows the problem on the Providers page, `check`
prints it and exits non-zero, `/v1/models` leaves the provider's models out,
and a request to it gets a 503 that carries the problem and
`x-should-retry: false` (chapter 07). Fixing the variable and reloading
turns it back on. The code is `keyProblem` and `Provider.Problem` in
`internal/gateway/snapshot.go`; try it with step 7 below.

A different case: `disabled_providers` in the settings lists built-in
providers kept off even though their key variable is set. Deleting an
environment provider on the admin page adds it there.

### Off providers: known by name, not on

The problem: `gateway.example.yaml` has models on Anthropic, OpenAI and
Gemini. With only `ANTHROPIC_API_KEY` set, OpenAI and Gemini are not on, so
`model "gpt": unknown provider "openai"` stopped the gateway. But `openai`
is not unknown: it is built in, just without its key. And when `openai` was
turned off on the admin page, `/openai/...` quietly went to some other
OpenAI-compatible provider, which is the opposite of turned off.

The idea: every built-in provider that is not on gets an **off provider**
(`Snapshot.Off`): no keys, and a problem that says why. Anything that names
it (a model, a route target, `openai/gpt-5` on `/v1`, the `/openai/...`
path) resolves to it and gets that reason, the same way a provider whose key
cannot be read does. Only a name the gateway does not know at all (`opnai`)
is a config error. And a path name means exactly that provider: nothing
stands in for it unless `passthrough:` says so.

Worked example, with only `ANTHROPIC_API_KEY` set and the example file
imported: `sonnet` works; `gpt` answers 503 "gpt is not available: openai is
built in but OPENAI_API_KEY is not set". Turn `openai` off on the admin page
with the key set, and both `/openai/v1/models` and `openai/gpt-5` answer
"openai is turned off on the admin page". The code is `offProvider` and
`Snapshot.Provider` in `internal/gateway/snapshot.go`; try it with step 8
below.

## One way in: a deep module

A module is **deep** when a small interface hides a lot of work, and
**shallow** when the interface is about as big as what it hides. Reading the
stored configuration takes three steps: load the rows, turn them into a
`File`, compile it with the stored keys. Until December 2026 each caller did
the steps itself: the gateway at start, the admin API on every change, the
CLI's `check` (which compiled with no keys at all) and `config import`. Four
copies of the same rule drift apart.

Worked example. `config import` used to read the version, refuse if one
existed, parse, build with no keys, then save. `NewState` did the same with
the connection pool's clients. Now both call `gateway.ImportConfig(d, yaml,
replace, from)`. A test of `Import` covers both callers; a new caller (a
future `config diff`, say) gets the same checks for free.

The test for whether a module earns its place: delete it and see where the
work goes. Delete `gateway.ImportConfig` and its steps reappear in `main.go` and
`state.go`. Delete the old `server/util.go` (`jsonUnmarshal` wrapped
`json.Unmarshal` and nothing else) and nothing reappears: it was shallow,
so it went.

## In this codebase

- `internal/gateway/config.go`: the `File` structs (JSON for the database, YAML
  for import and export). `snapshot.go`: validate and compile into
  `Snapshot`. Every error is collected, so one run shows them all.
- `internal/gateway/config_rows.go`: `File` to and from database rows, and YAML
  export.
- `internal/gateway/config_store.go`: the one way in to the stored configuration.
  `LoadConfig` reads it, `CompileSnapshot` builds a snapshot from it with the
  stored keys (the check every start, import and admin change runs),
  `ImportConfig` replaces it from YAML. The running gateway (`gateway.State`), the admin API and
  the CLI's `check` and `config` commands all call these three, so they
  cannot disagree about what a valid configuration is (ADR-0037).
- `internal/store/config.go`, `internal/store/migrations/002-config.sql`: the `config` and
  `config_meta` tables, `SaveConfig` with the version check.
- `internal/gateway/catalog.go`: the four built-in providers, enabled by their
  API key variable (ADR-0018). `resolve.go`: `provider/model` names.
- `internal/gateway/state.go`: the `atomic.Pointer[Snapshot]`; `Change`
  (load, apply, build, save, swap); reload when the config version or the
  keys table changes (polled every second), and on SIGHUP.
- `internal/gateway/adminconfig.go`: the admin API that edits the config.
- `internal/gateway`, `internal/gateway`: the registries that outlive a
  snapshot.
- `internal/gateway`: the `Secret` type and the `env:`, `file:`, `value:` and
  `enc:` references.
- Decisions: [ADR-0006](../docs/adr/0006-config-and-snapshot.md),
  [ADR-0018](../docs/adr/0018-simple-to-point-at.md),
  [ADR-0021](../docs/adr/0021-config-in-sqlite.md).

## Try it

Using the lab from [chapter 00](00-start-here.md#try-it), with the admin page
at http://localhost:8080/backstage/:

1. Start a slow stream (`mock/mock_tokens50_tps5`). While it runs, add a
   model on the Models tab. The log says `config reloaded`; the running
   stream is unaffected, and the new model name works on the next request.
2. Add a route that points at a model that does not exist (use the API
   directly, since the page offers only real ones):
   `curl -X PUT localhost:8080/backstage/api/config/routes/bad -H 'Content-Type: application/json' -d '{"version":N,"route":{"deployments":[{"model":"nope"}]}}'`
   with `N` from `/backstage/api/config/all`. The answer is 422 and nothing is saved.
3. Send the same request twice with the same `version`. The second answer is
   409: the version moved on.
4. `./bin/tiny-ai-gateway config export > /tmp/out.yaml`, edit it, and
   `./bin/tiny-ai-gateway config import -replace /tmp/out.yaml` while the
   gateway runs. Within a second the log says `config reloaded`.
5. Create a key with `-rpm 2`, use it twice, save any change on the admin
   page, and use it again: still refused. The bucket lives outside the
   snapshot.
6. Make a typo the old code let through. Export the config, add a route
   with `fallback_on: [rate_limit]` (the class is `rate_limited`), and
   import it. The import is refused and the error lists the six names that
   work. Before, the route was saved and simply never fell back.
7. Add a provider with `keys: ["env:LAB_NOT_SET"]` and restart without that
   variable. The gateway starts, the Providers page shows "is disabled:
   LAB_NOT_SET is not set", and a request to it gets a 503 saying so.
8. Unset `OPENAI_API_KEY` and run `./bin/tiny-ai-gateway check -config
   gateway.example.yaml`. It passes and lists the models that wait for a
   key. Then add a model with `provider: opnai`: that one is an error, and
   the message lists the providers that exist.

## Check yourself

1. What does "immutable" mean here, and what does it buy?
2. A stream started before a reload. Which config does its last chunk use?
3. Why validate before swapping instead of after?
4. Why do rate-limit buckets live outside the snapshot?
5. What goes wrong if a model is renamed, given that failure pauses are kept by
   deployment id?
6. Two admins save at the same moment. What does each one see, and why is
   nothing lost?
7. `check`, `config import`, a start and an admin change all validate the
   configuration. Why route them through one `CompileSnapshot` instead of
   letting each call `buildSnapshot` with whatever keys it has to hand?

## Go deeper

Research document, section 15.
