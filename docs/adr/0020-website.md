# 0020. A static project website in `website/`, with simulated demos

- Status: Accepted
- Date: 2026-12-07
- Learn: none. The site explains the gateway to visitors; it adds no concept
  to the gateway itself. Its demos point back at chapters
  [04](../../learn/04-translation.md), [07](../../learn/07-reliability.md)
  and [08](../../learn/08-rate-limiting.md).

## Context

The owner asked for an interactive website, built with Astro, that makes the
gateway's advantages clear. Astro is a tool that turns components into plain
HTML, CSS and a little JavaScript at build time, so the result can be served
from any static host. Three things had to be decided: where the site lives,
how its demos work, and what it is allowed to depend on.

## Decision

- **Where.** In this repository, under `website/`, as its own npm package.
  The Go module does not import it and the gateway binary does not serve it.
- **Dependencies.** ADR-0013's rule (standard library first) is about the
  gateway. The site has its own short list: `astro` and two self-hosted font
  packages. No UI framework: each demo is one `.astro` file with a plain
  TypeScript `<script>`.
- **Demos are simulations.** The playground, the failover demo and the limits
  demo run entirely in the browser. They follow the real rules and say that
  they are simulated:
  - forward when client and provider formats match, translate otherwise
    (ADR-0019);
  - two attempts, then the fallback; five failures in a row open the breaker;
    a 429 cools a deployment down without opening it (ADR-0009);
  - GCRA with a one-minute burst, and the budget checked before the rate
    limit (ADR-0010).
- **Facts on the page** (prices, flags, header names, status codes) are
  copied from `README.md`, `gateway.example.yaml` and the code. When those
  change, the site must change with them.

## Alternatives considered

- **A separate repository.** Keeps npm files out of a Go repository, but the
  site repeats facts from the code, and two repositories drift apart faster
  than two directories.
- **Demos that call a real, hosted gateway.** More convincing, but it needs a
  public instance with real provider keys and a budget, which is exactly the
  thing the project tells people to run for themselves. It would also send
  visitors' input to a server.
- **Serving the site from the gateway binary.** One less thing to host, but
  it adds marketing pages to a program whose point is being small.
- **A UI framework for the demos (React, Svelte).** Not needed for three
  small widgets, and it would be more to read.

## Consequences

- `make site` builds the site into `website/dist/`; `make site-dev` runs it
  locally. Building needs Node, which the gateway does not.
- The site can go stale. The simulation rules are written at the top of each
  demo component with the section of the design they follow.
- The site is not deployed anywhere yet. `SITE_URL` and `SITE_BASE` set the
  address at build time for a host that serves it under a sub-path.

## Revisit when

The site grows past one page (docs pages would want Astro's content
collections), or a public demo instance of the gateway exists.
