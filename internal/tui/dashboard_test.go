package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/instance"
)

func TestDashboardNavigationExplainAndSafeCancelConfirmation(t *testing.T) {
	snap := dbinspect.TopSnapshot{
		Health: dbinspect.DBHealth{
			Engine: instance.EnginePostgres, ServerVersion: "16.4",
			TotalConnections: 25, MaxConnections: 200, ConnectionPct: 12.5, CacheHitRatioPct: 99.7,
		},
		ActiveQueries: []dbinspect.ActiveQuery{
			{PID: "4101", User: "app", State: "active", DurationSec: 2.5, Query: "SELECT * FROM orders WHERE status='PENDING'"},
			{PID: "4102", User: "analytics", State: "active", DurationSec: 14.2, Query: "SELECT count(*) FROM events"},
		},
		Locks: []dbinspect.LockContention{
			{BlockedPID: "4103", BlockingPID: "4101", WaitSeconds: 5.0, BlockedQuery: "UPDATE orders SET status='PAID'"},
		},
		SlowQueries: []dbinspect.SlowQuery{
			{Calls: 900, MeanTimeMs: 42.1, TotalTimeMs: 37890, Query: "SELECT * FROM orders WHERE user_id = $1"},
		},
	}

	m := NewModel("acme-proj:us-central1:prod-pg", snap)
	cancelledPID := ""
	explainedSQL := ""

	act := Actions{
		Explain: func(_ context.Context, sqlText string) (explain.Report, error) {
			explainedSQL = sqlText
			return explain.Report{
				TotalCost:        8420.5,
				CandidateIndexes: []string{"CREATE INDEX CONCURRENTLY idx_orders_status ON orders (status);"},
				Issues:           []explain.Issue{{Code: "SEQ_SCAN_LARGE_TABLE", Message: "Seq Scan", Recommendation: "Add index"}},
			}, nil
		},
		Cancel: func(_ context.Context, pid string) error {
			cancelledPID = pid
			return nil
		},
	}

	ctx := context.Background()
	// Navigate down -> EXPLAIN -> cancel requires explicit confirmation
	m.HandleKey(ctx, 'j', act)
	if m.Selected != 1 {
		t.Fatalf("expected Selected=1 after 'j', got %d", m.Selected)
	}
	m.HandleKey(ctx, 'k', act)
	m.HandleKey(ctx, 'e', act)
	if explainedSQL == "" || m.ExplainReport == nil {
		t.Fatal("expected EXPLAIN drill-down populated")
	}

	// Press 'c' -> should enter PendingCancel, NOT cancel immediately!
	m.HandleKey(ctx, 'c', act)
	if cancelledPID != "" || m.PendingCancel != "4101" {
		t.Fatalf("expected pending confirmation for PID 4101, got cancelled=%q pending=%q", cancelledPID, m.PendingCancel)
	}
	// Press 'n' -> aborts cancel
	m.HandleKey(ctx, 'n', act)
	if cancelledPID != "" || m.PendingCancel != "" {
		t.Fatal("pressing 'n' should abort cancel")
	}
	// Press 'c' then 'y' -> executes cancel
	m.HandleKey(ctx, 'c', act)
	m.HandleKey(ctx, 'y', act)
	if cancelledPID != "4101" {
		t.Fatalf("expected PID 4101 cancelled after confirmation, got %q", cancelledPID)
	}

	// Switch tabs and render
	m.HandleKey(ctx, '2', act)
	if !strings.Contains(m.Render(), "4103") {
		t.Fatal("expected lock row 4103 in Tab 2 render")
	}
	m.HandleKey(ctx, '3', act)
	if !strings.Contains(m.Render(), "37890") {
		t.Fatal("expected slow digest in Tab 3 render")
	}

	// Run loop terminates cleanly on 'q'
	var out bytes.Buffer
	if err := Run(ctx, m, strings.NewReader("1q"), &out, time.Hour, act); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !m.Quit || !strings.Contains(out.String(), "csql top --tui") {
		t.Fatalf("expected clean TUI quit & render")
	}
}
