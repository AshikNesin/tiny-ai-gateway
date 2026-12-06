# 12. Security

*Status: built (`internal/upstream`, `internal/secret`, `internal/server`).*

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

- Provider keys enter through environment variables or files, never the
  config file, never the database.
- In memory they are wrapped in a `Secret` type whose `String()` prints `***`.
  The compiler then helps you: you cannot accidentally log one with `%v`.
- Virtual keys are stored only as hashes (chapter 06).
- Logs record headers from an allowlist. Bodies are not logged.
- Error bodies from providers are not echoed to clients on unified routes;
  they are normalised. Provider errors sometimes quote parts of the request.

### 2. Protecting money

Per-key budgets, rate limits and model allowlists (chapters 06, 08). A leaked
virtual key can spend at most its own budget, on its own allowed models, and
can be revoked in a second.

### 3. SSRF

**Server-side request forgery** (SSRF) means tricking a server into making a
request the attacker could not make. Your server sits inside your network. It
can reach `http://169.254.169.254/` (the cloud metadata service, which hands
out credentials), `http://localhost:8081/` (the admin port), and other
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
| Retries | Attempt cap and retry budget (chapter 07) |

The principle: an attacker, or a bug, should hit a limit and get an error, not
exhaust memory and take everyone down.

### 6. A small public surface

The gateway listens on two ports
([ADR-0014](../docs/adr/0014-two-listeners.md)). Only LLM routes and `/health`
are on the public one. The admin API, metrics and the profiler are on a
second port bound to localhost. The profiler in particular can dump memory,
which contains keys.

TLS is handled by the reverse proxy in front (Caddy, Traefik). The gateway
speaks plain HTTP on a private interface.

## In this codebase

- `internal/upstream/client.go`: the guarded dialer (`blockPrivate` runs on
  the resolved IP, so DNS tricks are caught), no redirects, no proxy from the
  environment.
- `internal/secret`: the `Secret` type prints `***` in logs, JSON and `%v`.
- `internal/server/call.go`: per-key body limits and a gateway-wide limit on
  body bytes held in memory.
- `internal/server/passthrough.go`: the request header allowlist.
- `internal/server/admin.go`: the admin token, or loopback only without one.

## Try it

1. Add a provider with `base_url: https://169.254.169.254/` and send a
   request to it. The gateway refuses to connect: `upstream address is not
   public`. With `http://` it refuses to even load the config.
2. Send a 100 MB body:
   `head -c 100000000 /dev/zero | curl -s -o /dev/null -w '%{http_code}\n'
   -H "Authorization: Bearer $TINYGW_KEY" --data-binary @- localhost:8080/v1/chat/completions`.
   Expect `413`, and no jump in RSS.
3. After a day of traffic, `grep` the gateway's logs and database for your
   provider key. Expect nothing.

## Check yourself

1. What is SSRF, and why is a gateway especially exposed to it?
2. Why is validating the hostname not enough? What attack does a connect-time
   check stop?
3. Why forward headers by allowlist?
4. What could an attacker learn from an exposed `/debug/pprof`?
5. Name four resources that are capped, and what happens at each cap.

## Go deeper

Research document, sections 12.3 and 16.
