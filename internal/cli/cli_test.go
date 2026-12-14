package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/logs"
	"github.com/aBITnav/csql/internal/runner"
	"github.com/aBITnav/csql/internal/schema"
)

type fakeLogClient struct{}

func (f *fakeLogClient) List(_ context.Context, _ logs.QueryOptions) ([]logs.Entry, string, error) {
	return []logs.Entry{
		{Timestamp: time.Now().UTC(), Severity: "ERROR", Message: "FATAL: sorry, too many clients already"},
		{Timestamp: time.Now().UTC(), Severity: "WARNING", Message: "LOG: duration: 1520.0 ms statement: SELECT * FROM orders"},
	}, `resource.type="cloudsql_database"`, nil
}

type cliMockAdmin struct {
	instances []gcp.InstanceInfo
	backups   []gcp.BackupInfo
	ident     gcp.IdentityInfo
}

func (m *cliMockAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return m.instances, nil
}
func (m *cliMockAdmin) GetInstance(_ context.Context, cn instance.ConnectionName) (gcp.InstanceInfo, error) {
	for _, inst := range m.instances {
		if inst.ConnectionName == cn.String() {
			return inst, nil
		}
	}
	return gcp.InstanceInfo{}, errors.New("instance not found")
}
func (m *cliMockAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return m.backups, nil
}
func (m *cliMockAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	now := time.Now().UTC()
	return []gcp.OperationInfo{
		{Name: "op-failover-1", OperationType: "BACKUP_VOLUME", Status: "DONE", InsertTime: now.Add(-time.Hour), StartTime: now.Add(-time.Hour), EndTime: now.Add(-58 * time.Minute), User: "engineer@example.com"},
	}, nil
}
func (m *cliMockAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{
		AccessToken: "ya29.mock-iam-login-token",
		TokenType:   "Bearer",
		Expiry:      time.Now().UTC().Add(55 * time.Minute),
		Principal:   "app-sa@acme-proj.iam.gserviceaccount.com",
	}, nil
}

type fakeInspector struct{}

func (f *fakeInspector) Health(context.Context) (dbinspect.DBHealth, error) {
	return dbinspect.DBHealth{
		Engine:            instance.EnginePostgres,
		ServerVersion:     "16.4",
		CurrentDatabase:   "orders",
		UptimeSeconds:     86400,
		MaxConnections:    200,
		TotalConnections:  42,
		ActiveConnections: 5,
		IdleConnections:   36,
		IdleInTx:          1,
		ConnectionPct:     21.0,
		CacheHitRatioPct:  99.82,
		DatabaseSizeHuman: "1.4 GiB",
		CollectedAt:       time.Now().UTC(),
	}, nil
}
func (f *fakeInspector) ActiveQueries(context.Context, int, bool) ([]dbinspect.ActiveQuery, error) {
	return []dbinspect.ActiveQuery{
		{PID: "4210", User: "app", Database: "orders", State: "active", DurationSec: 1.42, Query: "SELECT * FROM orders WHERE status = 'PENDING'"},
	}, nil
}
func (f *fakeInspector) Locks(context.Context) ([]dbinspect.LockContention, error) {
	return []dbinspect.LockContention{
		{BlockedPID: "4211", BlockingPID: "4210", WaitSeconds: 4.2, BlockedQuery: "UPDATE orders SET status='PAID'", BlockingQuery: "ALTER TABLE orders ADD COLUMN note text"},
	}, nil
}
func (f *fakeInspector) SlowQueries(context.Context, int) ([]dbinspect.SlowQuery, string, error) {
	return []dbinspect.SlowQuery{
		{Query: "SELECT * FROM orders WHERE user_id = $1", Calls: 1200, TotalTimeMs: 4520.5, MeanTimeMs: 3.77, Rows: 9600},
	}, "", nil
}
func (f *fakeInspector) SchemaStats(context.Context, int) (dbinspect.SchemaSnapshot, error) {
	return dbinspect.SchemaSnapshot{
		Engine:   instance.EnginePostgres,
		Database: "orders",
		Tables: []dbinspect.TableStat{
			{Schema: "public", Table: "orders", LiveRows: 125000, DeadRows: 3200, DeadRatioPct: 2.5, TotalHuman: "412.0 MiB", IndexHuman: "84.0 MiB"},
		},
		UnusedIndexes: []dbinspect.UnusedIndex{
			{Schema: "public", Table: "orders", Index: "idx_orders_legacy", Scans: 0, SizeHuman: "22.5 MiB"},
		},
	}, nil
}
func (f *fakeInspector) ExecuteQuery(_ context.Context, _ string, opts dbinspect.QueryOptions) (dbinspect.QueryResult, error) {
	return dbinspect.QueryResult{
		Columns:    []string{"version", "count", "customer_email"},
		Rows:       [][]string{{"PostgreSQL 16.4", "125000", "alice@example.com"}},
		RowCount:   1,
		DurationMs: 2.34,
		ReadOnly:   opts.ReadOnly,
	}, nil
}
func (f *fakeInspector) Close() error { return nil }
func (m *cliMockAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-cli-1", Status: "DONE"}, nil
}
func (m *cliMockAdmin) CloneInstance(_ context.Context, src instance.ConnectionName, req gcp.CloneRequest) (gcp.OperationInfo, error) {
	for _, inst := range m.instances {
		if inst.ConnectionName == src.String() {
			cp := inst
			cp.Name = req.DestinationName
			cp.ConnectionName = src.Project + ":" + src.Region + ":" + req.DestinationName
			cp.Labels = map[string]string{}
			m.instances = append(m.instances, cp)
			return gcp.OperationInfo{Name: "op-clone-1", Status: "DONE"}, nil
		}
	}
	return gcp.OperationInfo{}, errors.New("source instance not found")
}
func (m *cliMockAdmin) PatchInstance(_ context.Context, cn instance.ConnectionName, tier string, labels map[string]string) (gcp.OperationInfo, error) {
	for i := range m.instances {
		if m.instances[i].ConnectionName == cn.String() {
			if tier != "" {
				m.instances[i].Tier = tier
			}
			if m.instances[i].Labels == nil {
				m.instances[i].Labels = map[string]string{}
			}
			for k, v := range labels {
				m.instances[i].Labels[k] = v
			}
			return gcp.OperationInfo{Name: "op-patch-1", Status: "DONE"}, nil
		}
	}
	return gcp.OperationInfo{}, errors.New("instance not found")
}
func (m *cliMockAdmin) DeleteInstance(_ context.Context, cn instance.ConnectionName) (gcp.OperationInfo, error) {
	for i := range m.instances {
		if m.instances[i].ConnectionName == cn.String() {
			m.instances = append(m.instances[:i], m.instances[i+1:]...)
			return gcp.OperationInfo{Name: "op-del-1", Status: "DONE"}, nil
		}
	}
	return gcp.OperationInfo{}, errors.New("instance not found")
}
func (m *cliMockAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-user-1", Status: "DONE"}, nil
}
func (m *cliMockAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-cli-1", Status: "DONE"}, nil
}
func (m *cliMockAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return m.ident, nil
}

func newTestMock() *cliMockAdmin {
	now := time.Now().UTC()
	return &cliMockAdmin{
		ident: gcp.IdentityInfo{
			Principal:   "engineer@example.com",
			Source:      "adc",
			TokenValid:  true,
			TokenExpiry: now.Add(time.Hour),
		},
		instances: []gcp.InstanceInfo{
			{
				ConnectionName:  "acme-proj:us-central1:prod-pg",
				Project:         "acme-proj",
				Region:          "us-central1",
				Name:            "prod-pg",
				DatabaseVersion: "POSTGRES_16",
				Engine:          instance.EnginePostgres,
				State:           "RUNNABLE",
				Tier:            "db-custom-4-16384",
				PublicIP:        "34.10.20.30",
				PrivateIP:       "10.1.0.4",
				RequireSSL:      true,
				IAMAuthEnabled:  true,
				BackupsEnabled:  true,
				PITREnabled:     true,
			},
		},
		backups: []gcp.BackupInfo{
			{ID: 77, Status: "SUCCESSFUL", Type: "AUTOMATED", EndTime: now.Add(-1 * time.Hour)},
		},
	}
}

func TestCLIEndToEndCommands(t *testing.T) {
	mock := newTestMock()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	runCmdWithStdin := func(stdin string, args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		root := NewRootCmd(Deps{
			AdminFactory: func(context.Context) (gcp.AdminClient, error) { return mock, nil },
			InspectorFactory: func(context.Context, dbinspect.OpenParams) (dbinspect.Inspector, error) {
				return &fakeInspector{}, nil
			},
			SchemaFn: func(context.Context) ([]schema.TableDef, error) {
				return []schema.TableDef{
					{
						Schema: "public", Name: "users", ApproxRows: 50000, SizeHuman: "20 MiB",
						Columns: []schema.ColumnDef{
							{Name: "id", Type: "bigint", PrimaryKey: true},
							{Name: "email", Type: "text", PII: "EMAIL"},
						},
					},
					{
						Schema: "public", Name: "orders", ApproxRows: 500000, SizeHuman: "412 MiB",
						Columns: []schema.ColumnDef{
							{Name: "id", Type: "bigint", PrimaryKey: true},
							{Name: "user_id", Type: "bigint", ForeignKey: "users.id"},
							{Name: "status", Type: "text"},
						},
					},
				}, nil
			},
			SchemaByTargetFn: func(_ context.Context, target string) ([]schema.TableDef, error) {
				if target == "staging" {
					return []schema.TableDef{
						{
							Schema: "public", Name: "orders", ApproxRows: 1000,
							Columns: []schema.ColumnDef{
								{Name: "id", Type: "bigint", PrimaryKey: true},
								{Name: "status", Type: "text", Nullable: false},
								{Name: "currency", Type: "text", Nullable: true},
							},
						},
					}, nil
				}
				return []schema.TableDef{
					{
						Schema: "public", Name: "orders", ApproxRows: 500000,
						Columns: []schema.ColumnDef{
							{Name: "id", Type: "bigint", PrimaryKey: true},
							{Name: "status", Type: "text", Nullable: false},
						},
					},
				}, nil
			},
			LogClient: &fakeLogClient{},
			ExplainFn: func(context.Context, string, bool) (explain.Report, error) {
				return explain.Report{
					Engine:           instance.EnginePostgres,
					Analyzed:         true,
					TotalCost:        12500.5,
					ExecutionTimeMs:  340.2,
					HasLargeSeqScan:  true,
					CandidateIndexes: []string{"CREATE INDEX CONCURRENTLY idx_orders_status ON orders (status);"},
					Issues: []explain.Issue{
						{Code: "SEQ_SCAN_LARGE_TABLE", Severity: "HIGH", Relation: "orders", Message: "Seq Scan on orders", Recommendation: "Add index on status"},
					},
				}, nil
			},
			DialOverride: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", ln.Addr().String())
			},
			Stdin:  strings.NewReader(stdin),
			Stdout: &stdout,
			Stderr: &stderr,
		})
		root.SetArgs(args)
		err := root.ExecuteContext(context.Background())
		return stdout.String(), stderr.String(), err
	}
	runCmd := func(args ...string) (string, string, error) {
		return runCmdWithStdin("", args...)
	}

	// 1. csql ls --json
	out, _, err := runCmd("ls", "-P", "acme-proj", "--json")
	if err != nil {
		t.Fatalf("csql ls failed: %v", err)
	}
	var list []gcp.InstanceInfo
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 {
		t.Fatalf("expected 1 instance JSON, got %q err=%v", out, err)
	}

	// 2. csql doctor --json
	out, _, err = runCmd("doctor", "-i", "acme-proj:us-central1:prod-pg", "--iam", "--json")
	if err != nil {
		t.Fatalf("csql doctor failed: %v\noutput=%s", err, out)
	}
	if !strings.Contains(out, `"healthy": true`) {
		t.Fatalf("expected healthy doctor output: %s", out)
	}

	// 3. csql backup status
	out, _, err = runCmd("backup", "status", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil {
		t.Fatalf("csql backup status failed: %v", err)
	}
	if !strings.Contains(out, "[PASS] Point-in-Time Recovery") {
		t.Fatalf("unexpected backup status output: %s", out)
	}

	// 4. csql run --verify-backup -- /bin/sh -c 'echo $DATABASE_URL'
	out, _, err = runCmd("run", "-i", "acme-proj:us-central1:prod-pg", "--iam", "--verify-backup", "--", "/bin/sh", "-c", "printf '%s' \"$DATABASE_URL\"")
	if err != nil {
		t.Fatalf("csql run failed: %v", err)
	}
	if !strings.HasPrefix(out, "postgresql://engineer%40example.com@127.0.0.1:") {
		t.Fatalf("unexpected DATABASE_URL from csql run: %q", out)
	}

	// 5. csql init writes a valid .csql.yaml
	tmpCfg := filepath.Join(t.TempDir(), ".csql.yaml")
	_, _, err = runCmd("init", "-P", "acme-proj", "-o", tmpCfg)
	if err != nil {
		t.Fatalf("csql init failed: %v", err)
	}
	if _, err := os.Stat(tmpCfg); err != nil {
		t.Fatalf("expected %s to exist: %v", tmpCfg, err)
	}

	// 6. csql token --raw & --json
	out, _, err = runCmd("token", "--raw")
	if err != nil || out != "ya29.mock-iam-login-token" {
		t.Fatalf("csql token --raw failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("token", "--json")
	if err != nil || !strings.Contains(out, `"postgresUser": "app-sa@acme-proj.iam"`) {
		t.Fatalf("csql token --json failed: out=%q err=%v", out, err)
	}

	// 7. csql ops & csql inspect
	out, _, err = runCmd("ops", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "op-failover-1") {
		t.Fatalf("csql ops failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("inspect", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "POSTGRES_16") {
		t.Fatalf("csql inspect failed: out=%q err=%v", out, err)
	}

	// 8. csql query (CSV + JSON), csql stat, csql top, csql schema
	out, _, err = runCmd("query", "-i", "acme-proj:us-central1:prod-pg", "--read-only", "--format", "csv", "SELECT version(), count(*) FROM orders")
	if err != nil || !strings.Contains(out, "PostgreSQL 16.4,125000") {
		t.Fatalf("csql query csv failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("stat", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "99.82%") {
		t.Fatalf("csql stat failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("top", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "Lock Contention Chains") || !strings.Contains(out, "Top Slow Query Digests") {
		t.Fatalf("csql top failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("schema", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "idx_orders_legacy") {
		t.Fatalf("csql schema failed: out=%q err=%v", out, err)
	}

	// 9. Phase A: context (compact & mermaid), query --mask-pii --agent, skill install, mcp stdio
	out, _, err = runCmd("context", "-i", "acme-proj:us-central1:prod-pg", "--tables", "orders", "--depth", "1")
	if err != nil || !strings.Contains(out, "PII:EMAIL") || !strings.Contains(out, "FK->users.id") {
		t.Fatalf("csql context compact failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("context", "-i", "acme-proj:us-central1:prod-pg", "--tables", "orders", "--format", "mermaid")
	if err != nil || !strings.Contains(out, "erDiagram") {
		t.Fatalf("csql context mermaid failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("query", "-i", "acme-proj:us-central1:prod-pg", "--mask-pii", "--agent", "SELECT * FROM orders")
	if err != nil || strings.Contains(out, "alice@example.com") || !strings.Contains(out, "<EMAIL_1>") {
		t.Fatalf("csql query --mask-pii --agent failed: out=%q err=%v", out, err)
	}
	skillDir := t.TempDir()
	out, _, err = runCmd("skill", "install", "--target", "antigravity", "--dir", skillDir, "--agent")
	if err != nil || !strings.Contains(out, "SKILL.md") {
		t.Fatalf("csql skill install failed: out=%q err=%v", out, err)
	}
	mcpReq := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n"
	out, _, err = runCmdWithStdin(mcpReq, "mcp", "-i", "acme-proj:us-central1:prod-pg", "--read-only", "--mask-pii")
	if err != nil || !strings.Contains(out, "csql_safe_query") {
		t.Fatalf("csql mcp stdio failed: out=%q err=%v", out, err)
	}

	// 10. Phase B: lint-migration (exit 4 on unsafe, 0 on safe), run --lint-file, explain, advise, pool-audit
	unsafeFile := filepath.Join(t.TempDir(), "unsafe.sql")
	_ = os.WriteFile(unsafeFile, []byte("CREATE INDEX idx_bad ON orders (status);"), 0o644)
	_, _, err = runCmd("lint-migration", "-i", "acme-proj:us-central1:prod-pg", unsafeFile)
	var lintErr *ExitError
	if !errors.As(err, &lintErr) || lintErr.Code != ExitCodeLintFailed {
		t.Fatalf("expected ExitCodeLintFailed (4), got %v", err)
	}
	_, _, err = runCmd("run", "-i", "acme-proj:us-central1:prod-pg", "--lint-file", unsafeFile, "--", "/bin/echo", "NO")
	if !errors.As(err, &lintErr) || lintErr.Code != ExitCodeLintFailed {
		t.Fatalf("expected csql run --lint-file exit code 4, got %v", err)
	}
	safeFile := filepath.Join(t.TempDir(), "safe.sql")
	_ = os.WriteFile(safeFile, []byte("SET lock_timeout = '3s';\nCREATE INDEX CONCURRENTLY idx_ok ON orders (status);"), 0o644)
	out, _, err = runCmd("lint-migration", "-i", "acme-proj:us-central1:prod-pg", safeFile, "--agent")
	if err != nil || !strings.Contains(out, `"safe":true`) {
		t.Fatalf("safe lint-migration failed: out=%q err=%v", out, err)
	}

	out, _, err = runCmd("explain", "-i", "acme-proj:us-central1:prod-pg", "SELECT * FROM orders WHERE status = 'PENDING'")
	if err != nil || !strings.Contains(out, "SEQ_SCAN_LARGE_TABLE") || !strings.Contains(out, "CREATE INDEX CONCURRENTLY") {
		t.Fatalf("csql explain failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("advise", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil || !strings.Contains(out, "DROP INDEX CONCURRENTLY") {
		t.Fatalf("csql advise failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("pool-audit", "-i", "acme-proj:us-central1:prod-pg", "--max-replicas", "30", "--pool-size", "10", "--agent")
	if err != nil || !strings.Contains(out, `"status":"CRITICAL"`) {
		t.Fatalf("csql pool-audit failed: out=%q err=%v", out, err)
	}

	// 11. Phase C: iam grant & branch create -> list -> reap -> destroy
	out, _, err = runCmd("iam", "grant", "-i", "acme-proj:us-central1:prod-pg", "--member", "serviceAccount:bot@acme-proj.iam.gserviceaccount.com", "--preset", "agent-readonly", "--exclude-tables", "users_pii", "--agent")
	if err != nil || !strings.Contains(out, "default_transaction_read_only = on") {
		t.Fatalf("csql iam grant failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("branch", "create", "pr-42", "--from", "acme-proj:us-central1:prod-pg", "--ttl", "2h", "--tier", "db-custom-2-8192", "--agent")
	if err != nil || !strings.Contains(out, "csql-br-pr-42") {
		t.Fatalf("csql branch create failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("branch", "list", "-P", "acme-proj", "--agent")
	if err != nil || !strings.Contains(out, "pr-42") {
		t.Fatalf("csql branch list failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmd("branch", "destroy", "pr-42", "-P", "acme-proj", "--yes", "--agent")
	if err != nil || !strings.Contains(out, "csql-br-pr-42") {
		t.Fatalf("csql branch destroy failed: out=%q err=%v", out, err)
	}

	// 12. Phase D: csql diff (--format sql & --strict exit 5), csql logs (--agent anomalies), csql top --tui
	out, _, err = runCmd("diff", "--from", "staging", "--to", "prod", "--format", "sql")
	if err != nil || !strings.Contains(out, "ADD COLUMN currency") || !strings.Contains(out, "SET lock_timeout = '3s';") {
		t.Fatalf("csql diff --format sql failed: out=%q err=%v", out, err)
	}
	_, _, err = runCmd("diff", "--from", "staging", "--to", "prod", "--strict", "--agent")
	var driftErr *ExitError
	if !errors.As(err, &driftErr) || driftErr.Code != ExitCodeDriftDetected {
		t.Fatalf("expected ExitCodeDriftDetected (5), got %v", err)
	}
	out, _, err = runCmd("logs", "-i", "acme-proj:us-central1:prod-pg", "--agent")
	if err != nil || !strings.Contains(out, "TOO_MANY_CLIENTS") || !strings.Contains(out, "SLOW_QUERY_LOG") {
		t.Fatalf("csql logs --agent failed: out=%q err=%v", out, err)
	}
	out, _, err = runCmdWithStdin("23q", "top", "-i", "acme-proj:us-central1:prod-pg", "--tui")
	if err != nil || !strings.Contains(out, "csql top --tui") {
		t.Fatalf("csql top --tui failed: out=%q err=%v", out, err)
	}

	// 13. Verify backup guard returns ExitCodeBackupGuardFailed (2) on unsafe instance
	mock.instances[0].PITREnabled = false
	_, _, err = runCmd("backup", "status", "-i", "acme-proj:us-central1:prod-pg")
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != runner.ExitCodeBackupGuardFailed {
		t.Fatalf("expected ExitError code 2, got %v", err)
	}
}
