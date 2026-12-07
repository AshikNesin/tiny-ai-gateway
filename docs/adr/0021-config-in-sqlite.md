# 0021. Providers, models and routes live in SQLite and are edited on the admin page

- Status: Accepted
- Date: 2026-12-07
- Supersedes: decision 1 of [0006](0006-config-and-snapshot.md) (topology in `gateway.yaml`)
- Learn: [05 Config and snapshots](../../learn/05-config-and-snapshots.md)

## Context

ADR-0006 put providers, models, prices and routes in `gateway.yaml`, kept in
git, and only virtual keys in SQLite. The owner asked for the gateway to work
like Cloudflare AI Gateway, where everything is set up in the dashboard and
no file is edited. That was PRD open question 4.

A first attempt kept the file as the source of truth and made the admin page
edit it, splicing the changed entry into the YAML text so comments and layout
survived. It worked, but it was the most complicated part of the admin page,
and it still left two ways to change one thing (the page, or the file by
hand) and a read-only file in Docker as a special case. The owner then chose
to move everything into the app.

## Decision

The whole configuration lives in SQLite: one row per provider, model and
route, and one row for the gateway's settings (default limits, retention,
whether built-in providers turn on by themselves). The admin page has a tab
for each, and the CLI has `config export` and `config import`.

- **Storage.** Table `config (kind, name, position, body)`, where `body` is
  the JSON of the same structs the YAML used (`config.ProviderFile`,
  `ModelFile`, `RouteFile`, `Settings`). A table `config_meta` holds one
  version number.
- **Every change rewrites every row**, in one transaction. The configuration
  is a few dozen rows; rewriting it is simpler than per-row updates and keeps
  the order the operator sees.
- **Optimistic concurrency.** A save names the version it was based on. If
  the stored version differs (another tab, the CLI), the save is refused with
  409 and nothing is overwritten.
- **Validate before saving.** The change is applied in memory and compiled
  into a snapshot, exactly as at startup. If that fails the save is refused
  with 422 and the reason; nothing is written and the gateway keeps serving.
- **Hot reload** stays: the gateway polls the version every second, so a
  change from the CLI takes effect within a second. The snapshot machinery of
  ADR-0006 (immutable snapshot, atomic swap, state outside it) is unchanged.
- **Zero configuration still works.** A built-in provider whose key variable
  is set is turned on with nothing stored (ADR-0018).
- **Moving from the file.** The first time a database is used, an existing
  `gateway.yaml` (the `-config` flag, `TINY_AIGW_CONFIG`) is imported into it.
  After that the file is not read, and a warning at startup says so.
- **YAML remains the exchange format**: `config export` writes it (backups,
  review, copying to another gateway) and `config import` reads it.

## Alternatives considered

- **Keep `gateway.yaml` and edit it from the admin page.** Built and working
  (commit 1f3062a). It keeps config in git with comments, but needs a YAML
  splicer, a file fingerprint, an atomic rename that fails on single-file
  Docker mounts, and still allows hand edits that race with the page.
- **Normalized tables** (columns for every field of a provider, model and
  route). Typed in SQL, but the code already has these structs, and every new
  field would need a migration. JSON bodies reuse the structs.
- **File and database both, database overriding the file.** Two sources that
  override each other: "why is it routing there?" no longer has one place to
  look.
- **Per-row updates instead of rewriting all rows.** Less writing, more code,
  and no benefit at this size.

## Consequences

- One place to change anything, with no file to edit or mount. Setup is the
  admin page, or an import of a file someone shared.
- Configuration history is no longer in git. `config export` gives a file to
  commit if wanted; the database file is now the thing to back up (it already
  held keys and spend).
- Comments in an imported YAML file are lost: the database keeps the values.
- The admin API is now a real write surface, so it gained protections against
  cross-site requests (learn/12).
- Provider keys could now be pasted into the page, which raises the question
  of storing secrets: [0022](0022-provider-keys-at-rest.md).
- The config package still parses YAML, so `gopkg.in/yaml.v3` stays
  (ADR-0013), now for import and export only.

## Revisit when

More than one person edits the configuration and wants review before a change
goes live, or more than one gateway must share one configuration.
