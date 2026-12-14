# csql — Enterprise Zero-Config CLI for Google Cloud SQL

**Single-binary Go CLI embedding `cloud-sql-go-connector` (mTLS 1.3 + IAM AuthN) for zero-config instance discovery, 1-command DB shells & desktop GUIs, 9-point connectivity diagnostics (`csql doctor`), and backup/PITR-verified CI migrations (`csql run --verify-backup`).**

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Cloud SQL](https://img.shields.io/badge/Google%20Cloud-Cloud%20SQL-4285F4?logo=google-cloud&logoColor=white)](https://cloud.google.com/sql)

---

## Why `csql`?

Connecting to **Google Cloud SQL** securely today requires juggling too many manual steps compared to AWS SSM / Azure CLI workflows:
1. Downloading and managing background `cloud-sql-proxy` processes & port collisions on developer laptops.
2. Manually looking up `project:region:instance` strings and formatting IAM database usernames (stripping `.gserviceaccount.com` for Postgres vs. `@domain` for MySQL).
3. Debugging silent IAM, VPC/Private IP, PSC, or MySQL 8.4 / TLS connection failures with zero actionable error guidance.
4. Wiring ephemeral `DATABASE_URL` tunnels for **Prisma, Alembic, Flyway, or Liquibase** migrations in GitHub Actions — and risking destructive schema changes without verifying that **Automated Backups & Point-in-Time Recovery (PITR)** are healthy.

**`csql` eliminates all four** in a single, zero-dependency binary with Google's official `cloud.google.com/go/cloudsqlconn` embedded directly in-process.

---

## Architecture

```mermaid
flowchart LR
    Dev["Developer / GitHub Actions"] --> CLI["csql Binary (Go + Embedded cloud-sql-go-connector)"]
    CLI -->|"ADC / WIF Auth"| Admin["Cloud SQL Admin API (Discovery, Doctor, Backup Guard)"]
    CLI -->|"mTLS 1.3 + IAM AuthN"| Tunnel["Ephemeral 127.0.0.1:PORT Loopback Tunnel"]
    Tunnel --> Shell["psql / pgcli / mysql / mycli / sqlcmd"]
    Tunnel --> GUI["TablePlus / DBeaver / DataGrip / VS Code"]
    Tunnel --> Run["csql run -- prisma / alembic / flyway / app"]
    Tunnel --> Health["/healthz · /readyz · /stats (K8s Sidecar Mode)"]
    Tunnel --> CloudSQL["Cloud SQL (PostgreSQL · MySQL · SQL Server)"]
```

---

## Key Capabilities

| Command | What It Does |
| :--- | :--- |
| **`csql ls`** | Lists all Cloud SQL instances across a project with engine, state, Public/Private/PSC endpoints, IAM flag, and Backup/PITR status (`--json`, `--engine`). |
| **`csql connect`** | Opens a collision-free ephemeral mTLS+IAM tunnel, auto-formats your IAM DB username, and drops you straight into `psql`, `pgcli`, `mysql`, `mycli`, or `sqlcmd` (interactive picker when `-i` is omitted). |
| **`csql run -- <cmd>`** | Injects `DATABASE_URL`, `PG*`, and `MYSQL_*` into any migration or dev command, forwards signals, propagates the exact child exit code, and tears down cleanly. Supports **`--verify-backup`** (fails fast with exit code `2` if backups/PITR/RPO are unhealthy) and **`--take-backup`** (triggers & waits for an on-demand snapshot before migrating!). |
| **`csql doctor`** | Runs a **9-point diagnostic suite** (ADC token validity, instance state, `cloudsql.iam_authentication` flag + derived IAM user, Public/Private/PSC IP reachability, TLS posture, Backup/PITR RPO health, engine advisories like MySQL 8.4 `caching_sha2_password`, local DB binaries, and a live mTLS port-3307 dial latency probe) with exact copy-paste `gcloud` fixes. |
| **`csql gui <tool>`** | Launches **TablePlus**, **DBeaver**, **DataGrip**, or **VS Code** pre-wired to an active ephemeral tunnel. |
| **`csql proxy`** | Production local or Kubernetes sidecar proxy with graceful connection draining (`--drain-timeout`), TCP half-close support, and HTTP **`/healthz`**, **`/readyz`**, and **`/stats`** endpoints (`--health-addr :9090`). |
| **`csql backup`** | `status` (policy gate), `list` (recent runs), and `create` (trigger + wait for on-demand snapshot). |
| **`csql init`** | Scaffolds `.csql.yaml` multi-environment profiles (`dev`, `staging`, `prod`) with `protected: true` confirmation guards. |

---

## Installation

### From Source (Go 1.25+)
```bash
go install github.com/aBITnav/csql/cmd/csql@latest
```

### Build Locally
```bash
git clone https://github.com/aBITnav/csql.git
cd csql
make build
./bin/csql version
```

### Docker (Distroless Non-Root Sidecar / CI Image)
```bash
docker build -t csql:latest .
docker run --rm csql:latest --help
```

---

## Quick Start

### 1. Authenticate with GCP Application Default Credentials
```bash
gcloud auth application-default login
```

### 2. Discover Your Instances
```bash
csql ls -P my-gcp-project
```

### 3. Diagnose Connectivity Before Debugging Blindly
```bash
csql doctor -i my-gcp-project:us-central1:prod-pg --iam
```

### 4. Connect Directly with Zero Proxy Setup
```bash
# Auto-opens ephemeral mTLS+IAM tunnel & launches psql with formatted IAM username
csql connect -i my-gcp-project:us-central1:prod-pg -d orders --iam
```

### 5. Run Backup-Verified Schema Migrations (Local or CI)
```bash
# Aborts with exit code 2 if automated backups, PITR, or 24h RPO freshness fail!
csql run -i my-gcp-project:us-central1:prod-pg -d orders --iam --verify-backup -- \
  npx prisma migrate deploy

# Or trigger an on-demand pre-migration snapshot first and wait until DONE:
csql run -p prod --take-backup -- alembic upgrade head
```

### 6. Multi-Environment `.csql.yaml` Profiles
Run `csql init` to scaffold `.csql.yaml` (auto-discovered from any subdirectory; supports `${ENV_VAR}` expansion):

```yaml
version: 1
default_project: my-gcp-project
default_profile: dev

profiles:
  dev:
    instance: "my-gcp-project:us-central1:dev-pg"
    database: "app"
    iam_auth: true
    ip_type: "auto"

  prod:
    instance: "my-gcp-project:us-central1:prod-pg"
    database: "app"
    iam_auth: true
    ip_type: "private"
    protected: true # requires typing "prod" or passing --yes
    backup_policy:
      require_automated_backups: true
      require_pitr: true
      max_backup_age: "12h"
```

---

## Reusable GitHub Action (`action.yml`)

Run secure, backup-verified migrations from GitHub Actions using Workload Identity Federation — zero static JSON keys, zero manual proxy containers:

```yaml
- uses: google-github-actions/auth@v2
  with:
    workload_identity_provider: ${{ secrets.WIF_PROVIDER }}
    service_account: ${{ secrets.MIGRATOR_SA }}

- name: Run backup-verified Prisma migration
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
| `1` | Generic CLI, configuration, or runtime error |
| `2` | Pre-migration Data Protection / Backup Guard failed (`--verify-backup` or `csql backup status`) |
| `3` | `csql doctor` reported one or more `FAIL` checks |
| `N` | Exact exit code propagated from child process in `csql run` / `csql connect` |

---

## Development & Testing

Every internal package uses clean dependency injection (`AdminClient`, `tunnel.DialFunc`) so the entire codebase runs deterministically under Go's race detector with zero cloud flakiness:

```bash
make vet
make test-race
make cover
```

---

## Companion Projects in the Cloud SQL Open-Source DevKit

- **[`cloudsql-edge`](https://github.com/aBITnav/cloudsql-edge)** — Serverless HTTP Data API & Drizzle/Prisma Edge Driver for Cloud SQL.
- **[`cloud-sql-rust-connector`](https://github.com/aBITnav/cloud-sql-rust-connector)** — Native async Rust mTLS 1.3 + IAM connector crate for `tokio-postgres` and `sqlx`.

## Clean-Room & Disclaimer

`csql` is an independent open-source project built strictly against publicly documented Google Cloud SQL Admin APIs and the official open-source `cloud-sql-go-connector`. It is not an officially supported Google Cloud product.

## License

MIT — see [LICENSE](LICENSE).
