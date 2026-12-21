-- Passkeys (WebAuthn credentials) for groot/core/passkey (groot: packages/core/src/database/schema.ts).
CREATE TABLE passkeys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    credential_id TEXT NOT NULL UNIQUE,   -- base64url, no padding
    public_key BLOB NOT NULL,             -- the COSE key from the authenticator data
    counter INTEGER NOT NULL DEFAULT 0,   -- last signature counter seen
    device_type TEXT,                     -- singleDevice | multiDevice
    backed_up INTEGER NOT NULL DEFAULT 0,
    transports TEXT NOT NULL DEFAULT '[]', -- JSON array: usb, nfc, ble, internal, hybrid...
    credential_name TEXT,
    last_used_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX passkeys_user_id_idx ON passkeys (user_id);
