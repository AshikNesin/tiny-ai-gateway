-- Accounts and the key-value store (groot: packages/core/src/database/schema.ts).
CREATE TABLE users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    email TEXT NOT NULL UNIQUE,
    password TEXT NOT NULL,           -- pbkdf2-sha256$<iterations>$<salt>$<hash>
    name TEXT,
    is_admin INTEGER NOT NULL DEFAULT 0,
    token_version INTEGER NOT NULL DEFAULT 0, -- logout bumps it: every session of the account ends
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE kv (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,              -- JSON
    expires_at INTEGER                -- null: never
);
CREATE INDEX kv_expires_at_idx ON kv (expires_at);
