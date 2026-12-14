package instance

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Engine represents a normalized Cloud SQL database engine family.
type Engine string

const (
	EnginePostgres  Engine = "postgres"
	EngineMySQL     Engine = "mysql"
	EngineSQLServer Engine = "sqlserver"
	EngineUnknown   Engine = "unknown"
)

// IPType represents the Cloud SQL connection IP routing mode.
type IPType string

const (
	IPTypePublic  IPType = "public"
	IPTypePrivate IPType = "private"
	IPTypePSC     IPType = "psc"
	IPTypeAuto    IPType = "auto"
)

var (
	// ErrInvalidConnectionName is returned when a connection name does not match project:region:instance.
	ErrInvalidConnectionName = errors.New("invalid Cloud SQL connection name")

	regionPattern   = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	instancePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,97}$`)
	projectPattern  = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,29}$`)
)

// ConnectionName represents a parsed Cloud SQL instance connection name.
// It supports both standard projects (project:region:instance) and
// domain-scoped GCP projects (example.com:project:region:instance).
type ConnectionName struct {
	Project  string `json:"project"`
	Region   string `json:"region"`
	Instance string `json:"instance"`
}

// ParseConnectionName parses and validates a Cloud SQL connection name.
func ParseConnectionName(raw string) (ConnectionName, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ConnectionName{}, fmt.Errorf("%w: empty value (expected project:region:instance)", ErrInvalidConnectionName)
	}

	parts := strings.Split(trimmed, ":")
	var cn ConnectionName
	switch len(parts) {
	case 3:
		cn = ConnectionName{
			Project:  parts[0],
			Region:   parts[1],
			Instance: parts[2],
		}
	case 4:
		// Domain-scoped project ID: domain:project:region:instance
		cn = ConnectionName{
			Project:  parts[0] + ":" + parts[1],
			Region:   parts[2],
			Instance: parts[3],
		}
	default:
		return ConnectionName{}, fmt.Errorf("%w %q: expected project:region:instance", ErrInvalidConnectionName, raw)
	}

	if !projectPattern.MatchString(cn.Project) {
		return ConnectionName{}, fmt.Errorf("%w %q: invalid project ID %q", ErrInvalidConnectionName, raw, cn.Project)
	}
	if !regionPattern.MatchString(cn.Region) {
		return ConnectionName{}, fmt.Errorf("%w %q: invalid region %q", ErrInvalidConnectionName, raw, cn.Region)
	}
	if !instancePattern.MatchString(cn.Instance) {
		return ConnectionName{}, fmt.Errorf("%w %q: invalid instance ID %q", ErrInvalidConnectionName, raw, cn.Instance)
	}

	return cn, nil
}

// String formats the ConnectionName in canonical project:region:instance form.
func (c ConnectionName) String() string {
	return fmt.Sprintf("%s:%s:%s", c.Project, c.Region, c.Instance)
}

// NormalizeEngine derives the Engine family from a Cloud SQL databaseVersion string
// (e.g., "POSTGRES_16", "MYSQL_8_4", "SQLSERVER_2022_STANDARD").
func NormalizeEngine(databaseVersion string) Engine {
	v := strings.ToUpper(strings.TrimSpace(databaseVersion))
	switch {
	case strings.HasPrefix(v, "POSTGRES"):
		return EnginePostgres
	case strings.HasPrefix(v, "MYSQL"):
		return EngineMySQL
	case strings.HasPrefix(v, "SQLSERVER"):
		return EngineSQLServer
	default:
		return EngineUnknown
	}
}

// DefaultPort returns the standard wire-protocol TCP port for the engine.
func (e Engine) DefaultPort() int {
	switch e {
	case EnginePostgres:
		return 5432
	case EngineMySQL:
		return 3306
	case EngineSQLServer:
		return 1433
	default:
		return 5432
	}
}

// DefaultDatabase returns the standard bootstrap database name for the engine.
func (e Engine) DefaultDatabase() string {
	switch e {
	case EnginePostgres:
		return "postgres"
	case EngineMySQL:
		return ""
	case EngineSQLServer:
		return "master"
	default:
		return ""
	}
}

// ParseIPType normalizes user-supplied IP type flags.
func ParseIPType(raw string) (IPType, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return IPTypeAuto, nil
	case "public":
		return IPTypePublic, nil
	case "private":
		return IPTypePrivate, nil
	case "psc":
		return IPTypePSC, nil
	default:
		return "", fmt.Errorf("invalid ip-type %q: must be one of auto, public, private, psc", raw)
	}
}

// FormatIAMUsername converts a Google Cloud principal email (user or service account)
// into the exact database username expected by Cloud SQL IAM Database Authentication.
//
// Rules per public Cloud SQL documentation:
//   - PostgreSQL user accounts: full email (alice@example.com)
//   - PostgreSQL service accounts: strip ".gserviceaccount.com" suffix (app@proj.iam)
//   - MySQL user & service accounts: local-part before '@' (alice or app)
func FormatIAMUsername(email string, engine Engine) string {
	cleaned := strings.TrimSpace(email)
	if cleaned == "" {
		return ""
	}
	switch engine {
	case EnginePostgres:
		if strings.HasSuffix(cleaned, ".gserviceaccount.com") {
			return strings.TrimSuffix(cleaned, ".gserviceaccount.com")
		}
		return cleaned
	case EngineMySQL:
		if idx := strings.IndexByte(cleaned, '@'); idx > 0 {
			return cleaned[:idx]
		}
		return cleaned
	default:
		return cleaned
	}
}

// BuildDatabaseURL constructs a properly escaped connection URI for the local tunnel endpoint.
func BuildDatabaseURL(engine Engine, host string, port int, user, password, database string) string {
	if host == "" {
		host = "127.0.0.1"
	}
	hostPort := net.JoinHostPort(host, strconv.Itoa(port))

	var scheme string
	switch engine {
	case EnginePostgres:
		scheme = "postgresql"
	case EngineMySQL:
		scheme = "mysql"
	case EngineSQLServer:
		scheme = "sqlserver"
	default:
		scheme = "postgresql"
	}

	u := &url.URL{
		Scheme: scheme,
		Host:   hostPort,
	}

	if user != "" {
		if password != "" {
			u.User = url.UserPassword(user, password)
		} else {
			u.User = url.User(user)
		}
	}

	if database != "" {
		u.Path = "/" + database
	}

	// Disable client-side SSL over the loopback socket because traffic is already
	// encrypted end-to-end over mTLS 1.3 by the embedded Cloud SQL connector.
	if engine == EnginePostgres {
		q := u.Query()
		q.Set("sslmode", "disable")
		u.RawQuery = q.Encode()
	}

	return u.String()
}

// BuildChildEnv returns standard environment variables injected into `csql run` child processes.
func BuildChildEnv(engine Engine, host string, port int, user, password, database string) map[string]string {
	if host == "" {
		host = "127.0.0.1"
	}
	portStr := strconv.Itoa(port)
	dbURL := BuildDatabaseURL(engine, host, port, user, password, database)

	env := map[string]string{
		"DATABASE_URL":  dbURL,
		"CSQL_HOST":     host,
		"CSQL_PORT":     portStr,
		"CSQL_ENGINE":   string(engine),
		"CSQL_DATABASE": database,
	}
	if user != "" {
		env["CSQL_USER"] = user
	}

	switch engine {
	case EnginePostgres:
		env["PGHOST"] = host
		env["PGPORT"] = portStr
		env["PGSSLMODE"] = "disable"
		if user != "" {
			env["PGUSER"] = user
		}
		if password != "" {
			env["PGPASSWORD"] = password
		}
		if database != "" {
			env["PGDATABASE"] = database
		}
	case EngineMySQL:
		env["MYSQL_HOST"] = host
		env["MYSQL_TCP_PORT"] = portStr
		if user != "" {
			env["MYSQL_USER"] = user
		}
		if password != "" {
			env["MYSQL_PWD"] = password
		}
	case EngineSQLServer:
		env["SQLCMDSERVER"] = fmt.Sprintf("%s,%s", host, portStr)
		if user != "" {
			env["SQLCMDUSER"] = user
		}
		if password != "" {
			env["SQLCMDPASSWORD"] = password
		}
		if database != "" {
			env["SQLCMDDBNAME"] = database
		}
	}

	return env
}
