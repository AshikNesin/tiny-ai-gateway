# 0001. Record architecture decisions as ADRs

- Status: Accepted
- Date: 2026-12-06

## Context

The owner wants to understand everything in this codebase from first
principles, and much of it will be written with AI help. Code shows what was
built. It does not show what was rejected or why. Six months later, "why is
there no Redis?" should have a written answer.

## Decision

Every decision that had a real alternative gets one numbered Markdown file in
`docs/adr/`, following `template.md`: context, decision, alternatives,
consequences, and a "revisit when" signal.

## Alternatives considered

- **One big design document only.** A design document describes the current
  state and is rewritten as things change, so the reasoning behind earlier
  choices is lost. We keep `DESIGN.md` for the current state and ADRs for the
  history.
- **Commit messages.** They are tied to code changes, hard to browse, and too
  short for alternatives.

## Consequences

- A small writing cost per decision.
- A reader can rebuild the reasoning without the original conversation.
- Changing a decision means writing a new ADR, which forces the reason to be
  stated.

## Revisit when

ADRs become a chore that is filled in without thought. Then raise the bar for
what counts as a decision instead of dropping the practice.
