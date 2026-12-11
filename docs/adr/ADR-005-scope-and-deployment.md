# ADR-005: Scope and deployment

- **Status:** Accepted; "No throughline UI" amended by [ADR-007](ADR-007-admin-console.md)
- **Date:** 2026-12-04
- **Deciders:** Chuck (product), Claude (analysis)

> One person's machines, on one home network, with the user deciding where it runs and what registers.

## Context

Throughline is an optional add-on to continuity, a local-first tool for one person. Every feature beyond that audience (tenants, isolation, remote access) adds mechanism the intended user does not need.

## Decision

- **Single user per instance.** One throughline serves one person's hosts. Another person runs their own.
- **No OS-user isolation.** Throughline does not distinguish OS users on a registered machine. Everything that host's continuity holds, including every transcript under that user's Claude Code directory, is mirrored and readable by every registered host.
- **Register machines, not sessions.** Ephemeral hosts (cloud agent sessions, CI runners, scratch VMs) do not register; each would mint a new `host_id` and leave a dead mirror. Reimaged or retired machines leave stale mirrors, visible by last-seen time and removed with `forget`.
- **Deploy on an always-on machine on the user's local network.** A host off that network runs local-only, which best effort already covers. Exposure beyond the LAN (VPN, ACLs) is a deployment choice that does not change the design, and is deferred.
- **No throughline UI.** continuity's UI is the human surface; a fleet view, if wanted, goes there through the API.
- **Posture.** Throughline complements continuity. Where it runs and which machines register are the user's call. The design states what throughline stores and who can read it; whether that fits a given security posture is for the user to decide.

## Alternatives considered

- **Multi-user with per-user collections and ACLs.** Adds roles, sharing rules, and identity for an audience of one.
- **Per-OS-user isolation on a host.** Would need throughline to understand local accounts on every machine.

## Consequences

- The security model in [ADR-002](ADR-002-access-control.md) fits: tokens keep casual intruders out of a home network.
- A laptop away from home loses cross-host search until it returns, with no error beyond "throughline unreachable."
- Stale mirrors accumulate if nobody runs `forget`; [roadmap.md](../roadmap.md) lists a stale-host cleanup command.
