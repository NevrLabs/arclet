# arclet

A durable, self-modifying agent runtime written in Go.

- **Durable:** kill the process at any point, start it again, and every session continues from its last checkpoint.
- **Self-modifying:** the agent can edit arclet's own source, build it, swap the binary, resume, and roll back if the new build breaks.
- **Standalone or under Stellarc:** install it and use it like Hermes, or attach it to Stellarc as an ACP harness.

**Status:** design. No implementation yet.

- [ADR 0001: arclet core](docs/adr/0001-arclet-core.md)
