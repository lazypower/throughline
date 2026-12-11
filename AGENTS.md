# Throughline

Cross-host, read-only memory search for [continuity](https://github.com/lazypower/continuity). Registered hosts push their live memories and session transcripts to throughline, which mirrors each host and answers searches across the others; it never writes back to a host.

## Read first

Read [DESIGN.md](DESIGN.md) before changing anything. Then go to the doc that owns your question:

| Where | Authoritative for |
|---|---|
| [docs/adr/](docs/adr/) | Decisions and the alternatives they rejected |
| [docs/spec/contract.md](docs/spec/contract.md) | Endpoints, authorization rules, secure defaults, changes continuity needs |
| [docs/spec/lifecycle.md](docs/spec/lifecycle.md) | Credentials, registration, lifecycle events, admin commands |
| [docs/spec/agent-orientation.md](docs/spec/agent-orientation.md) | What the agent sees: SessionStart text, search output, `show`, host-qualified URIs |
| [docs/spec/implementation-plan.md](docs/spec/implementation-plan.md) | Build order, acceptance checks per milestone, continuity-go risks |
| [docs/hardening.md](docs/hardening.md) | Secure defaults, operator steps, accepted risks |
| [docs/roadmap.md](docs/roadmap.md) | Ideas, not commitments. Nothing there is built until it moves into a spec |

## Precedence

- ADRs record decisions. Don't relitigate one in code or in a PR; write a superseding ADR and get it accepted first.
- Specs are the implementation contract. Code follows them.
- DESIGN.md orients. It summarizes and links; it does not override a spec or ADR.
- If code and a spec disagree, fix one of them deliberately in the same change. Never let them drift.

## The contract rule

Wire types, the manifest hash function, encoders, decoders, and golden fixtures live in continuity's public `throughline` package (`github.com/lazypower/continuity/throughline`). This repo imports them and never redefines a type that crosses the wire. A contract change starts in continuity, lands there with updated goldens, and then this repo bumps the module.

## The simplicity governor

Simple tools for simple domains. Throughline absorbs distributed-state complexity so the user and the agent don't have to, and it serves one person's machines on a home network.

- Reject mechanism for rare cases unless the case is common or loses data the user would care about.
- Prefer deleting a mechanism to hardening it.
- If a change pushes toward security-tool complexity (PKI, audit pipelines, per-request signing, intrusion detection), stop and raise it instead of building it. A risk only those would fix is recorded as an accepted risk.

## Security requirements

The secure defaults in [docs/hardening.md](docs/hardening.md) and [docs/spec/contract.md](docs/spec/contract.md#secure-defaults) are requirements, not suggestions. In particular: tokens are never logged, host tokens are stored only as hashes, and every token comparison runs in constant time.

## Tooling

Everything runs through devbox. Don't install toolchains outside it.

```bash
devbox run check
```

`devbox run build`, `test`, `vet`, `lint`, and `e2e` run the pieces on their own. `e2e` runs real continuity and throughline binaries through the multi-host scenario in the implementation plan; its first run downloads the model2vec model to the user cache directory.

## Docs

- DESIGN.md stays an 8-minute read at most, about 1,600 words including the diagram. New decisions go to an ADR; new detail goes to a spec.
- Sentence-case headings. No em dashes.

## Public repo

This repo is public. Code, comments, docs, and commit messages carry no hostnames, IPs, network topology, or homelab specifics; use generic examples such as `192.168.1.0/24`. Commits carry no session links and no AI attribution trailers.

## Git

Commit locally. The user gates remotes and pushes.
