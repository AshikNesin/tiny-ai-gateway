-- MCP credentials (groot: api_keys, oauth_clients, oauth_grants in
-- packages/core/src/database/schema.ts). Only the SHA-256 (hex) of a key,
-- token or client secret is stored. Timestamps are Unix milliseconds.

-- Long-lived keys that sign an MCP client in as their owner
-- (Authorization: Bearer groot_sk_...).
CREATE TABLE api_keys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    prefix TEXT NOT NULL,             -- the key's first characters, for display
    key_hash TEXT NOT NULL UNIQUE,
    last_used_at INTEGER,
    expires_at INTEGER,               -- null: never expires
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX api_keys_user_id_idx ON api_keys (user_id);

-- Clients that registered themselves (RFC 7591). Client ID Metadata
-- Document clients are never stored.
CREATE TABLE oauth_clients (
    id TEXT PRIMARY KEY,              -- the client_id handed out at registration
    name TEXT NOT NULL,
    redirect_uris TEXT NOT NULL,      -- JSON array of strings
    token_endpoint_auth_method TEXT NOT NULL DEFAULT 'none'
        CHECK (token_endpoint_auth_method IN ('none', 'client_secret_basic', 'client_secret_post')),
    secret_hash TEXT,                 -- null for a public client
    client_uri TEXT,
    logo_uri TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

-- One app a user let reach the MCP server: its current access and refresh
-- tokens. A refresh rotates both in one compare-and-set update; deleting
-- the row revokes the app.
CREATE TABLE oauth_grants (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL,          -- a registered client's id, or a metadata document URL
    client_name TEXT NOT NULL,
    scope TEXT NOT NULL,              -- space-separated
    resource TEXT NOT NULL,           -- RFC 8707: the MCP endpoint URL
    access_token_hash TEXT NOT NULL UNIQUE,
    access_token_expires_at INTEGER NOT NULL,
    refresh_token_hash TEXT NOT NULL UNIQUE,
    refresh_token_expires_at INTEGER NOT NULL,
    last_used_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX oauth_grants_user_id_idx ON oauth_grants (user_id);
