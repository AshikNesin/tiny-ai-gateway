-- Opt-in storage of request and response bodies (ADR-0028). A key stores
-- bodies only when log_bodies is 1; the default is off, so prompts and
-- answers are kept only for keys the operator chose.
ALTER TABLE api_keys ADD COLUMN log_bodies INTEGER NOT NULL DEFAULT 0;

-- One row per request whose key opted in. Each body is capped (the
-- *_truncated flags say when it was cut) and the table is pruned sooner
-- than requests (defaults.body_retention_days).
CREATE TABLE request_bodies (
  request_id          TEXT PRIMARY KEY,     -- requests.id
  ts                  TEXT NOT NULL,
  key_id              TEXT NOT NULL,
  request             TEXT NOT NULL,        -- what the client sent
  response            TEXT NOT NULL,        -- what the gateway sent back
  request_truncated   INTEGER NOT NULL DEFAULT 0,
  response_truncated  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX request_bodies_ts ON request_bodies(ts);
