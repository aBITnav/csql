# csql — Enterprise Zero-Config CLI, Guardrailed MCP Server & DBA Safety Suite for Google Cloud SQL

**Single-binary Go CLI (`v1.0.0`) embedding `cloud-sql-go-connector` (mTLS 1.3 + IAM AuthN) across PostgreSQL, MySQL, and SQL Server — unifying AWS RDS / Azure Database DX parity, a 4-layer guardrailed MCP server for AI agents, zero-downtime migration linting & schema drift diffing, Cloud Logging anomaly clustering, interactive DBA TUI, and TTL-reaped Fast Clone branching.**

[![CI](https://github.com/aBITnav/csql/actions/workflows/ci.yml/badge.svg)](https://github.com/aBITnav/csql/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Cloud SQL](https://img.shields.io/badge/Google%20Cloud-Cloud%20SQL-4285F4?logo=google-cloud&logoColor=white)](https://cloud.google.com/sql)

---

## Why `csql`?

`csql` closes both the **AWS RDS / Azure Database DX gaps** and the **production AI-agent & DBA reliability gaps** on Google Cloud SQL in one zero-dependency binary:

- **Guardrailed AI-Agent Database Runtime (`csql mcp`, `--agent`, `csql context`, `csql skill install`):**
  - Built-in zero-dependency **stdio JSON-RPC 2.0 MCP server** with 8 typed Cloud SQL tools and 4 hard safety layers: server-side `READ ONLY` transactions, pre-execution `EXPLAIN` cost gate (`--max-cost`), deterministic session-scoped **streaming PII pseudonymization** (`--mask-pii`), and a redacted JSONL audit log.
  - **`csql context --from-git-diff --depth 1`** replaces giant `pg_dump` dumps with a ~90% smaller FK-graph schema digest + PII tags + Mermaid ER diagrams.
  - Global **`--agent`** & **`--max-tokens`** flags emit compact deterministic JSON envelopes with machine-readable `CSQL_ERR_*` codes and self-healing `nextCommands[]`.
- **Zero-Outage DBA, Drift & Migration Safety (`csql diff`, `csql lint-migration`, `csql explain`, `csql advise`, `csql pool-audit`, `csql logs`):**
  - Cross-environment schema drift diffing (`csql diff --from staging --to prod --strict`) generating pre-linted zero-downtime DDL.
  - Static + live-table-size SQL migration lock linter (`LOCK001`–`LOCK006` + `OPS001` active Cloud SQL op queue) wired straight into `csql run --lint-file --wait-ops-queue --verify-backup`.
  - Safe rolled-back `EXPLAIN (ANALYZE, BUFFERS)` + `hypopg` simulation, Cloud Run/GKE fleet connection-pool math, and Cloud Logging anomaly clustering (`TOO_MANY_CLIENTS`, `DEADLOCK_DETECTED`, `SLOW_QUERY_LOG`).
- **Full 3-Engine Parity, Interactive TUI & Production Proxy:**
  - Full internal DB introspection across **PostgreSQL (`pgx/v5`), MySQL (`go-sql-driver/mysql`), and SQL Server (`go-mssqldb`)**.
  - Interactive full-screen **`csql top --tui`** dashboard (tabs, `EXPLAIN` drill-down, safe `y/N` query cancel confirmation).
  - Sidecar **`csql proxy`** with `--replica` round-robin failover, SQL-aware **`--rw-split`**, bounded **`--pool-size`** connection pooler, and Prometheus `/metrics`.
- **Zero-Friction IAM, Ephemeral Branching & Release Packaging:**
  - Role-preset IAM DB provisioning (`csql iam grant --preset agent-readonly --exclude-tables`), TTL-labeled Fast Clone branching (`csql branch`), offline emulator (Admin v1 + Logging v2), `.goreleaser.yaml` (Homebrew/Scoop/Cosign), distroless `Dockerfile`, and GitHub Pages docs (`docs/index.html`).

> See **[ROADMAP.md](ROADMAP.md)** for the complete **v1.0.0 Shipped Capability Matrix vs. Upstream Cloud SQL API Dependencies**.

---

## Command Reference (28 Commands)

### AI-Agent Core & Guardrailed MCP Server
| Command | Purpose |
| :--- | :--- |
| **`csql mcp`** | Guardrailed stdio JSON-RPC 2.0 MCP server (8 tools) with `--read-only`, `--mask-pii`, `--max-cost`, and `--audit-log`. |
| **`csql context`** | Exports a token-budgeted FK-graph schema digest (`--tables`, `--from-git-diff`, `--depth`, `--format compact\|mermaid\|json`) with `PII:*` tags. |
| **`csql skill install`** | Installs ready-to-use MCP JSON configs and `SKILL.md` / rules for `antigravity`, `claude`, `cursor`, and `codex`. |

### Zero-Outage DBA, Schema Drift, Logs & Performance
| Command | Purpose |
| :--- | :--- |
| **`csql diff`** | Compares two Cloud SQL environments (`--from`, `--to`), generates zero-downtime migration SQL, auto-lints it, and exits `5` under `--strict` if drift exists. |
| **`csql lint-migration`** | Lints SQL migrations for blocking locks (`CONCURRENTLY`, `NOT VALID`, `ALTER COLUMN TYPE`, `lock_timeout`, destructive DDL) + live row counts & active Cloud SQL ops (exit `4` on errors). |
| **`csql explain` / `csql advise`** | Safe rolled-back `EXPLAIN (ANALYZE, BUFFERS)`, candidate `CREATE INDEX CONCURRENTLY` DDL, `--hypopg` simulation, bloat & unused index correlation. |
| **`csql pool-audit`** | Cloud Run / GKE HPA worst-case fleet connection math (`--max-replicas × --pool-size` vs `max_connections`) and `idle in transaction` leak detection. |
| **`csql logs`** | Tails Cloud Logging slow-query & error entries (`--since`, `--severity`, `--filter`, `--follow`) with automatic anomaly grouping & copy-paste `csql` fixes. |

### IAM Provisioning & Ephemeral Cloud SQL Branching
| Command | Purpose |
| :--- | :--- |
| **`csql iam grant\|check\|plan`** | Automates Cloud SQL IAM DB user creation & role-preset SQL (`agent-readonly`, `dev-readonly`, `app-readwrite`, `migrator`) with `--exclude-tables` and PG `default_transaction_read_only = on`. |
| **`csql branch create\|list\|destroy\|reap`** | Manages TTL-labeled Cloud SQL Fast Clones (`--from`, `--ttl`, `--tier`, `--pitr`, `--sanitize-sql`), auto-reaps expired clones, and blocks deletion of non-ephemeral production instances. |

### Connectivity, Interactive TUI, Sidecar Proxy & Operations
| Command | Purpose |
| :--- | :--- |
| **`csql ls` / `csql inspect`** | Discover instances, IPs, IAM flags, Backup/PITR posture, replicas, CMEK keys, and DB flags. |
| **`csql connect` / `csql gui`** | Ephemeral mTLS+IAM tunnel + `psql`/`pgcli`/`mysql`/`mycli`/`sqlcmd` or **TablePlus / DBeaver / DataGrip / VS Code**. |
| **`csql query`** | One-shot SQL runner (`table\|json\|csv`) with `--read-only`, `--mask-pii`, `--agent`, `--max-rows`, and `--timeout` (Postgres, MySQL, SQL Server). |
| **`csql stat` / `csql top` / `csql schema`** | Live internal DB health, active queries (**`--tui`** interactive full-screen dashboard), lock chains, slow digests, dead-tuple bloat, and unused indexes. |
| **`csql run -- <cmd>`** | Injects `DATABASE_URL` + `PG*`/`MYSQL*` with `--verify-backup`, `--take-backup`, `--lint-file`, and `--wait-ops-queue`. |
| **`csql proxy`** | Sidecar TCP proxy with `--replica` round-robin failover, `--rw-split`, `--pool-size` bounded connection cap, and `/healthz`, `/readyz`, `/stats`, `/metrics`. |
| **`csql doctor` / `csql token`** | 9-point connectivity/IAM/TLS/backup diagnostics and short-lived IAM OAuth2 token minting. |
| **`csql backup` / `csql ops`** | Backup/PITR policy gate, on-demand snapshots, and Cloud SQL Admin operations log. |
| **`csql emulator` / `csql init` / `csql version`** | Offline Cloud SQL Admin v1 + Logging v2 emulator, `.csql.yaml` scaffolding, and version metadata. |

---

## Installation & Distribution

```bash
# Install from source (Go 1.25+)
go install github.com/aBITnav/csql/cmd/csql@latest

# Or build locally
git clone https://github.com/aBITnav/csql.git
cd csql && make build

# Or build the minimal distroless sidecar container
docker build -t csql:v1.0.0 .
```

Cross-platform archives (`darwin/linux/windows` `amd64/arm64`), SHA256 checksums, Cosign signatures, Homebrew tap (`aBITnav/homebrew-tap`), and Scoop bucket definitions are configured in [`.goreleaser.yaml`](.goreleaser.yaml).

---

## Exit Codes

| Code | Meaning | `--agent` Error Code |
| :-: | :--- | :--- |
| `0` | Success | — |
| `1` | Generic CLI, config, IAM, or runtime error | `CSQL_ERR_*` (`ADC_MISSING`, `PERMISSION_DENIED`, `OP_IN_PROGRESS`, ...) |
| `2` | Pre-migration Data Protection / Backup Guard failed | `CSQL_ERR_BACKUP_POLICY_FAILED` |
| `3` | `csql doctor` reported one or more `FAIL` checks | `CSQL_ERR_DOCTOR_FAILED` |
| `4` | `csql lint-migration` / `csql run --lint-file` detected blocking lock or active-op ERRORs | `CSQL_ERR_MIGRATION_LOCK_UNSAFE` |
| `5` | `csql diff --strict` detected schema drift between environments | — |
| `N` | Exact exit code propagated from child process in `csql run` / `csql connect` | — |

---

## Companion Projects in the Cloud SQL Open-Source DevKit

- **[`cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Serverless HTTP Data API & Drizzle/Prisma Edge Driver for Cloud SQL.
- **[`cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx`.

## Clean-Room & Disclaimer

`csql` is an independent open-source project built strictly against publicly documented Google Cloud SQL Admin APIs, Google Cloud Logging APIs, and the official open-source `cloud-sql-go-connector`. It is not an officially supported Google Cloud product.

## License

MIT — see [LICENSE](LICENSE).
