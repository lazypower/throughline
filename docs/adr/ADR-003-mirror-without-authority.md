# ADR-003: Throughline mirrors and holds no authority

- **Status:** Accepted
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> Hosts push, nothing ever pulls into a host, and hosts never converge. Throughline holds what each host holds now, messy as it is.

## Context

continuity's RFC lists multi-device sync as a non-goal to keep each host simple and local-first. Reading memories across hosts is still useful, but syncing them would bring conflict resolution, merge rules, and cross-host retraction into every host.

## Decision

- Each host's local SQLite stays the only authority for that host's memories.
- Replication is one-way. Throughline keeps one mirror per host and never writes into a host's database.
- Remote hits are read at query time and never stored locally.
- Retraction is per host. A retraction on host A says nothing about host B; disagreement across hosts is expected and visible, labeled by host and last-seen time.
- Throughline holds each host's current memories only, with no event history. Transcripts are the exception: they are upload only, so pruning on a host leaves throughline's copy. `forget` deletes them ([ADR-008](ADR-008-forget-removes-everything.md)).
- There is no subject or scope field. Origin host plus content is enough for the agent to judge relevance.

## Alternatives considered

- **Sync with convergence.** Every host would need merge and conflict rules, and a retraction on one host would have to propagate. The complexity lands on hosts and agents, the opposite of the goal.
- **Throughline as the authority.** Throughline builds on continuity's primitives and never replaces continuity; a central store would make the server a dependency for every write.
- **A scope field on memories** naming which hosts or projects a memory applies to. Rejected as an edge-case treadmill: every new case needs a new scope rule.
- **Retaining an event log server-side.** Would keep content a host no longer has, including retracted text.

## Consequences

- If throughline is down, every host works exactly as before.
- An agent can see a stale or locally retracted memory from another host; the orientation text tells it how to weigh that ([spec/agent-orientation.md](../spec/agent-orientation.md)).
- A retracted memory leaves its mirror, but the transcript that produced it keeps the text, on the host and on throughline alike.
