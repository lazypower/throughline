# throughline

Cross-host, read-only memory search for [continuity](https://github.com/lazypower/continuity). Registered hosts push their live memories and session transcripts here; throughline mirrors each host and answers searches across the others. It never writes back to a host.

Design: [DESIGN.md](DESIGN.md). Decisions: [docs/adr/](docs/adr/). Specs: [docs/spec/](docs/spec/). Hardening: [docs/hardening.md](docs/hardening.md). Ideas, not commitments: [docs/roadmap.md](docs/roadmap.md).

## Development

All tooling comes from devbox.

```bash
devbox run check
```
