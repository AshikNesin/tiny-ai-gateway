# 06. Auth and virtual keys

*Status: built (`internal/gateway`, `tiny-ai-gateway keys`).*

## The problem

Apps must prove who they are on every request, without holding a real
provider key. The check runs on every request, so it must cost almost nothing.
And if someone copies the database, the keys in it must be useless to them.

## The idea

### A virtual key

A **virtual key** is a key the gateway issues. It means nothing to any
provider. The gateway maps it to a record: a name, which models it may use,
its limits and budget. Then the gateway attaches the real provider key to the
outbound request.

Format:

```
tgw_7Hk2ab9Q_3vX9...43 characters...kL2
└┬┘ └──┬───┘ └────────────┬────────────┘
prefix key id           secret
```

- **Prefix** `tgw_`: makes a leaked key recognisable to secret scanners and to
  you.
- **Key id**: 8 characters, public. It appears in logs and the UI. It is the
  lookup handle.
- **Secret**: 32 bytes from the operating system's random source
  (`crypto/rand`), written in base62. This is the part that proves identity.

### Store a hash, not the key

A **hash function** turns any input into a fixed-size fingerprint, and cannot
be run backwards. The gateway stores `SHA-256(secret)` and nothing else.

- To check a request: hash the presented secret and compare with the stored
  hash.
- If the database leaks: the attacker has fingerprints. To use one they would
  need an input that hashes to it, which for SHA-256 means guessing the
  secret.

### Why not bcrypt?

You may know that passwords should be hashed with a *slow* function such as
bcrypt or Argon2. Why not here?

Slow hashes defend against **guessing**. Human passwords come from a small
space: an attacker with the hash can try billions of likely passwords. Making
each try cost 100 ms makes that impractical.

Our secret is 32 random bytes: 2^256 possibilities. Trying them all is
impossible at any speed. So slowness protects nothing, and it would add
milliseconds to *every request*. A fast hash is the right tool when the secret
is long and random.

### Why constant-time comparison

Comparing two byte strings with `==` usually stops at the first difference.
That means a comparison that matches the first 10 bytes takes slightly longer
than one that matches none. In principle an attacker who measures response
times very precisely could learn the hash one byte at a time.

`subtle.ConstantTimeCompare` always looks at every byte, so the time says
nothing. It costs nothing extra, so we use it.

### The check, start to finish

```go
// "Authorization: Bearer tgw_7Hk2ab9Q_3vX9...kL2"
id, secret, ok := parse(token)            // split on "_"
rec, found := snap.Keys[id]               // map lookup in the snapshot
sum := sha256.Sum256([]byte(secret))
if !ok || !found || subtle.ConstantTimeCompare(sum[:], rec.Hash) != 1 {
    // 401
}
if rec.Revoked || rec.Expired(now) { /* 401 */ }
```

No database, no network, one hash. Tens of nanoseconds to a microsecond.

One subtlety: do the hash and compare even when the key id is unknown (against
a dummy hash), so "unknown id" and "wrong secret" take the same time.

### Authentication and authorization

Two different questions:

- **Authentication**: who are you? Answered by the key check above.
- **Authorization**: are you allowed to do this? Answered by the record: is
  this model in the key's allowlist, is the key under budget?

Unknown or bad key: `401`. Known key, forbidden model: `403`.

### The other direction: provider keys

The gateway also holds real provider keys. Rules:

- They come from environment variables or files by reference (`env:NAME`,
  `file:/path`). A key pasted on the admin page is stored encrypted, never in
  plain text (chapter 12).
- In memory they are a `Secret` type that prints as `***`.
- The client's own `Authorization` header is never forwarded upstream. It is
  removed and replaced.

### Whose key failed?

A request through the gateway carries two keys: the app's gateway key
(`tgw_...`) to the gateway, and the operator's provider key from the
gateway to the provider. Either can be wrong, and the status code must point
at the right one.

- The gateway key is wrong: the gateway answers **401**. The app's developer
  fixes it.
- The provider key is wrong: the provider answers 401 to the gateway. If the
  gateway passed that 401 on, the app's SDK would report "invalid API key"
  and the developer would check the wrong key. So on unified routes the
  gateway answers **502 Bad Gateway** ("the server behind me failed") with a
  message naming the provider
  ([ADR-0023](../docs/adr/0023-errors-that-name-the-fix.md)):

```json
{"error": {"code": 502, "type": "upstream_auth",
  "message": "provider \"anthropic\" refused the gateway's API key (401: invalid x-api-key); check that provider's key on the admin page"}}
```

Passthrough routes (`/anthropic/...`) still return the provider's 401
unchanged: a native SDK there expects the provider's exact behaviour.

### Creating a key

```bash
tiny-ai-gateway keys create --name blog-summarizer --models smart,fast --budget 20
# prints the full key once; it cannot be shown again
```

The command generates the id and secret, stores the hash and settings in
SQLite, prints the key, and asks the running gateway to rebuild its snapshot.

### Changing a key

A key's name, models, limits and budget can change without a new secret:
the Edit item on the Keys page, or `PUT /backstage/api/keys/{id}`. The secret
is who holds the key; the settings are what it may do. Changing what it
may do does not change who holds it, so apps keep working (ADR-0038).

When a key is created or edited, each `provider/...` entry in its models
list must name a configured provider. `mok/*` is refused with the list of
providers, instead of being saved and answering 403 forever. Route and
model names are not checked, because a key may be made before its routes.

On the Keys page you rarely meet that error: the models list is picked,
not typed (ADR-0040). The picker offers routes, models and `provider/*`
for each provider; type `openai/` and it lists OpenAI's own models. A
`provider/...` name with an unknown provider cannot be added at all.
Picking nothing still means every model.

### Keyless calls from the tailnet

**The problem.** Every tool on every one of your machines needs a key in its
config. On your own laptop, behind your own network, that is friction with
little protection: the key sits in a dotfile next to the tool.

**The idea.** When the gateway is a machine on your tailnet (chapter 12),
the network has already authenticated the caller. Tailscale knows which
machine owns each tailnet address and who owns the machine; asking is called
**WhoIs**. So a request that arrives on the tailnet listener with **no key**
can be let in as a built-in caller named **Tailnet** (ADR-0045), when:

1. keyless access is on (Settings > Tailnet),
2. the caller's address passes the allow and deny lists (deny wins),
3. WhoIs says the machine is not **shared in** from another tailnet
   (Tailscale lets people share single machines across tailnets; such a
   machine can reach yours but is not yours), and
4. the machine's name ends with your tailnet's suffix (`.tail1234.ts.net`).

The Tailnet caller is like a key without a secret: it has its own models
allowlist, rate limits and monthly budget, and its spend is kept under the
id `tailnet`. The request log gets the machine in its `client` column:
`laptop (you@example.com)`, or just `ci-runner` for a tagged machine (one
owned by a tag rather than a person).

Two rules make it safe to add:

- **A valid key still wins; a blank or invalid key falls back to keyless
  (ADR-0051).** If a client sends a valid `tgw_...` key over the tailnet, it
  runs as that key. If it sends no key, a blank key, or a placeholder/wrong
  key while keyless access is on, the gateway ignores the key and runs as
  `Tailnet` — so SDKs that require a non-empty API key field work without
  special headers. With keyless off, an invalid key is still a 401.
- **Only the tailnet listener can be keyless.** The handler for the tailnet
  listener is wrapped (`ViaTailnet`) to mark its requests. The public port
  has no mark, so a request there without a key is a 401 whatever address
  it seems to come from.

**Worked example.** Your laptop (`100.64.0.5`) sends `POST
/v1/chat/completions` to `http://tiny-ai-gateway/` with no `Authorization`.
`authenticate` sees no key and the tailnet mark; `tailnetCaller` checks that
keyless is on, that `100.64.0.5` is allowed, asks WhoIs (cached for 30
seconds per address, so the next call skips it) and gets `laptop.tail1234.ts.net.`,
owner `you@example.com`. The request runs as Tailnet with client
`laptop (you@example.com)`. Shared-in tailnet machines are also admitted
(ADR-0051) and controlled by the allow/deny lists; an unknown peer where
WhoIs fails still gets a 403.

## In this codebase

- `internal/gateway/tailnet.go`: `tailnetCaller` (the four checks),
  `ViaTailnet` (the mark), `whoisCache`, `compileTailnet` (the Tailnet
  caller and the address lists); `call.go` `authenticate` chooses between a
  key and the Tailnet caller. `internal/tailnet/node.go`: `WhoIs` and
  `peerOf`, which read the shared flags from Tailscale's answer.
- `internal/gateway/keys.go`: `generateKey` (with rejection sampling for
  unbiased base62), `ParseKey`, `checkKey` (constant-time compare, with a
  dummy hash for unknown ids), `keyFromRequest` (the three header styles plus
  Gemini's `?key=`).
- `cmd/tiny-ai-gateway/main.go`: `keys create | list | revoke`.
- `internal/gateway/keys_create.go`: `CreateKey` and `UpdateKey`, which the CLI and the
  admin page share; `gateway.Snapshot.CheckAllowlist` checks provider names.
- `internal/gateway/admin.go`: the same over HTTP, for the admin page.
- `internal/gateway/unified.go`: `clientError`, which turns a provider's 401
  into a 502 on unified routes.
- `internal/store/keys.go` and `internal/store/migrations/001-base.sql`: the `api_keys` table. Only
  the SHA-256 of the secret is stored.
- Decision: [ADR-0007](../docs/adr/0007-virtual-keys.md).

## Try it

```bash
head -c 32 /dev/urandom | base64          # what a 256-bit secret looks like
printf 'my-secret' | sha256sum            # hash it
printf 'my-secreT' | sha256sum            # one letter changed: a completely different hash
```

With the lab running: create a key, use it, then revoke it and time how long
until it stops working (about a second: the keys table is polled).

```bash
./bin/tiny-ai-gateway keys list -db /tmp/lab.db
./bin/tiny-ai-gateway keys revoke -db /tmp/lab.db <id>
sqlite3 /tmp/lab.db 'select id, hex(secret_hash) from api_keys'   # no secrets here
```

Then see whose key failed. The mock answers 401 for `mock_fail401`, as a
provider does for a bad key:

```bash
curl -s localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINY_AIGW_KEY" \
  -d '{"model":"mock/mock_fail401","messages":[{"role":"user","content":"hi"}]}'    # 502, names the provider
curl -s localhost:8080/v1/chat/completions -H "Authorization: Bearer tgw_wrong_key" \
  -d '{"model":"mock/mock_tokens3","messages":[{"role":"user","content":"hi"}]}'    # 401, your key
```

Then edit the key without breaking it. Open Keys, choose Edit, set the
models to `mok/*` (refused, with the providers named), then `mock/*`. The
same secret keeps working; a request for a model outside `mock/*` gets 403.

Keyless access needs a real tailnet, but its rules are tested with a fake
one. Read `TestTailnetRefusesOtherMachines` and `TestTailnetNeverReplacesAKey`
in `internal/gateway/tailnet_test.go`, then run them:

```bash
go test ./internal/gateway -run 'Tailnet|Whois' -v
```

Change `peerOf` in `internal/tailnet/node.go` to ignore `ShareeNode` and run
`go test ./internal/tailnet`: which test catches it?

## Check yourself

1. What are the three parts of a virtual key and what is each for?
2. Why is a fast hash safe here when it would not be for a password?
3. What could plain `==` leak, and to whom?
4. A key is valid but asks for a model outside its allowlist. Which status
   code, and why not 401?
5. After the database is stolen, what can the thief do with the `api_keys`
   table?
6. An app gets a 502 with type `upstream_auth`. Whose key is wrong, and who
   can fix it?
7. Why can a key's budget change without a new secret, but a leaked key
   cannot be fixed by editing it?
8. A tailnet request sends an expired key. Why is the answer 401 rather than
   running it as the Tailnet caller?
9. Why is WhoIs cached per IP address and not per `IP:port`?

## Go deeper

Research document, section 12.
