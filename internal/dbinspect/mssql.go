package dbinspect

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

type mssqlInspector struct {
	db       *sql.DB
	database string
}

// BuildSQLServerDSN formats a go-mssqldb connection URI over the local csql mTLS tunnel.
func BuildSQLServerDSN(p OpenParams) string {
	host := p.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := p.Port
	if port <= 0 {
		port = 1433
	}
	u := &url.URL{
		Scheme: "sqlserver",
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	if p.User != "" {
		if p.Password != "" {
			u.User = url.UserPassword(p.User, p.Password)
		} else {
			u.User = url.User(p.User)
		}
	}
	q := u.Query()
	if p.Database != "" {
		q.Set("database", p.Database)
	}
	q.Set("encrypt", "disable") // loopback inside embedded Cloud SQL mTLS 1.3 tunnel
	q.Set("connection timeout", "10")
	u.RawQuery = q.Encode()
	return u.String()
}

func (m *mssqlInspector) Close() error {
	if m.db != nil {
		return m.db.Close()
	}
	return nil
}

func (m *mssqlInspector) Health(ctx context.Context) (DBHealth, error) {
	h := DBHealth{
		Engine:          instance.EngineSQLServer,
		CurrentDatabase: m.database,
		CollectedAt:     time.Now().UTC(),
	}

	var ver, dbName string
	var uptimeSec int64
	_ = m.db.QueryRowContext(ctx, `
		SELECT
			CAST(SERVERPROPERTY('ProductVersion') AS nvarchar(64)),
			DB_NAME(),
			DATEDIFF(SECOND, sqlserver_start_time, GETDATE())
		FROM sys.dm_os_sys_info
	`).Scan(&ver, &dbName, &uptimeSec)
	h.ServerVersion = ver
	if dbName != "" {
		h.CurrentDatabase = dbName
	}
	h.UptimeSeconds = uptimeSec

	var maxConns int
	_ = m.db.QueryRowContext(ctx, `
		SELECT CAST(value_in_use AS int)
		FROM sys.configurations
		WHERE name = 'user connections'
	`).Scan(&maxConns)
	if maxConns <= 0 {
		maxConns = 32767 // SQL Server dynamic default ceiling
	}
	h.MaxConnections = maxConns

	_ = m.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*) AS total_conns,
			SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END) AS active_conns,
			SUM(CASE WHEN status = 'sleeping' THEN 1 ELSE 0 END) AS idle_conns,
			SUM(CASE WHEN open_transaction_count > 0 AND status = 'sleeping' THEN 1 ELSE 0 END) AS idle_in_tx
		FROM sys.dm_exec_sessions
		WHERE is_user_process = 1
	`).Scan(&h.TotalConnections, &h.ActiveConnections, &h.IdleConnections, &h.IdleInTx)

	if h.MaxConnections > 0 {
		h.ConnectionPct = math.Round((float64(h.TotalConnections)/float64(h.MaxConnections))*1000) / 10
	}

	_ = m.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sys.dm_exec_requests
		WHERE blocking_session_id <> 0
	`).Scan(&h.WaitingOnLocks)

	var cacheHit float64
	if err := m.db.QueryRowContext(ctx, `
		SELECT
			CAST(a.cntr_value AS float) * 100.0 / NULLIF(CAST(b.cntr_value AS float), 0)
		FROM sys.dm_os_performance_counters a
		JOIN sys.dm_os_performance_counters b
			ON a.object_name = b.object_name
		WHERE a.counter_name = 'Buffer cache hit ratio'
		  AND b.counter_name = 'Buffer cache hit ratio base'
	`).Scan(&cacheHit); err == nil {
		h.CacheHitRatioPct = math.Round(cacheHit*100) / 100
	}

	var sizeBytes int64
	if err := m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(CAST(size AS bigint)) * 8192, 0)
		FROM sys.database_files
	`).Scan(&sizeBytes); err == nil {
		h.DatabaseSizeBytes = sizeBytes
		h.DatabaseSizeHuman = HumanBytes(sizeBytes)
	}

	return h, nil
}

func (m *mssqlInspector) ActiveQueries(ctx context.Context, limit int, includeIdle bool) ([]ActiveQuery, error) {
	if limit <= 0 {
		limit = 20
	}
	filter := "AND r.session_id IS NOT NULL"
	if includeIdle {
		filter = ""
	}
	query := fmt.Sprintf(`
		SELECT TOP (%d)
			CAST(s.session_id AS nvarchar(16)),
			COALESCE(s.login_name, ''),
			COALESCE(DB_NAME(s.database_id), ''),
			COALESCE(r.status, s.status, ''),
			COALESCE(r.wait_type, ''),
			CASE WHEN COALESCE(r.blocking_session_id, 0) > 0 THEN CAST(r.blocking_session_id AS nvarchar(16)) ELSE '' END,
			CAST(COALESCE(r.total_elapsed_time, 0) AS float) / 1000.0,
			COALESCE(t.text, '')
		FROM sys.dm_exec_sessions s
		LEFT JOIN sys.dm_exec_requests r ON s.session_id = r.session_id
		OUTER APPLY sys.dm_exec_sql_text(r.sql_handle) t
		WHERE s.is_user_process = 1
		  AND s.session_id <> @@SPID
		  %s
		ORDER BY COALESCE(r.total_elapsed_time, 0) DESC
	`, limit, filter)

	rows, err := m.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying SQL Server active requests: %w", err)
	}
	defer rows.Close()

	var out []ActiveQuery
	for rows.Next() {
		var aq ActiveQuery
		if err := rows.Scan(&aq.PID, &aq.User, &aq.Database, &aq.State, &aq.WaitEvent, &aq.BlockedBy, &aq.DurationSec, &aq.Query); err != nil {
			return nil, err
		}
		aq.DurationSec = math.Round(aq.DurationSec*100) / 100
		aq.Query = TruncateQuery(aq.Query, 180)
		out = append(out, aq)
	}
	return out, rows.Err()
}

func (m *mssqlInspector) Locks(ctx context.Context) ([]LockContention, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT
			CAST(blocked.session_id AS nvarchar(16)),
			COALESCE(bs.login_name, ''),
			COALESCE(bt.text, ''),
			CAST(blocked.blocking_session_id AS nvarchar(16)),
			COALESCE(hs.login_name, ''),
			COALESCE(ht.text, ''),
			CAST(blocked.wait_time AS float) / 1000.0
		FROM sys.dm_exec_requests blocked
		JOIN sys.dm_exec_sessions bs ON blocked.session_id = bs.session_id
		LEFT JOIN sys.dm_exec_sessions hs ON blocked.blocking_session_id = hs.session_id
		LEFT JOIN sys.dm_exec_requests hr ON blocked.blocking_session_id = hr.session_id
		OUTER APPLY sys.dm_exec_sql_text(blocked.sql_handle) bt
		OUTER APPLY sys.dm_exec_sql_text(hr.sql_handle) ht
		WHERE blocked.blocking_session_id <> 0
		ORDER BY blocked.wait_time DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("querying SQL Server lock chains: %w", err)
	}
	defer rows.Close()

	var out []LockContention
	for rows.Next() {
		var lc LockContention
		if err := rows.Scan(&lc.BlockedPID, &lc.BlockedUser, &lc.BlockedQuery, &lc.BlockingPID, &lc.BlockingUser, &lc.BlockingQuery, &lc.WaitSeconds); err != nil {
			return nil, err
		}
		lc.WaitSeconds = math.Round(lc.WaitSeconds*100) / 100
		lc.BlockedQuery = TruncateQuery(lc.BlockedQuery, 140)
		lc.BlockingQuery = TruncateQuery(lc.BlockingQuery, 140)
		out = append(out, lc)
	}
	return out, rows.Err()
}

func (m *mssqlInspector) SlowQueries(ctx context.Context, limit int) ([]SlowQuery, string, error) {
	if limit <= 0 {
		limit = 10
	}
	q := fmt.Sprintf(`
		SELECT TOP (%d)
			COALESCE(st.text, ''),
			qs.execution_count,
			CAST(qs.total_elapsed_time AS float) / 1000.0,
			CAST(qs.total_elapsed_time AS float) / NULLIF(qs.execution_count, 0) / 1000.0,
			COALESCE(qs.total_rows, 0)
		FROM sys.dm_exec_query_stats qs
		CROSS APPLY sys.dm_exec_sql_text(qs.sql_handle) st
		ORDER BY qs.total_elapsed_time DESC
	`, limit)
	rows, err := m.db.QueryContext(ctx, q)
	if err != nil {
		return nil, "VIEW SERVER STATE permission required for sys.dm_exec_query_stats", nil
	}
	defer rows.Close()

	var out []SlowQuery
	for rows.Next() {
		var sq SlowQuery
		if err := rows.Scan(&sq.Query, &sq.Calls, &sq.TotalTimeMs, &sq.MeanTimeMs, &sq.Rows); err != nil {
			return nil, "", err
		}
		sq.Query = TruncateQuery(sq.Query, 180)
		sq.TotalTimeMs = math.Round(sq.TotalTimeMs*100) / 100
		sq.MeanTimeMs = math.Round(sq.MeanTimeMs*100) / 100
		out = append(out, sq)
	}
	return out, "", rows.Err()
}

func (m *mssqlInspector) SchemaStats(ctx context.Context, limit int) (SchemaSnapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	snap := SchemaSnapshot{
		Engine:   instance.EngineSQLServer,
		Database: m.database,
	}

	tblQ := fmt.Sprintf(`
		SELECT TOP (%d)
			s.name AS schema_name,
			t.name AS table_name,
			SUM(p.rows) AS row_cnt,
			SUM(a.total_pages) * 8192 AS total_bytes,
			SUM(a.used_pages - a.data_pages) * 8192 AS index_bytes
		FROM sys.tables t
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		JOIN sys.indexes i ON t.object_id = i.object_id
		JOIN sys.partitions p ON i.object_id = p.object_id AND i.index_id = p.index_id
		JOIN sys.allocation_units a ON p.partition_id = a.container_id
		WHERE t.is_ms_shipped = 0
		GROUP BY s.name, t.name
		ORDER BY total_bytes DESC
	`, limit)
	if rows, err := m.db.QueryContext(ctx, tblQ); err == nil {
		defer rows.Close()
		for rows.Next() {
			var ts TableStat
			if err := rows.Scan(&ts.Schema, &ts.Table, &ts.LiveRows, &ts.TotalBytes, &ts.IndexBytes); err == nil {
				if ts.IndexBytes < 0 {
					ts.IndexBytes = 0
				}
				ts.TotalHuman = HumanBytes(ts.TotalBytes)
				ts.IndexHuman = HumanBytes(ts.IndexBytes)
				snap.Tables = append(snap.Tables, ts)
			}
		}
	}

	idxQ := fmt.Sprintf(`
		SELECT TOP (%d)
			s.name, t.name, i.name,
			COALESCE(u.user_seeks + u.user_scans + u.user_lookups, 0) AS scans
		FROM sys.indexes i
		JOIN sys.tables t ON i.object_id = t.object_id
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		LEFT JOIN sys.dm_db_index_usage_stats u
			ON u.object_id = i.object_id AND u.index_id = i.index_id AND u.database_id = DB_ID()
		WHERE i.type_desc = 'NONCLUSTERED'
		  AND i.is_primary_key = 0
		  AND i.is_unique = 0
		  AND COALESCE(u.user_seeks + u.user_scans + u.user_lookups, 0) = 0
		ORDER BY t.name, i.name
	`, limit)
	if rows, err := m.db.QueryContext(ctx, idxQ); err == nil {
		defer rows.Close()
		for rows.Next() {
			var ui UnusedIndex
			if err := rows.Scan(&ui.Schema, &ui.Table, &ui.Index, &ui.Scans); err == nil {
				ui.SizeHuman = "-"
				snap.UnusedIndexes = append(snap.UnusedIndexes, ui)
			}
		}
	}

	return snap, nil
}

func (m *mssqlInspector) ExecuteQuery(ctx context.Context, sqlText string, opts QueryOptions) (QueryResult, error) {
	return executeSQL(ctx, m.db, instance.EngineSQLServer, sqlText, opts)
}
