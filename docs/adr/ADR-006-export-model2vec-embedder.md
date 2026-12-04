# ADR-006: Export continuity's model2vec embedder as a public package

- **Status:** Proposed
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> Throughline embeds with the same pinned model2vec backend continuity ships, imported from a new public package in continuity rather than copied.

## Context

Throughline embeds every mirror and every query itself with one model, in-process. continuity already has that backend: `Model2VecEmbedder` in `internal/engine`, pinned to `potion-retrieval-32M` (512 dims). Measured in continuity-go:

- The backend is four files (`model2vec_embedder.go`, `model2vec_tokenizer.go`, `model2vec_safetensors.go`, `model2vec_decomposition.go`, about 1,270 lines) importing only the standard library.
- It shares `internal/engine` with the `Engine` type, which pulls in `store` and `llm`. `internal/` cannot be imported from another module.
- The `Embedder` interface and the `normalize` helper live in `embedder.go` in the same package.
- `EnsureModel2VecFiles` downloads `model.safetensors` (~32 MB, int8) and `tokenizer.json` from continuity's GitHub release on first use.
- The vector-identity lock (`identity.go`) is a method on `Engine` and reads continuity's `mem_meta`; it does not move with the embedder.
- continuity exposes no public packages today. The contract package from M0 and this one would be its first.

Throughline never compares its vectors with a host's: it embeds both the mirrors and the query. So it needs a good embedder, not parity with continuity.

## Decision

Move the model2vec backend, the `Embedder` interface, and `normalize` from `internal/engine` to a public package in continuity (proposed path `github.com/lazypower/continuity/embed`). `internal/engine` imports it, so continuity's behavior and tests do not change. Throughline imports it alongside the contract package and keeps its own identity record in its data directory, following continuity's lock pattern.

## Alternatives considered

- **Vendor a copy into throughline.** No change to continuity, but about 1,270 lines and a parity fixture are duplicated and drift on the next fix.
- **A different embedder in throughline** (Ollama, a hosted API). Adds a daemon or a network dependency to a server meant to be one binary, and loses the measured retrieval quality of the pinned model.
- **An embedding endpoint on continuity.** Throughline would depend on a host being up to embed anything, which breaks its independence from hosts.

## Consequences

- continuity gains a public API it must keep stable for throughline; the package stays small (one interface, one backend, the loader).
- The move is mechanical: four files plus the interface, with `internal/engine` re-pointed at the new package. continuity's existing tests, including the parity fixture, must stay green.
- Throughline downloads the model from continuity's release on first start, or the operator places the two files in the data directory beforehand. A server with no outbound network needs the second path.
- Throughline needs its own vector-identity check so a model change re-embeds from mirror text instead of mixing vector spaces ([roadmap.md](../roadmap.md), embedding model change).
