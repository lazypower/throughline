# ADR-002: Enrollment token plus per-host API tokens

- **Status:** Accepted
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> Two credentials, each with one job: a server-wide enrollment token gates registration, and a per-host API token identifies the caller and limits what it may write.

## Context

Throughline runs on one person's home network and stores memories and session transcripts from every registered machine. The goal is to keep casual intruders out and stop one host from writing as another, without turning throughline into a security product. `host_id` is not secret: it appears in every search hit.

## Decision

- **Enrollment token.** One per server, generated on first `throughline serve`, stored 0600 in the data directory, printed only to a terminal. Used only to register. `throughline rotate-enrollment` replaces it without affecting registered hosts.
- **Host API token.** Issued at registration, bound to that `host_id`, stored only as a hash. Every other request carries it as a bearer header; throughline derives the caller's `host_id` from it, so write paths carry no `host_id`.
- **Authorization.** A host writes only its own mirror; a host writes a transcript only if the `session_id` is new or it uploaded it first; any registered host reads everything.
- **Transcripts are stored as plaintext.** They already sit in plaintext on every host; full-disk encryption on the server is the recommended protection ([hardening.md](../hardening.md)).

The exact rules and defaults are in [spec/contract.md](../spec/contract.md) and [spec/lifecycle.md](../spec/lifecycle.md).

## Alternatives considered

- **Network only, no tokens.** Anything on the LAN could register, push as any host, and read every transcript. Too weak even for a home network.
- **One shared token for everything.** Keeps strangers out, but every host can write as every other host, and revoking one machine means re-enrolling all of them.
- **Per-host tokens with open registration.** Re-registering rotates a host's token, and `host_id` is public, so anyone on the network could claim any host. The token would guard nothing.
- **Client-side transcript encryption with a key shared among hosts.** Adds key distribution and rotation for data that is already plaintext on each host, and every registered host must read every transcript anyway.
- **Server-side encryption at rest with a key in the data directory.** The key sits next to the ciphertext, so it protects nothing a disk thief cannot also read.

## Consequences

- A leaked host token is revoked alone; other hosts are untouched.
- Anyone holding the enrollment token can register under any `host_id`, including an existing one. That is accepted: rerunning register is the recovery path, and the token is rotated after enrollment.
- Losing the server's disk means a new enrollment token, so every host registers again.
- Plain HTTP on the LAN exposes tokens to a LAN observer. Accepted for this threat model; TLS in front is optional.
