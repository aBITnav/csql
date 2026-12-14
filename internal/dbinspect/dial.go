package dbinspect

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/aBITnav/csql/internal/instance"
	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"
)

// Open opens a live *sql.DB connection through the local csql mTLS+IAM tunnel
// and returns an engine-specific Inspector.
func Open(ctx context.Context, p OpenParams) (Inspector, error) {
	db, err := OpenRaw(ctx, p)
	if err != nil {
		return nil, err
	}
	return NewFromSQLDB(db, p.Engine, p.Database), nil
}

// OpenRaw opens and pings a raw *sql.DB through the local csql loopback tunnel.
func OpenRaw(ctx context.Context, p OpenParams) (*sql.DB, error) {
	host := p.Host
	if host == "" {
		host = "127.0.0.1"
	}

	var (
		driverName string
		dsn        string
	)

	switch p.Engine {
	case instance.EnginePostgres:
		driverName = "pgx"
		dbName := p.Database
		if dbName == "" {
			dbName = "postgres"
		}
		u := &url.URL{
			Scheme: "postgres",
			Host:   net.JoinHostPort(host, strconv.Itoa(p.Port)),
			Path:   "/" + dbName,
		}
		if p.User != "" {
			if p.Password != "" {
				u.User = url.UserPassword(p.User, p.Password)
			} else {
				u.User = url.User(p.User)
			}
		}
		q := u.Query()
		q.Set("sslmode", "disable") // loopback to embedded mTLS 1.3 connector
		u.RawQuery = q.Encode()
		dsn = u.String()

	case instance.EngineMySQL:
		driverName = "mysql"
		cfg := mysql.NewConfig()
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(host, strconv.Itoa(p.Port))
		cfg.User = p.User
		cfg.Passwd = p.Password
		cfg.DBName = p.Database
		cfg.ParseTime = true
		cfg.AllowCleartextPasswords = p.IAMAuth
		cfg.Timeout = 10 * time.Second
		dsn = cfg.FormatDSN()

	case instance.EngineSQLServer:
		driverName = "sqlserver"
		dsn = BuildSQLServerDSN(p)

	default:
		return nil, fmt.Errorf("internal DB inspection is supported for postgres, mysql, and sqlserver (got %q)", p.Engine)
	}

	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("opening %s connection: %w", p.Engine, err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connecting to %s over tunnel %s:%d: %w", p.Engine, host, p.Port, err)
	}

	return db, nil
}

// HumanBytes formats byte counts cleanly (e.g., 14.2 MiB, 2.4 GiB).
func HumanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	if exp >= len(suffixes) {
		exp = len(suffixes) - 1
	}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), suffixes[exp])
}

// TruncateQuery normalizes whitespace and truncates SQL snippets cleanly for display.
func TruncateQuery(q string, maxLen int) string {
	out := make([]byte, 0, len(q))
	prevSpace := false
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\n' || c == '\r' || c == '\t' || c == ' ' {
			if !prevSpace && len(out) > 0 {
				out = append(out, ' ')
			}
			prevSpace = true
		} else {
			out = append(out, c)
			prevSpace = false
		}
	}
	s := string(out)
	if len(s) > 0 && s[len(s)-1] == ' ' {
		s = s[:len(s)-1]
	}
	if maxLen > 3 && len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}
