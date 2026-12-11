# Lifecycle spec

Registration, recovery, and admin commands. Companion to [DESIGN.md](../../DESIGN.md); the decisions behind it are [ADR-002](../adr/ADR-002-access-control.md) and [ADR-005](../adr/ADR-005-scope-and-deployment.md).

## Credentials

- **Enrollment token.** One per server. The first `throughline serve` generates it, stores it in the data directory, and prints the registration command when run from a terminal; `throughline token` prints it again. It is used only to register.
- **Host API token.** One per host. Issued at registration and bound to that `host_id`; throughline stores only its hash. Every other request carries it as a bearer header, and throughline derives the caller's `host_id` from it.

## Register

`continuity register throughline <url> <enrollment-token>`:

1. creates `host_id` in continuity's database if absent;
2. sends `host_id` and hostname with the enrollment token; throughline issues an API token, replacing any earlier one for that `host_id`;
3. writes the URL and API token to continuity's config (mode 0600) only after the server confirms; the enrollment token is not stored;
4. reconciles at once and prints the result, for example `pushed 850 memories, queued 709 transcripts`.

## Lifecycle

| Event | What happens |
|---|---|
| Rerun register | Same `host_id`, new API token, old one invalid, mirror kept. Recovery from a botched registration is running it again. |
| Host database wiped | New `host_id`; register again. The old mirror stays searchable, labeled with its last-seen time, until `throughline forget <host>`. |
| `throughline revoke <host>` | Invalidates that host's API token. Its mirror stays searchable until `forget`. |
| Server disk lost | New enrollment token; each host registers again, and reconcile refills its mirror. Transcripts refill from hosts that still have them. |
| `continuity unregister throughline` | Removes the config. Server data stays until `forget`. |
| A 401 on any call | continuity treats it like an unreachable server, and `serve` logs that the host should register again. |

## Admin commands

`status`, `revoke`, `forget`, `token`, `rotate-enrollment`, and `console` are local commands against the data directory, not API endpoints. Every command takes `--data-dir` (default `~/.throughline`). `<host>` is a hostname, a label such as `laptop~a71c04d2`, or a `host_id`; a bare hostname names the most recently seen host with that name.

- **`status`**: each host with its last-seen time.
- **`revoke <host>`**: invalidates that host's API token; its mirror stays searchable until `forget`.
- **`forget <host>`**: deletes that host's mirror and token. Transcripts it uploaded stay; whether `forget` should delete them is an open question in DESIGN.md.
- **`token`**: prints the current enrollment token.
- **`rotate-enrollment`**: replaces the enrollment token. Registered hosts keep working; only new registrations need the new token.
- **`console`**: a full-screen terminal view of the same operations ([ADR-007](../adr/ADR-007-admin-console.md)): the hosts table, a detail pane per host, revoke, forget, and rotate-enrollment behind a confirmation, the enrollment token on request, and read-only search across every mirror. It refreshes every 2 seconds and works while `serve` runs. It needs a terminal; scripts use the commands above.
- Flags may come before or after `<host>`.

## Edge cases

- **Ephemeral hosts** (cloud agent sessions, CI runners, scratch VMs) do not register; each would mint a new `host_id` and leave a dead mirror.
- **Reimaged or retired machines** leave stale mirrors, visible by last-seen time in `status` and continuity's `HealthPanel`, removed with `forget`.
- **A copied continuity database** carries the same `host_id` to a second machine, and the two hosts overwrite one mirror. Documented, not solved.
