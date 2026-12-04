# Implementation plan

Build order for v1. Companion to [DESIGN.md](../../DESIGN.md); the specs in this directory are the acceptance contract, and this page says what lands where and how to prove it.

## Milestones

M0 lands first. **M1 and M2 run in parallel once M0 has landed**; they share nothing but the M0 packages. M3 needs both.

### M0: contract package (continuity-go)

Touches: new public packages `throughline/` and, if [ADR-006](../adr/ADR-006-export-model2vec-embedder.md) is accepted, `embed/`; `internal/engine` re-pointed at `embed/`.

- Wire types for every endpoint in [contract.md](contract.md), the manifest hash, encoders, and decoders.
- Golden fixtures for each request and response, and tests that run the live encoders against them (not only fixture-against-schema).
- The hash is stable: a golden test pins `hash(category, l0, l1, l2, source_session)` for known inputs.
- `embed/` move: continuity's existing suite, including the model2vec parity fixture, passes unchanged.

### M1: `throughline serve` (this repo)

Touches: `cmd/throughline`, plus internal packages for the store (mirrors, transcripts, tokens), the HTTP API, and the admin commands.

- Every endpoint in [contract.md](contract.md) behaves as specified, checked through the M0 encoders.
- Authorization: a host cannot write another host's mirror; a second uploader cannot overwrite a transcript; write paths ignore any `host_id` other than the token's.
- Reconcile: manifest drops missing URIs and requests changed ones; mirror equals the manifest afterward.
- Admin commands from [lifecycle.md](lifecycle.md): `status`, `revoke`, `forget`, `token`, `rotate-enrollment`.
- Secure defaults, one test each:
  - data directory 0700 and token files 0600 on create; `serve` refuses to start when either is group- or world-accessible;
  - `serve` with no `--listen` exits non-zero;
  - captured logs from a full register-reconcile-search run contain no token and no `Authorization` value;
  - token comparison goes through `crypto/subtle` (asserted by code review and a unit test on the compare helper);
  - host tokens are stored only as hashes (the data directory never contains a host token in plain text);
  - bodies over 8 MiB, 16 MiB, and 256 MiB get 413 on the matching endpoints;
  - header, body, and idle timeouts are set on the server;
  - non-UUID `session_id` is rejected before any filesystem access;
  - `/healthz` returns `ok` without a token and nothing else.
- `devbox run check` is green.

### M2: continuity client (continuity-go)

Touches: `internal/cli` (register, unregister), `internal/config` (`[throughline]` section), a new internal package for the throughline client and reconcile loop, `internal/server` (`handleSearch` merge, `show`), `internal/mcp` (search description and output, `show` arguments), `internal/hooks` (SessionStart block), `ui/src/components` (`MemoryCard`, `SearchPanel`, `HealthPanel`).

- With no `[throughline]` section, behavior and every existing test are unchanged; no network call is attempted.
- Register follows [lifecycle.md](lifecycle.md): config written 0600 only after the server confirms; enrollment token not stored; rerun keeps `host_id`.
- Reconcile runs on register, after session end, and every 15 minutes, from `serve` only (never inside a hook).
- `/api/search` merges remote hits after local ones with a 500 ms timeout; unreachable and 401 are reported; `local_only` skips the call.
- `show` resolves `mem://@` URIs; `transcript: true` resolves locally first, then downloads to the 0700 cache; non-UUID `source_session` is refused.
- SessionStart output matches [agent-orientation.md](agent-orientation.md) byte for byte when registered, and is unchanged when not.
- continuity warns when `config.toml` holds a token and is readable by group or others.
- RFC.md §17 amended in the same change.

### M3: multi-host end-to-end harness (this repo)

Touches: a new `e2e/` package. It builds continuity from the version pinned in `go.mod` with `go build -tags noembed github.com/lazypower/continuity/cmd/continuity` (the same tag continuity's own `internal/testharness` uses to skip the UI build), and runs two continuity instances with separate data directories and `host_id`s against one local throughline.

Scenario, each step asserted:

1. Register A and B; both mirrors populated.
2. Search from B returns A's hits under the remote header, never B's own.
3. Retract on A; after reconcile it is gone from B's results.
4. Hard delete on A; gone from B's results.
5. `show(uri, transcript: true)` from B returns a file matching A's transcript.
6. Wipe A's data and register again: new `host_id`, old mirror listed as stale with `@<hostname>~<id>`.
7. Revoke A: A's calls get 401, A reports it, B still sees A's mirror.
8. Delete throughline's data directory: hosts re-register with the new enrollment token and mirrors refill.
9. Stop throughline: B's search returns local results and reports "throughline unreachable."

## continuity-go risk notes

- It is an active repo. Every change sits behind the `[throughline]` config section; absent means off.
- Existing tests stay green, including the e2e tests built on `internal/testharness`, the migration fixtures, and the retrieval goldens.
- Its CLAUDE.md requires devbox for tooling and constrains hooks: exit code 0 is success, 1 is a non-blocking error, 2 feeds stderr to Claude. Reconcile and uploads never run inside a hook.
- Go version: continuity's `go.mod` is the single authority (`go 1.27.4`); devbox pins the same toolchain and every CI workflow reads it through `go-version-file: go.mod`. This repo matches: `go.mod` and devbox both pin 1.27.4. CI also gates on `gofmt -l .`.
- M0 creates continuity's first public packages. Keep them minimal; everything else stays in `internal/`.

## Out of scope for v1

Everything in [roadmap.md](../roadmap.md), including the items tagged `v1 candidate`, until one is moved into a spec.
