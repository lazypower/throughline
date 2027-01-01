# Data flow

What a registered host sends to throughline, what throughline keeps, who can read it, and how it goes away. Read this before you run a server or register a host. For the host-side view of the same flow, see continuity's [cross-host search guide](https://github.com/lazypower/continuity/blob/main/docs/guides/cross-host-search.md).

<p align="center">
  <img src="assets/data-flow.svg" alt="Host A pushes its live memories and its session transcripts to the throughline server. Host B sends search query text and receives hits, full memories, and transcripts, which it caches as files. The server never writes into either host's database. Config, observations, local vectors, tags, retracted memories, and project paths stay on each host." width="800" />
</p>

## In short

- Every registered host can read every other registered host's memories and transcripts. There is no per-host or per-user restriction on reads.
- Hosts push. Throughline never writes into a host's database.
- Nothing is encrypted by throughline: not on disk and not on the wire. It speaks plain HTTP.
- `throughline forget <host>` deletes everything that host pushed: its mirror, its token, and every transcript it uploaded.

## What a host sends

A host talks to throughline only while `continuity serve` runs. It reconciles when `serve` starts, every 15 minutes, when a session ends, and right after `continuity register`. Remembering or retracting a memory does not start a reconcile; the change goes out on the next one.

**Memories.** The host sends a manifest mapping each live memory's URI to a hash of its content. Throughline drops the URIs the manifest lacks and asks for the ones it lacks or holds with a different hash. The host then sends only those. Each memory carries its URI, category, all three content tiers (L0, L1, L2), the session that wrote it, and its update time. Tags, relevance, access counts, and other local metadata are not sent.

"Live" means every memory in every category that is not retracted, superseded, or deleted. That includes the relational profile continuity builds about how you work.

**Transcripts.** The host sends `{session_id: size}` for every Claude Code transcript under `~/.claude/projects/` (or `$CLAUDE_CONFIG_DIR/projects`), then uploads the ones throughline asks for. That is every session in every project, including sessions from before registration and sessions no memory points at. Project directory names and paths are not sent. A transcript over 256 MiB is skipped. When a host's own transcript grows, it uploads the whole file again.

Transcripts hold whatever the session saw, secrets included.

**Searches.** A search that covers other hosts sends its query text and a result limit. `show` on a remote memory sends its `mem://@<host>/...` URI. The category filter runs on the host, so the category is not sent. Throughline embeds the query, ranks, and replies; it neither stores nor logs the query.

**Registration.** `continuity register` sends the enrollment token, the host's `host_id`, and its hostname.

## What comes back

- **Search hits** from every mirror except the caller's: host, host-qualified URI, category, L0 summary, source session, score, and the list of hosts searched with their last-seen times.
- **Full memories** for `show`: all three tiers, update time, source session, and host.
- **Transcripts** by session id, for `show --transcript`. The host saves them under `~/.cache/continuity/transcripts/` (directory 0700, files 0600). continuity never prunes that cache; `continuity unregister throughline` removes it.

None of this enters the host's database. Remote hits are shown, not stored.

The server makes outbound calls of its own only on first start, when it downloads the embedding model's files from continuity's GitHub release into `models/`. No host data leaves the server that way.

## What the server stores

Everything lives in one data directory (default `~/.throughline`). `serve` creates it 0700, writes the database, token, and transcript files 0600, and refuses to start if the directory or the enrollment token file is readable by group or others.

| Path | Holds |
|---|---|
| `throughline.db` | SQLite: registered hosts, one mirror per host, and the transcript index |
| `transcripts/` | One `<session_id>.jsonl` file per uploaded transcript, as uploaded |
| `models/` | The embedding model |
| `enrollment.token` | The current enrollment token, in plaintext |

In `throughline.db`:

- **Hosts:** `host_id`, hostname, the SHA-256 hash of the host's API token, and registration and last-seen times. The API token itself is never stored.
- **Mirrors:** per host, each live memory's URI, category, L0, L1, L2, source session, update time, content hash, and a vector of its L0. No history: an update replaces the row.
- **Transcript index:** session id, owning `host_id`, size, and upload time. The first host to upload a session id owns it.

Request logs record method, path, status, duration, and `host_id`. They never record headers, tokens, query text, or request bodies.

## Who can read what

| Who | Can |
|---|---|
| Any registered host | Search and `show` every other host's mirror, list the other hosts, and download any transcript by session id, whoever uploaded it |
| A registered host, writing | Replace its own mirror, and upload transcripts whose session id is new or that it uploaded first |
| Holder of the enrollment token | Register as any `host_id`, including an existing one, which replaces that host's token and takes over its mirror. From then on it reads everything a registered host can |
| A revoked or forgotten host | Nothing. Its token gets 401 until it registers again with the enrollment token |
| Anyone with access to the data directory | Everything, including the enrollment token, through the files or the admin commands |

Revoking a host stops it from reading or writing. It does not hide that host's mirror: the mirror stays in every other host's search results until `forget`.

## At rest and in transit

Throughline encrypts nothing.

- **On the wire.** `serve` speaks plain HTTP and has no TLS option. continuity accepts an `http://` or `https://` URL and trusts the system certificate store. Over `http://`, every token, memory, transcript, and query crosses the network in cleartext.
- **On disk.** The database and transcripts are plaintext files.

The operator provides the rest: a listen address and firewall that keep the port on the LAN, full-disk encryption on the server, a TLS reverse proxy if LAN observers are a concern, and backups kept private, since a backup holds the enrollment token and every transcript. [hardening.md](hardening.md) covers each step and the accepted risks.

## Lifetime and removal

| Event | Mirror | Transcripts on the server |
|---|---|---|
| A memory is edited on its host | Replaced on the next reconcile | Unchanged |
| A memory is retracted, superseded, or deleted on its host | Dropped on the next reconcile | Unchanged; the transcript behind it still holds the text |
| Claude Code deletes a transcript on its host | Unchanged | Kept. Throughline mirrors what a host pushed, not what it still holds. A transcript deleted before it was uploaded is gone |
| `continuity unregister throughline` | Kept and still searchable. Unregister makes no call to the server; it removes the host's local config and its transcript cache | Kept |
| `throughline revoke <host>` | Kept and still searchable | Kept |
| `throughline forget <host>` | Deleted, with the host's token hash | Deleted: every transcript the host uploaded first. A download returns 404 |
| Host database wiped | The old mirror stays under the old `host_id` until `forget`; the host registers under a new one | Kept until `forget` on the old `host_id` |

"Next reconcile" is at most 15 minutes away while the host's `serve` runs, and whenever `serve` next starts otherwise.

A transcript file deleted by hand under `transcripts/` is supported. The next download drops its index row and returns 404, and the owning host uploads it again on its next reconcile if it still has the file. `serve` also checks the directory when it starts: it removes files with no index row, drops rows with no file, and deletes transcripts owned by hosts that are no longer registered, and it logs the counts. To remove a transcript for good, remove it on its host first. Copies other hosts already fetched stay in their `~/.cache/continuity/transcripts/`; nothing on the server reaches them.

## What never leaves a host

continuity sends only the messages above. These stay local:

- `~/.continuity/config.toml`. Its API token goes out only as the `Authorization` header.
- Observations, the raw tool-use records `continuity prune` reclaims.
- Local vectors. Throughline embeds memories itself.
- Tags, relevance, access counts, and other memory metadata outside the fields listed above.
- Retracted memories, including the summary continuity keeps locally after a retraction.
- Session state, the extraction queue, metrics, and the SQLite file as a whole.
- Transcript file paths. The transcripts themselves do record working directories and any paths a session touched, and those go to the server with them.
- Transcripts over 256 MiB, and memories with a malformed URI or empty category. A transcript that grows past 256 MiB after an earlier upload leaves that earlier copy on the server.

A host that never registers makes no network call to throughline at all.
