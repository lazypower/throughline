# Throughline design

## What this is

Throughline gives each continuity host read-only search over the memories of the user's other hosts. It is an optional add-on: a host that never registers behaves exactly as today. A registered host keeps its local SQLite as the only authority and regularly sends throughline a manifest of what it holds. Throughline asks for what changed and mirrors that host's current state, messy as it is. Replication is one-way: hosts push, nothing ever pulls into a host, and hosts never converge. When the agent searches, continuity appends hits from other hosts after its local results. Throughline also keeps copies of session transcripts so the agent can read the conversation behind a remote memory.

## Diagram

```mermaid
flowchart LR
    subgraph A["Host A: continuity"]
        A_db[("SQLite: live leaves")]
        A_tx[("session transcripts")]
    end
    subgraph B["Host B: continuity"]
        B_search["search, show"]
    end
    subgraph T["throughline serve"]
        rec["reconcile"]
        mirA[("mirror: host A")]
        mirB[("mirror: host B")]
        q["search all mirrors except asker"]
        blobs[("transcripts by session_id")]
    end
    A_db -- "1: manifest of uri and hash" --> rec
    rec -. "2: URIs it needs" .-> A_db
    A_db -- "3: bodies of needed URIs" --> rec
    rec --> mirA
    A_tx -- "missing transcripts, upload only" --> blobs
    B_search -- "query, excluding B" --> q
    mirA --> q
    mirB --> q
    q -. "hits: host, last seen, uri, L0, session_id" .-> B_search
    B_search -- "show: full memory by uri" --> mirA
    B_search -- "fetch by session_id" --> blobs
```

Dashed arrows are replies. No arrow writes into a host's database.

## How it works

### Reconcile

A host's manifest maps each live leaf URI to a hash of its category, content tiers (L0, L1, L2), and `source_session`. Retracted and deleted memories are absent from it. Throughline drops URIs the manifest lacks and replies with the URIs it needs; the host sends those bodies. Afterward the mirror equals the host's live state.

That one exchange covers creates, updates, retractions, hard deletes, a host offline for a year, and a server that lost its disk. The host keeps no sync state. `continuity serve` reconciles on register, after each session ends, and every 15 minutes; at about 850 memories a manifest is under 100 KB. Why not a mutation log: [ADR-001](docs/adr/ADR-001-manifest-reconciliation.md).

### Transcripts

Same shape. continuity's `session_id` is Claude Code's, and Claude Code writes each transcript to `~/.claude/projects/<project>/<session_id>.jsonl`; one function resolves that path for both reconcile and `show`. The host sends `{session_id: size}`, throughline names the ones it lacks (or this host's own whose size changed), and the host uploads them. The first uploader owns each `session_id`, and the transcript index decides what is served: a file with no row is never sent.

No migration: `mem_nodes.source_session` already holds the session id and is set on every new memory. Older memories carry no pointer or point at a pruned transcript; under best effort that is accepted, with no backfill.

Upload only: pruning on the host leaves throughline's copy, and a transcript pruned before upload is gone. `forget <host>` deletes every transcript that host uploaded, and `serve` sweeps orphan files and rows when it starts ([ADR-008](docs/adr/ADR-008-forget-removes-everything.md)). Transcripts are never indexed or searched. Retraction removes a memory from its mirror, but the transcript behind it keeps the text.

### Search

Every continuity search surface (UI, MCP, CLI) goes through `/api/search`, so the merge lives in one handler: query throughline with a 500 ms timeout, append remote hits after local ones. Throughline skips the caller's own mirror and embeds every mirror with one model (model2vec, in-process). Remote hits are never stored locally and skip smart mode's LLM rerank. A timeout or 401 is reported in the output, so an empty remote section never means "couldn't ask."

Remote hits carry host-qualified URIs (`mem://@<hostname>/...`), which `show` accepts. `show(uri, transcript: true)` returns a local file path for any memory, local or remote, fetching throughline's copy when the host no longer has the file. In the UI, remote cards carry a host badge and are read-only.

SessionStart makes no network call and injects no remote memories. When registered, it adds one block of static orientation text telling the agent when to search other hosts and how to weigh what comes back ([ADR-004](docs/adr/ADR-004-no-remote-injection-at-sessionstart.md)). The block, output formats, and URI rules are in [spec/agent-orientation.md](docs/spec/agent-orientation.md).

## Registration

`throughline serve --listen <addr:port>` runs on an always-on machine on the user's local network: one binary, all state in one data directory. On first run it creates an enrollment token and prints the command to run on each host:

```
continuity register throughline <url> <enrollment-token>
```

Register creates the host's `host_id` if absent, trades the enrollment token for a per-host API token, saves the URL and API token only after the server confirms, and reconciles at once. Rerunning it is the recovery for anything that went wrong. `throughline revoke <host>` cuts off one host's token, `forget` deletes everything that host pushed (mirror, token, transcripts), and `rotate-enrollment` retires the enrollment token. `continuity unregister throughline` also removes the host's transcript cache. A wiped host returns under a new `host_id`; a server that lost its disk issues a new enrollment token and every host registers again. Register machines, not sessions: ephemeral hosts would each leave a dead mirror. A host off the LAN runs local-only. Full table and commands: [spec/lifecycle.md](docs/spec/lifecycle.md).

## Security

Every request but a bare health check carries a token. A host writes only its own mirror and the transcripts it uploaded first; every registered host reads everything, which is the point of the service ([ADR-002](docs/adr/ADR-002-access-control.md)).

Protects against: devices without a token; a revoked host; one host overwriting another's mirror or transcripts; a leaked host token, revocable without re-enrolling the others.

Does not protect against:

- a registered host reading everything, by design;
- anyone holding the enrollment token, who can register under any `host_id`, including an existing one, and take over its mirror;
- a registered host writing misleading memories or transcripts that other hosts' agents read; they arrive labeled as another host's view and as data;
- a registered host claiming another session's transcript id before its owner uploads it;
- root on the server, or anyone with its disk if that disk is unencrypted;
- a LAN observer: throughline speaks plain HTTP, so anyone watching LAN traffic could capture a host token and use it as that host until it is revoked. Tokens exist to keep casual intruders out of a home network, and that exposure is accepted. TLS in front remains an option.

Secure defaults and operator steps: [docs/hardening.md](docs/hardening.md).

## Non-goals

- **Sync or convergence.** No host receives another host's memories into its own database ([ADR-003](docs/adr/ADR-003-mirror-without-authority.md)).
- **Authority.** Throughline mirrors. A retraction on host A says nothing about host B; disagreement across hosts is expected.
- **Memory history.** Throughline holds each host's current memories, nothing older.
- **Multi-user or user isolation.** One throughline serves one person's hosts. It does not distinguish OS users on a registered machine: everything that host's continuity holds, including every transcript under that user's Claude Code directory, is mirrored and readable by every registered host ([ADR-005](docs/adr/ADR-005-scope-and-deployment.md)).
- **Scope modeling.** Origin host plus content is enough for the agent.
- **Remote memories at SessionStart** ([ADR-004](docs/adr/ADR-004-no-remote-injection-at-sessionstart.md)).

## Posture

Throughline complements continuity. Where it runs and which machines register are the user's call. This design states what throughline stores and who can read it; whether that fits a given security posture is for the user to decide.

## Open questions

1. A continuity database copied to a second machine carries the same `host_id`, and the two hosts overwrite one mirror. Rare enough to document rather than solve.

## Further reading

- [ADR-001: Manifest reconciliation over a mutation log](docs/adr/ADR-001-manifest-reconciliation.md): why hosts send current state instead of a log.
- [ADR-002: Enrollment token plus per-host API tokens](docs/adr/ADR-002-access-control.md): authentication, authorization, and plaintext transcripts.
- [ADR-003: Throughline mirrors and holds no authority](docs/adr/ADR-003-mirror-without-authority.md): one-way replication, per-host retraction.
- [ADR-004: No remote memory injection at SessionStart](docs/adr/ADR-004-no-remote-injection-at-sessionstart.md): search instead of injection, and the promoted-corrections option.
- [ADR-005: Scope and deployment](docs/adr/ADR-005-scope-and-deployment.md): one user, machines not sessions, home network, no throughline UI (amended by ADR-007).
- [ADR-006: Export continuity's model2vec embedder](docs/adr/ADR-006-export-model2vec-embedder.md): one embedder, imported rather than copied.
- [ADR-007: Admin console](docs/adr/ADR-007-admin-console.md): a terminal front end to the admin commands on the server's machine; amends ADR-005's "no throughline UI."
- [ADR-008: Forget removes everything a host pushed](docs/adr/ADR-008-forget-removes-everything.md): forget deletes the host's transcripts, the index decides what is served, `serve` sweeps.
- [spec/implementation-plan.md](docs/spec/implementation-plan.md): milestones, acceptance checks, and continuity-go risks.
- [spec/contract.md](docs/spec/contract.md): endpoints, secure defaults, and the changes continuity needs.
- [spec/lifecycle.md](docs/spec/lifecycle.md): credentials, register steps, lifecycle table, admin commands.
- [spec/agent-orientation.md](docs/spec/agent-orientation.md): the SessionStart block, search output, `show`, and host-qualified URIs.
- [data-flow.md](docs/data-flow.md): what each host sends, what the server stores, who can read it, and what removal deletes.
- [hardening.md](docs/hardening.md): secure defaults, five-minute operator steps, accepted risks.
- [roadmap.md](docs/roadmap.md): ideas, not commitments.
