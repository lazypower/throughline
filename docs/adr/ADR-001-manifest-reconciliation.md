# ADR-001: Manifest reconciliation over a mutation log

- **Status:** Accepted
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> A host proves what it holds now; throughline asks for the difference. No log, no cursor, no sequence numbers on the host.

## Context

Each continuity host is authoritative for its own memories and must get its current live state into throughline. continuity changes memories through several paths:

- creates and in-place updates (merges rewrite `l0`/`l1`/`l2` and `source_session`);
- retraction, which keeps the row, erases `l1` and `l2`, sets tombstone columns, and bumps `updated_at` (`internal/store/retract.go`);
- hard deletes through `DeleteNode`, called by the GC sweep, dedup, and one store path (`internal/store/nodes.go`).

Hosts go offline for long stretches, the server can lose its disk, and a host can re-register.

## Decision

Each reconcile, the host sends a manifest mapping every live leaf URI to a hash of its category, `l0`, `l1`, `l2`, and `source_session`. Retracted and deleted memories are absent. Throughline drops URIs the manifest lacks, replies with the URIs it needs, and the host sends those bodies. Afterward the mirror equals the host's live state.

Transcripts use the same shape with `{session_id: size}`, upload only.

Reconcile runs on register, after each session ends, and every 15 minutes. At about 850 memories a manifest is under 100 KB.

## Alternatives considered

- **Outbound mutation log with an acked cursor.** Each write appends an event; the host pushes past the last ack. Rejected: every write path above needs a hook, including hard deletes and in-place retraction, and any path that misses one silently diverges. Server disk loss, a lower ack than the host's cursor, and re-registration each need their own handling. It also needs a new table and changes to continuity's write paths.

## Consequences

- One mechanism covers creates, updates, retractions, hard deletes, a host offline for a year, a wiped server, and re-registration.
- continuity needs no new table and no change to its write paths.
- Every reconcile sends the full manifest. At this corpus size that costs under 100 KB per run; a much larger corpus would want a root-hash check first.
- Throughline holds current state only. It has no history of what a host used to hold.
