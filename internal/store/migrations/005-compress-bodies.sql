-- Stored bodies are gzip-compressed (ADR-0034). encoding says how a row's
-- request and response are stored: '' plain text (rows written before
-- this migration), 'gzip' both columns hold gzip bytes as a BLOB.
ALTER TABLE request_bodies ADD COLUMN encoding TEXT NOT NULL DEFAULT '';
