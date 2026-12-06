# 0015. A learn/ chapter and ADRs are part of every milestone

- Status: Accepted
- Date: 2026-12-06

## Context

The owner's stated requirement: "I need to understand everything that you've
done from first principles." Much of the code will be written with AI help.
Working code that its owner cannot explain is a liability, and explanations
written long after the fact are thin.

## Decision

A milestone or change is not done until:

1. Each new concept it introduces is explained in a `learn/` chapter, in a
   fixed shape: the problem, the idea from first principles, a worked example,
   where it lives in the code, an experiment to run, and questions to check
   understanding.
2. Each decision with a real alternative has an ADR.
3. `learn/journal.md` has a dated entry for the session: what was done, why,
   what was learned, what is next.
4. `docs/DESIGN.md` matches the code.

`AGENTS.md` states this so that AI agents working in the repo follow it.

## Alternatives considered

- **Document at the end.** The reasoning is forgotten by then.
- **Code comments only.** Comments explain a line; they do not teach a concept
  or record a rejected alternative.
- **Rely on the original research document.** It explains gateways in general,
  not this codebase, and it will not track changes.

## Consequences

- Every milestone is slower by the time it takes to write its chapter.
- The repository doubles as a course on building a gateway.
- The owner can check understanding with each chapter's questions before
  moving on.

## Revisit when

The chapters stop being read. Then shorten them; do not drop them.
