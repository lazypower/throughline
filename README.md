<p align="center">
  <img src=".github/throughline.jpg" alt="throughline" width="720" />
</p>

<h1 align="center">throughline</h1>

<p align="center">
  <strong>Cross-host memory search for <a href="https://github.com/lazypower/continuity">continuity</a>.</strong><br/>
  One server on your home network. Every machine's agent can read what the others learned.
</p>

<p align="center">
  <a href="#install">Install</a> &bull;
  <a href="#register-a-host">Register a host</a> &bull;
  <a href="#operate">Operate</a> &bull;
  <a href="DESIGN.md">Design</a> &bull;
  <a href="docs/hardening.md">Hardening</a>
</p>

---

continuity gives an agent memory on one machine. throughline lets the agent on your laptop search what the agent on your desktop learned, without merging the two.

Each registered host pushes its live memories and session transcripts to throughline, which keeps a read-only mirror per host. When an agent searches, continuity appends hits from the other hosts after its local results, labeled with the host they came from. throughline never writes back to a host, and each host's local database stays the only authority over its own memories.

It serves one person's machines on a trusted network. It is not multi-user, and every registered host can read every other host's memories and transcripts. Read [docs/data-flow.md](docs/data-flow.md) for what each host sends and who can read it, [DESIGN.md](DESIGN.md) for the model, and [docs/hardening.md](docs/hardening.md) before exposing the port.

## Install

The server needs no other services. It listens on one port (8770 by convention) and keeps everything in one data directory.

### Container

```bash
podman run -d --name throughline \
  -p 192.168.1.10:8770:8770 \
  -v throughline-data:/home/nonroot \
  ghcr.io/lazypower/throughline:latest
```

Images are published for `linux/amd64` and `linux/arm64`. The data directory is `~/.throughline` inside the volume, so admin commands run through `podman exec` need no flags:

```bash
podman exec throughline throughline token
```

`docker` works the same way.

### Binary

Download `throughline-<os>-<arch>` and `SHA256SUMS` from the [latest release](https://github.com/lazypower/throughline/releases/latest), then:

```bash
sha256sum --ignore-missing -c SHA256SUMS
install -m 0755 throughline-linux-amd64 /usr/local/bin/throughline
throughline serve --listen 192.168.1.10:8770 --data-dir /var/lib/throughline
```

`--listen` has no default; bind to the server's LAN address. [docs/hardening.md](docs/hardening.md) has a sandboxed systemd unit and a dedicated-user setup.

### First start

The first `serve` creates the data directory (mode 0700) and an enrollment token, and downloads the embedding model (about 32 MB) into `models/` unless it is already there. Run from a terminal, it prints the registration command. Under systemd or in a container it logs that a token exists instead, so the token never lands in a log.

`GET /healthz` answers `ok` without a token, for health checks.

## Register a host

On each machine that runs continuity:

```bash
continuity register throughline http://192.168.1.10:8770 <enrollment-token>
```

Get the token with `throughline token`. Register trades it for a per-host API token, saves the URL and API token in continuity's config, and reconciles at once. From then on `continuity serve` reconciles after each session and every 15 minutes.

Register machines, not sessions. Cloud agents, CI runners, and scratch VMs should not register; each would leave a dead mirror.

Rerunning register is the recovery for anything that went wrong. Using throughline from the agent's side, including remote search, `mem://@host` URIs, and `unregister`, is covered in continuity's [throughline guide](https://github.com/lazypower/continuity/blob/main/docs/guides/cross-host-search.md).

## Operate

Admin commands run against the data directory, not over the network, and work while `serve` is running. Each takes `--data-dir` (default `~/.throughline`).

| Command | Does |
|---|---|
| `throughline status` | Lists hosts with last-seen times |
| `throughline token` | Prints the enrollment token |
| `throughline rotate-enrollment` | Replaces the enrollment token; registered hosts keep working |
| `throughline revoke <host>` | Invalidates a host's API token; its mirror stays searchable |
| `throughline forget <host>` | Deletes a host's mirror and token |
| `throughline console` | Full-screen view of hosts and mirrors, with search and the actions above |
| `throughline version` | Prints the version |
| `throughline help` | Lists commands |

`<host>` is a hostname, a label such as `laptop~a71c04d2`, or a `host_id`. A bare hostname names the most recently seen host with that name. Full lifecycle table: [docs/spec/lifecycle.md](docs/spec/lifecycle.md).

### Rotate tokens

- **Enrollment token.** Rotate it once every host has registered, since it passed through shell history on the way: `throughline rotate-enrollment`. Only new registrations need the new token.
- **A host's API token.** Rerun `continuity register throughline <url> <token>` on that host. It keeps its `host_id` and mirror; the old API token stops working.
- **A lost or untrusted host.** `throughline revoke <host>`, then `throughline forget <host>` once you no longer want its memories searchable.

### Back up and restore

The data directory holds everything: `throughline.db` (SQLite in WAL mode), `transcripts/`, `models/`, and `enrollment.token`. Stop the server before copying it, so the database and its WAL are consistent. The archive holds the enrollment token and every host's transcripts, so the commands below create it readable only by its owner.

```bash
# binary under systemd
sudo systemctl stop throughline
sudo sh -c 'umask 077 && tar -C /var/lib -czpf throughline-backup.tar.gz throughline'
sudo systemctl start throughline

# container
podman stop throughline
(umask 077 && podman volume export throughline-data -o throughline-backup.tar)
podman start throughline
```

Restore by stopping the server, extracting the archive back in place (or `podman volume import throughline-data throughline-backup.tar`), and starting it. Keep ownership and modes: the server refuses to start on a data directory or token file that group or others can read.

A backup is a convenience, not a necessity. Without one, a fresh server issues a new enrollment token, each host registers again, and reconcile refills its mirror. What a backup saves is the re-registration and any transcripts the hosts have since pruned.

### Upgrade

1. Back up the data directory.
2. Replace the binary or pull the new image (`podman pull ghcr.io/lazypower/throughline:<version>`, where the image tag drops the `v`: release `v0.1.0` is image `0.1.0`).
3. Restart. Hosts reconnect on their next reconcile; nothing changes on their side.

Release notes say when a release needs a newer continuity on the hosts.

## Documentation

| | |
|---|---|
| [DESIGN.md](DESIGN.md) | What throughline is, how reconcile and search work, security model |
| [docs/data-flow.md](docs/data-flow.md) | What hosts send, what the server stores, who can read it, how it is removed |
| [docs/hardening.md](docs/hardening.md) | Secure defaults, systemd sandbox, firewall, TLS, accepted risks |
| [docs/spec/](docs/spec/) | Wire contract, lifecycle, what the agent sees |
| [docs/adr/](docs/adr/) | Decisions and the alternatives they rejected |
| [docs/roadmap.md](docs/roadmap.md) | Ideas, not commitments |

## Development

All tooling comes from [devbox](https://www.jetify.com/devbox).

```bash
devbox run check
```

That runs vet, golangci-lint, the race-enabled unit tests, and the e2e suite, which builds real continuity and throughline binaries and drives a multi-host scenario. [AGENTS.md](AGENTS.md) covers the doc precedence and the contract rule: wire types live in continuity's `throughline` package, never here.

## License

[MIT](LICENSE)
