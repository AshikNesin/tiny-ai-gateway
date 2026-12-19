-- Where each request's cost came from (ADR-0027): config | provider |
-- models.dev | none. Empty for rows written before this migration and for
-- requests that used no tokens.
ALTER TABLE requests ADD COLUMN price_source TEXT NOT NULL DEFAULT '';
