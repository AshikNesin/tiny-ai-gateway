# 0006. YAML for topology, SQLite for runtime state, one immutable snapshot

- Status: Accepted (2026-12-06, owner accepted the recommendation). Decision 1 superseded by [0021](0021-config-in-sqlite.md) on 2026-12-07: topology now lives in SQLite. Decisions 2 to 5 stand.
- Date: 2026-12-06
- Learn: [05 Config and snapshots](../../learn/05-config-and-snapshots.md)

## Context

The gateway needs two kinds of configuration that behave differently:

- **Topology**: providers, models, prices, routes. It changes rarely, benefits
  from review and history, and a mistake can break everything.
- **Runtime records**: virtual keys and their limits. They are created and
  revoked while the gateway runs, and their secrets must never be written to
  a file in readable form.

Every request must read configuration without locks, and a reload must never
leave a request holding half-old, half-new settings.

## Decision

1. Topology lives in `gateway.yaml`, kept in git. Provider keys are referenced
   (`env:NAME`, `file:/path`), never written in the file.
2. Virtual keys live in SQLite, managed by the CLI and later the admin UI.
3. Both are compiled into one immutable `Snapshot` held in an
   `atomic.Pointer`. A request loads the pointer once and uses that snapshot
   until it ends.
4. A reload (SIGHUP, file change, or a key change) builds and validates a new
   snapshot, then swaps the pointer. A snapshot that fails validation is
   discarded and the old one keeps serving.
5. State that must survive reloads (rate buckets, breakers, spend totals,
   connection pools) lives outside the snapshot in registries keyed by stable
   ids.

## Alternatives considered

- **Everything in SQLite, edited in a UI (release-hub's model).** One source
  of truth and a friendlier experience, but routing changes lose git history
  and review, the gateway is unusable until a UI or API exists, and a bad
  change is harder to roll back than `git revert`.
- **Everything in YAML (the research's v1).** Simplest loader, but creating a
  key means editing a file and reloading, and key hashes sit in git.
- **A mutex-guarded config struct.** Readers contend on a lock on every
  request, and a reload can be observed halfway through.
- **Rebuilding registries on reload.** Would reset rate limits and breakers on
  every reload, which lets a reload bypass limits.

## Consequences

- Two places to look for "why is the gateway doing this?". The admin API
  exposes the effective snapshot to make that one place again.
- Reads are a single atomic pointer load.
- Old snapshots are garbage-collected when the last request using them ends.
- Stable ids matter: renaming a model in YAML resets its breaker state.

## Revisit when

Editing YAML on the server becomes the annoying part of running the gateway.
Then move topology into SQLite behind the same snapshot compiler; the hot path
does not change.
