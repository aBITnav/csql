package dbinspect

import (
	"context"
	"database/sql"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

// DBHealth captures high-level internal database health & operational telemetry.
type DBHealth struct {
	Engine            instance.Engine `json:"engine"`
	ServerVersion     string          `json:"serverVersion"`
	CurrentDatabase   string          `json:"currentDatabase"`
	UptimeSeconds     int64           `json:"uptimeSeconds,omitempty"`
	MaxConnections    int             `json:"maxConnections"`
	TotalConnections  int             `json:"totalConnections"`
	ActiveConnections int             `json:"activeConnections"`
	IdleConnections   int             `json:"idleConnections"`
	IdleInTx          int             `json:"idleInTransaction"`
	WaitingOnLocks    int             `json:"waitingOnLocks"`
	ConnectionPct     float64         `json:"connectionUsagePercent"`
	CacheHitRatioPct  float64         `json:"cacheHitRatioPercent,omitempty"`
	DatabaseSizeBytes int64           `json:"databaseSizeBytes,omitempty"`
	DatabaseSizeHuman string          `json:"databaseSizeHuman,omitempty"`
	IsReplica         bool            `json:"isReplica"`
	ReplicationLagSec *float64        `json:"replicationLagSeconds,omitempty"`
	CollectedAt       time.Time       `json:"collectedAt"`
}

// ActiveQuery represents an in-flight session or query inside the database.
type ActiveQuery struct {
	PID         string  `json:"pid"`
	User        string  `json:"user"`
	Database    string  `json:"database"`
	State       string  `json:"state"`
	WaitEvent   string  `json:"waitEvent,omitempty"`
	BlockedBy   string  `json:"blockedBy,omitempty"`
	DurationSec float64 `json:"durationSeconds"`
	Query       string  `json:"query"`
}

// LockContention describes a blocked query and the session holding the lock.
type LockContention struct {
	BlockedPID    string  `json:"blockedPid"`
	BlockedUser   string  `json:"blockedUser"`
	BlockedQuery  string  `json:"blockedQuery"`
	BlockingPID   string  `json:"blockingPid"`
	BlockingUser  string  `json:"blockingUser"`
	BlockingQuery string  `json:"blockingQuery"`
	WaitSeconds   float64 `json:"waitSeconds"`
}

// SlowQuery captures aggregated statement latency telemetry (pg_stat_statements / performance_schema).
type SlowQuery struct {
	Query       string  `json:"query"`
	Calls       int64   `json:"calls"`
	TotalTimeMs float64 `json:"totalTimeMs"`
	MeanTimeMs  float64 `json:"meanTimeMs"`
	Rows        int64   `json:"rows"`
}

// TableStat captures table storage footprint, row estimate, and bloat/dead-tuple signals.
type TableStat struct {
	Schema       string  `json:"schema"`
	Table        string  `json:"table"`
	LiveRows     int64   `json:"liveRows"`
	DeadRows     int64   `json:"deadRows,omitempty"`
	DeadRatioPct float64 `json:"deadRatioPercent,omitempty"`
	TotalBytes   int64   `json:"totalBytes"`
	TotalHuman   string  `json:"totalHuman"`
	IndexBytes   int64   `json:"indexBytes"`
	IndexHuman   string  `json:"indexHuman"`
}

// UnusedIndex identifies indexes that consume storage & write overhead with zero scans.
type UnusedIndex struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Index      string `json:"index"`
	Scans      int64  `json:"scans"`
	SizeBytes  int64  `json:"sizeBytes"`
	SizeHuman  string `json:"sizeHuman"`
}

// TopSnapshot aggregates active queries, lock waits, and slow query digests.
type TopSnapshot struct {
	Health        DBHealth         `json:"health"`
	ActiveQueries []ActiveQuery    `json:"activeQueries"`
	Locks         []LockContention `json:"locks"`
	SlowQueries   []SlowQuery      `json:"slowQueries,omitempty"`
	SlowNote      string           `json:"slowNote,omitempty"`
}

// SchemaSnapshot aggregates table footprints and unused-index candidates.
type SchemaSnapshot struct {
	Engine        instance.Engine `json:"engine"`
	Database      string          `json:"database"`
	Tables        []TableStat     `json:"tables"`
	UnusedIndexes []UnusedIndex   `json:"unusedIndexes"`
}

// QueryResult captures tabular output from `csql query`.
type QueryResult struct {
	Columns    []string        `json:"columns"`
	Rows       [][]string      `json:"rows"`
	RowCount   int             `json:"rowCount"`
	DurationMs float64         `json:"durationMs"`
	ReadOnly   bool            `json:"readOnly"`
	Truncated  bool            `json:"truncated,omitempty"`
}

// Inspector provides engine-agnostic internal DB observability & ad-hoc SQL execution.
type Inspector interface {
	Health(ctx context.Context) (DBHealth, error)
	ActiveQueries(ctx context.Context, limit int, includeIdle bool) ([]ActiveQuery, error)
	Locks(ctx context.Context) ([]LockContention, error)
	SlowQueries(ctx context.Context, limit int) ([]SlowQuery, string, error)
	SchemaStats(ctx context.Context, limit int) (SchemaSnapshot, error)
	ExecuteQuery(ctx context.Context, sqlText string, opts QueryOptions) (QueryResult, error)
	Close() error
}

// QueryOptions controls safety and formatting constraints for `csql query`.
type QueryOptions struct {
	ReadOnly bool
	MaxRows  int
	Timeout  time.Duration
}

// OpenParams defines connection parameters over an active local loopback tunnel.
type OpenParams struct {
	Engine   instance.Engine
	Host     string
	Port     int
	User     string
	Password string
	Database string
	IAMAuth  bool
}

// NewFromSQLDB wraps an existing *sql.DB (used in both production and deterministic unit tests).
func NewFromSQLDB(db *sql.DB, engine instance.Engine, database string) Inspector {
	switch engine {
	case instance.EngineMySQL:
		return &mysqlInspector{db: db, database: database}
	case instance.EngineSQLServer:
		return &mssqlInspector{db: db, database: database}
	default:
		return &postgresInspector{db: db, database: database}
	}
}
