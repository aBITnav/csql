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
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/runner"
)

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
		Columns:    []string{"version", "count"},
		Rows:       [][]string{{"PostgreSQL 16.4", "125000"}},
		RowCount:   1,
		DurationMs: 2.34,
		ReadOnly:   opts.ReadOnly,
	}, nil
}
func (f *fakeInspector) Close() error { return nil }
func (m *cliMockAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-cli-1", Status: "DONE"}, nil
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

	runCmd := func(args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		root := NewRootCmd(Deps{
			AdminFactory: func(context.Context) (gcp.AdminClient, error) { return mock, nil },
			InspectorFactory: func(context.Context, dbinspect.OpenParams) (dbinspect.Inspector, error) {
				return &fakeInspector{}, nil
			},
			DialOverride: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", ln.Addr().String())
			},
			Stdin:  strings.NewReader(""),
			Stdout: &stdout,
			Stderr: &stderr,
		})
		root.SetArgs(args)
		err := root.ExecuteContext(context.Background())
		return stdout.String(), stderr.String(), err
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

	// 9. Verify backup guard returns ExitCodeBackupGuardFailed (2) on unsafe instance
	mock.instances[0].PITREnabled = false
	_, _, err = runCmd("backup", "status", "-i", "acme-proj:us-central1:prod-pg")
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != runner.ExitCodeBackupGuardFailed {
		t.Fatalf("expected ExitError code 2, got %v", err)
	}
}
