# C6-I1 F1: pgx client-certificate defaults

**Source disposition: keep the empty overrides.** No product change. This answers [F1](../../../../arclet-lane-backup/docs/spikes/2026-11-21-backup/connection-policy-i1-review.md#L222) for the exact reviewed donor bytes, not real TLS or restore acceptance.

- Donor `lane/backup` at `dbabae457105b7cff99a074109b6b3b6942fcdc8` plus reviewed I3/I1 changes. Verified [backup.go](../../../../arclet-lane-backup/cmd/arclet/backup.go#L153) SHA-256 `ef3b20c60d73cb907bad5ac0a9e8506b824d1f636a397d3fb605f732a9530f64`; the six execution pins in [I1 GREEN](../../../../arclet-lane-backup/docs/spikes/2026-11-21-backup/connection-policy-i1-green.log) still match. That receipt used an empty `HOME`; it does not prove this boundary.
- Read the [public pgx v5.11.0 module archive](https://proxy.golang.org/github.com/jackc/pgx/v5/@v/v5.11.0.zip) without running it. Recomputed its Go `h1` digest from the sorted ZIP entries and matched [donor go.sum](../../../../arclet-lane-backup/go.sum#L34): `h1:IzBBtyK9AHqf98cctWFifYSci2hgQR/cd56wB4p+ogg=`. The cited archive members are `pgconn/defaults.go` (`b2b98d40262f16e1cdb89b54f463f5b2b9ce0fc0bc1fc9b0f2a3c66d86c2ac10`), `pgconn/parse_url.go` (`afbe68ebdcb3e8814409043d7aa6e06cceeca02464d279269b6bf575e85b7758`), and `pgconn/config.go` (`3da4d15f8e6be68d339e0cbc48dd3b2e978fc42c70d161ff259a696785c461da`).

## Source trace

1. Both drill connections use `backupConnection.pgxDSN`, which emits explicit `sslcert=&sslkey=` along with the chosen TLS mode and CA. The drill rejects nonempty inherited `PG*` settings before connection. Both calls reach [Engine.Connect](../../../../arclet-lane-backup/internal/engine/engine.go#L60), then pgx `pgxpool/pool.go:362–363` → `conn.go:239–240,166–167` → pgconn.
2. `pgconn/defaults.go:46–57` can stat and select the two default certificate paths when both exist. `pgconn/parse_url.go:193–205,240–281` retains the explicit empty query values. `pgconn/config.go:428,691–698` copies the connection-string map last, so the empty values overwrite the home-derived paths. This suppresses loading, not the initial file-existence checks.
3. `pgconn/config.go:883–889,997–1005,1044–1053` uses the merged values and reads the key and cert only when both are nonempty. The review's proposed nonexistent-path override would instead enter that block and fail parsing; it is not interchangeable with the libpq environment setting.

## Remaining check

Add the populated-home control to the next changed-input C6 fixture: put two synthetic files at the default client-cert paths under `t.TempDir()`, show that an otherwise identical pgx config **without** the overrides reaches the client-key loader, then assert the actual admin and scratch DSNs parse with no client certificate and keep their explicit verified TLS settings. Use the existing restore connection seam; no dialing or real credentials needed. No tests ran for this source check. C6 composition stays on HOLD for I2/I4/I5, real libpq/TLS, and disposable v5 restore/readiness.
