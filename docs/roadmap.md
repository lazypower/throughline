# Throughline roadmap

Ideas worth keeping, not commitments. [DESIGN.md](../DESIGN.md) is authoritative; nothing here is built until it moves there.

Tags: `v1 candidate`, `later`, `needs design`.

## Fleet enrollment

Goal: the user names the hosts they run Claude on, and an agent enrolls them all safely.

- **Token from stdin** (`v1 candidate`). `register --token-stdin` reads the enrollment token from a pipe, e.g. `ssh <server> throughline token | ssh <host> continuity register throughline <url> --token-stdin`. The token never appears in the agent's context, transcripts, shell history, or `ps`.
- **Dry-run check** (`v1 candidate`). `register --check` confirms the continuity version meets the contract and the server's unauthenticated health endpoint is reachable, and changes nothing. It catches a host that would fail before anything is written.
- **Structured status** (`v1 candidate`). `--json` on register plus a client `continuity throughline status --json`, cross-checked against server `throughline status`. The agent verifies results from fields instead of parsing prose.
- **Enrollment skill** (`v1 candidate`). A `throughline-enroll` skill holds the runbook: show the plan and wait for go, check every host, enroll the ones that pass one at a time, verify both sides, report a table. Register is idempotent, so a rerun skips finished hosts and an asleep host is "run again later."

## Operations

- **`throughline status`** (`v1 candidate`). Per host: last-seen, mirror size, transcript storage used, token state. One command answers "is everything checking in?"
- **Host version reporting** (`v1 candidate`). Reconcile sends the continuity version and embedder, and status shows skew across hosts. Version skew is the main long-term maintenance cost; reuse continuity's skew-detection pattern (`internal/hooks/skew_detect.go`), and have the server accept the previous contract version.
- **Export** (`later`). `throughline export` writes one tarball of all mirrors and transcripts. It gives the user their data in one piece without reading the data directory.
- **Transcript pruning by age** (`later`). Drop transcripts older than a set age. Only worth building if storage growth hurts.
- **Stale-host cleanup** (`later`). `throughline forget --stale <age>` removes mirrors not seen in N days. Saves forgetting retired and reimaged machines one at a time.
- **Embedding model change** (`later`). Re-embed from mirror text at startup when the model changes, copying continuity's vector-identity lock. Lets the model improve without hosts doing anything.

- **TUI for the admin commands** (`needs design`, UX polish). An interactive view over `status`, `revoke`, `forget`, and `rotate-enrollment` on the server's terminal. It conflicts with ADR-005's "no throughline UI" as written; building it needs a superseding ADR, or an accepted reading that a terminal front end to the local admin commands is not the fleet view ADR-005 rejects.

Decided, not a feature: **no throughline UI**. continuity's UI is the human surface; a fleet view, if wanted, goes there through the API.

## Agent context

- **Transcript grep across hosts** (`v1 candidate`). Brute-force server-side search over plaintext transcripts, no index. It finds what was never written down as a memory, which makes it the highest-value, cheapest item here.
- **Changes feed** (`v1 candidate`). `changes --since 24h` per host, e.g. "6 new memories, 2 sessions last night." The agent pulls it when useful; nothing is injected.
- **Session backlinks** (`later`). From a session, list the memories it produced, the reverse of `show(uri, transcript: true)`. `source_session` already holds the data.
- **Disagreement flags in search** (`needs design`). Mark local and remote hits on the same topic that conflict, for visibility only, with no resolution. Helps the agent notice drift; false positives are the risk.

## For the human

- **Promoted corrections, human-approved** (`needs design`, v2 or v3). The user marks a feedback memory "applies everywhere" in continuity's UI, throughline serves that set, and SessionStart injects it. Human approval answers the authorization and retraction objections in [ADR-004](adr/ADR-004-no-remote-injection-at-sessionstart.md): un-promoting removes it everywhere.
- **Weekly digest** (`later`). A page of what all hosts learned this week. Cheap once the changes feed exists.
- **Transcript viewer** (`later`). Open the conversation behind a memory in continuity's UI. Easier for a human than grepping JSONL.
