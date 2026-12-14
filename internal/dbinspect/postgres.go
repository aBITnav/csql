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

type postgresInspector struct {
	db       *sql.DB
	database string
}

func (p *postgresInspector) Close() error {
	if p.db == nil {
		return nil
	}
	return p.db.Close()
}

func (p *postgresInspector) Health(ctx context.Context) (DBHealth, error) {
	h := DBHealth{
		Engine:      instance.EnginePostgres,
		CollectedAt: time.Now().UTC(),
	}

	// 1. Version, current DB, uptime, max_connections, DB size, replica status
	var maxConnStr string
	var uptimeFloat sql.NullFloat64
	var dbSize sql.NullInt64
	err := p.db.QueryRowContext(ctx, `
		SELECT
			current_setting('server_version'),
			current_database(),
			EXTRACT(EPOCH FROM (now() - pg_postmaster_start_time())),
			current_setting('max_connections'),
			pg_database_size(current_database()),
			pg_is_in_recovery()
	`).Scan(&h.ServerVersion, &h.CurrentDatabase, &uptimeFloat, &maxConnStr, &dbSize, &h.IsReplica)
	if err != nil {
		return h, fmt.Errorf("querying postgres health summary: %w", err)
	}
	if uptimeFloat.Valid {
		h.UptimeSeconds = int64(uptimeFloat.Float64)
	}
	if mc, err := strconv.Atoi(maxConnStr); err == nil {
		h.MaxConnections = mc
	}
	if dbSize.Valid {
		h.DatabaseSizeBytes = dbSize.Int64
		h.DatabaseSizeHuman = HumanBytes(dbSize.Int64)
	}

	// 2. Connection state breakdown
	rows, err := p.db.QueryContext(ctx, `
		SELECT COALESCE(state, 'background'), COUNT(*),
		       COUNT(*) FILTER (WHERE wait_event_type = 'Lock')
		FROM pg_stat_activity
		WHERE pid <> pg_backend_pid()
		GROUP BY 1
	`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var st string
			var cnt, lockCnt int
			if err := rows.Scan(&st, &cnt, &lockCnt); err == nil {
				h.TotalConnections += cnt
				h.WaitingOnLocks += lockCnt
				switch st {
				case "active":
					h.ActiveConnections += cnt
				case "idle":
					h.IdleConnections += cnt
				case "idle in transaction", "idle in transaction (aborted)":
					h.IdleInTx += cnt
				}
			}
		}
	}
	if h.MaxConnections > 0 {
		h.ConnectionPct = math.Round((float64(h.TotalConnections)/float64(h.MaxConnections))*1000) / 10
	}

	// 3. Buffer cache hit ratio
	var hitRatio sql.NullFloat64
	_ = p.db.QueryRowContext(ctx, `
		SELECT CASE WHEN (blks_hit + blks_read) > 0
			THEN ROUND((blks_hit::numeric / (blks_hit + blks_read)) * 100, 2)
			ELSE 100 END
		FROM pg_stat_database
		WHERE datname = current_database()
	`).Scan(&hitRatio)
	if hitRatio.Valid {
		h.CacheHitRatioPct = hitRatio.Float64
	}

	// 4. Replication lag (if read replica)
	if h.IsReplica {
		var lagSec sql.NullFloat64
		_ = p.db.QueryRowContext(ctx, `
			SELECT CASE WHEN pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn()
				THEN 0
				ELSE EXTRACT(EPOCH FROM (now() - pg_last_xact_replay_timestamp()))
			END
		`).Scan(&lagSec)
		if lagSec.Valid {
			v := math.Round(lagSec.Float64*100) / 100
			h.ReplicationLagSec = &v
		}
	}

	return h, nil
}

func (p *postgresInspector) ActiveQueries(ctx context.Context, limit int, includeIdle bool) ([]ActiveQuery, error) {
	if limit <= 0 {
		limit = 20
	}
	where := "WHERE pid <> pg_backend_pid()"
	if !includeIdle {
		where += " AND state <> 'idle'"
	}
	q := fmt.Sprintf(`
		SELECT
			pid::text,
			COALESCE(usename, ''),
			COALESCE(datname, ''),
			COALESCE(state, 'unknown'),
			COALESCE(wait_event_type || ':' || wait_event, ''),
			COALESCE(array_to_string(pg_blocking_pids(pid), ','), ''),
			COALESCE(EXTRACT(EPOCH FROM (now() - query_start)), 0),
			COALESCE(query, '')
		FROM pg_stat_activity
		%s
		ORDER BY query_start ASC NULLS LAST
		LIMIT $1
	`, where)

	rows, err := p.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("querying pg_stat_activity: %w", err)
	}
	defer rows.Close()

	var out []ActiveQuery
	for rows.Next() {
		var aq ActiveQuery
		if err := rows.Scan(&aq.PID, &aq.User, &aq.Database, &aq.State, &aq.WaitEvent, &aq.BlockedBy, &aq.DurationSec, &aq.Query); err != nil {
			return nil, err
		}
		aq.DurationSec = math.Round(aq.DurationSec*100) / 100
		aq.Query = TruncateQuery(aq.Query, 120)
		out = append(out, aq)
	}
	return out, rows.Err()
}

func (p *postgresInspector) Locks(ctx context.Context) ([]LockContention, error) {
	rows, err := p.db.QueryContext(ctx, `
		SELECT
			blocked.pid::text,
			COALESCE(blocked.usename, ''),
			COALESCE(blocked.query, ''),
			blocker.pid::text,
			COALESCE(blocker.usename, ''),
			COALESCE(blocker.query, ''),
			COALESCE(EXTRACT(EPOCH FROM (now() - blocked.query_start)), 0)
		FROM pg_stat_activity blocked
		JOIN LATERAL unnest(pg_blocking_pids(blocked.pid)) AS blocker_pid ON true
		JOIN pg_stat_activity blocker ON blocker.pid = blocker_pid
		ORDER BY blocked.query_start ASC
		LIMIT 25
	`)
	if err != nil {
		return nil, fmt.Errorf("querying postgres lock contention: %w", err)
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
		lc.WaitSeconds = math.Round(lc.WaitSeconds*100) / 100
		out = append(out, lc)
	}
	return out, rows.Err()
}

func (p *postgresInspector) SlowQueries(ctx context.Context, limit int) ([]SlowQuery, string, error) {
	if limit <= 0 {
		limit = 10
	}
	// Check if pg_stat_statements extension is installed.
	var extExists bool
	if err := p.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = 'pg_stat_statements')`).Scan(&extExists); err != nil || !extExists {
		return nil, "Enable `pg_stat_statements` (CREATE EXTENSION pg_stat_statements;) for historical top slow query digests", nil
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT query, calls, total_exec_time, mean_exec_time, rows
		FROM pg_stat_statements
		ORDER BY total_exec_time DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Sprintf("pg_stat_statements unavailable: %v", err), nil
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

func (p *postgresInspector) SchemaStats(ctx context.Context, limit int) (SchemaSnapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	snap := SchemaSnapshot{
		Engine:   instance.EnginePostgres,
		Database: p.database,
	}

	// Table sizes + dead tuples (bloat signal)
	rows, err := p.db.QueryContext(ctx, `
		SELECT
			schemaname,
			relname,
			n_live_tup,
			n_dead_tup,
			pg_total_relation_size(relid),
			pg_indexes_size(relid)
		FROM pg_stat_user_tables
		ORDER BY pg_total_relation_size(relid) DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return snap, fmt.Errorf("querying pg_stat_user_tables: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var ts TableStat
		if err := rows.Scan(&ts.Schema, &ts.Table, &ts.LiveRows, &ts.DeadRows, &ts.TotalBytes, &ts.IndexBytes); err != nil {
			return snap, err
		}
		ts.TotalHuman = HumanBytes(ts.TotalBytes)
		ts.IndexHuman = HumanBytes(ts.IndexBytes)
		if total := ts.LiveRows + ts.DeadRows; total > 0 {
			ts.DeadRatioPct = math.Round((float64(ts.DeadRows)/float64(total))*1000) / 10
		}
		snap.Tables = append(snap.Tables, ts)
	}
	if err := rows.Err(); err != nil {
		return snap, err
	}

	// Unused non-unique indexes (candidates for write-amplification reduction)
	idxRows, err := p.db.QueryContext(ctx, `
		SELECT
			s.schemaname,
			s.relname,
			s.indexrelname,
			s.idx_scan,
			pg_relation_size(s.indexrelid)
		FROM pg_stat_user_indexes s
		JOIN pg_index i ON s.indexrelid = i.indexrelid
		WHERE s.idx_scan = 0 AND NOT i.indisunique AND NOT i.indisprimary
		ORDER BY pg_relation_size(s.indexrelid) DESC
		LIMIT $1
	`, limit)
	if err == nil {
		defer idxRows.Close()
		for idxRows.Next() {
			var ui UnusedIndex
			if err := idxRows.Scan(&ui.Schema, &ui.Table, &ui.Index, &ui.Scans, &ui.SizeBytes); err == nil {
				ui.SizeHuman = HumanBytes(ui.SizeBytes)
				snap.UnusedIndexes = append(snap.UnusedIndexes, ui)
			}
		}
	}

	return snap, nil
}

func (p *postgresInspector) ExecuteQuery(ctx context.Context, sqlText string, opts QueryOptions) (QueryResult, error) {
	return executeSQL(ctx, p.db, instance.EnginePostgres, sqlText, opts)
}

func sanitizeSQL(s string) string {
	return strings.TrimSpace(s)
}
