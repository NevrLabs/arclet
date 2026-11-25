# Eternus go-live receipt (2026-11-25)

Host: eternus, Ubuntu 26.04.1 LTS, Linux 7.0.0-15 x86_64, PostgreSQL 18 (distro binaries).

1. **C7 Linux install:** `gh release download v0.1.0` (linux-amd64 tarball, install.sh, SHA256SUMS, SHA256SUMS.sig) → the exact docs/install.md verification block → `install.sh --prefix ~/.local`. Signature `Good "arclet-release" signature ... SHA256:z67Srtzo3ejt34psA+NMkanIXE8yKHio8f0eXvfgxFI`; installed ELF x86-64 static binary; verified reinstall left inode/mtime unchanged. Log: [eternus-install.log](eternus-install.log).
2. **C2 hosted route:** private PG18 cluster on a 0700 Unix socket; `arclet init`; the 9router key piped from the operator config into `arclet secrets set 9router --origin http://127.0.0.1:20128` over an anonymous pipe (never displayed). `secrets list` → `9router http://127.0.0.1:20128`. `doctor`: all OK, `provider secret 9router bound`.
3. **Real turn (C1/C2):** `arclet chat golive` with model `glm-flash` via 9router → `Arclet: pong`.
4. **Restart:** gateway stopped and restarted; `history golive` replayed the turn; a follow-up turn used the prior context.
5. **Key custody check:** byte search of `~/.arclet`, the serve log and a full `pg_dump` for the plaintext key: 0 hits.
6. **Left running:** gateway started via `~/.config/arclet/start-gateway.sh` (env in `~/.config/arclet/eternus.env`, mode 0600, no key value; the key lives encrypted in PG). `doctor` gateway OK.
