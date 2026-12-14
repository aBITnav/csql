# csql — Enterprise Zero-Config CLI & Observability Suite for Google Cloud SQL

**Single-binary Go CLI embedding `cloud-sql-go-connector` (mTLS 1.3 + IAM AuthN) — bringing AWS RDS & Azure Database developer-experience parity plus live internal DB observability, diagnostics, and backup/PITR-verified CI migrations to Google Cloud SQL.**

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Cloud SQL](https://img.shields.io/badge/Google%20Cloud-Cloud%20SQL-4285F4?logo=google-cloud&logoColor=white)](https://cloud.google.com/sql)

---

## Why `csql`?

`csql` closes the daily developer-experience gaps between **AWS RDS / Azure Database tooling** and **Google Cloud SQL** in one zero-dependency binary:

- **Zero Background Proxy Friction:** Embeds Google's official `cloud.google.com/go/cloudsqlconn` directly in-process (mTLS 1.3 + IAM AuthN, collision-free ephemeral ports, TCP half-close, graceful draining).
- **AWS & Azure CLI Parity:** `csql token` (like `aws rds generate-db-auth-token`), `csql query` (one-shot SQL to Table/JSON/CSV with server-side `--read-only`), `csql proxy --replica` (round-robin failover read-replica routing + Prometheus `/metrics`), `csql ops` (RDS Events parity), and `csql emulator` (offline LocalStack-style Admin API emulator).
- **Live Internal DB Observability:** `csql stat`, `csql top`, and `csql schema` connect directly through the encrypted tunnel (`pgx/v5` & `go-sql-driver/mysql`) to inspect **active queries, blocking lock chains, `pg_stat_statements` / `performance_schema` slow queries, cache hit ratio, connection headroom, replication lag, dead-tuple bloat, and unused indexes**.
- **Pre-Migration Data Protection Guard:** `csql run --verify-backup` / `--take-backup` verifies Automated Backups, Point-in-Time Recovery (PITR), and RPO freshness before running Prisma/Alembic/Flyway migrations (exiting with code `2` if unsafe).

> See **[ROADMAP.md](ROADMAP.md)** for the complete **Shipped Now vs. Roadmap (Client-Side vs. Upstream Cloud SQL API Dependencies)** matrix.

---

## Architecture

```mermaid
flowchart LR
    Dev["Developer / GitHub Actions"] --> CLI["csql Binary (Go + Embedded cloud-sql-go-connector)"]
    CLI -->|"ADC / WIF Auth"| Admin["Cloud SQL Admin API (Discovery, Doctor, Ops, Backup Guard)"]
    CLI -->|"mTLS 1.3 + IAM AuthN"| Tunnel["Ephemeral 127.0.0.1:PORT Loopback Tunnel"]
    Tunnel --> Inspect["csql stat / top / schema / query (pgx & mysql)"]
    Tunnel --> Shell["psql / pgcli / mysql / mycli / sqlcmd"]
    Tunnel --> GUI["TablePlus / DBeaver / DataGrip / VS Code"]
    Tunnel --> Run["csql run -- prisma / alembic / flyway / app"]
    Tunnel --> Sidecar["/healthz · /readyz · /stats · /metrics (Prometheus)"]
    Tunnel --> CloudSQL["Cloud SQL (Primary + Read Replicas)"]
```

---

## Command Reference (16 Commands)

### Connectivity, Shells & Proxying
| Command | Purpose |
| :--- | :--- |
| **`csql ls`** | Discover Cloud SQL instances with engine, state, Public/Private/PSC endpoints, IAM flag, and Backup/PITR status (`--json`, `--engine`). |
| **`csql inspect`** | Deep topology & security view: Primary/Replicas, HA, CMEK KMS key, storage auto-resize, SSL mode, maintenance window, and DB flags. |
| **`csql connect`** | Opens an ephemeral mTLS+IAM tunnel, derives the exact PG/MySQL IAM username, and launches `psql`, `pgcli`, `mysql`, `mycli`, or `sqlcmd`. |
| **`csql gui <tool>`** | Launches **TablePlus**, **DBeaver**, **DataGrip**, or **VS Code** pre-wired to an active ephemeral tunnel. |
| **`csql proxy`** | Managed local or K8s sidecar proxy with `--replica` round-robin failover read pool, graceful drain, and HTTP `/healthz`, `/readyz`, `/stats`, **`/metrics` (Prometheus)**. |
| **`csql token`** | Mints a short-lived Cloud SQL IAM OAuth2 token + derived IAM DB username (`export PGPASSWORD=$(csql token --raw)`). |

### Live Internal DB Observability & Ad-Hoc SQL
| Command | Purpose |
| :--- | :--- |
| **`csql stat`** | Live internal DB health (`--watch 2s`): connections (`% of max`), active/idle/idle-in-tx, buffer cache hit ratio, DB size, lock waiters, and replication lag. |
| **`csql top`** | Live activity monitor (`--watch 2s`): running queries, **lock contention / blocking chains**, and **top slow query digests** (`pg_stat_statements` / `performance_schema`). |
| **`csql schema`** | Table sizes, live rows, **dead-tuple bloat ratios**, index sizes, and **unused indexes (`0 scans`)**. |
| **`csql query`** | One-shot SQL runner (`--format table\|json\|csv`, `--file`, stdin) with server-side **`--read-only`** transactions (default on `protected` profiles) and `--timeout`. |

### Diagnostics, Data Protection, Operations & Offline Testing
| Command | Purpose |
| :--- | :--- |
| **`csql doctor`** | 9-point connectivity, IAM flag, VPC/Private IP/PSC, TLS, Backup/PITR, MySQL 8.4/PG advisories, local CLI, and live mTLS port-3307 dial latency diagnostics with copy-paste `gcloud` fixes. |
| **`csql run -- <cmd>`** | Injects `DATABASE_URL` + `PG*`/`MYSQL*` into any migration or app command with `--verify-backup` (exit code `2` on unsafe RPO/PITR) and `--take-backup`. |
| **`csql backup`** | `status` (RPO/PITR policy gate), `list` (recent runs), and `create` (trigger & wait for on-demand snapshot). |
| **`csql ops`** | Lists recent Cloud SQL Admin operations (failovers, backups, maintenance, patches) with duration and initiator. |
| **`csql emulator`** | Offline in-memory Cloud SQL Admin API v1 emulator (`CSQL_ADMIN_ENDPOINT`) for zero-GCP local testing & CI. |
| **`csql init`** | Scaffolds `.csql.yaml` multi-environment profiles (`dev`, `staging`, `prod` with `protected: true` guards). |

---

## Installation & Quick Start

```bash
# Install from source (Go 1.25+)
go install github.com/aBITnav/csql/cmd/csql@latest

# Or clone and build locally
git clone https://github.com/aBITnav/csql.git
cd csql && make build
```

### Common Workflows
```bash
# 1. Diagnose connectivity, IAM & backup readiness in 2 seconds
csql doctor -i my-proj:us-central1:prod-pg --iam

# 2. Check internal DB health, blocking locks & slow queries live
csql stat -i my-proj:us-central1:prod-pg --watch 3s
csql top  -i my-proj:us-central1:prod-pg --slow
csql schema -i my-proj:us-central1:prod-pg

# 3. Run read-only SQL directly to CSV / JSON
csql query -i my-proj:us-central1:prod-pg --read-only --format csv "SELECT id, status FROM orders LIMIT 50"

# 4. Run a backup-verified Prisma/Alembic migration
csql run -i my-proj:us-central1:prod-pg -d app --iam --verify-backup -- npx prisma migrate deploy

# 5. Sidecar proxy with Prometheus /metrics and round-robin read-replica routing
csql proxy -i my-proj:us-central1:prod-pg \
  --replica my-proj:us-central1:prod-pg-read-1 \
  --replica my-proj:us-central1:prod-pg-read-2 \
  --port 5432 --replica-port 5433 --health-addr :9090 --iam

# 6. Test offline with zero GCP credentials
csql emulator --bind 127.0.0.1:8099 --project-id local-dev
```

---

## Reusable GitHub Action (`action.yml`)

```yaml
- uses: google-github-actions/auth@v2
  with:
    workload_identity_provider: ${{ secrets.WIF_PROVIDER }}
    service_account: ${{ secrets.MIGRATOR_SA }}

- name: Run backup-verified migration
  uses: aBITnav/csql@main
  with:
    instance: my-gcp-project:us-central1:prod-pg
    database: app
    iam: "true"
    verify-backup: "true"
    max-backup-age: "12h"
    command: npx prisma migrate deploy
```

---

## Exit Codes

| Code | Meaning |
| :-: | :--- |
| `0` | Success |
| `1` | Generic CLI, config, or runtime error |
| `2` | Pre-migration Data Protection / Backup Guard failed (`--verify-backup` or `csql backup status`) |
| `3` | `csql doctor` reported one or more `FAIL` checks |
| `N` | Exact exit code propagated from child process in `csql run` / `csql connect` |

---

## Development & Verification

```bash
make vet
make test-race
make cover
```

## Companion Projects in the Cloud SQL Open-Source DevKit

- **[`cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Serverless HTTP Data API & Drizzle/Prisma Edge Driver for Cloud SQL.
- **[`cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx`.

## Clean-Room & Disclaimer

`csql` is an independent open-source project built strictly against publicly documented Google Cloud SQL Admin APIs and the official open-source `cloud-sql-go-connector`. It is not an officially supported Google Cloud product.

## License

MIT — see [LICENSE](LICENSE).
