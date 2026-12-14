# `csql` Capability Matrix: Shipped Now vs. Roadmap

This document cleanly separates **what `csql` delivers today** (using strictly public Cloud SQL Admin APIs, `cloud-sql-go-connector`, and direct PostgreSQL/MySQL introspection) from **longer-term engineering work** and **capabilities that require new upstream Google Cloud SQL server-side APIs**.

---

## 1. Shipped Now in `csql` v0.3.0 (Available Today)

All features below are implemented, race-tested (`go test -race -count=1 ./...`), and usable immediately against real Cloud SQL instances (or offline via `csql emulator`):

### Phase A — Agentic Core & Guardrailed MCP Server
| Capability | `csql` Command (Now) | How It Works |
| :--- | :--- | :--- |
| Guardrailed MCP Server for AI Agents | **`csql mcp`** | Zero-dependency stdio JSON-RPC 2.0 MCP server exposing 8 typed tools (`csql_schema_context`, `csql_safe_query`, `csql_explain`, `csql_health`, `csql_top_queries`, `csql_lint_migration`, `csql_backup_status`, `csql_doctor`) with 4 safety layers (`READ ONLY` tx, `EXPLAIN` cost gate, streaming PII redaction, redacted JSONL audit trail). |
| Token-Budgeted Schema Context | **`csql context`** | Extracts an undirected N-hop FK neighborhood (`--tables`, `--from-git-diff`, `--depth`) annotated with `PII:*` column hints in compact text (`~90%` smaller than `pg_dump`), Mermaid `erDiagram`, or JSON. |
| Streaming PII Redaction & Pseudonymization | **`csql query --mask-pii` / `csql mcp --mask-pii`** | Thread-safe session-stable pseudonymization (`<EMAIL_1>`, `<CARD_1>` w/ Luhn check, `<SSN_1>`, `<PHONE_1>`, `<SECRET_1>`) across both column heuristics and cell contents before results reach LLM context. |
| Agent-First CLI Mode | **Global `--agent` & `--max-tokens`** | Emits compact HTML-unescaped JSON envelopes with deterministic `CSQL_ERR_*` codes, `retryable` flags, and copy-paste self-healing `nextCommands[]`. |
| 1-Command Agent Skill Installer | **`csql skill install`** | Generates MCP JSON configs and `SKILL.md` / rules for `antigravity`, `claude`, `cursor`, and `codex`. |

### Phase B — Zero-Outage DBA & Migration Safety
| Capability | `csql` Command (Now) | How It Works |
| :--- | :--- | :--- |
| Zero-Downtime SQL Migration Linter | **`csql lint-migration`** & **`csql run --lint-file --wait-ops-queue`** | Flags `LOCK001` (`CREATE INDEX` w/o `CONCURRENTLY`), `LOCK002` (`ADD CONSTRAINT` w/o `NOT VALID`), `LOCK003` (`ALTER COLUMN TYPE`), `LOCK004` (missing `lock_timeout`), `LOCK005` (destructive DDL), `LOCK006` (`NOT NULL` / volatile `DEFAULT`), and `OPS001` (active Cloud SQL admin op collision), enriched with live row counts (exit code `4` on blocking errors). |
| Safe `EXPLAIN ANALYZE` & Index Advisor | **`csql explain`**, **`csql advise`** | Runs `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` inside a rolled-back `READ ONLY` tx, detects large Seq Scans, external disk sorts, stale statistics, supports `hypopg` simulation, and correlates slow queries + bloat + `0-scan` unused indexes. |
| Cloud Run / GKE Connection Pool Audit | **`csql pool-audit`** | Computes worst-case fleet connection math (`maxReplicas × poolSize` vs `max_connections - reserved`), recommends safe per-replica pool size, and flags long-lived `idle in transaction` session leaks. |

### Phase C — IAM Automation & Ephemeral Cloud SQL Branching
| Capability | `csql` Command (Now) | How It Works |
| :--- | :--- | :--- |
| Least-Privilege IAM DB Onboarding | **`csql iam grant\|check\|plan`** | End-to-end IAM DB user creation + role-preset SQL (`agent-readonly`, `dev-readonly`, `app-readwrite`, `migrator`), `--exclude-tables` `REVOKE`, `ALTER DEFAULT PRIVILEGES`, and PG `default_transaction_read_only = on` + `statement_timeout = '15s'`. |
| Ephemeral Cloud SQL Fast Clone Branching | **`csql branch create\|list\|destroy\|reap`** | Orchestrates TTL-labeled Cloud SQL Fast Clones (`--from`, `--ttl`, `--tier`, `--point-in-time`), pre-flights active op-queue collisions, auto-reaps expired clones, and refuses to delete non-ephemeral production instances. |

### Core Connectivity, AWS/Azure Parity & Offline CI (v0.1–v0.2)
| AWS / Azure Capability | `csql` Command (Now) | How It Works |
| :--- | :--- | :--- |
| AWS `aws rds generate-db-auth-token` / Azure token | **`csql token`** | Mints a fresh short-lived `sqlservice.login` OAuth2 token + derived PG/MySQL IAM DB username. |
| Performance Insights / Enhanced Monitoring | **`csql stat`**, **`csql top`**, **`csql schema`** | Live active queries, blocking lock chains, slow query digests, cache hit ratio, bloat ratios, and unused indexes. |
| RDS Data API / Azure `execute` (CLI) | **`csql query`** | One-shot SQL over mTLS+IAM (`table`, `json`, `csv`) with `--read-only` and `--mask-pii`. |
| RDS Events / Describe / Replica Proxy | **`csql ls`**, **`csql inspect`**, **`csql ops`**, **`csql proxy`** | Discovery, topology, Admin ops log, round-robin failover read-replica routing, and Prometheus `/metrics`. |
| Backup-Verified CI Migrations & Offline Emulator | **`csql run`**, **`csql backup`**, **`csql doctor`**, **`csql emulator`** | Pre-migration RPO/PITR guard (exit `2`), 9-point diagnostics (exit `3`), and full offline Admin API v1 emulator (supporting clones, patches, deletes, and IAM users). |

---

## 2. Next Engineering Roadmap (Phase D — Client-Side, No New Cloud API Needed)

- [ ] **Schema Drift & Safe-Migration Diff (`csql diff <envA> <envB>`)** — Structural comparison of tables, columns, constraints, and indexes across staging vs. prod profiles emitting a linted migration plan.
- [ ] **SQL Server (`go-mssqldb`) Full Introspection Parity** — Extend `stat`, `top`, `schema`, `context`, and `query` to Cloud SQL for SQL Server.
- [ ] **Cloud Logging Slow-Query & Audit Tail (`csql logs`)** — Stream Cloud SQL slow-query and error logs alongside `csql top` with `--agent` anomaly grouping.
- [ ] **Interactive Full-Screen TUI Dashboard (`csql top --tui`)** — Bubble Tea live terminal UI with keyboard-driven `EXPLAIN` drill-down and safe `pg_cancel_backend()` confirmation prompts.
- [ ] **Single-Port SQL-Aware Read/Write Splitter (`csql proxy --rw-split`)** — Protocol-aware routing of read-only queries to replicas over a single `DATABASE_URL`.
- [ ] **Built-In Transaction-Mode Connection Pooler (`csql proxy --pool-size N`)** — Lightweight sidecar multiplexing for Cloud SQL Enterprise (Standard) instances.
- [ ] **Automated Release Distribution** — Signed Homebrew tap (`brew install aBITnav/tap/csql`), Winget, Scoop, and Cosign-attested Docker images on GHCR.

---

## 3. Companion Ecosystem Repositories

- **[`aBITnav/cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Serverless HTTP / WebSocket Data API & Drizzle/Prisma Edge Driver for Cloudflare Workers, Vercel Edge, Deno, and Bun.
- **[`aBITnav/cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust (`tokio` + `rustls`) mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx`.

---

## 4. Long-Term Platform Gaps (Require Upstream Google Cloud SQL Server-Side APIs)

| Gap | AWS / Azure Reference | Why Upstream Cloud SQL API / Platform Support Is Required |
| :--- | :--- | :--- |
| **Native Managed Serverless HTTP Data API** | AWS RDS Data API | Eliminating the user-managed Cloud Run hop requires a Google-managed regional HTTPS SQL endpoint directly in front of Cloud SQL. |
| **Native Scale-to-Zero / Sub-Second Auto-Pause** | Aurora Serverless v2 / Neon | Requires storage-compute separation and control-plane instant suspend/resume. |
| **Managed Blue/Green Zero-Downtime Cutover API** | AWS RDS Blue/Green Deployments | Requires control-plane synchronized shadow cluster cloning, logical replication orchestration, and atomic endpoint swap. |
| **Server-Pushed Cluster Topology Notifications** | AWS Aurora Fast Failover | Sub-second client failover without polling requires a server-side topology push stream during primary promotion. |
| **Fine-Grained Backup Vault Immutability API** | Cross-cloud Immutable Backup APIs | Exposing full BackupDR / Vault retention-lock enforcement metadata uniformly across editions in the public `sqladmin` API. |
