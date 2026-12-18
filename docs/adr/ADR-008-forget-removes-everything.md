# ADR-008: Forget removes everything a host pushed

- **Status:** Accepted
- **Date:** 2026-12-17
- **Deciders:** Chuck (product), Claude (analysis)
- **Amends:** [ADR-003](ADR-003-mirror-without-authority.md), the transcript exception
- **Closes:** DESIGN.md open question 2

> The host is the authority for what exists, and throughline mirrors it. `forget` means "forget everything this host pushed"; `revoke` handles the credential.

## Context

`forget` deleted a host's mirror and token but left the transcripts it uploaded, still owned by a `host_id` that no longer existed and still readable by every registered host. Deleting a transcript file by hand left its index row behind, so the owner was never asked to upload it again. An upload racing a `forget` from the admin process could recreate a transcript for a host that was gone.

## Decision

1. `throughline forget <host>` deletes the host's mirror, its token, and every transcript it owns. Index rows commit before files are unlinked.
2. The transcript index decides what can be read. A transcript is served only while its row exists, a row whose file is gone is dropped, and an upload commits only for a host that still exists.
3. `serve` sweeps the transcript directory at start: files without rows, rows without files, and transcripts owned by forgotten hosts.
4. `revoke` stays credential-only, and there is no per-transcript delete or tombstone. The host is the authority for what exists, so a transcript is removed for good by removing it on its host first.
5. `continuity unregister throughline` removes the host's transcript cache.

## Alternatives considered

- **Keep transcripts after `forget`.** Leaves data no operator command can remove and that no owner can claim.
- **Tombstones or a per-transcript delete endpoint.** New state and a new write path for a case the host already decides: a transcript that still exists on its host is uploaded again, and one that does not is not missed.
- **Hide revoked hosts from search.** `revoke` is the credential; `forget` is the data. Mixing them makes revoking a stolen token also remove a mirror the user may want.
- **Owner checks on GET.** Reading across hosts is the feature ([ADR-002](ADR-002-access-control.md)).

## Consequences

- No wire change, no new table, no new endpoint. The sweep runs only from `serve`, so admin commands never race it.
- Deleting a transcript file by hand is supported; the owner re-uploads it on its next reconcile if it still has the file.
- The first `serve` after the upgrade removes transcripts owned by already-forgotten hosts and logs the counts.
- A file that cannot be unlinked after `forget` commits is reported to the operator; the host is already forgotten and the next `serve` start removes the file.
- Transcripts other hosts already fetched stay in their local caches.
