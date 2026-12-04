# ADR-004: No remote memory injection at SessionStart

- **Status:** Accepted
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> Other hosts' memories reach the agent through search, labeled as data. SessionStart injects only static orientation text and makes no network call.

## Context

continuity injects profile, feedback, and other contract memories at SessionStart, where they act as standing instructions. With throughline, a correction taught on one host could in principle apply on every host.

## Decision

- SessionStart injects no memories from other hosts.
- When registered, it injects one orientation block of static text shipped in continuity's code ([spec/agent-orientation.md](../spec/agent-orientation.md)). It tells the agent when to search other hosts and how to weigh what comes back.
- SessionStart makes no network call. Point-in-time state (hosts searched, last-seen times) arrives with search results.

## Alternatives considered

- **Inject other hosts' profile and feedback.** Rejected:
  - **Retraction breaks.** A correction retracted on host A still lives in host B's mirror, and injection would turn it back into a standing instruction. Search labels results by host; injection presents them as guidance.
  - **It escalates authorization.** A host writes only its own mirror, but injected memories act as instructions on every host. One host's write would become a global instruction.
  - **Category is not scope.** Feedback written on one host is often about that host; injecting it everywhere reopens the rejected scope modeling ([ADR-003](ADR-003-mirror-without-authority.md)).
  - **Guidance would depend on reachability.** The same host would behave differently online and offline.
- **A hosts line filled from `GET /v1/hosts` at SessionStart.** Rejected: it made session start wait on the network for a line that search results already carry.

## Consequences

- No host's writes ever become another host's instructions.
- A correction taught on one host does not apply elsewhere until the agent finds it by search.
- **Future option: promoted corrections.** The user marks a feedback memory "applies everywhere" in continuity's UI, throughline serves that set, and SessionStart injects it. Human approval answers the authorization objection, and un-promoting removes it everywhere, which answers the retraction one. Tracked in [roadmap.md](../roadmap.md); it needs its own design.
