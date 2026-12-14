package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

const DefaultLoggingEndpoint = "https://logging.googleapis.com"

// Entry represents a single Cloud SQL database log record from Google Cloud Logging.
type Entry struct {
	Timestamp time.Time `json:"timestamp"`
	Severity  string    `json:"severity"`
	LogName   string    `json:"logName,omitempty"`
	Message   string    `json:"message"`
}

// AnomalyGroup clusters recurring database errors/slow-query signals into actionable insights.
type AnomalyGroup struct {
	Code           string `json:"code"`
	Severity       string `json:"severity"`
	Count          int    `json:"count"`
	Sample         string `json:"sample"`
	Recommendation string `json:"recommendation"`
}

// QueryOptions controls filtering when listing Cloud SQL logs.
type QueryOptions struct {
	ConnectionName instance.ConnectionName
	Severity       string        // e.g. ERROR, WARNING, INFO
	Since          time.Duration // defaults to 1h
	FilterText     string        // optional substring filter
	Limit          int           // defaults to 50
}

// Report bundles raw log entries with grouped anomaly diagnostics.
type Report struct {
	Instance   string         `json:"instance"`
	Filter     string         `json:"filter"`
	Entries    []Entry        `json:"entries"`
	Anomalies  []AnomalyGroup `json:"anomalies,omitempty"`
	EntryCount int            `json:"entryCount"`
}

// Client abstracts Cloud Logging v2 entry retrieval for production & offline emulator testing.
type Client interface {
	List(ctx context.Context, opts QueryOptions) ([]Entry, string, error)
}

// HTTPClient queries Google Cloud Logging REST API v2 (`entries:list`) using a short-lived Bearer token.
type HTTPClient struct {
	Endpoint   string
	HTTP       *http.Client
	Admin      gcp.AdminClient
	SkipAuth   bool
	Now        func() time.Time
}

// BuildCloudSQLFilter constructs a standard Google Cloud Logging filter for a Cloud SQL instance.
func BuildCloudSQLFilter(opts QueryOptions, now time.Time) string {
	if opts.Since <= 0 {
		opts.Since = time.Hour
	}
	parts := []string{
		`resource.type="cloudsql_database"`,
		fmt.Sprintf(`resource.labels.database_id="%s:%s"`, opts.ConnectionName.Project, opts.ConnectionName.Instance),
		fmt.Sprintf(`timestamp>="%s"`, now.Add(-opts.Since).UTC().Format(time.RFC3339)),
	}
	if sev := strings.ToUpper(strings.TrimSpace(opts.Severity)); sev != "" {
		parts = append(parts, fmt.Sprintf(`severity>=%s`, sev))
	}
	if txt := strings.TrimSpace(opts.FilterText); txt != "" {
		escaped := strings.ReplaceAll(txt, `"`, `\"`)
		parts = append(parts, fmt.Sprintf(`textPayload:"%s"`, escaped))
	}
	return strings.Join(parts, " AND ")
}

// List fetches matching Cloud SQL log entries from Cloud Logging REST v2.
func (c *HTTPClient) List(ctx context.Context, opts QueryOptions) ([]Entry, string, error) {
	ep := strings.TrimRight(c.Endpoint, "/")
	if ep == "" {
		ep = DefaultLoggingEndpoint
	}
	nowFn := c.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	filter := BuildCloudSQLFilter(opts, nowFn())

	reqBody, _ := json.Marshal(map[string]any{
		"resourceNames": []string{"projects/" + opts.ConnectionName.Project},
		"filter":        filter,
		"orderBy":       "timestamp desc",
		"pageSize":      limit,
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ep+"/v2/entries:list", bytes.NewReader(reqBody))
	if err != nil {
		return nil, filter, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if !c.SkipAuth && c.Admin != nil {
		tok, tErr := c.Admin.AccessToken(ctx)
		if tErr != nil {
			return nil, filter, fmt.Errorf("obtaining GCP access token for Cloud Logging: %w", tErr)
		}
		httpReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	}

	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return nil, filter, fmt.Errorf("querying Cloud Logging API: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, filter, err
	}
	if resp.StatusCode >= 300 {
		return nil, filter, fmt.Errorf("Cloud Logging API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Entries []struct {
			Timestamp   string         `json:"timestamp"`
			Severity    string         `json:"severity"`
			LogName     string         `json:"logName"`
			TextPayload string         `json:"textPayload"`
			JSONPayload map[string]any `json:"jsonPayload"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, filter, fmt.Errorf("decoding Cloud Logging response: %w", err)
	}

	out := make([]Entry, 0, len(parsed.Entries))
	for _, raw := range parsed.Entries {
		ts, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
		msg := strings.TrimSpace(raw.TextPayload)
		if msg == "" && len(raw.JSONPayload) > 0 {
			if m, ok := raw.JSONPayload["message"].(string); ok {
				msg = m
			} else {
				b, _ := json.Marshal(raw.JSONPayload)
				msg = string(b)
			}
		}
		sev := raw.Severity
		if sev == "" {
			sev = "INFO"
		}
		out = append(out, Entry{
			Timestamp: ts,
			Severity:  sev,
			LogName:   raw.LogName,
			Message:   msg,
		})
	}
	return out, filter, nil
}

// AnalyzeAnomalies clusters recurring Cloud SQL log failure patterns and maps each to a csql command.
func AnalyzeAnomalies(entries []Entry) []AnomalyGroup {
	type rule struct {
		code     string
		severity string
		match    func(lower string) bool
		rec      string
	}
	rules := []rule{
		{
			code: "TOO_MANY_CLIENTS", severity: "CRITICAL",
			match: func(s string) bool {
				return strings.Contains(s, "too many clients") || strings.Contains(s, "too many connections")
			},
			rec: "Run `csql pool-audit --max-replicas <N> --pool-size <M>` and enable Managed Connection Pooling or `csql proxy --pool-size`",
		},
		{
			code: "DEADLOCK_DETECTED", severity: "HIGH",
			match: func(s string) bool {
				return strings.Contains(s, "deadlock detected") || strings.Contains(s, "deadlock found")
			},
			rec: "Inspect lock ordering via `csql top --locks` and ensure transactions acquire row locks in deterministic primary-key order",
		},
		{
			code: "LOCK_OR_STMT_TIMEOUT", severity: "HIGH",
			match: func(s string) bool {
				return strings.Contains(s, "lock timeout") || strings.Contains(s, "statement timeout") || strings.Contains(s, "lock wait timeout")
			},
			rec: "Audit blocking DDL with `csql lint-migration` and inspect active blockers via `csql top`",
		},
		{
			code: "SLOW_QUERY_LOG", severity: "WARN",
			match: func(s string) bool {
				return strings.Contains(s, "duration:") || strings.Contains(s, "query_time:")
			},
			rec: "Run `csql explain --analyze` or `csql advise --hypopg` to eliminate sequential scans and disk sorts",
		},
		{
			code: "AUTH_OR_IAM_FAILURE", severity: "HIGH",
			match: func(s string) bool {
				return strings.Contains(s, "authentication failed") || strings.Contains(s, "permission denied") || strings.Contains(s, "access denied for user")
			},
			rec: "Run `csql doctor --iam` and `csql iam grant --preset <role>` to verify IAM bindings and DB role grants",
		},
	}

	groups := make(map[string]*AnomalyGroup)
	for _, e := range entries {
		lower := strings.ToLower(e.Message)
		for _, r := range rules {
			if r.match(lower) {
				g, ok := groups[r.code]
				if !ok {
					sample := e.Message
					if len(sample) > 140 {
						sample = sample[:137] + "..."
					}
					g = &AnomalyGroup{
						Code:           r.code,
						Severity:       r.severity,
						Sample:         sample,
						Recommendation: r.rec,
					}
					groups[r.code] = g
				}
				g.Count++
			}
		}
	}

	out := make([]AnomalyGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Code < out[j].Code
	})
	return out
}
