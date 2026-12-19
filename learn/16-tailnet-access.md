# 16. Tailnet access: calling without a key from your own machines

*Built after v1. ADR: [0043](../docs/adr/0043-keyless-access-from-the-tailnet.md).
Code: `internal/tailnet/`, `internal/server/origin.go`.*

## The problem

Every request to the gateway carries a virtual key (chapter 06). That is
right for anything on the internet. But your laptop, your phone and your
home server are already joined in a private network you control, and making
a key for each script on them, pasting it, and keeping it out of git is
busywork. You want: "if it comes from one of my machines, let it in, and
write down which machine and which app".

The hard part is the word *comes from*. A request can claim anything in its
headers. Even the source address of the connection can mislead: a proxy on
one of your machines could forward the whole internet, and Tailscale's
addresses (100.64.0.0/10) are a shared range other networks use too.

## The idea

**A tailnet** is a set of machines joined by Tailscale. Each runs a daemon,
**tailscaled**, which builds WireGuard tunnels to the others. WireGuard
checks every packet against the sending machine's key, so when a packet
arrives from 100.101.102.103 over the tunnel, tailscaled *knows* it came
from the machine that owns that address. A header cannot fake this, and
neither can another network that happens to use the same range: its
packets do not arrive through tailscaled.

tailscaled answers questions about this through the **LocalAPI**: a small
HTTP API on a Unix socket, reachable only by programs on the same machine.
Its **whois** call takes an address and port and names the peer behind it,
or answers 404 when it knows no such peer.

"My tailnet alone" needs one more step. Tailscale lets you **share** a
machine with someone in another tailnet. Their machines can then connect to
yours, so whois knows them too. The answer says so: a machine shared *into*
your tailnet has `Sharer` set, and a machine that only appears because you
shared something *out* has `Hostinfo.ShareeNode` set. Each tailnet also has
a **MagicDNS** suffix (`tail1234.ts.net`) that all its own machines' names
end in. The gateway accepts a peer only if none of these says "foreign".

On top of that proof the owner keeps two plain lists of addresses or CIDR
ranges: **deny** (never keyless) and **allow** (if not empty, only these).
Deny is checked first, so it always wins.

Finally, the request is not given special powers. It is served *as* a key
you pick, so that key's model allowlist, rate limits and budget apply, and
revoking that key stops keyless access at once.

The app name is a separate, simpler idea. An app names itself in an
`X-App-Name` header. OpenRouter asked apps to do the same with `X-Title`
(now also `X-OpenRouter-Title`), so many tools already send one of those;
the gateway reads them too, after `X-App-Name`, and writes the name to the
request log. It is a label, not a proof: an app can write anything there.

## A worked example

Settings:

```yaml
tailnet:
  key: Ab3dE5fG           # requests without a key act as this key
  deny: ["100.90.1.7"]    # the shared family PC
```

Your laptop (100.101.102.103) sends:

```http
POST /v1/chat/completions HTTP/1.1
Host: 100.70.0.5:8080
Content-Type: application/json
X-App-Name: mimmi

{"model": "anthropic/claude-sonnet-4-5", "messages": [...]}
```

No `Authorization` header, so the gateway tries keyless access:

1. No `X-Forwarded-For` and friends: not proxied.
2. `RemoteAddr` is `100.101.102.103:51234`; not on the deny list, and there
   is no allow list.
3. `GET http://local-tailscaled.sock/localapi/v0/whois?addr=100.101.102.103:51234`
   over the socket answers
   `{"Node": {"Name": "laptop.tail1234.ts.net.", ...}, "UserProfile": {...}}`.
4. No `Sharer`, no `ShareeNode`, and the name ends in `.tail1234.ts.net`,
   the suffix `GET /localapi/v0/status?peers=false` reported.

The request runs as key `Ab3dE5fG`. Its row in the request log has
`app = "mimmi"` and `client = "laptop"`.

The same request from 100.90.1.7 gets 401 "missing API key". So does one
from a friend's machine you shared your server with, and one that Caddy on
your server forwarded from the internet.

## In this codebase

- `internal/tailnet/tailnet.go`: `Client.Lookup` (whois plus the "this
  tailnet" checks, cached 30 seconds per address; an address outside
  Tailscale's ranges is refused without asking, which keeps internet
  traffic off the socket) and `Check` (status, for
  the startup log and the admin page). Standard library only: an
  `http.Transport` whose `DialContext` dials the Unix socket.
- `internal/tailnet/tailnettest`: a fake tailscaled for tests.
- `internal/config`: `TailnetFile` in the settings, compiled to
  `Snapshot.Tailnet` with parsed `netip.Prefix` lists and `Permits`.
- `internal/server/origin.go`: `identify` (key or keyless),
  `fromTailnet` (the four checks in order) and `appName`.
- `db/migrations/006-request-origin.sql`: the `app` and `client` columns.
- `web/src/pages/settings/TailnetSettings.tsx`: the Settings › Tailnet page.

## Try it

On a Linux machine in your tailnet, with the gateway running there:

```bash
curl -s --unix-socket /var/run/tailscale/tailscaled.sock \
  'http://local-tailscaled.sock/localapi/v0/whois?addr=100.101.102.103:1' | jq .Node.Name
```

Then turn keyless access on (Settings › Tailnet, pick a key) and, from
another machine in the tailnet:

```bash
curl http://GATEWAY-TAILNET-IP:8080/v1/models -H 'X-App-Name: curl-test'
```

It answers without a key. Add that machine's address to Deny and it gets
401. Open the Requests page and find `app:curl-test`.

## Check yourself

1. Why is `X-Forwarded-For` a reason to refuse, rather than a better source
   of the caller's address?
2. A machine at 100.64.3.4 that is not in your tailnet connects. Which check
   stops it, and what would happen if the gateway trusted the address range
   alone?
3. You revoke the key that keyless requests act as. What do keyless callers
   see, and why is that better than falling back to "no limits"?
4. Why does a request with a *wrong* key from your laptop get 401 instead of
   being served keyless?
5. A machine is removed from the tailnet. For how long can it still call,
   and where does that number come from?
