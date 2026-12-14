package dbinspect

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

type mysqlInspector struct {
	db       *sql.DB
	database string
}

func (m *mysqlInspector) Close() error {
	if m.db == nil {
		return nil
	}
	return m.db.Close()
}

func (m *mysqlInspector) Health(ctx context.Context) (DBHealth, error) {
	h := DBHealth{
		Engine:      instance.EngineMySQL,
		CollectedAt: time.Now().UTC(),
	}

	var curDB sql.NullString
	if err := m.db.QueryRowContext(ctx, `SELECT VERSION(), DATABASE()`).Scan(&h.ServerVersion, &curDB); err != nil {
		return h, fmt.Errorf("querying mysql version: %w", err)
	}
	if curDB.Valid {
		h.CurrentDatabase = curDB.String
	}

	// Read key status/variable metrics
	var k, v string
	if err := m.db.QueryRowContext(ctx, `SHOW VARIABLES LIKE 'max_connections'`).Scan(&k, &v); err == nil {
		h.MaxConnections, _ = strconv.Atoi(v)
	}
	if err := m.db.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Threads_connected'`).Scan(&k, &v); err == nil {
		h.TotalConnections, _ = strconv.Atoi(v)
	}
	if err := m.db.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Threads_running'`).Scan(&k, &v); err == nil {
		h.ActiveConnections, _ = strconv.Atoi(v)
	}
	if err := m.db.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Uptime'`).Scan(&k, &v); err == nil {
		h.UptimeSeconds, _ = strconv.ParseInt(v, 10, 64)
	}
	if h.TotalConnections >= h.ActiveConnections {
		h.IdleConnections = h.TotalConnections - h.ActiveConnections
	}
	if h.MaxConnections > 0 {
		h.ConnectionPct = math.Round((float64(h.TotalConnections)/float64(h.MaxConnections))*1000) / 10
	}

	// InnoDB buffer pool hit ratio
	var reads, reqs int64
	if err := m.db.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Innodb_buffer_pool_reads'`).Scan(&k, &v); err == nil {
		reads, _ = strconv.ParseInt(v, 10, 64)
	}
	if err := m.db.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Innodb_buffer_pool_read_requests'`).Scan(&k, &v); err == nil {
		reqs, _ = strconv.ParseInt(v, 10, 64)
	}
	if reqs > 0 {
		h.CacheHitRatioPct = math.Round((1.0-float64(reads)/float64(reqs))*10000) / 100
	}

	// Current database size
	if h.CurrentDatabase != "" {
		var sz sql.NullInt64
		_ = m.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(data_length + index_length), 0)
			FROM information_schema.TABLES
			WHERE table_schema = ?
		`, h.CurrentDatabase).Scan(&sz)
		if sz.Valid {
			h.DatabaseSizeBytes = sz.Int64
			h.DatabaseSizeHuman = HumanBytes(sz.Int64)
		}
	}

	return h, nil
}

func (m *mysqlInspector) ActiveQueries(ctx context.Context, limit int, includeIdle bool) ([]ActiveQuery, error) {
	if limit <= 0 {
		limit = 20
	}
	where := "WHERE ID <> CONNECTION_ID()"
	if !includeIdle {
		where += " AND COMMAND <> 'Sleep'"
	}
	q := fmt.Sprintf(`
		SELECT
			CAST(ID AS CHAR),
			COALESCE(USER, ''),
			COALESCE(DB, ''),
			COALESCE(STATE, COMMAND, ''),
			COALESCE(TIME, 0),
			COALESCE(INFO, '')
		FROM information_schema.PROCESSLIST
		%s
		ORDER BY TIME DESC
		LIMIT ?
	`, where)

	rows, err := m.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("querying information_schema.PROCESSLIST: %w", err)
	}
	defer rows.Close()

	var out []ActiveQuery
	for rows.Next() {
		var aq ActiveQuery
		if err := rows.Scan(&aq.PID, &aq.User, &aq.Database, &aq.State, &aq.DurationSec, &aq.Query); err != nil {
			return nil, err
		}
		aq.Query = TruncateQuery(aq.Query, 120)
		out = append(out, aq)
	}
	return out, rows.Err()
}

func (m *mysqlInspector) Locks(ctx context.Context) ([]LockContention, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT
			CAST(r.trx_mysql_thread_id AS CHAR),
			COALESCE(p1.USER, ''),
			COALESCE(r.trx_query, ''),
			CAST(b.trx_mysql_thread_id AS CHAR),
			COALESCE(p2.USER, ''),
			COALESCE(b.trx_query, ''),
			TIMESTAMPDIFF(SECOND, r.trx_wait_started, NOW())
		FROM performance_schema.data_lock_waits w
		JOIN information_schema.innodb_trx b ON b.trx_id = w.BLOCKING_ENGINE_TRANSACTION_ID
		JOIN information_schema.innodb_trx r ON r.trx_id = w.REQUESTING_ENGINE_TRANSACTION_ID
		LEFT JOIN information_schema.PROCESSLIST p1 ON p1.ID = r.trx_mysql_thread_id
		LEFT JOIN information_schema.PROCESSLIST p2 ON p2.ID = b.trx_mysql_thread_id
		LIMIT 25
	`)
	if err != nil {
		// Gracefully return empty if performance_schema is disabled
		return nil, nil
	}
	defer rows.Close()

	var out []LockContention
	for rows.Next() {
		var lc LockContention
		if err := rows.Scan(&lc.BlockedPID, &lc.BlockedUser, &lc.BlockedQuery, &lc.BlockingPID, &lc.BlockingUser, &lc.BlockingQuery, &lc.WaitSeconds); err != nil {
			return nil, err
		}
		lc.BlockedQuery = TruncateQuery(lc.BlockedQuery, 90)
		lc.BlockingQuery = TruncateQuery(lc.BlockingQuery, 90)
		out = append(out, lc)
	}
	return out, rows.Err()
}

func (m *mysqlInspector) SlowQueries(ctx context.Context, limit int) ([]SlowQuery, string, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT
			COALESCE(DIGEST_TEXT, ''),
			COUNT_STAR,
			SUM_TIMER_WAIT / 1000000000.0,
			AVG_TIMER_WAIT / 1000000000.0,
			SUM_ROWS_SENT
		FROM performance_schema.events_statements_summary_by_digest
		WHERE DIGEST_TEXT IS NOT NULL
		ORDER BY SUM_TIMER_WAIT DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, "Enable `performance_schema` flag on Cloud SQL MySQL for top slow query digests", nil
	}
	defer rows.Close()

	var out []SlowQuery
	for rows.Next() {
		var sq SlowQuery
		if err := rows.Scan(&sq.Query, &sq.Calls, &sq.TotalTimeMs, &sq.MeanTimeMs, &sq.Rows); err != nil {
			return nil, "", err
		}
		sq.Query = TruncateQuery(sq.Query, 110)
		sq.TotalTimeMs = math.Round(sq.TotalTimeMs*100) / 100
		sq.MeanTimeMs = math.Round(sq.MeanTimeMs*100) / 100
		out = append(out, sq)
	}
	return out, "", rows.Err()
}

func (m *mysqlInspector) SchemaStats(ctx context.Context, limit int) (SchemaSnapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	snap := SchemaSnapshot{
		Engine:   instance.EngineMySQL,
		Database: m.database,
	}

	rows, err := m.db.QueryContext(ctx, `
		SELECT
			TABLE_SCHEMA,
			TABLE_NAME,
			COALESCE(TABLE_ROWS, 0),
			COALESCE(DATA_LENGTH + INDEX_LENGTH, 0),
			COALESCE(INDEX_LENGTH, 0)
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')
		ORDER BY (DATA_LENGTH + INDEX_LENGTH) DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return snap, fmt.Errorf("querying information_schema.TABLES: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var ts TableStat
		if err := rows.Scan(&ts.Schema, &ts.Table, &ts.LiveRows, &ts.TotalBytes, &ts.IndexBytes); err != nil {
			return snap, err
		}
		ts.TotalHuman = HumanBytes(ts.TotalBytes)
		ts.IndexHuman = HumanBytes(ts.IndexBytes)
		snap.Tables = append(snap.Tables, ts)
	}

	// Unused indexes via sys.schema_unused_indexes (if available)
	idxRows, err := m.db.QueryContext(ctx, `
		SELECT object_schema, object_name, index_name
		FROM sys.schema_unused_indexes
		WHERE object_schema NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')
		LIMIT ?
	`, limit)
	if err == nil {
		defer idxRows.Close()
		for idxRows.Next() {
			var ui UnusedIndex
			if err := idxRows.Scan(&ui.Schema, &ui.Table, &ui.Index); err == nil {
				ui.SizeHuman = "—"
				snap.UnusedIndexes = append(snap.UnusedIndexes, ui)
			}
		}
	}

	return snap, rows.Err()
}

func (m *mysqlInspector) ExecuteQuery(ctx context.Context, sqlText string, opts QueryOptions) (QueryResult, error) {
	return executeSQL(ctx, m.db, instance.EngineMySQL, sqlText, opts)
}

func isLikelyWriteStatement(q string) bool {
	u := strings.ToUpper(strings.TrimSpace(q))
	for _, prefix := range []string{"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "TRUNCATE", "CREATE", "GRANT", "REVOKE"} {
		if strings.HasPrefix(u, prefix) {
			return true
		}
	}
	return false
}
