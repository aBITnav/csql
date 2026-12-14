# `csql` Capability Matrix: Shipped Now (v1.0.0 — Phases A, B, C & D Complete) vs. Upstream Cloud SQL Platform Gaps

This document summarizes **every client-side capability shipped in `csql` v1.0.0** (built strictly against public Cloud SQL Admin APIs, Cloud Logging REST v2, `cloud-sql-go-connector`, and standard PostgreSQL/MySQL/SQL Server drivers) alongside the **upstream server-side Cloud SQL APIs** required to close remaining platform-level gaps.

---

## 1. Shipped Now in `csql` v1.0.0 (All Phases A–D Complete)

Every package below is verified with `go vet ./...` and `go test -race -count=1 ./...` across all **25 packages**:

### Phase A — Agentic Core & Guardrailed MCP Server
- [x] **`csql mcp`**: Zero-dependency stdio JSON-RPC 2.0 MCP server (8 typed Cloud SQL tools, server-side `READ ONLY` + comment/CTE guard, `EXPLAIN` cost gate, streaming PII redaction, redacted JSONL audit log).
- [x] **`csql context`**: Undirected N-hop FK-graph schema packager (`--tables`, `--from-git-diff`, `--depth`, `--max-tokens`, `PII:*` tags, compact/Mermaid/JSON).
- [x] **Streaming PII Redaction (`--mask-pii`)**: Thread-safe deterministic session pseudonymization (`<EMAIL_1>`, Luhn-verified `<CARD_1>`, `<SSN_1>`, `<PHONE_1>`, JWT & cloud API keys `<SECRET_1>`).
- [x] **Global `--agent` & `--max-tokens` Mode**: Compact HTML-unescaped JSON envelopes with deterministic `CSQL_ERR_*` codes, `retryable` flags, and self-healing `nextCommands[]`.
- [x] **`csql skill install`**: 1-command MCP & `SKILL.md` / rules installer for `antigravity`, `claude`, `cursor`, and `codex`.

### Phase B — Zero-Outage DBA & Migration Safety
- [x] **`csql lint-migration` & `csql run --lint-file --wait-ops-queue`**: Static + live-table-size zero-downtime DDL linter (`LOCK001`–`LOCK006` + `OPS001`, exit code `4`).
- [x] **`csql explain` & `csql advise --hypopg`**: Safe rolled-back `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)`, candidate `CREATE INDEX CONCURRENTLY` extraction, `hypopg` simulation, and bloat/unused-index correlation.
- [x] **`csql pool-audit`**: Cloud Run / GKE worst-case fleet connection math and `idle in transaction` leak detection.

### Phase C — IAM Automation & Ephemeral Cloud SQL Branching
- [x] **`csql iam grant|check|plan`**: Least-privilege role presets (`agent-readonly`, `dev-readonly`, `app-readwrite`, `migrator`), `--exclude-tables` `REVOKE`, `ALTER DEFAULT PRIVILEGES`, and PG `default_transaction_read_only = on`.
- [x] **`csql branch create|list|destroy|reap`**: TTL-labeled Cloud SQL Fast Clone branching (`--ttl`, `--tier`, `--pitr`, `--sanitize-sql`), active op-queue pre-flight, auto-reaping, and non-ephemeral production deletion protection.

### Phase D — Enterprise Parity, TUI, Drift, Logs & v1.0.0 Distribution
- [x] **`csql diff`**: Cross-environment schema drift comparator emitting pre-linted zero-downtime migration SQL (`--strict` exit code `5`).
- [x] **SQL Server (`go-mssqldb`) Full Introspection Parity**: Full `Health`, `ActiveQueries`, `Locks`, `SlowQueries`, `SchemaStats`, `ExecuteQuery`, and `schema.LoadLiveTables` support for Cloud SQL for SQL Server alongside PostgreSQL and MySQL.
- [x] **SQL-Aware Read/Write Splitter & Bounded Connection Pooler (`csql proxy --rw-split --pool-size N --pool-wait 5s`)**: PostgreSQL v3 & MySQL `COM_QUERY` classifier + session transaction pinner + bounded pool semaphore with Prometheus `/metrics`.
- [x] **`csql logs`**: Google Cloud Logging v2 REST tail with automatic anomaly clustering (`TOO_MANY_CLIENTS`, `DEADLOCK_DETECTED`, `LOCK_OR_STMT_TIMEOUT`, `SLOW_QUERY_LOG`, `AUTH_OR_IAM_FAILURE`) and offline `csql emulator` support.
- [x] **Interactive Full-Screen DBA Dashboard (`csql top --tui`)**: Keyboard-driven tabs (`1/2/3`), `j/k` navigation, `e` `EXPLAIN` drill-down, and `c` query cancel with explicit `y/N` confirmation.
- [x] **Release & Docs Distribution**: `.goreleaser.yaml` (macOS/Linux/Windows `amd64/arm64`, SHA256, Cosign, Homebrew tap, Scoop bucket), distroless multi-stage `Dockerfile`, and interactive GitHub Pages documentation site (`docs/index.html`).

---

## 2. Companion Ecosystem Repositories

- **[`aBITnav/cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Open-source Cloud Run **Serverless HTTP / WebSocket Data API** + zero-Node-dependency TypeScript SDK (`@cloudsql/edge`, Drizzle ORM driver, Prisma Driver Adapter).
- **[`aBITnav/cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust (`tokio` + `rustls`) mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx`.

---

## 3. Long-Term Platform Gaps (Require Upstream Google Cloud SQL Server-Side APIs)

| Gap | AWS / Azure Reference | Why Upstream Cloud SQL API / Platform Support Is Required |
| :--- | :--- | :--- |
| **Native Managed Serverless HTTP Data API** | AWS RDS Data API | Eliminating the user-managed Cloud Run hop requires a Google-managed regional HTTPS SQL endpoint directly in front of Cloud SQL. |
| **Native Scale-to-Zero / Sub-Second Auto-Pause** | Aurora Serverless v2 / Neon | Requires storage-compute separation and control-plane instant suspend/resume. |
| **Managed Blue/Green Zero-Downtime Cutover API** | AWS RDS Blue/Green Deployments | Requires control-plane synchronized shadow cluster cloning, logical replication orchestration, and atomic DNS/endpoint swap. |
| **Server-Pushed Cluster Topology Notifications** | AWS Aurora Fast Failover | Sub-second client-side failover without polling requires a server-side topology push stream during primary promotion. |
| **Fine-Grained Backup Vault Immutability API** | Cross-cloud Immutable Backup APIs | Exposing full BackupDR / Vault retention-lock enforcement metadata uniformly across editions in the public `sqladmin` API. |
