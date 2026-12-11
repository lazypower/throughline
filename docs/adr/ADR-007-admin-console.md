# ADR-007: Admin console on the server's terminal

- **Status:** Proposed
- **Date:** 2026-12-11
- **Deciders:** Chuck (product), Claude (analysis)
- **Amends:** [ADR-005](ADR-005-scope-and-deployment.md), "No throughline UI"

> `throughline console` is an interactive terminal front end to the local admin commands. It adds no API, no listener, and no second implementation of any admin operation.

## Context

ADR-005 rejected a throughline UI so that continuity's UI stays the one human surface and throughline grows no fleet dashboard. The admin commands (`status`, `revoke`, `forget`, `token`, `rotate-enrollment`) are one-shot CLI calls. Running a server for several hosts means reading `status`, copying a label, and running another command; checking what a host mirrored means reading SQLite by hand.

## Decision

- **`throughline console`** opens a full-screen terminal view on the machine that holds the data directory. It reads and writes the data directory the way the admin commands do, through the same `mirror` and `datadir` functions, and works while `serve` runs.
- **Scope.** The hosts table from `status`; a detail pane for the selected host (host_id, registration and last-seen times, memories by category, transcripts owned, most recent memories); revoke, forget, and rotate-enrollment behind a confirmation; the enrollment token, hidden until asked for; and search across every mirror, read-only.
- **Not in scope.** No network access of its own, no API endpoint, no editing of memories, nothing a host could reach. It requires a terminal and refuses to start without one.
- ADR-005's reasoning stands for everything else: continuity's UI is the agent and user surface, and any fleet view for hosts goes there through the API.

## Alternatives considered

- **Web UI served by `throughline serve`.** A second listener and an authentication story for a human, which is the surface ADR-005 rejected.
- **A fleet view in continuity's UI.** Right for "what do other hosts know"; wrong for revoke and forget, which the [lifecycle spec](../spec/lifecycle.md#admin-commands) keeps as local commands on the server's machine, never API endpoints.
- **Keep the CLI only.** Works, at the cost of label copying and hand-written SQL to inspect a mirror.
- **Bubble Tea or another TUI framework.** Pulls in a widget stack and its look for one screen; the hand-rolled view is a few hundred lines with one small dependency.

## Consequences

- No UI framework: raw mode from `golang.org/x/term` and plain ANSI output, about 730 lines in `internal/console`. Frames are drawn as one synchronized update, with fixed column widths and every line clipped to the terminal.
- The console loads the embedding model only for search; without the model files, search is off and the rest works.
- The token is shown on screen when asked for, the same exposure as `throughline token`.
