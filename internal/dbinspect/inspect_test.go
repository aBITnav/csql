package dbinspect

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

func TestHelpersAndCSV(t *testing.T) {
	if HumanBytes(512) != "512 B" {
		t.Fatalf("unexpected HumanBytes(512): %s", HumanBytes(512))
	}
	if HumanBytes(2*1024*1024) != "2.0 MiB" {
		t.Fatalf("unexpected HumanBytes(2MiB): %s", HumanBytes(2*1024*1024))
	}
	if got := TruncateQuery("  SELECT   *\n\tFROM   orders  ", 20); got != "SELECT * FROM orders" {
		t.Fatalf("unexpected TruncateQuery: %q", got)
	}
	if got := TruncateQuery("SELECT a, b, c, d, e FROM very_long_table_name", 20); len(got) != 20 || !strings.HasSuffix(got, "...") {
		t.Fatalf("unexpected truncated query: %q", got)
	}
	if !isLikelyWriteStatement("  delete from users") || isLikelyWriteStatement("SELECT 1") {
		t.Fatal("isLikelyWriteStatement classification error")
	}

	var buf bytes.Buffer
	err := WriteCSV(&buf, QueryResult{
		Columns: []string{"id", "name"},
		Rows:    [][]string{{"1", "Alice, PhD"}, {"2", "Bob"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"Alice, PhD"`) {
		t.Fatalf("expected RFC4180 quoted CSV cell, got %q", buf.String())
	}
}

// Lightweight in-memory database/sql driver to test executeSQL & read-only tx enforcement deterministically.
type stubDriver struct{}
type stubConn struct{}
type stubTx struct{ readOnly bool }
type stubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (d *stubDriver) Open(string) (driver.Conn, error) { return &stubConn{}, nil }
func (c *stubConn) Prepare(string) (driver.Stmt, error) {
	return nil, driver.ErrSkip
}
func (c *stubConn) Close() error              { return nil }
func (c *stubConn) Begin() (driver.Tx, error) { return &stubTx{}, nil }
func (c *stubConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return &stubTx{readOnly: opts.ReadOnly}, nil
}
func (c *stubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	return &stubRows{
		cols: []string{"id", "label", "ts"},
		data: [][]driver.Value{
			{int64(1), []byte("alpha"), time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)},
			{int64(2), nil, "ok"},
			{int64(3), "gamma", "extra"},
		},
	}, nil
}
func (t *stubTx) Commit() error   { return nil }
func (t *stubTx) Rollback() error { return nil }
func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func init() {
	sql.Register("csql_stub", &stubDriver{})
}

func TestExecuteQueryReadOnlyAndTruncation(t *testing.T) {
	db, err := sql.Open("csql_stub", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	insp := NewFromSQLDB(db, instance.EnginePostgres, "orders")
	res, err := insp.ExecuteQuery(context.Background(), "SELECT id, label, ts FROM items", QueryOptions{
		ReadOnly: true,
		MaxRows:  2,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ExecuteQuery failed: %v", err)
	}
	if !res.ReadOnly || !res.Truncated || res.RowCount != 2 {
		t.Fatalf("unexpected query result metadata: %+v", res)
	}
	if res.Rows[0][1] != "alpha" || res.Rows[1][1] != "NULL" {
		t.Fatalf("unexpected formatted rows: %+v", res.Rows)
	}
}

func TestSQLServerDSNAndInspectorWiring(t *testing.T) {
	dsn := BuildSQLServerDSN(OpenParams{
		Engine:   instance.EngineSQLServer,
		Host:     "127.0.0.1",
		Port:     14330,
		User:     "sqlserver",
		Password: "secret",
		Database: "analytics",
	})
	if !strings.HasPrefix(dsn, "sqlserver://sqlserver:secret@127.0.0.1:14330?") || !strings.Contains(dsn, "database=analytics") || !strings.Contains(dsn, "encrypt=disable") {
		t.Fatalf("unexpected SQL Server DSN: %q", dsn)
	}

	db, err := sql.Open("csql_stub", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insp := NewFromSQLDB(db, instance.EngineSQLServer, "analytics")
	if _, ok := insp.(*mssqlInspector); !ok {
		t.Fatalf("expected *mssqlInspector, got %T", insp)
	}
	res, err := insp.ExecuteQuery(context.Background(), "SELECT 1", QueryOptions{ReadOnly: true, MaxRows: 1})
	if err != nil || res.RowCount != 1 {
		t.Fatalf("SQL Server ExecuteQuery failed: %+v err=%v", res, err)
	}
}
