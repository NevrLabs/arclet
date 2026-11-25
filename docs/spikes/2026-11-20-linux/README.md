# Linux preview and service supervision (C1, C3, A11)

Arclet Go inputs are unchanged from `2c1bd3e55714256da1264ac3d00d9392b1ab66ea`. All runs used the shared MacBook gate lock. The Apple Silicon MacBook ran Colima Docker 29.5.2: Debian 13 arm64, Linux `6.8.0-117-generic` aarch64, cgroup v2, systemd `257.13-1~deb13u1`, and Go 1.26.11. PostgreSQL server and client were `18.7 (Debian 18.7-1.pgdg13+2)` from the pinned official `postgres:18` image. The scratch cluster listened on a private Unix socket only. The systemd fixture used a privileged disposable container in the Colima VM, with a private cgroup namespace, no published ports, and no Docker socket or writable host bind mounts. Containers and anonymous volumes were removed; the PostgreSQL image cache was kept. No production services were tested or changed.

## Receipts

| Run | Result | Receipt SHA-256 |
| --- | --- | --- |
| [RED: baseline without unit](systemd-baseline.log) | Linux build and scratch init reached `systemctl --user enable --now`; failed with `Unit arclet.service does not exist`. The old runner also hit a read-only module-cache cleanup error; that scratch cache and container were removed afterward. | `2fa1da13bcc551d70e0ce4a7bdd1880b4fb30636b2ab4399a51c8819988bf0e5` |
| [GREEN: native Linux gate](native-green.log) | Exit 0. Format, module verification, vet, 42 top-level tests and 116 subtests passed; only the child-process entry point `TestHelperProcess` skipped as a top-level test. Built static Linux arm64 and amd64 ELF binaries and recorded both hashes. Native arm64 preview smoke passed, including real PTY, ACP, and PostgreSQL dump/restore checks. | `da8df909d7ec58f5c7636ae1048cf3d9859697178b53e1c8308d4a4122185cd5` |
| [amd64 under QEMU 10.0.13](amd64-qemu-partial.log) | Exit 1. The amd64 gateway and clients ran with native arm64 PostgreSQL. Session listing, ACP, a CLI turn and token rotation reached the PTY check; the TUI did not reach `Ready` within the existing five-second deadline. The cause was not isolated; this is partial execution, not C1 sign-off on the native amd64 cutover class. This run used a modified runner that installs `qemu-user`, so its `gate.sh` and `run-in-container.sh` pins differ from the repository; its Go-input pins match. | `2ba99a2cf2de8ffb5b7771672eab7c2ed490d66b7cf011d5cb1ac5c1adb7524b` |
| [systemd recheck, hardened unit](systemd-hardened.log) | Exit 0. After review finding F2 the unit gained `NoNewPrivileges`, `PrivateTmp`, `ProtectSystem=strict` and `ReadWritePaths=%h/.arclet`. The `-- systemd` run repeated enable/serve, SIGKILL restart with one admission, clean drain and recovery of both request IDs. | `062c603606edec60df9003e154506b2a794ff5378d3f2e0d07bc9014379f0455` |
| [Earlier native attempt](native-setup-failure.log) | Preview and builds passed; service check stopped before enable because the fixture's `.config` parent was root-owned. The runner now creates it as the fixture user. | `c098b4d860ca1d9e7a25da2c35d7ddfa7bef4b4549e0a265e0ede7270ed7b2db` |
| [Earlier setup attempt](module-tls-failure.log) | Container module download failed TLS verification before the baseline assertion. The runner now prefetches checksum-verified modules on the MacBook and uses a file proxy in Linux, without disabling verification. | `8ffe1ea79688a0d7a84a0d344098a90da91ef416fd0555acef1d8f952b024903` |

The GREEN receipt includes `systemd-analyze --user verify`, enable/start, and an automatic restart with a new PID after sending SIGKILL to the gateway. The original in-flight request completed with `interrupted,done:1` and one admission. An explicit stop of a second in-flight turn exited 0, removed the listener and released the lease (`drained:0`); after explicit start the original request completed with `drained,done:0` and one admission. Enablement was checked; a host boot was not exercised. macOS `plutil -lint` passed but the LaunchAgent was not bootstrapped.

The same GREEN receipt includes CPU-only Linux llama.cpp `b12535` (`573aa89de`) with the pinned Qwen2.5-0.5B-Instruct Q4_K_M GGUF and the endpoint bound to container loopback. CLI chat returned `Paris` and recovered the saved `violet` note after restart. A real PTY turn passed; a second ACP turn recalled `violet`, and both ACP replies remained readable after restarting the gateway. No hosted model route or credentials were used.

## S2 streaming memory

Single native Linux GREEN run, `TestS2Memory` only; RSS is sampled for the Go test process, not PostgreSQL or the whole container. MiB:

| Phase | RSS | Go heap in use | Go heap released |
| --- | ---: | ---: | ---: |
| Pool open | 13.4 | 1.5 | 5.6 |
| 1,000 session rows only | 13.4 | 1.6 | 5.5 |
| 1,000 leases held | 17.5 | 3.6 | 5.5 |
| 20 × 256 KiB streams, sampled peak at 100 ms intervals | 35.9 | — | — |
| Settled, leases still held | 21.9 | 6.2 | 29.2 |
| Settled, leases released | 18.7 | 5.0 | 32.4 |

The [Darwin S2 run](../2026-11-19-s1-engine/s1.log) stayed at 60.5 MiB RSS after eviction despite 7.0 MiB heap in use. Linux RSS fell after streaming and eviction. RSS includes resident memory outside the in-use Go heap; the differing residency of pages Go released is a plausible contributor, not a measured breakdown of the Darwin gap. This does not establish a leak or its absence.

## Reproduce

From the checkout root, with the pinned `model.gguf` in the named MacBook assets directory:

```sh
s=docs/spikes/2026-11-20-linux
python3 scripts/macbook-gate.py --runner "$s/run-linux.sh" \
  --include "$s/run-in-container.sh" --include "$s/check-systemd.py" \
  --include "$s/run-qwen.sh" --include deploy/systemd/arclet.service \
  --include deploy/launchd/dev.arclet.gateway.plist \
  --out "$s/recheck.log" -- all /Users/rpw/work/arclet-live.IIkB0X
```

For the systemd-only check, use `-- systemd` instead (no model assets needed). The shipped runner does not install QEMU or change host emulation settings. Native amd64, launchd lifecycle, machine boot, and a PostgreSQL/host crash remain unverified. See [installation](../../install.md).
