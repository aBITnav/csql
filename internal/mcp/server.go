package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/doctor"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/migrate"
	"github.com/aBITnav/csql/internal/redact"
	"github.com/aBITnav/csql/internal/schema"
	"github.com/aBITnav/csql/internal/version"
)

const ProtocolVersion = "2024-11-05"

// Options configures the guardrailed stdio MCP server.
type Options struct {
	ConnectionName instance.ConnectionName
	ReadOnly       bool
	MaskPII        bool
	MaxRows        int
	MaxCost        float64
	QueryTimeout   time.Duration
	AuditLogPath   string

	AdminClient gcp.AdminClient
	Inspector   dbinspect.Inspector
	SchemaFn    func(ctx context.Context) ([]schema.TableDef, error)
	ExplainFn   func(ctx context.Context, sqlText string, analyze bool) (explain.Report, error)
}

// AuditEntry is appended to the JSONL audit log without ever storing raw PII.
type AuditEntry struct {
	Timestamp     time.Time `json:"timestamp"`
	Tool          string    `json:"tool"`
	Instance      string    `json:"instance"`
	SQLHash       string    `json:"sqlHash,omitempty"`
	RowCount      int       `json:"rowCount,omitempty"`
	RedactedCount int       `json:"redactedCount,omitempty"`
	Blocked       bool      `json:"blocked,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	DurationMs    int64     `json:"durationMs"`
}

// Server implements a zero-dependency stdio JSON-RPC 2.0 MCP server for Cloud SQL.
type Server struct {
	opts     Options
	redactor *redact.Redactor
	auditMu  sync.Mutex
	auditOut io.Writer
}

// NewServer creates a guardrailed MCP Server.
func NewServer(opts Options) (*Server, error) {
	if opts.MaxRows <= 0 {
		opts.MaxRows = 100
	}
	if opts.QueryTimeout <= 0 {
		opts.QueryTimeout = 15 * time.Second
	}
	s := &Server{
		opts:     opts,
		redactor: redact.New(opts.MaskPII),
	}
	if opts.AuditLogPath != "" {
		f, err := os.OpenFile(opts.AuditLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("opening MCP audit log %s: %w", opts.AuditLogPath, err)
		}
		s.auditOut = f
	}
	return s, nil
}

// Close closes the optional audit log file if opened.
func (s *Server) Close() error {
	if c, ok := s.auditOut.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve runs the stdio JSON-RPC 2.0 loop until EOF or context cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}

		// JSON-RPC notifications (no ID) require no response.
		if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
			continue
		}

		resp := s.HandleRequest(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// HandleRequest dispatches a single MCP JSON-RPC 2.0 request.
func (s *Server) HandleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "csql-mcp",
					"version": version.Version,
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": s.toolDefinitions()}}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid tool call params: " + err.Error()}}
		}
		res, isErr := s.callTool(ctx, params.Name, params.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": res}},
				"isError": isErr,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "csql_schema_context",
			"description": "Return a compact, token-budgeted FK-graph schema digest with PII column tags (avoids full pg_dump context bloat).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tables":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional seed table names"},
					"depth":      map[string]any{"type": "integer", "description": "FK neighborhood hop depth (default 1)"},
					"max_tokens": map[string]any{"type": "integer", "description": "Output token ceiling (default 4000)"},
				},
			},
		},
		{
			"name":        "csql_safe_query",
			"description": "Execute a guardrailed SQL query with server-side READ ONLY transaction, EXPLAIN cost gate, row cap, and automatic streaming PII redaction.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sql"},
				"properties": map[string]any{
					"sql":      map[string]any{"type": "string", "description": "SQL query to execute"},
					"max_rows": map[string]any{"type": "integer", "description": "Max rows to return (capped by server policy)"},
				},
			},
		},
		{
			"name":        "csql_explain",
			"description": "Analyze a SQL query execution plan via EXPLAIN (FORMAT JSON) and surface seq-scans, disk sorts, stale stats, and candidate CREATE INDEX CONCURRENTLY statements.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sql"},
				"properties": map[string]any{
					"sql":     map[string]any{"type": "string"},
					"analyze": map[string]any{"type": "boolean", "description": "Run EXPLAIN ANALYZE inside a rolled-back READ ONLY transaction"},
				},
			},
		},
		{
			"name":        "csql_health",
			"description": "Inspect live internal DB health: connection utilization, cache hit ratio, DB size, lock waiters, and replication lag.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "csql_top_queries",
			"description": "Inspect live active queries, blocking lock contention chains, and top slow query digests (with PII redacted).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer"},
				},
			},
		},
		{
			"name":        "csql_lint_migration",
			"description": "Lint a SQL migration script against zero-downtime locking rules (CONCURRENTLY, NOT VALID, lock_timeout, destructive DDL, active Cloud SQL ops).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sql"},
				"properties": map[string]any{
					"sql": map[string]any{"type": "string", "description": "Migration SQL text to lint"},
				},
			},
		},
		{
			"name":        "csql_backup_status",
			"description": "Verify Cloud SQL Automated Backups, Point-in-Time Recovery (PITR), and latest backup RPO freshness.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "csql_doctor",
			"description": "Run Cloud SQL connectivity, IAM flag, network routing, TLS, and backup diagnostics.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) (string, bool) {
	start := time.Now()
	entry := AuditEntry{
		Timestamp: start.UTC(),
		Tool:      name,
		Instance:  s.opts.ConnectionName.String(),
	}
	defer func() {
		entry.DurationMs = time.Since(start).Milliseconds()
		s.writeAudit(entry)
	}()

	switch name {
	case "csql_schema_context":
		if s.opts.SchemaFn == nil {
			return errJSON("schema introspection is not configured"), true
		}
		all, err := s.opts.SchemaFn(ctx)
		if err != nil {
			return errJSON(err.Error()), true
		}
		seeds := strSliceArg(args["tables"])
		depth := intArg(args["depth"], 1)
		maxTok := intArg(args["max_tokens"], 4000)
		filtered := schema.FilterNeighborhood(all, seeds, depth)
		g := schema.Graph{
			TotalTables:  len(all),
			SelectedSeed: seeds,
			Depth:        depth,
			Tables:       filtered,
		}
		text, _ := schema.RenderCompact(g, maxTok)
		return text, false

	case "csql_safe_query":
		sqlText := strArg(args["sql"])
		entry.SQLHash = hashSQL(sqlText)
		if strings.TrimSpace(sqlText) == "" {
			entry.Blocked = true
			entry.Reason = "empty sql"
			return errJSON("sql argument is required"), true
		}
		if s.opts.ReadOnly && isWriteSQL(sqlText) {
			entry.Blocked = true
			entry.Reason = "write blocked in read-only mode"
			return errJSON("CSQL_ERR_READ_ONLY: write/DDL statements are blocked by csql mcp --read-only"), true
		}

		// Pre-execution EXPLAIN cost gate
		if s.opts.MaxCost > 0 && s.opts.ExplainFn != nil {
			plan, pErr := s.opts.ExplainFn(ctx, sqlText, false)
			if pErr == nil && plan.TotalCost > s.opts.MaxCost {
				entry.Blocked = true
				entry.Reason = fmt.Sprintf("cost %.1f > max %.1f", plan.TotalCost, s.opts.MaxCost)
				return mustJSON(map[string]any{
					"ok":               false,
					"errorCode":        "CSQL_ERR_QUERY_COST_EXCEEDED",
					"message":          fmt.Sprintf("Query blocked by cost gate: estimated cost %.1f exceeds --max-cost %.1f", plan.TotalCost, s.opts.MaxCost),
					"issues":           plan.Issues,
					"candidateIndexes": plan.CandidateIndexes,
				}), true
			}
		}

		if s.opts.Inspector == nil {
			return errJSON("database inspector not connected"), true
		}
		maxRows := intArg(args["max_rows"], s.opts.MaxRows)
		if maxRows > s.opts.MaxRows {
			maxRows = s.opts.MaxRows
		}
		qr, err := s.opts.Inspector.ExecuteQuery(ctx, sqlText, dbinspect.QueryOptions{
			ReadOnly: s.opts.ReadOnly,
			MaxRows:  maxRows,
			Timeout:  s.opts.QueryTimeout,
		})
		if err != nil {
			return errJSON(err.Error()), true
		}
		redacted, rStats := s.redactor.RedactQueryResult(qr)
		entry.RowCount = redacted.RowCount
		entry.RedactedCount = rStats.TotalRedacted
		return mustJSON(map[string]any{
			"ok":          true,
			"result":      redacted,
			"piiRedacted": rStats,
		}), false

	case "csql_explain":
		sqlText := strArg(args["sql"])
		entry.SQLHash = hashSQL(sqlText)
		if s.opts.ExplainFn == nil {
			return errJSON("EXPLAIN analyzer is not configured"), true
		}
		analyze, _ := args["analyze"].(bool)
		plan, err := s.opts.ExplainFn(ctx, sqlText, analyze)
		if err != nil {
			return errJSON(err.Error()), true
		}
		plan.RawPlanJSON = "" // save agent context tokens
		return mustJSON(plan), false

	case "csql_health":
		if s.opts.Inspector == nil {
			return errJSON("database inspector not connected"), true
		}
		h, err := s.opts.Inspector.Health(ctx)
		if err != nil {
			return errJSON(err.Error()), true
		}
		return mustJSON(h), false

	case "csql_top_queries":
		if s.opts.Inspector == nil {
			return errJSON("database inspector not connected"), true
		}
		limit := intArg(args["limit"], 15)
		active, err := s.opts.Inspector.ActiveQueries(ctx, limit, false)
		if err != nil {
			return errJSON(err.Error()), true
		}
		for i := range active {
			active[i].Query, _ = s.redactor.RedactString(active[i].Query)
		}
		locks, _ := s.opts.Inspector.Locks(ctx)
		slow, note, _ := s.opts.Inspector.SlowQueries(ctx, 10)
		return mustJSON(map[string]any{
			"activeQueries": active,
			"locks":         locks,
			"slowQueries":   slow,
			"slowNote":      note,
		}), false

	case "csql_lint_migration":
		sqlText := strArg(args["sql"])
		entry.SQLHash = hashSQL(sqlText)
		lintOpts := migrate.Options{}
		if s.opts.AdminClient != nil {
			if ops, err := s.opts.AdminClient.ListOperations(ctx, s.opts.ConnectionName, 5); err == nil {
				lintOpts.ActiveOperations = ops
			}
		}
		if s.opts.SchemaFn != nil {
			if tables, err := s.opts.SchemaFn(ctx); err == nil {
				counts := make(map[string]int64, len(tables))
				for _, t := range tables {
					counts[strings.ToLower(t.Name)] = t.ApproxRows
				}
				lintOpts.TableRowCounts = counts
			}
		}
		rep := migrate.Lint(sqlText, lintOpts)
		return mustJSON(rep), !rep.Safe

	case "csql_backup_status":
		if s.opts.AdminClient == nil {
			return errJSON("admin client not configured"), true
		}
		guard := backup.NewGuard(s.opts.AdminClient)
		rep, err := guard.Evaluate(ctx, s.opts.ConnectionName, backup.DefaultPolicy())
		if err != nil {
			return errJSON(err.Error()), true
		}
		return mustJSON(rep), !rep.Passed

	case "csql_doctor":
		if s.opts.AdminClient == nil {
			return errJSON("admin client not configured"), true
		}
		dr := doctor.NewRunner(s.opts.AdminClient)
		rep := dr.Run(ctx, doctor.Options{
			ConnectionName: s.opts.ConnectionName,
			IAMAuth:        true,
			SkipDialProbe:  true,
		})
		return mustJSON(rep), !rep.Healthy

	default:
		return errJSON("unknown tool: " + name), true
	}
}

func (s *Server) writeAudit(e AuditEntry) {
	if s.auditOut == nil {
		return
	}
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	_ = json.NewEncoder(s.auditOut).Encode(e)
}

func isWriteSQL(q string) bool {
	// Strip leading SQL comments before inspecting statement verb.
	s := strings.TrimSpace(q)
	for {
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = strings.TrimSpace(s[idx+1:])
				continue
			}
			return false
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s, "*/"); idx >= 0 {
				s = strings.TrimSpace(s[idx+2:])
				continue
			}
			return false
		}
		break
	}
	u := strings.ToUpper(s)
	writeVerbs := []string{"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "TRUNCATE", "CREATE", "GRANT", "REVOKE", "COPY"}
	for _, kw := range writeVerbs {
		if u == kw || strings.HasPrefix(u, kw+" ") || strings.HasPrefix(u, kw+"\t") || strings.HasPrefix(u, kw+"\n") {
			return true
		}
	}
	// Catch data-modifying CTEs like WITH d AS (DELETE FROM ...)
	if strings.HasPrefix(u, "WITH ") || strings.HasPrefix(u, "WITH\t") || strings.HasPrefix(u, "WITH\n") {
		for _, kw := range []string{"(INSERT ", "(UPDATE ", "(DELETE ", " INSERT ", " UPDATE ", " DELETE "} {
			if strings.Contains(u, kw) {
				return true
			}
		}
	}
	return false
}

func hashSQL(q string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(q)))
	return hex.EncodeToString(sum[:8])
}

func strArg(v any) string {
	s, _ := v.(string)
	return s
}

func intArg(v any, def int) int {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int(n)
		}
	case int:
		if n > 0 {
			return n
		}
	}
	return def
}

func strSliceArg(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func mustJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return errJSON(errors.New("marshal failure").Error())
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func errJSON(msg string) string {
	b, _ := json.Marshal(map[string]any{"ok": false, "error": msg})
	return string(b)
}
