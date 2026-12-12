# 0029. A Connect page with per-agent setup steps, built in the browser

- Status: Accepted, amended by [0030](0030-connect-placeholder-and-logos.md)
- Date: 2026-12-12
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "Connecting an app"

## Context

The gateway is useful only once an app points at it. The owner uses several
coding agents (Claude Code, Pi, OpenCode, Codex and others), and each one
wants the gateway's address, a key and a model in its own place: an
environment variable, a JSON file, a TOML file, a settings screen. Until now
the admin UI showed three generic snippets (curl, OpenAI variables,
Anthropic variables) once, right after a key was created. Turning those
into a working setup for a given agent meant reading that agent's docs.

The owner asked for setup to be quick: pick the agent, copy, paste.

Two facts shape the answer:

- The gateway stores only a hash of each key (ADR-0007), so it cannot fill
  a real key into a snippet later. Only the moment of creation has it.
- The page is served by the gateway (ADR-0026), so `location.origin` is
  already the address apps must use, also behind a reverse proxy.

## Decision

Add a **Connect** page and use the same picker in the "Key created" dialog.

- `web/src/lib/agents.ts` holds one plain object per agent: id, name, icon,
  and a function from `{base, key, model}` to numbered steps. A step has a
  title, a sentence, and optionally a snippet to copy and a docs link.
  Adding an agent is adding one object.
- `ConnectAgents` shows a search box, a grid of agents (folded after six),
  and the picked agent's steps.
- On the Connect page the owner pastes a key; it is held in React state
  only, never in `localStorage` or the URL, and is gone on reload. Without
  one, snippets show `<your-gateway-key>`. In the "Key created" dialog the
  new secret is filled in.
- Where an agent can speak both formats, the steps use the one the gateway
  translates least for that agent: Anthropic Messages for Claude Code, Chat
  Completions for the rest. Agents that only speak the OpenAI Responses API
  are left out or noted, because the gateway does not serve
  `/v1/responses`.

## Alternatives considered

- **Keep the three generic snippets.** No upkeep, but every agent still
  needs a trip to its docs, which is the problem the owner raised.
- **Generate the snippets in Go and serve them from the admin API.** One
  more endpoint and the same strings in a different file; the browser
  already knows the address and the model list.
- **Remember the pasted key in `localStorage`.** Saves pasting it again, but
  leaves a working secret in the browser profile, against the spirit of
  ADR-0007 and chapter 12. Pasting is cheap.
- **Write the agent's config file for the owner** (a CLI command such as
  `tiny-ai-gateway connect pi`). Faster still, but it edits files the
  gateway does not own, on a machine it may not run on. Revisit if pasting
  turns out to be the slow part.

## Consequences

- Agent config formats change. A wrong snippet fails quietly (the agent
  ignores a key it does not know), so each entry links to the agent's own
  docs, and `agents.ts` names the date the formats were checked.
- The list is opinionated: agents the owner does not use are not there.
  "Other" covers any app with a base-URL field.

## Revisit when

A snippet is found wrong twice in a month (then generate from the agents'
own schemas, or drop the agent), or the gateway gains `/v1/responses`
(then Codex and other Responses-only agents can be listed).
