# csql — Enterprise Zero-Config CLI, Guardrailed MCP Server & DBA Safety Suite for Google Cloud SQL

**Single-binary Go CLI embedding `cloud-sql-go-connector` (mTLS 1.3 + IAM AuthN) — combining AWS RDS / Azure Database DX parity, live internal DB observability, zero-downtime migration linting, ephemeral Fast Clone branching, and a 4-layer guardrailed MCP server for AI coding agents.**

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
- **Zero-Outage DBA & Migration Safety (`csql lint-migration`, `csql explain`, `csql advise`, `csql pool-audit`):**
  - Static + live-table-size SQL migration lock linter (`LOCK001`–`LOCK006` + `OPS001` active Cloud SQL operation queue check) integrated directly into `csql run --lint-file --wait-ops-queue --verify-backup`.
  - Safe rolled-back `EXPLAIN (ANALYZE, BUFFERS)` analyzer + `hypopg` virtual index simulator + Cloud Run/GKE fleet connection-pool oversubscription calculator.
- **Zero-Friction IAM & Ephemeral Branching (`csql iam`, `csql branch`):**
  - Role-preset Cloud SQL IAM DB provisioning (`agent-readonly`, `dev-readonly`, `app-readwrite`, `migrator`) with `--exclude-tables` and engine-level `default_transaction_read_only = on`.
  - TTL-labeled Cloud SQL Fast Clone ephemeral branches (`create`, `list`, `destroy`, `reap --dry-run`) with non-ephemeral production deletion protection.
- **Full Connectivity, Observability & Offline CI Parity:** Embedded mTLS 1.3 + IAM tunnels (`connect`, `gui`, `proxy --replica` + Prometheus `/metrics`), live DB introspection (`stat`, `top`, `schema`, `query`), 9-point `doctor`, `token`, `backup`, `ops`, and offline `emulator`.

> See **[ROADMAP.md](ROADMAP.md)** for the complete **Shipped Now (v0.3.0) vs. Roadmap** matrix.

---

## Architecture

```mermaid
flowchart LR
    Agent["AI Coding Agents (Antigravity / Claude / Cursor / Codex)"] -->|"stdio JSON-RPC 2.0 MCP or --agent"| CLI["csql Binary (Go + Embedded cloud-sql-go-connector)"]
    Dev["Developer / GitHub Actions"] --> CLI
    CLI -->|"ADC / WIF Auth"| Admin["Cloud SQL Admin API (Discovery, Doctor, Ops, Backup Guard, Fast Clone Branching)"]
    CLI -->|"mTLS 1.3 + IAM AuthN"| Tunnel["Ephemeral 127.0.0.1:PORT Loopback Tunnel"]
    Tunnel --> Guard["4-Layer Guardrail Engine (READ ONLY · EXPLAIN Cost Gate · Streaming PII Redactor · JSONL Audit)"]
    Guard --> Inspect["csql stat / top / schema / context / explain / advise / pool-audit / query"]
    Tunnel --> Shell["psql / pgcli / mysql / mycli / sqlcmd & GUI Launchers"]
    Tunnel --> Run["csql run --lint-file --wait-ops-queue --verify-backup -- prisma / alembic / flyway"]
    Tunnel --> Sidecar["csql proxy (/healthz · /readyz · /stats · /metrics + Read Replicas)"]
    Tunnel --> CloudSQL["Cloud SQL (Primary + Read Replicas + Ephemeral Clones)"]
```

---

## Command Reference (26 Commands)

### AI-Agent Core & Guardrailed MCP Server
| Command | Purpose |
| :--- | :--- |
| **`csql mcp`** | Guardrailed stdio JSON-RPC 2.0 MCP server (8 tools: `csql_schema_context`, `csql_safe_query`, `csql_explain`, `csql_health`, `csql_top_queries`, `csql_lint_migration`, `csql_backup_status`, `csql_doctor`) with `--read-only`, `--mask-pii`, `--max-cost`, and `--audit-log`. |
| **`csql context`** | Exports a token-budgeted FK-graph schema digest (`--tables`, `--from-git-diff`, `--depth`, `--format compact\|mermaid\|json`) annotated with `PII:*` column tags. |
| **`csql skill install`** | Installs ready-to-use MCP server JSON configs and `SKILL.md` / rules for `--target antigravity\|claude\|cursor\|codex`. |

### Zero-Outage DBA, Migration Safety & Performance
| Command | Purpose |
| :--- | :--- |
| **`csql lint-migration`** | Lints SQL migrations for blocking locks (`CONCURRENTLY`, `NOT VALID`, `ALTER COLUMN TYPE`, `lock_timeout`, `NOT NULL`, destructive DDL) + live table row counts & active Cloud SQL Admin operations (exit code `4` on blocking errors). |
| **`csql explain`** | Runs safe rolled-back `EXPLAIN (FORMAT JSON)` / `--analyze` (`ANALYZE, BUFFERS`), flagging large Seq Scans, external disk sorts, stale stats, and candidate `CREATE INDEX CONCURRENTLY` DDL. |
| **`csql advise`** | Correlates `pg_stat_statements` / `performance_schema`, dead-tuple bloat, and unused `0-scan` indexes into prioritized tuning SQL. |
| **`csql pool-audit`** | Calculates worst-case Cloud Run / GKE HPA fleet connection math (`--max-replicas × --pool-size` vs `max_connections`) and detects `idle in transaction` session leaks. |

### IAM Provisioning & Ephemeral Cloud SQL Branching
| Command | Purpose |
| :--- | :--- |
| **`csql iam grant\|check\|plan`** | Automates end-to-end Cloud SQL IAM DB onboarding (`agent-readonly`, `dev-readonly`, `app-readwrite`, `migrator`), `--exclude-tables`, `ALTER DEFAULT PRIVILEGES`, and PG `default_transaction_read_only = on`. |
| **`csql branch create\|list\|destroy\|reap`** | Manages TTL-labeled Cloud SQL Fast Clones (`--from`, `--ttl 4h`, `--tier`, `--point-in-time`), auto-reaps expired clones, and blocks deletion of non-ephemeral production instances. |

### Connectivity, Shells, Live Observability & Operations
| Command | Purpose |
| :--- | :--- |
| **`csql ls` / `csql inspect`** | Discover instances, IPs, IAM flags, Backup/PITR posture, replicas, CMEK keys, and DB flags. |
| **`csql connect` / `csql gui`** | Ephemeral mTLS+IAM tunnel + `psql`/`pgcli`/`mysql`/`mycli`/`sqlcmd` or **TablePlus / DBeaver / DataGrip / VS Code**. |
| **`csql query`** | One-shot SQL runner (`table\|json\|csv`) with `--read-only`, **`--mask-pii`**, `--agent`, `--max-rows`, and `--timeout`. |
| **`csql stat` / `csql top` / `csql schema`** | Live internal DB health, active queries, blocking lock chains, slow query digests, dead-tuple bloat, and unused indexes. |
| **`csql run -- <cmd>`** | Injects `DATABASE_URL` + `PG*`/`MYSQL*` with `--verify-backup`, `--take-backup`, **`--lint-file`**, and **`--wait-ops-queue`**. |
| **`csql proxy`** | Production local/sidecar TCP proxy with `--replica` round-robin failover pool and `/healthz`, `/readyz`, `/stats`, `/metrics`. |
| **`csql doctor` / `csql token`** | 9-point connectivity/IAM/TLS/backup diagnostics and short-lived IAM OAuth2 token minting. |
| **`csql backup` / `csql ops`** | Backup/PITR policy gate, on-demand snapshots, and Cloud SQL Admin operations log. |
| **`csql emulator` / `csql init` / `csql version`** | Offline Cloud SQL Admin API v1 emulator (supporting clones, patches, deletes, IAM users), `.csql.yaml` scaffolding, and build version info. |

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
# 1. Mount guardrailed MCP + Agent Skill in one command
csql skill install --target antigravity -p prod
csql mcp -p prod --read-only --mask-pii --max-cost 50000 --audit-log ./csql-mcp.jsonl

# 2. Export minimal FK-neighborhood schema context for an AI agent
csql context -p prod --from-git-diff --depth 1 --max-tokens 4000

# 3. Lint + ops-queue wait + backup-verify before applying production migrations
csql run -p prod --lint-file ./migrations/0042.sql --wait-ops-queue --verify-backup -- npx prisma migrate deploy

# 4. Run fleet connection pool math & safe EXPLAIN diagnostics
csql pool-audit -p prod --max-replicas 40 --pool-size 10 --agent
csql explain -p prod --analyze "SELECT * FROM orders WHERE tenant_id = 42 AND status = 'PENDING'"

# 5. Provision a read-only AI agent SA excluding PII tables
csql iam grant -p prod --member serviceAccount:agent@my-proj.iam.gserviceaccount.com \
  --preset agent-readonly --exclude-tables users_pii,oauth_tokens --apply

# 6. Spin up a 4-hour ephemeral Fast Clone branch for PR/agent verification
csql branch create pr-42 --from my-proj:us-central1:prod-pg --ttl 4h --tier db-custom-2-8192
csql branch reap -P my-proj --dry-run

# 7. Test everything offline with zero GCP credentials
csql emulator --bind 127.0.0.1:8099 --project-id local-dev
```

---

## Exit Codes

| Code | Meaning | `--agent` Error Code |
| :-: | :--- | :--- |
| `0` | Success | — |
| `1` | Generic CLI, config, IAM, or runtime error | `CSQL_ERR_*` (`ADC_MISSING`, `PERMISSION_DENIED`, `OP_IN_PROGRESS`, ...) |
| `2` | Pre-migration Data Protection / Backup Guard failed | `CSQL_ERR_BACKUP_POLICY_FAILED` |
| `3` | `csql doctor` reported one or more `FAIL` checks | `CSQL_ERR_DOCTOR_FAILED` |
| `4` | `csql lint-migration` / `csql run --lint-file` detected blocking lock or active-op ERRORs | `CSQL_ERR_MIGRATION_LOCK_UNSAFE` |
| `N` | Exact exit code propagated from child process in `csql run` / `csql connect` | — |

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
