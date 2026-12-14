package tunnel

import (
	"bytes"
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"
)

// RouteTarget determines whether a SQL statement should run on the primary or a read replica.
type RouteTarget string

const (
	RoutePrimary RouteTarget = "primary"
	RouteReplica RouteTarget = "replica"
)

// SQLAction categorizes a statement's effect on transaction state and routing.
type SQLAction int

const (
	ActionRead SQLAction = iota
	ActionWrite
	ActionTxBegin
	ActionTxEnd
)

// ClassifySQL inspects a top-level SQL statement (stripping leading comments) and returns
// whether it is a safe read, a write/locking statement, or a transaction boundary.
func ClassifySQL(sqlText string) SQLAction {
	s := stripLeadingComments(sqlText)
	if s == "" {
		return ActionRead
	}
	u := strings.ToUpper(s)

	// Transaction boundaries pin traffic to primary until COMMIT/ROLLBACK.
	if hasVerb(u, "BEGIN") || strings.HasPrefix(u, "START TRANSACTION") {
		return ActionTxBegin
	}
	if hasVerb(u, "COMMIT") || hasVerb(u, "ROLLBACK") || hasVerb(u, "END") {
		return ActionTxEnd
	}

	// Locking SELECTs (FOR UPDATE / FOR SHARE / FOR NO KEY UPDATE) MUST run on primary.
	if hasVerb(u, "SELECT") || hasVerb(u, "SHOW") || hasVerb(u, "EXPLAIN") || hasVerb(u, "DESCRIBE") || hasVerb(u, "DESC") {
		if strings.Contains(u, " FOR UPDATE") || strings.Contains(u, " FOR SHARE") || strings.Contains(u, " FOR NO KEY UPDATE") || strings.Contains(u, " FOR KEY SHARE") {
			return ActionWrite
		}
		if strings.Contains(u, " NEXTVAL(") || strings.Contains(u, " SETVAL(") || strings.Contains(u, " PG_ADVISORY_LOCK") {
			return ActionWrite
		}
		return ActionRead
	}

	// Read-only CTEs route to replica unless they contain data-modifying statements.
	if hasVerb(u, "WITH") {
		for _, kw := range []string{"(INSERT ", "(UPDATE ", "(DELETE ", " INSERT ", " UPDATE ", " DELETE ", " FOR UPDATE"} {
			if strings.Contains(u, kw) {
				return ActionWrite
			}
		}
		return ActionRead
	}

	return ActionWrite
}

// ExtractPGWireQuery extracts the SQL string from a PostgreSQL v3 frontend message
// ('Q' Simple Query or 'P' Parse). Returns ("", false) for non-query messages.
func ExtractPGWireQuery(pkt []byte) (string, bool) {
	if len(pkt) < 6 {
		return "", false
	}
	msgType := pkt[0]
	msgLen := int(binary.BigEndian.Uint32(pkt[1:5]))
	if msgLen < 4 || 1+msgLen > len(pkt) {
		return "", false
	}
	payload := pkt[5 : 1+msgLen]
	switch msgType {
	case 'Q':
		// Null-terminated SQL string
		q := bytes.TrimRight(payload, "\x00")
		return string(q), true
	case 'P':
		// Parse: statementName\0 + query\0 + paramCount(int16)...
		idx := bytes.IndexByte(payload, 0)
		if idx < 0 || idx+1 >= len(payload) {
			return "", false
		}
		rest := payload[idx+1:]
		qEnd := bytes.IndexByte(rest, 0)
		if qEnd < 0 {
			return string(rest), true
		}
		return string(rest[:qEnd]), true
	default:
		return "", false
	}
}

// ExtractMySQLWireQuery extracts the SQL string from a MySQL COM_QUERY (0x03) packet.
func ExtractMySQLWireQuery(pkt []byte) (string, bool) {
	// MySQL packet header: 3-byte little-endian payload length + 1-byte sequence ID + payload
	if len(pkt) < 5 {
		return "", false
	}
	payloadLen := int(pkt[0]) | int(pkt[1])<<8 | int(pkt[2])<<16
	if payloadLen < 2 || 4+payloadLen > len(pkt) {
		return "", false
	}
	if pkt[4] != 0x03 { // COM_QUERY
		return "", false
	}
	return string(pkt[5 : 4+payloadLen]), true
}

// RWSessionRouter tracks per-session transaction pinning and routes statements cleanly
// between primary and read replicas while maintaining thread-safe routing counters.
type RWSessionRouter struct {
	mu           sync.Mutex
	inTx         bool
	hasReplicas  bool
	readsRouted  atomic.Int64
	writesRouted atomic.Int64
}

// NewRWSessionRouter creates a new SQL-aware read/write router for a client session.
func NewRWSessionRouter(hasReplicas bool) *RWSessionRouter {
	return &RWSessionRouter{hasReplicas: hasReplicas}
}

// Route decides whether sqlText goes to RouteReplica or RoutePrimary, updating tx state.
func (r *RWSessionRouter) Route(sqlText string) RouteTarget {
	r.mu.Lock()
	defer r.mu.Unlock()

	act := ClassifySQL(sqlText)
	switch act {
	case ActionTxBegin:
		r.inTx = true
		r.writesRouted.Add(1)
		return RoutePrimary
	case ActionTxEnd:
		r.inTx = false
		r.writesRouted.Add(1)
		return RoutePrimary
	case ActionWrite:
		r.writesRouted.Add(1)
		return RoutePrimary
	default: // ActionRead
		if r.inTx || !r.hasReplicas {
			r.writesRouted.Add(1)
			return RoutePrimary
		}
		r.readsRouted.Add(1)
		return RouteReplica
	}
}

// InTransaction reports whether the session is currently pinned to primary inside a transaction.
func (r *RWSessionRouter) InTransaction() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inTx
}

// Counts returns (readsRouted, writesRouted).
func (r *RWSessionRouter) Counts() (int64, int64) {
	return r.readsRouted.Load(), r.writesRouted.Load()
}

func stripLeadingComments(q string) string {
	s := strings.TrimSpace(q)
	for {
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s, "*/"); idx >= 0 {
				s = strings.TrimSpace(s[idx+2:])
				continue
			}
			return ""
		}
		break
	}
	return s
}

func hasVerb(upper, verb string) bool {
	return upper == verb || strings.HasPrefix(upper, verb+" ") || strings.HasPrefix(upper, verb+"\t") || strings.HasPrefix(upper, verb+"\n") || strings.HasPrefix(upper, verb+";")
}
