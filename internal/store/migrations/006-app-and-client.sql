-- Who sent each request, beyond the key (ADR-0045, ADR-0046):
--   app     the X-App-Name header, cleaned and cut to 100 characters
--   client  the tailnet machine of a keyless request ("laptop", or
--           "laptop (someone@example.com)" for a node owned by a user)
ALTER TABLE requests ADD COLUMN app TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN client TEXT NOT NULL DEFAULT '';
