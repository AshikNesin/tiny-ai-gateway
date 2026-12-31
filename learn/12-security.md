# 12. Security

*Status: built (`internal/llm`, `internal/gateway`, `internal/tailnet`).*

## The problem

The gateway holds every provider key you own, accepts requests from the
internet, and makes outbound requests on behalf of whoever asks. Each of those
is a way to get hurt.

## The idea

Think in terms of what an attacker could want:

1. Your provider keys.
2. To spend your money.
3. To use your server to reach things they cannot reach themselves.
4. To knock the gateway over.

### 1. Protecting keys

- Provider keys are best kept outside the gateway: the config holds a
  reference such as `env:OPENAI_API_KEY` or `file:/run/secrets/openai`, and
  the value is read when the snapshot is built.
- A key pasted into the admin page has to be stored somewhere. It is stored
  encrypted (below), and the page never shows it again.
- In memory they are wrapped in a `Secret` type whose `String()` prints `***`.
  The compiler then helps you: you cannot accidentally log one with `%v`.
- Virtual keys are stored only as hashes (chapter 06).
- Logs record headers from an allowlist. Bodies are not logged. A key can
  opt in to having its bodies stored in SQLite for a few days (ADR-0028);
  they are never written to the log, and only the admin API reads them.
- Error bodies from providers are not echoed to clients on unified routes;
  they are normalised. Provider errors sometimes quote parts of the request.

#### Encrypting keys at rest

**Data at rest** is data sitting on a disk, as opposed to data moving over a
network. The question is what someone learns who gets a copy of `gw.db`: a
backup, a leaked volume, a laptop.

The answer here is nothing useful, as long as they do not also have the
**master key**: a secret set in the `TINY_AIGW_SECRET_KEY` environment variable,
never stored in the database. The gateway does not start without it
([ADR-0025](../docs/adr/0025-master-key-required.md)), so a pasted key is
always encrypted and the page behaves the same on every install. A pasted key is encrypted with
**AES-GCM** before it is written
([ADR-0022](../docs/adr/0022-provider-keys-at-rest.md)):

- AES is the block cipher: it scrambles data with a 32-byte key. The gateway
  derives that key as SHA-256 of the master key, so any length of secret
  works.
- GCM is the mode: it turns AES into something that encrypts a message of
  any length *and* adds a 16-byte tag. Decryption checks the tag first. If
  even one bit of the stored value was changed, or the master key is wrong,
  decryption fails instead of returning garbage.
- A **nonce** ("number used once") is 12 random bytes fed in with each
  encryption. The same key encrypted twice gives two different outputs, so
  nobody can tell that two providers share a key. Reusing a nonce with the
  same AES key breaks GCM badly, which is why it is random every time.

What is stored: `enc:` followed by base64url of nonce plus ciphertext plus
tag. Worked example: pasting `sk-test-123` stores something like
`enc:q2Vt...` (about 50 characters), and the admin page shows only
"stored (encrypted)".

What this does not protect against: someone who can read the gateway's
environment or memory has the master key too. Encryption at rest protects the
file, not a compromised running process. And if `TINY_AIGW_SECRET_KEY` is lost,
the stored keys are lost with it: paste them again.

Why not let the gateway make the master key itself, in a file next to the
database? It was tried. It removes a setup step, but then the data folder
holds the locked keys and the key that opens them side by side, and a copy
of the folder (a backup, a moved volume) is as good as the keys. Keeping the
master key in the environment means it lives somewhere else by default: the
deploy platform's secrets, or your password manager.

### 2. Protecting money

Per-key budgets, rate limits and model allowlists (chapters 06, 08). A leaked
virtual key can spend at most its own budget, on its own allowed models, and
can be revoked in a second.

### 3. SSRF

**Server-side request forgery** (SSRF) means tricking a server into making a
request the attacker could not make. Your server sits inside your network. It
can reach `http://169.254.169.254/` (the cloud metadata service, which hands
out credentials), `http://localhost:8080/backstage/api/` (the admin API, open to this machine
when no admin token is set), and other
internal services. An attacker outside cannot, unless they can make your
server fetch a URL they choose.

A gateway exists to make outbound requests, so it must be strict about
*where*:

- **Upstream URLs come only from the operator's config.** A request can choose
  a model name. It can never supply a URL.
- **Check the IP address at connect time.** Checking the hostname is not
  enough. With **DNS rebinding**, a hostname resolves to a harmless public
  address when you validate it and to `127.0.0.1` a moment later when you
  connect. So the check goes in the dialer, on the address actually being
  connected to:

  ```go
  dialer := &net.Dialer{Control: func(network, address string, _ syscall.RawConn) error {
      ip := hostIP(address)
      if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || isCGNAT(ip) {
          return errBlockedAddress
      }
      return nil
  }}
  ```

- **Private upstreams are an explicit exception.** A local Ollama needs a
  private address. That provider gets `allow_private: true`. There is no
  global switch.
- **The gateway does not fetch URLs found in requests** (for example image
  URLs) in v1. That is the path attackers reach for first.

### 4. Headers

A proxy copies headers in both directions. Copy the wrong ones and you leak or
break things.

- **Allowlist, do not denylist.** Forward only headers you know are needed.
- **Never forward** the client's `Authorization`, cookies or `Host`.
- **Drop hop-by-hop headers**: `Connection`, `Keep-Alive`, `Transfer-Encoding`,
  `Upgrade`, `TE`, `Trailer`, `Proxy-*`. They describe one connection, not the
  message.
- **Do not leak provider rate-limit headers** by default. They reveal your
  account's limits.

### 5. Staying up

Every resource a request can consume needs a ceiling.

| Resource | Limit |
| --- | --- |
| Time to send headers | `ReadHeaderTimeout`, against slow-header attacks |
| Header size | `MaxHeaderBytes` |
| Body size | `http.MaxBytesReader`, per key; 413 beyond it |
| Bodies in flight, whole process | A global byte cap; 503 beyond it |
| Streams per key | Concurrency limit |
| One SSE line | 1 MB cap in the parser |
| Queues | Bounded (chapter 10) |
| Retries | Attempt cap per request, failing deployments paused (chapter 07) |

The principle: an attacker, or a bug, should hit a limit and get an error, not
exhaust memory and take everyone down.

### 6. A small public surface

The gateway listens on one port
([ADR-0026](../docs/adr/0026-one-port-admin-under-prefix.md)). LLM routes and
`/health` need a virtual key or nothing. Everything else lives under one
prefix, `/backstage/`: the admin API, metrics and the profiler. The profiler in
particular can dump memory, which contains keys, so all three need the admin
token. Without a token they answer only requests from this machine, and a
reverse proxy can refuse `/backstage/` with one rule.

(Until 2026-12-11 the admin side was on a second port bound to localhost,
[ADR-0014](../docs/adr/0014-two-listeners.md). That was safe by default but
needed a second proxy rule or a tunnel to reach the page at all.)

#### Who is "this machine"?

Without a token the gateway asks three questions about a request to the
admin API:

1. Did the connection come from a loopback address (`127.0.0.1`, `::1`)?
2. Does the `Host` header name this machine (see DNS rebinding below)?
3. Is there **no forwarding header**: `Forwarded`, `X-Forwarded-For`,
   `X-Forwarded-Host` or `X-Real-IP`?

The third question exists because of the **reverse proxy**. Caddy or nginx
on the same machine receives a request from the internet and opens its own
connection to the gateway, from `127.0.0.1`. To the gateway that looks
local. Proxies add a forwarding header naming the real client, so its
presence means "someone else sent this". A proxy configured to strip those
headers and rewrite `Host` to `127.0.0.1` would still slip through, which is
why any gateway others can reach should have `TINY_AIGW_ADMIN_TOKEN` set.

TLS is handled by the reverse proxy in front (Caddy, Traefik). The gateway
speaks plain HTTP on a private interface.

#### Attacks through the browser

Without a token the admin API answers only this machine, but the browser of
the person running the gateway is also on this machine. A web page they
visit can make their browser send requests to `localhost:8080`. Two tricks
matter:

- **CSRF** (cross-site request forgery): a hostile page submits a form to
  `http://localhost:8080/backstage/api/keys`. The browser sends it. The page cannot read
  the answer, but the key may be created anyway. Defence: every request that
  changes something must have `Content-Type: application/json`. A plain form
  cannot set that; a script can only set it after a CORS preflight, which the
  gateway never approves. So the request is refused with 415.
- **DNS rebinding**: a hostile site `evil.example` first resolves to its own
  server, then, a minute later, to `127.0.0.1`. To the browser it is still
  the same site, so the page *can* read answers from the gateway. Defence:
  without an admin token, the gateway checks the `Host` header and accepts
  only `localhost`, `127.0.0.1` or `[::1]`. A rebinding page sends
  `Host: evil.example` and gets 403.

With an admin token both attacks fail anyway: the hostile page does not know
the token.

### 7. The tailnet

A **tailnet** is your private Tailscale network: your machines, each with an
address like `100.64.0.5` and a name like `laptop.tail1234.ts.net`. With
`TINY_AIGW_TAILSCALE=1` the gateway joins it as a machine of its own,
`tiny-ai-gateway`, using **tsnet**, Tailscale's library for putting one
program (not the whole computer) on a tailnet
([ADR-0044](../docs/adr/0044-embedded-tailnet-node.md)). It then serves the
same handler on port 80 of that tailnet address, and on 443 with a real
certificate when HTTPS is turned on for the tailnet. The public port is
unchanged.

What this changes for safety:

- **The state directory is an identity.** tsnet keeps the machine's private
  key in `/data/tailscale`. Anyone who copies that folder can join your
  tailnet as `tiny-ai-gateway`. Treat it like a provider key: keep it on the
  volume, out of backups you share, and remove the machine in the Tailscale
  admin console if the folder leaks.
- **The auth key is spent once.** `TS_AUTHKEY` is only used for the first
  login; after that the state directory is what counts. A reusable auth key
  left in the environment is a standing invitation to your tailnet, so use a
  one-off key, or log in with the link the Settings > Tailnet page shows.
- **Who is calling comes from Tailscale, not from the request.** WireGuard,
  the encryption under Tailscale, means a packet from `100.64.0.5` really
  came from the machine that owns that address. The gateway asks its own
  tsnet node (WhoIs), never a header, so a caller cannot claim to be another
  machine.
- **Not every machine that can reach you is yours.** A machine can be
  *shared in* from someone else's tailnet. Keyless access refuses those, and
  anything whose name lacks your tailnet's suffix (chapter 06).
- **The public port always needs a key.** Only the tailnet listener marks
  its requests as tailnet requests; the mark lives in the request's context,
  which nothing outside the process can set. An address in `100.64.0.0/10`
  on the public port is just an address.
- **The admin API is not opened up.** A tailnet request does not come from
  loopback, so without `TINY_AIGW_ADMIN_TOKEN` the admin side refuses it,
  the same as any other remote caller.
- **Logs stay ours.** `TS_NO_LOGS_NO_SUPPORT` is set by default, so the
  embedded node does not upload its logs to Tailscale.

#### Outbound exit node

An **exit node** is a machine on your tailnet that forwards internet-bound
traffic on behalf of other tailnet devices. With `tailnet.exit_node` (or
`TINY_AIGW_TAILSCALE_EXIT_NODE` / `--tailscale-exit-node`), the gateway can
route its outbound upstream LLM API calls through an exit node via the embedded
`tsnet` node ([ADR-0053](../docs/adr/0053-tailscale-exit-node.md)):

- **How it works.** When the tailnet node is running, `internal/tailnet`
  discovers peers advertising `ExitNodeOption == true`, resolves the configured
  selector (`auto`, hostname, MagicDNS name, Tailscale IP, or `StableNodeID`),
  and sets `ExitNodeID` on `tsnet` via `LocalClient.EditPrefs`. Every
  provider's `http.Transport` dials through a wrapper (`internal/gateway/exitnode.go`)
  that uses `tsnet.Server.Dial` when an online exit node is active.
- **Automatic direct fallback.** Tailscale normally fails closed when an exit
  node disappears (installing a blackhole route). Here, the gateway prefers
  availability: if the tailnet node is off, no matching exit node is online, or
  dialing through `tsnet` fails at connection time while the request is still
  alive, the dialer falls back to the standard host `net.Dialer` and reports
  `active_path: "direct"` with the fallback reason in **Settings → Tailnet**
  and `GET /backstage/api/tailnet`. When the route changes (exit node turned
  on/off, switched, degraded, or recovered), `clientPool.CloseIdleConnections()`
  drops stale keep-alive sockets so new requests switch immediately.
- **Worked example.** Set `exit_node: "home-pi"` on a VPS gateway. While
  `home-pi` is online, a request to `https://api.anthropic.com` dials
  `api.anthropic.com:443` via `tsnet.Server.Dial`, exiting through `home-pi`.
  If `home-pi` reboots mid-session, the next dial fails in `tsnet`, logs a
  warning, enters a 30-second direct-fallback cooldown, and redials directly
  from the VPS so the chat completion still returns 200. Meanwhile, a local
  Ollama provider at `http://127.0.0.1:11434` always bypasses the exit node and
  dials loopback directly.
- **SSRF note.** Loopback hosts (`localhost`, `127.0.0.1`, `::1`) bypass the
  exit node so local providers keep working and `allow_private: false` still
  blocks them. Literal non-public IPs on `allow_private: false` providers are
  rejected before touching `tsnet`. For public hostnames dialed via `tsnet`,
  DNS resolves inside `tsnet`'s resolver rather than the host's `Dialer.Control`;
  direct fallback always enforces `blockPrivate` on resolved IPs.

## In this codebase

- `internal/llm/client.go`: the guarded dialer (`blockPrivate` runs on
  the resolved IP, so DNS tricks are caught), no redirects, no proxy from the
  environment.
- `internal/gateway`: the `Secret` type prints `***` in logs, JSON and `%v`.
- `internal/gateway/call.go`: per-key body limits and a gateway-wide limit on
  body bytes held in memory.
- `internal/gateway/passthrough.go`: the request header allowlist.
- `internal/gateway/admin.go`: the admin token, or this machine only without
  one (`forwarded` spots a reverse proxy); the JSON content-type check (CSRF)
  and the `Host` check (DNS rebinding).
- `internal/gateway/sealed.go`: AES-GCM sealing of pasted provider keys.
- `internal/tailnet/node.go`, `internal/tailnet/exitnode.go`: the tsnet node
  (state directory, auth key, listeners on 80 and 443, WhoIs, exit-node
  discovery, `EditPrefs`, and guarded `DialContext`);
  `internal/gateway/tailnet.go`, `internal/gateway/exitnode.go`: the tailnet
  mark (`ViaTailnet`), keyless caller checks, and the outbound exit-node
  `DialContext` wrapper with automatic direct fallback.

## Try it

1. Add a provider with `base_url: https://169.254.169.254/` and send a
   request to it. The gateway refuses to connect: `upstream address is not
   public`. With `http://` it refuses to even load the config.
2. Send a 100 MB body:
   `head -c 100000000 /dev/zero | curl -s -o /dev/null -w '%{http_code}\n'
   -H "Authorization: Bearer $TINY_AIGW_KEY" --data-binary @- localhost:8080/v1/chat/completions`.
   Expect `413`, and no jump in RSS.
3. After a day of traffic, `grep` the gateway's logs and database for your
   provider key. Expect nothing.
4. Start the gateway with `TINY_AIGW_SECRET_KEY` unset and read the message.
   Then set it, paste a provider key on the admin page, and run
   `sqlite3 gw.db "select body from config where kind='provider'"`. You see
   `enc:...`, never the key. Restart with a different `TINY_AIGW_SECRET_KEY`:
   `./bin/tiny-ai-gateway check` reports that the key cannot be decrypted.
5. `curl -X POST localhost:8080/backstage/api/keys -d name=x` (a form post) gets 415.
   `curl localhost:8080/backstage/api/keys -H 'Host: evil.example'` gets 403.
6. Pretend to be a reverse proxy:
   `curl localhost:8080/backstage/api/keys -H 'X-Forwarded-For: 203.0.113.5'`
   gets 403. Now start the gateway with `TINY_AIGW_ADMIN_TOKEN=test` and send
   the same request with `-H 'Authorization: Bearer test'`: 200.
7. Start with `TINY_AIGW_TAILSCALE=1` and no `TS_AUTHKEY`, then
   `curl -s localhost:8080/backstage/api/tailnet`. The node is `needs_login`
   with a login URL, and `ls data/tailscale` shows the state it keeps. On the
   public port, a request with no key still gets 401 while the node runs:
   `go test ./internal/gateway -run TestTailnetKeylessFallback -v`.
8. Configure an exit node in **Settings → Tailnet** (or pass
   `TINY_AIGW_TAILSCALE_EXIT_NODE=auto`) while the tailnet node is off, then
   `curl -s localhost:8080/backstage/api/tailnet | jq .exit_node`: expect
   `status: "fallback_direct"`, `active_path: "direct"`, and
   `reason: "tailnet node is off"`, while LLM calls continue succeeding via
   direct outbound. Turn the tailnet node on with an advertised exit node
   online and check again: expect `status: "connected"` and
   `active_path: "exit_node"`.

## Check yourself

1. What is SSRF, and why is a gateway especially exposed to it?
2. Why is validating the hostname not enough? What attack does a connect-time
   check stop?
3. Why forward headers by allowlist?
4. What could an attacker learn from an exposed `/debug/pprof`?
5. Name four resources that are capped, and what happens at each cap.
6. Why does every encryption use a fresh random nonce?
7. What does encrypting keys at rest protect against, and what not?
8. Why does requiring a JSON content type stop a cross-site form post?
9. Someone copies `/data/tailscale` from a backup. What can they do, and how
   do you stop it?
10. Why does the gateway ask WhoIs instead of trusting the client's address
    on its own, and why not a header?

## Go deeper

Research document, sections 12.3 and 16.
