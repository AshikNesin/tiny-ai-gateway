-- Where a request came from (ADR-0043). app is what the client named itself
-- in the X-Title header (OpenRouter's name for it), cut to 100 characters;
-- '' when it sent none. client is the tailnet machine a keyless request came
-- from; '' for a request that sent a key.
ALTER TABLE requests ADD COLUMN app TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN client TEXT NOT NULL DEFAULT '';
