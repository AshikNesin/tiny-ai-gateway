-- Virtual keys. Only a SHA-256 of the secret is stored (ADR-0007).
CREATE TABLE api_keys (
  id               TEXT PRIMARY KEY,          -- public key id, safe to log
  secret_hash      BLOB NOT NULL,
  name             TEXT NOT NULL,
  models           TEXT NOT NULL DEFAULT '[]', -- JSON list; empty = every model
  rpm              INTEGER,                   -- NULL = default from gateway.yaml
  tpm              INTEGER,
  max_concurrency  INTEGER,
  max_body_bytes   INTEGER,
  budget_usd_month REAL,                      -- NULL = no budget
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  expires_at       TEXT,
  revoked_at       TEXT
);

-- One row per request; pruned after the retention period.
CREATE TABLE requests (
  id               TEXT PRIMARY KEY,
  ts               TEXT NOT NULL,
  key_id           TEXT NOT NULL,
  mode             TEXT NOT NULL,             -- unified | passthrough
  route            TEXT NOT NULL DEFAULT '',
  provider         TEXT NOT NULL DEFAULT '',
  upstream_model   TEXT NOT NULL DEFAULT '',
  path             TEXT NOT NULL DEFAULT '',
  stream           INTEGER NOT NULL DEFAULT 0,
  status           INTEGER NOT NULL,
  attempts         INTEGER NOT NULL DEFAULT 0,
  ttft_ms          INTEGER,
  total_ms         INTEGER NOT NULL,
  input_tokens     INTEGER NOT NULL DEFAULT 0,
  output_tokens    INTEGER NOT NULL DEFAULT 0,
  cached_tokens    INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd         REAL NOT NULL DEFAULT 0,
  usage_estimated  INTEGER NOT NULL DEFAULT 0,
  error_type       TEXT NOT NULL DEFAULT '',
  error_message    TEXT NOT NULL DEFAULT '',
  client_cancelled INTEGER NOT NULL DEFAULT 0,
  stream_truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX requests_ts ON requests(ts);
CREATE INDEX requests_key_ts ON requests(key_id, ts);

-- Running spend per key per calendar month (UTC). Kept forever.
CREATE TABLE spend (
  key_id        TEXT NOT NULL,
  month         TEXT NOT NULL,                -- "2026-12"
  cost_usd      REAL NOT NULL DEFAULT 0,
  input_tokens  INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  requests      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (key_id, month)
);
