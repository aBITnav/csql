# `csql` Capability Matrix: Shipped Now vs. Roadmap

This document cleanly separates **what `csql` delivers today** (using strictly public Cloud SQL Admin APIs, `cloud-sql-go-connector`, and direct PostgreSQL/MySQL introspection) from **longer-term engineering work** and **capabilities that require new upstream Google Cloud SQL server-side APIs**.

---

## 1. Shipped Now in `csql` v0.2.0 (Available Today)

All features below are implemented, race-tested (`go test -race ./...`), and usable immediately against real Cloud SQL instances (or offline via `csql emulator`):

| AWS / Azure Capability | `csql` Command (Now) | How It Works |
| :--- | :--- | :--- |
| AWS `aws rds generate-db-auth-token` / Azure `az account get-access-token` | **`csql token`** | Mints a fresh short-lived `sqlservice.login` OAuth2 token + derived PG/MySQL IAM DB username (`--raw` for shell piping, `--json` for scripts). |
| AWS Performance Insights / Azure Query Performance Insight (Live Activity) | **`csql top`** | Streams live active queries (`pg_stat_activity` / `PROCESSLIST`), **blocking lock chains** (`pg_blocking_pids` / `data_lock_waits`), and **top slow query digests** (`pg_stat_statements` / `events_statements_summary_by_digest`) with `--watch 2s`. |
| AWS RDS Enhanced Monitoring / Azure DB Health | **`csql stat`** | Inspects internal DB uptime, connection pool utilization (`active`, `idle`, `idle-in-tx`, `% of max_connections`), buffer cache hit ratio, DB size, lock waiters, and replication lag (`--watch`). |
| DBA Schema & Bloat Audit | **`csql schema`** | Reports largest tables, live rows vs. **dead tuples / bloat ratio** (`pg_stat_user_tables`), index sizes, and **unused non-unique indexes (`0 scans`)**. |
| AWS RDS Data API / Azure `az postgres flexible-server execute` (CLI) | **`csql query`** | Executes one-shot SQL over embedded mTLS+IAM with **Table, JSON, or RFC 4180 CSV** output, server-side **`--read-only`** transactions (default on `protected` profiles), `--file`, `--max-rows`, and `--timeout`. |
| AWS RDS Events / Describe DB Instance | **`csql ops`** & **`csql inspect`** | Lists Cloud SQL Admin operations (failovers, backups, patches, maintenance) and inspects full topology (Primary, Read Replicas, HA, CMEK KMS key, disk auto-resize, maintenance window, DB flags). |
| AWS Advanced Driver Read-Replica Routing + RDS Proxy Probes | **`csql proxy --replica ... --health-addr :9090`** | Runs primary write listener + round-robin health-checked read-replica pool port with automatic failover across replicas, plus HTTP `/healthz`, `/readyz`, `/stats`, and **Prometheus `/metrics`**. |
| AWS SSM + Azure CLI Connect + VS Code / GUI DX | **`csql ls`**, **`csql connect`**, **`csql gui`** | Auto-discovers instances, opens collision-free ephemeral mTLS+IAM tunnels, formats IAM usernames, and launches `psql`/`mysql`/`pgcli`/`mycli`/`sqlcmd` or **TablePlus / DBeaver / DataGrip / VS Code**. |
| CI/CD Secure Migrations + Unique Data Protection Guard | **`csql run --verify-backup` / `--take-backup`** | Injects `DATABASE_URL` + `PG*`/`MYSQL*` into any migration command (`prisma`, `alembic`, `flyway`) and verifies Automated Backups, PITR, and RPO freshness first (exit code `2` if unsafe). Also ships as a reusable **GitHub Action (`action.yml`)**. |
| Connectivity Troubleshooting | **`csql doctor`** | 9-point diagnostic suite (ADC token, instance state, `cloudsql.iam_authentication` flag, Public/Private/PSC routing, TLS posture, Backup/PITR health, MySQL 8.4/PG advisories, local clients, live mTLS dial latency probe) with copy-paste `gcloud` fixes. |
| AWS LocalStack / Azure Azurite Offline CI Testing | **`csql emulator`** | Built-in offline Cloud SQL Admin API v1 emulator (`instances`, `backupRuns`, `operations`) so teams can run `csql` CI pipelines with zero GCP credentials. |

---

## 2. Near-Term Engineering Roadmap (Client-Side — No New Cloud API Needed)

These are larger client-side engineering efforts planned for `csql` v0.3–v1.0:

- [ ] **Interactive Full-Screen TUI Dashboard (`csql top --tui`)** — Bubble Tea live terminal UI with keyboard-driven query inspection, `EXPLAIN (ANALYZE, BUFFERS)` drill-down, and safe `pg_cancel_backend()` confirmation prompts.
- [ ] **SQL Server (`go-mssqldb`) Full Introspection Parity** — Extend `csql stat`, `csql top` (`sys.dm_exec_requests` / `sys.dm_os_waiting_tasks`), `csql schema`, and `csql query` to SQL Server instances.
- [ ] **Single-Port SQL-Aware Read/Write Splitter (`csql proxy --rw-split`)** — Lightweight PostgreSQL/MySQL protocol parser that inspects top-level statements (`SELECT` outside explicit `BEGIN` transactions vs. writes/DDL) to split reads onto replicas over a single application `DATABASE_URL`.
- [ ] **Built-In Transaction-Mode Connection Pooler (`csql proxy --pool-size N`)** — Lightweight client/sidecar multiplexing for Cloud SQL Enterprise (Standard) instances that do not have Enterprise Plus Managed Connection Pooling.
- [ ] **Cloud Logging Slow-Query & Audit Tail (`csql logs`)** — Stream Cloud SQL slow-query logs and PostgreSQL/MySQL error logs from Google Cloud Logging directly alongside `csql top`.
- [ ] **Schema Drift & Safe-Migration Linter (`csql diff` / `csql lint`)** — Compare table/index schemas between `staging` and `prod` profiles and flag lock-heavy DDL (`ALTER TABLE ... ADD COLUMN ... DEFAULT`, non-`CONCURRENTLY` index builds) before running `csql run`.
- [ ] **Automated Release Distribution** — Signed Homebrew tap (`brew install aBITnav/tap/csql`), Winget, Scoop, and Cosign-attested Docker images on GHCR.

---

## 3. Companion Ecosystem Repositories (Longer-Term Multi-Runtime Work)

Capabilities that belong in dedicated companion libraries/gateways rather than inside the CLI binary:

- **[`aBITnav/cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Open-source Cloud Run **Serverless HTTP / WebSocket Data API** + zero-Node-dependency TypeScript SDK (`@cloudsql/edge`, Drizzle ORM driver, Prisma Driver Adapter) for Cloudflare Workers, Vercel Edge, Deno, and Bun.
- **[`aBITnav/cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust (`tokio` + `rustls`) mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx` (bringing Rust to parity with Google's official Go, Python, Java, and Node.js connectors).

---

## 4. Long-Term Platform Gaps (Require Upstream Google Cloud SQL Server-Side APIs)

These AWS/Azure features **cannot** be fully replicated purely on the client side and require new managed control-plane or data-plane APIs from Google Cloud SQL itself:

| Gap | AWS / Azure Reference | Why Upstream Cloud SQL API / Platform Support Is Required |
| :--- | :--- | :--- |
| **Native Managed Serverless HTTP Data API** | AWS RDS Data API | Eliminating the user-managed Cloud Run hop requires a Google-managed regional HTTPS SQL endpoint directly in front of Cloud SQL. |
| **Native Scale-to-Zero / Sub-Second Auto-Pause** | Aurora Serverless v2 / Neon | Requires storage-compute separation and control-plane instant suspend/resume (cannot be simulated by a CLI). |
| **Managed Blue/Green Zero-Downtime Cutover API** | AWS RDS Blue/Green Deployments | Requires control-plane synchronized shadow cluster cloning, logical replication orchestration, and atomic DNS/endpoint swap for major-version upgrades. |
| **Server-Pushed Cluster Topology Notifications** | AWS Aurora Fast Failover (`aurora_replica_status`) | Sub-second client-side failover without polling requires a server-side topology push stream or low-latency metadata endpoint during primary promotion. |
| **Fine-Grained Backup Vault Immutability / Retention-Lock Inspection** | Cross-cloud Immutable Backup APIs | Exposing full BackupDR / Vault retention-lock enforcement metadata uniformly across all editions in the public `sqladmin` API would let `csql run --verify-backup` also assert immutability locks before migrations. |
