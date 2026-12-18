# Contract spec

Wire contract, secure defaults, and the changes continuity needs. Companion to [DESIGN.md](../../DESIGN.md); host-qualified URIs are defined in [agent-orientation.md](agent-orientation.md) and registration in [lifecycle.md](lifecycle.md).

## Wire contract

The wire contract has one authority: a public package in continuity, `github.com/lazypower/continuity/throughline`, which this repo imports, so the two sides cannot drift. Every request except `GET /healthz` carries `Authorization: Bearer <token>`: the enrollment token for register, the host API token for everything else. Write paths carry no `host_id`; the token decides whose mirror changes. It owns:

- **Register:** `POST /v1/register` with `{host_id, hostname}`, returning `{api_token}`. `host_id` is a lowercase UUID; `hostname` is letters, digits, dots, and hyphens.
- **Reconcile:** `POST /v1/manifest` with `{uri: hash}`, returning `{need, dropped}`; then `PUT /v1/memories` with `{memories}`, each `{uri, category, l0, l1, l2, source_session, updated_at}`. The hash is SHA-256 over category, L0, L1, L2, and `source_session`, each prefixed with its 64-bit big-endian length, in lowercase hex.
- **Show:** `GET /v1/memory?uri=<host-qualified uri>` returning the full body.
- **Transcripts:** `POST /v1/transcripts/manifest` returning `{need}`; `PUT` and `GET /v1/transcripts/{session_id}`. `GET` returns 404 once the owning host is forgotten, and `PUT` from a host that is no longer registered gets 401.
- **Hosts:** `GET /v1/hosts` returning `{hosts}`, each `{hostname, last_seen}`, for every registered host except the caller, for `HealthPanel`.
- **Search:** `POST /v1/search` with `{query, limit}`, returning `{hosts, hits}`: `hosts` is `[{hostname, last_seen}]` for the hosts searched, and each hit is `{host_id, hostname, last_seen, uri, category, l0, score, source_session}`, where `uri` is host-qualified. The caller's own mirror is excluded.
- **Errors:** every non-2xx response except 413 carries `{error}`.
- The hash function, encoders, decoders, and golden fixtures. Decoders validate every message and ignore unknown fields. The goldens ship in `throughline/golden`; continuity pins its encoders against them and throughline replays them through its handlers, so a drifting side fails CI.

## Authorization

- A host writes only its own mirror (`/v1/manifest`, `/v1/memories`).
- A host writes a transcript only if the `session_id` is new or the host uploaded it first.
- Any registered host reads everything: search, show, hosts, and every transcript.

## Secure defaults

Throughline enforces these with no operator action; [hardening.md](../hardening.md) explains them.

- Data directory created 0700, token files 0600; `serve` refuses to start if either is group- or world-accessible.
- `serve` requires `--listen <addr:port>`; there is no default address.
- Tokens are 32 random bytes, compared in constant time, and never logged; host tokens are stored only as SHA-256 hashes, and logs redact `Authorization`.
- Body limits: manifest 8 MiB, memory batch 16 MiB, transcript 256 MiB. A declared length over the limit gets 413 at once; otherwise reads stop at the limit and the request fails.
- Timeouts: headers 10 s, body 10 min, idle connections 2 min.
- `session_id` must be a canonical lowercase UUID before it reaches the filesystem.
- The enrollment token is printed only to a terminal, never to logs.
- `GET /healthz` is the only unauthenticated endpoint and returns `ok` with no version or host detail.

## Changes continuity needs

1. Amend RFC.md §17: sync stays a non-goal; read-only cross-host search through optional throughline is in scope.
2. Store `host_id` in `mem_meta`.
3. `register` and `unregister` verbs; a `[throughline]` config section (mode 0600) holding the URL and host API token. continuity warns at startup if `config.toml` holds a token and is readable by group or others. No section, feature off. A 401 is treated like an unreachable server, and `serve` logs that the host should register again.
4. Reconcile in `serve`: timer plus after session end. One function resolves `~/.claude/projects/<project>/<session_id>.jsonl`; reconcile uses it to list transcripts and `show` uses it to find one.
5. Merge remote hits in `handleSearch`, not the engine; `search` gains `local_only`. `show` resolves `mem://@` URIs through throughline and gains `transcript: true`: local file first, else throughline's copy downloaded to `~/.cache/continuity/transcripts/` (directory 0700, files 0600), after checking `source_session` is a UUID. `unregister` removes that cache directory after it removes the config section.
6. Move the model2vec embedder out of `internal/engine` so throughline can import it ([ADR-006](../adr/ADR-006-export-model2vec-embedder.md)).
7. The contract package above.
8. SessionStart injects the static orientation block when registered, with no network call; the MCP `search` description and output change as specified in [agent-orientation.md](agent-orientation.md).
9. UI: host badge and read-only remote cards in `MemoryCard`; scope toggle in `SearchPanel` (this host or all hosts, default all); a throughline block in `HealthPanel` with registration status, last reconcile and what it pushed, and each other host's last-seen time. `TreeBrowser` stays local.

No new tables and no changes to write paths.
