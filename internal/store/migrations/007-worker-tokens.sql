-- Worker tokens authenticate tiny-ai-worker processes against the
-- gateway's /backstage/workers/... endpoints (ADR-0054). Only the SHA-256
-- of the secret is stored; a token is shown once when created.
CREATE TABLE worker_tokens (
  id         TEXT PRIMARY KEY,
  secret_hash BLOB NOT NULL,
  name       TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT
);
