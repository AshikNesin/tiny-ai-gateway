# 05. Config and snapshots

*Status: built (`internal/config`, `internal/server/state.go`).*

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

Some things change on every request: rate-limit buckets, circuit breakers,
spend totals. If they lived inside the snapshot, a reload would create fresh
empty ones. Anyone could reset their rate limit by triggering a reload.

So that state lives **outside**, in registries keyed by a stable id:

```
snapshot (replaced on reload)        registries (live for the process)
  key "7Hk2ab9Q": limit 600 rpm  ──▶   buckets["7Hk2ab9Q"]: current bucket state
  deployment "claude-sonnet#0"   ──▶   breakers["claude-sonnet#0"]: state, counters
```

The snapshot says what the *limit* is. The registry holds how much has been
*used*. A reload can change the limit without forgetting the usage.

### Two sources, one snapshot

In this gateway the snapshot is built from two places
([ADR-0006](../docs/adr/0006-config-and-snapshot.md)):

- `gateway.yaml`: providers, models, prices, routes. Reviewed and kept in git.
- SQLite: virtual keys. Created and revoked at runtime.

Creating a key writes a row, then triggers the same rebuild-and-swap. The
request path cannot tell where any part of the snapshot came from, which means
the sources can change later without touching it.

### Secrets by reference

The YAML never contains a provider key. It contains a reference:
`env:ANTHROPIC_API_KEY` or `file:/run/secrets/anthropic`. References are
resolved while building the snapshot. The resolved value is held in a `Secret`
type that prints as `***`, so logging a config by accident leaks nothing.

## In this codebase

- `internal/config/file.go`: parse. `snapshot.go`: validate and compile into
  `Snapshot`. Every error is collected, so one run shows them all.
- `internal/config/catalog.go`: the four built-in providers, enabled by their
  API key variable (ADR-0018). `resolve.go`: `provider/model` names.
- `internal/server/state.go`: the `atomic.Pointer[Snapshot]`, reload on file
  change (mtime polled every 2 s), on SIGHUP, and when the keys table changes
  (polled every second).
- `internal/limits`, `internal/reliability`: the registries that outlive a
  snapshot.
- `internal/secret`: the `Secret` type and the `env:`, `file:`, `value:`
  references.
- Decisions: [ADR-0006](../docs/adr/0006-config-and-snapshot.md),
  [ADR-0018](../docs/adr/0018-simple-to-point-at.md).

## Try it

Using the lab from [chapter 00](00-start-here.md#try-it):

1. Start a slow stream (`mock/mock_tokens50_tps5`). While it runs, add a model
   to `/tmp/lab.yaml`. Within two seconds the log says `config reloaded`; the
   running stream is unaffected, and the new model name works on the next
   request.
2. Put a syntax error in the file. The log shows the error and the gateway
   keeps serving with the previous config. `./bin/tiny-ai-gateway check
   -config /tmp/lab.yaml` shows the same error without a running gateway.
3. Create a key with `-rpm 2`, use it twice, edit the file to force a reload,
   and use it again: still refused. The bucket lives outside the snapshot.

## Check yourself

1. What does "immutable" mean here, and what does it buy?
2. A stream started before a reload. Which config does its last chunk use?
3. Why validate before swapping instead of after?
4. Why do rate-limit buckets live outside the snapshot?
5. What goes wrong if a model is renamed in YAML, given that breakers are
   keyed by deployment id?

## Go deeper

Research document, section 15.
