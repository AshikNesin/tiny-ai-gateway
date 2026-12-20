# Kit migrations

Applied by `schema.Migrate` in numeric order and recorded in
`groot_migrations`. Timestamps are integer Unix milliseconds, as in groot.

| Number | Owner |
| ------ | ----- |
| 001    | core: users, kv |
| 002    | kit/passkey |
| 003    | kit/mcp: api_keys, oauth_clients, oauth_grants |
| 004    | kit/jobs |
| 005    | kit/storage (reserved; storage keeps no rows) |
| 006    | kit/settings (reserved; settings live in kv) |
| 007+   | next free |
