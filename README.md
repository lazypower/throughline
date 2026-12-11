# throughline

Cross-host, read-only memory search for [continuity](https://github.com/lazypower/continuity). Registered hosts push their live memories and session transcripts here; throughline mirrors each host and answers searches across the others. It never writes back to a host.

Design: [DESIGN.md](DESIGN.md). Decisions: [docs/adr/](docs/adr/). Specs: [docs/spec/](docs/spec/). Hardening: [docs/hardening.md](docs/hardening.md). Ideas, not commitments: [docs/roadmap.md](docs/roadmap.md).

## Running

```bash
throughline serve --listen 192.168.1.10:8770 --data-dir /var/lib/throughline
```

The first start creates the data directory and an enrollment token, and downloads the embedding model (about 32 MB) unless `models/potion-retrieval-32M/` already holds `model.safetensors` and `tokenizer.json`. `throughline token` prints the token for `continuity register throughline <url> <token>`. Run `throughline help` for the admin commands, or `throughline console` for an interactive view of hosts, mirrors, and the enrollment token, and see [docs/hardening.md](docs/hardening.md) before exposing the port.

## Development

All tooling comes from devbox.

```bash
devbox run check
```
