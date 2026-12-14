package migrate

import (
	"testing"

	"github.com/aBITnav/csql/internal/gcp"
)

func TestSplitStatementsHandlesCommentsAndQuotes(t *testing.T) {
	sql := `
-- Leading comment with ; semicolon
SET lock_timeout = '3s';
/* Block comment ; inside */
INSERT INTO notes (body) VALUES ('hello; world ''quoted;''');
CREATE INDEX CONCURRENTLY idx_notes_created ON notes (created_at);
`
	stmts := SplitStatements(sql)
	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d: %#v", len(stmts), stmts)
	}
}

func TestLintCatchesAllBlockingLockAndOpsRules(t *testing.T) {
	unsafeSQL := `
CREATE INDEX idx_orders_status ON orders (status);
ALTER TABLE orders ADD CONSTRAINT fk_user FOREIGN KEY (user_id) REFERENCES users(id);
ALTER TABLE orders ALTER COLUMN amount TYPE numeric(18,4);
ALTER TABLE orders ADD COLUMN tenant_id text NOT NULL;
ALTER TABLE orders ADD COLUMN token uuid DEFAULT gen_random_uuid();
DROP TABLE legacy_audit;
`
	rep := Lint(unsafeSQL, Options{
		TableRowCounts: map[string]int64{"orders": 2_500_000},
		ActiveOperations: []gcp.OperationInfo{
			{Name: "op-backup-1", OperationType: "BACKUP_VOLUME", Status: "RUNNING"},
		},
	})

	if rep.Safe {
		t.Fatalf("expected unsafe migration report, got %+v", rep)
	}
	found := map[string]bool{}
	for _, f := range rep.Findings {
		found[f.Rule] = true
	}
	for _, rule := range []string{"OPS001", "LOCK001", "LOCK002", "LOCK003", "LOCK004", "LOCK005", "LOCK006"} {
		if !found[rule] {
			t.Errorf("expected rule %s in findings: %+v", rule, rep.Findings)
		}
	}
}

func TestLintSmallTableDowngradesToWarnAndSafeMigrationPasses(t *testing.T) {
	// Small table (<100k rows) with lock_timeout downgrades LOCK001 to WARN (still Safe=true)
	smallSQL := `
SET lock_timeout = '3s';
CREATE INDEX idx_small_code ON tiny_lookup (code);
`
	repSmall := Lint(smallSQL, Options{
		TableRowCounts: map[string]int64{"tiny_lookup": 500},
	})
	if !repSmall.Safe || repSmall.ErrorCount != 0 || repSmall.WarnCount != 1 {
		t.Fatalf("expected 0 errors and 1 warning on small table, got %+v", repSmall)
	}

	// Fully compliant zero-downtime migration
	safeSQL := `
SET lock_timeout = '3s';
SET statement_timeout = '30s';
CREATE INDEX CONCURRENTLY idx_orders_status ON orders (status);
ALTER TABLE orders ADD CONSTRAINT chk_amt CHECK (amount >= 0) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT chk_amt;
`
	repSafe := Lint(safeSQL, Options{
		TableRowCounts: map[string]int64{"orders": 5_000_000},
	})
	if !repSafe.Safe || len(repSafe.Findings) != 0 {
		t.Fatalf("expected 0 findings on safe migration, got %+v", repSafe)
	}
}
