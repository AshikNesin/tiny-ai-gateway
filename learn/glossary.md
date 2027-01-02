# Glossary

Every term used in this repository, defined once. Add a term the first time it
appears in a chapter.

| Term | Meaning | Chapter |
| --- | --- | --- |
| 502 Bad Gateway | The status a proxy returns when the server behind it failed; the gateway uses it when a provider refuses the gateway's own key | 06 |
| Adapter | The package that converts between the canonical schema and one provider's wire format | 04 |
| ACP | Agent Client Protocol: a JSON-RPC protocol an editor uses to start an agent session, send a prompt and stream updates; the CLI here speaks it in `agy acp --stdio` | 16 |
| ADR | Architecture decision record: one file per decision, with the alternatives rejected | docs/adr |
| Agent worker | The outbound `tiny-ai-worker` process that runs the signed-in Antigravity CLI and connects to the gateway as a worker provider (`agent_worker`) | 16 |
| AES-GCM | A standard way to encrypt data with a key so that any change to the stored result is detected | 12 |
| Alias | See route | 07 |
| App name | The `X-App-Name` header a client may send to label its requests; stored in the request log's `app` column (ADR-0046) | 09 |
| Auth key (Tailscale) | A pre-made credential that lets a new machine join a tailnet without a browser login; given to the gateway as `TS_AUTHKEY` | 12 |
| Authentication | Proving who a caller is | 06 |
| Authorization | Deciding what an identified caller may do | 06 |
| Backoff | Waiting between retries, longer each time | 07 |
| Backpressure | A slow consumer slowing the producer, instead of the middle storing everything | 03 |
| Base path | The path prefix a web app is served under (here `/backstage/`); the build, the router and the server must all agree on it | 14 |
| Base URL | The address a client puts in front of every API path, such as `https://gw.example.com/v1`; pointing an app at the gateway means changing it | 14 |
| Body | The data a request or response carries after its headers: here the JSON prompt or the answer's bytes | 10 |
| Borrowed slice | A slice pointing into someone else's buffer, valid only for a short, stated time | 04 |
| Bounded | Having a fixed maximum size | 10 |
| Budget | A cap on dollars spent by a key in a month | 08 |
| Built-in catalog | The four providers the gateway knows without a config file, each turned on by its key's environment variable | 00 |
| Bundler | A build tool (here Vite) that follows the imports from one entry file and writes a few files a browser can load | 14 |
| BYOK | "Bring your own key": a router such as OpenRouter calls the provider with the caller's own provider key and charges only its fee | 09 |
| Canonical schema | The single internal shape all requests and responses are converted to and from | 04 |
| Cardinality | The number of distinct time series a metric creates across its label values | 10 |
| CIDR prefix | A range of IP addresses written as address/bits: `100.64.0.0/10` is every address whose first 10 bits match | 12 |
| Circuit breaker | A switch that stops sending traffic to a deployment that keeps failing; here, five failures in a row pause the deployment | 07 |
| Client format | The wire format a client speaks on the unified API: OpenAI Chat Completions or Anthropic Messages | 04 |
| Client-side routing | The page's own program choosing what to show from the address bar, so the server answers every page path with the same HTML | 14 |
| Coding agent | A program that calls a model in a loop, running the tools the model asks for (read a file, run a command) until it answers; pi, Claude Code, OpenCode | 15 |
| Commit point | The moment the first response byte goes to the client; no retries after it | 07 |
| Compare-and-swap | Store a new value only if the old one is unchanged since you read it | 08 |
| Component | In React, a function that takes values and returns what to show; pages are built from them | 14 |
| Compression | Storing data in fewer bytes by writing repeats as references to earlier text; undone exactly on read | 10 |
| Connection pool | Open connections kept for reuse | 01 |
| Container query | A CSS rule that depends on the width of an element's container, not the window; the request panel uses one to put request and response side by side only when it is wide | 14 |
| Content block | One piece of an Anthropic message (text, tool use, thinking), streamed as start, deltas and stop events | 04 |
| Content hash | A short fingerprint of a file's bytes put in its name, so a changed file gets a new name and old copies can be cached forever | 14 |
| Content-Security-Policy | A response header telling the browser which scripts, styles and frames a page may use; here, scripts from the gateway and the Quickfix feedback origin | 14 |
| Control plane | The parts that decide what the data plane should do: config, keys, UI | 00 |
| Cooldown | Parking a provider key after a 429 (until its `Retry-After` time) or a 401/403 (five minutes); every model on the key and passthrough skip it meanwhile | 07 |
| Coordinated omission | A load-testing flaw where the tool sends less when the server slows, hiding the slowness | 11 |
| CSRF | Cross-site request forgery: a web page making the visitor's browser send a request to another site | 12 |
| Data at rest | Data stored on a disk, as opposed to moving over a network | 12 |
| Data plane | The code path every request runs through | 00 |
| Deep module | A module whose small interface hides a lot of work; its opposite, a shallow module, has an interface about as big as what it does | 05 |
| Deployment | One concrete target: provider, upstream model and key | 07 |
| Deployment id | A deployment's stable name, model plus key index (`sonnet#0`); failure pauses are kept by it, cooldowns by the key's id (`anthropic#0`) | 07 |
| DNS rebinding | A hostname that resolves to a safe address when checked and an internal one when used | 12 |
| Dynamic catalog | A model list an agent fetches from a service at run time and caches, instead of one shipped inside the agent | 15 |
| Edge | The client-facing side of the gateway; an edge encoder writes one client format | 04 |
| Exit node | A Tailscale peer that forwards internet-bound traffic for other devices on the tailnet; the gateway can route upstream LLM calls through one with automatic fallback to direct outbound (ADR-0053) | 12 |
| Fail open | Keep doing the main job when a supporting system breaks | 10 |
| Fallback | Moving a request to a different route after its route is exhausted | 07 |
| Flush | Forcing buffered response bytes onto the network now | 03 |
| Forwarding header | A header a reverse proxy adds to say who the real client was (`X-Forwarded-For`, `Forwarded`, `X-Real-IP`) | 12 |
| Fuzzing | Testing with huge numbers of machine-generated inputs | 13 |
| Gateway | A reverse proxy that understands LLM traffic | 00 |
| GC | Garbage collector: the Go runtime's automatic memory reclamation | 11 |
| GCRA | Generic cell rate algorithm: a token bucket stored as one timestamp | 08 |
| go:embed | A Go directive that copies files into the binary at compile time | 14 |
| Golden file | A stored expected output that a test compares against exactly | 13 |
| Goroutine | A lightweight thread managed by the Go runtime | 01 |
| groot-go | The owner's Go boilerplate: groot's React UI vendored, groot's packages in Go (`groot/`) and a sync tool (`.groot/`); this project pulls its changes with `make groot-sync` (ADR-0049) | 14 |
| gzip | A standard compression format (DEFLATE) in Go's standard library; stored bodies use it | 10 |
| Half-open | The breaker state after its open period: one probe request is let through to test the deployment; here, the first request after a pause | 07 |
| Hash | A one-way fingerprint of some bytes | 06 |
| Hop-by-hop header | A header about one connection, not the message; never forwarded | 01 |
| HTTP/2 multiplexing | Many independent request streams over one connection | 01 |
| Immutable | Never modified after it is built | 05 |
| Jitter | Randomness added to retry delays so clients do not retry in step | 07 |
| Keyless access | Calls from the owner's own tailnet machines that need no gateway key; they run as the Tailnet caller (ADR-0045) | 06 |
| List price | The price per token a provider publishes for everyone; the actual charge can differ (discounts, long-context rates) | 09 |
| Log explorer | A page for narrowing a large list of events (time window, search) and opening one to read it in full; the Requests page is one | 14 |
| Machine (request log) | The tailnet machine that made a keyless call, kept in the request log's `client` column | 06 |
| MagicDNS | Tailscale's naming: every machine gets a name under the tailnet's suffix, such as `laptop.tail1234.ts.net` | 12 |
| Master key | The secret (`TINY_AIGW_SECRET_KEY`) that encrypts stored provider keys; required to start, never stored itself | 12 |
| Model facts | What `GET /v1/models` says about a name besides its id: format, upstream, limits, reasoning, image input, price | 15 |
| Model list endpoint | A provider's GET that lists the model ids a key may call (`/models`, `/v1/models`, `/v1beta/models`) | 14 |
| Mock (`mockllm`) | A fake provider with controllable timing and failures | 11 |
| models.dev | An open catalog of AI providers and models with their list prices; the gateway's fallback price source | 09 |
| Nested route | A route inside another: the parent draws a frame once (the Settings menu) and an `<Outlet/>` where the child page goes, so moving between children redraws only the child | 14 |
| Non-modal | A panel or dialog that leaves the rest of the page usable while it is open; a modal one blocks the page until it is closed | 14 |
| Nonce | A number used once: random bytes that make each encryption of the same data different | 12 |
| Open-loop load | Load sent on a fixed schedule whatever the server's speed, which avoids coordinated omission | 11 |
| Opt-in | A setting that is off until someone deliberately turns it on | 10 |
| Optimistic concurrency | Saving only if the data still has the version that was read; otherwise refusing with a conflict | 05 |
| p50, p99 | The latency that 50% or 99% of requests are at or below | 10 |
| Passthrough | Forwarding a provider-native request with only auth replaced | 04 |
| Passthrough alias | A path name in `/{name}/...` that `passthrough:` points at another provider, such as `openai: ollama`; without one, a path name means only the provider with that name | 04 |
| Off provider | A built-in provider that is not on (key variable not set, or turned off on the admin page); names that use it get the reason instead of "unknown provider" (`Snapshot.Off`) | 05 |
| pi | An open-source coding agent whose providers are extensions; `integrations/pi/` makes the gateway one | 15 |
| Plan pricing | Recording a worker model's cost as `price_source = "plan"` and `cost_usd = 0` because it runs on a subscription, not a metered API key | 16 |
| Playground | A former admin page for chatting with a model; removed in the rewrite (ADR-0047) | 14 |
| Percentile | The value below which a share of the measurements fall: half are below the median (p50), 95 in 100 below p95 | 14 |
| Price source | Where a request's cost came from: `config`, `provider`, `models.dev`, `plan` or `none`; `plan` means a worker-backed model on the agent subscription, cost 0 | 09 |
| Provider | A company or server that runs models: OpenAI, Anthropic, Ollama | 02 |
| Provider problem | Why some or all of a provider's keys cannot be read (a variable not set, a key sealed with another secret key); with no key left the provider is disabled, not fatal | 05 |
| `provider/model` | A model name that picks a provider and its upstream model directly, without a route in the config | 07 |
| Prune | Cut away the parts of a tree that do not match, keeping the branches that lead to a match | 14 |
| Query key | The name React Query caches an answer under, such as `["keys"]`; invalidating it fetches the answer again | 14 |
| Query language | A small set of rules for writing a search as text, such as `status:error in>30000`; it is parsed into terms, then each row is checked against them | 14 |
| Quirk | A known difference of one provider from the format its kind speaks, set under `quirks:` in its config: `no_stream_options`, or `messages_models` for models served only in Anthropic's format (ADR-0055) | 04 |
| React Query | TanStack Query: a library that fetches, caches and refreshes server data for React components | 14 |
| Recursive component | A component that draws itself for each child, one level deeper, until it reaches plain values; how a JSON tree is drawn | 14 |
| Reserve-then-settle | Charge an estimate at admission; correct it when the real usage is known | 08 |
| Reseller | A provider that sells other companies' models under its own name; price catalogs do not list it, so the gateway prices its models by their maker (ADR-0057) | 09 |
| Retired model | A model its provider has replaced and catalogs stop listing, though the provider may serve it for months; the gateway keeps its last known price | 09 |
| Retry budget | A cap on retries as a share of normal traffic; this gateway no longer has one (ADR-0043) | 07 |
| Reverse proxy | A server that accepts requests on behalf of another and forwards them | 00 |
| Route | The model name a client asks for; maps to one or more deployments | 07 |
| RSS | Resident set size: the memory the operating system charges to a process | 11 |
| Shared-in machine | A machine of another tailnet shared into yours (Tailscale node sharing): it can connect, but it is not yours, so it needs a key | 06 |
| Single-page app (SPA) | A web UI that loads one HTML page and a program once, then asks the server only for data | 14 |
| Slide-over | A panel that slides in from the edge of the screen over the page, here to show one request while the list stays usable | 14 |
| Snapshot | The complete, immutable, compiled configuration requests read | 05 |
| SSE | Server-Sent Events: a line-based text format for streaming over HTTP | 03 |
| SSRF | Server-side request forgery: making a server send requests an attacker chooses | 12 |
| StripPrefix | Go's `http.StripPrefix`: cuts a path prefix off a request before passing it to the inner handler | 14 |
| Tailnet | A private network of one owner's devices, run by Tailscale; addresses in 100.64.0.0/10, names under `<tailnet>.ts.net` | 12 |
| Tailnet caller | The built-in identity, id `tailnet`, that keyless tailnet calls run as, with its own models, limits and budget | 06 |
| TAT | Theoretical arrival time: the single timestamp GCRA stores | 08 |
| Term | One word of a query, read: a field, an operator, a value, and whether it is negated | 14 |
| Thinking level | How hard a reasoning model thinks, as an agent names it (off, low, medium, high...); mapped to each API's own spelling (`reasoning_effort`, Anthropic's effort) | 15 |
| Three-way merge | Combining two edited copies of a file by comparing each with the version both started from: a change on one side is taken, a change on both sides to the same lines is a conflict | 14 |
| Token bucket | A rate limiter: tokens drip in at a steady rate; requests take them out | 08 |
| Token | A piece of text as a model counts it; the unit of billing | 09 |
| TPM, RPM | Tokens per minute, requests per minute | 08 |
| Truncate | Cut data at a size limit, keeping the start; the gateway marks stored bodies it cut | 10 |
| Truncation | An upstream stream ending without its final event | 03 |
| tsnet | Tailscale's Go package that runs a tailnet node inside a program, in user space (ADR-0044) | 12 |
| TTFT | Time to first token | 10 |
| Unified mode | Clients speak the OpenAI format; the gateway translates to any provider | 04 |
| Upstream | The provider side of the gateway | 01 |
| Usage tap | Code that reads token counts out of a response while copying it to the client, without changing it | 05 |
| Virtual key | A gateway-issued key that maps to permissions and limits | 06 |
| Worker token | A revocable `tgww_...` credential that lets one `tiny-ai-worker` register and receive jobs; separate from admin tokens and virtual keys | 16 |
| WAL | Write-ahead log: SQLite's mode where readers are not blocked by the writer | 09 |
| Watchdog timeout | A timer that cancels a request when one phase (headers, an idle gap, the whole call) takes too long | 01 |
| WhoIs | Asking the tailnet which machine and user an address belongs to | 06 |
| Wrapper | A value that holds another of the same interface and adds behaviour to its methods (also called a decorator) | 10 |
| x-should-retry | A response header OpenAI's and Anthropic's SDKs obey: `false` stops their automatic retries; the gateway sends it on refusals that cannot succeed until something changes | 07 |
