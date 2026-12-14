package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/schema"
)

type mcpFakeInspector struct{}

func (m *mcpFakeInspector) Health(context.Context) (dbinspect.DBHealth, error) {
	return dbinspect.DBHealth{Engine: instance.EnginePostgres, MaxConnections: 200, TotalConnections: 30, CacheHitRatioPct: 99.5}, nil
}
func (m *mcpFakeInspector) ActiveQueries(context.Context, int, bool) ([]dbinspect.ActiveQuery, error) {
	return []dbinspect.ActiveQuery{{PID: "7", State: "active", Query: "SELECT * FROM users WHERE email = 'secret@example.com'"}}, nil
}
func (m *mcpFakeInspector) Locks(context.Context) ([]dbinspect.LockContention, error) {
	return nil, nil
}
func (m *mcpFakeInspector) SlowQueries(context.Context, int) ([]dbinspect.SlowQuery, string, error) {
	return nil, "", nil
}
func (m *mcpFakeInspector) SchemaStats(context.Context, int) (dbinspect.SchemaSnapshot, error) {
	return dbinspect.SchemaSnapshot{}, nil
}
func (m *mcpFakeInspector) ExecuteQuery(_ context.Context, _ string, opts dbinspect.QueryOptions) (dbinspect.QueryResult, error) {
	return dbinspect.QueryResult{
		Columns:  []string{"id", "email"},
		Rows:     [][]string{{"1", "alice@example.com"}, {"2", "alice@example.com"}},
		RowCount: 2,
		ReadOnly: opts.ReadOnly,
	}, nil
}
func (m *mcpFakeInspector) Close() error { return nil }

type mcpFakeAdmin struct{}

func (a *mcpFakeAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return nil, nil
}
func (a *mcpFakeAdmin) GetInstance(context.Context, instance.ConnectionName) (gcp.InstanceInfo, error) {
	return gcp.InstanceInfo{
		ConnectionName: "acme:us-central1:prod-pg",
		Project:        "acme",
		Name:           "prod-pg",
		Engine:         instance.EnginePostgres,
		State:          "RUNNABLE",
		IAMAuthEnabled: true,
		RequireSSL:     true,
		BackupsEnabled: true,
		PITREnabled:    true,
		PublicIP:       "34.1.2.3",
	}, nil
}
func (a *mcpFakeAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return []gcp.BackupInfo{{ID: 1, Status: "SUCCESSFUL", Type: "AUTOMATED", EndTime: time.Now().UTC().Add(-time.Hour)}}, nil
}
func (a *mcpFakeAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	return nil, nil
}
func (a *mcpFakeAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) CloneInstance(context.Context, instance.ConnectionName, gcp.CloneRequest) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) PatchInstance(context.Context, instance.ConnectionName, string, map[string]string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) DeleteInstance(context.Context, instance.ConnectionName) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (a *mcpFakeAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return gcp.IdentityInfo{Principal: "agent@acme.iam.gserviceaccount.com", Source: "adc", TokenValid: true}, nil
}
func (a *mcpFakeAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{AccessToken: "tok", Expiry: time.Now().Add(time.Hour)}, nil
}

func TestMCPServerFullStdioGuardrailSession(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "mcp_audit.jsonl")
	cn, _ := instance.ParseConnectionName("acme:us-central1:prod-pg")

	srv, err := NewServer(Options{
		ConnectionName: cn,
		ReadOnly:       true,
		MaskPII:        true,
		MaxRows:        50,
		MaxCost:        10000,
		AuditLogPath:   auditPath,
		AdminClient:    &mcpFakeAdmin{},
		Inspector:      &mcpFakeInspector{},
		SchemaFn: func(context.Context) ([]schema.TableDef, error) {
			return []schema.TableDef{
				{
					Schema: "public", Name: "users", ApproxRows: 500000,
					Columns: []schema.ColumnDef{
						{Name: "id", Type: "bigint", PrimaryKey: true},
						{Name: "email", Type: "text", PII: "EMAIL"},
					},
				},
			}, nil
		},
		ExplainFn: func(_ context.Context, sqlText string, _ bool) (explain.Report, error) {
			if strings.Contains(strings.ToUpper(sqlText), "EXPENSIVE") {
				return explain.Report{TotalCost: 99999, HasLargeSeqScan: true}, nil
			}
			return explain.Report{TotalCost: 42.5}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Close()

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"csql_schema_context","arguments":{"tables":["users"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"csql_safe_query","arguments":{"sql":"SELECT id, email FROM users"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"csql_safe_query","arguments":{"sql":"-- sneaky\nDELETE FROM users"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"csql_safe_query","arguments":{"sql":"SELECT * FROM EXPENSIVE"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"csql_lint_migration","arguments":{"sql":"CREATE INDEX idx_u ON users (email);"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"csql_top_queries","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"csql_backup_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"csql_doctor","arguments":{}}}`,
	}

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(strings.Join(requests, "\n")+"\n"), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// 12 requests minus 1 notification = 11 responses
	if len(lines) != 11 {
		t.Fatalf("expected 11 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	// Parse responses by ID
	byID := map[int]map[string]any{}
	for _, line := range lines {
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("invalid JSON-RPC line: %v (%s)", err, line)
		}
		if idf, ok := resp["id"].(float64); ok {
			byID[int(idf)] = resp
		}
	}

	// Verify 8 tools listed
	toolsList := byID[3]["result"].(map[string]any)["tools"].([]any)
	if len(toolsList) != 8 {
		t.Fatalf("expected 8 MCP tools, got %d", len(toolsList))
	}

	// Verify safe query redacted alice@example.com into <EMAIL_1>
	q5 := byID[5]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(q5, "alice@example.com") || !strings.Contains(q5, "<EMAIL_1>") {
		t.Fatalf("expected PII redaction in csql_safe_query output: %s", q5)
	}

	// Verify commented DELETE blocked by read-only guardrail
	r6 := byID[6]["result"].(map[string]any)
	if r6["isError"] != true {
		t.Fatalf("expected write query blocked with isError=true: %+v", r6)
	}

	// Verify expensive query blocked by EXPLAIN cost gate
	r7 := byID[7]["result"].(map[string]any)
	t7 := r7["content"].([]any)[0].(map[string]any)["text"].(string)
	if r7["isError"] != true || !strings.Contains(t7, "CSQL_ERR_QUERY_COST_EXCEEDED") {
		t.Fatalf("expected cost gate error, got %+v", r7)
	}

	// Verify migration linter caught LOCK001 on 500k-row users table
	r8 := byID[8]["result"].(map[string]any)
	if r8["isError"] != true {
		t.Fatalf("expected unsafe migration lint to return isError=true: %+v", r8)
	}

	// Verify top queries redacted email literal in active SQL
	t9 := byID[9]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(t9, "secret@example.com") {
		t.Fatalf("expected PII redacted in csql_top_queries: %s", t9)
	}

	// Verify JSONL audit log exists and contains ZERO raw PII
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("reading audit log failed: %v", err)
	}
	auditText := string(auditBytes)
	if strings.Contains(auditText, "alice@example.com") || strings.Contains(auditText, "secret@example.com") {
		t.Fatalf("audit log leaked raw PII:\n%s", auditText)
	}
	if !strings.Contains(auditText, `"blocked":true`) {
		t.Fatalf("expected blocked audit entries in:\n%s", auditText)
	}
}
