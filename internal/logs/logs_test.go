package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

func TestHTTPClientListAndAnomalyGrouping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/entries:list" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"entries": []map[string]any{
				{"timestamp": "2026-12-14T10:00:00Z", "severity": "ERROR", "textPayload": "FATAL: sorry, too many clients already"},
				{"timestamp": "2026-12-14T09:59:00Z", "severity": "ERROR", "textPayload": "FATAL: sorry, too many clients already"},
				{"timestamp": "2026-12-14T09:58:00Z", "severity": "ERROR", "textPayload": "ERROR: deadlock detected on relation orders"},
				{"timestamp": "2026-12-14T09:57:00Z", "severity": "INFO", "textPayload": "LOG: duration: 1842.312 ms  statement: SELECT * FROM orders"},
				{"timestamp": "2026-12-14T09:56:00Z", "severity": "ERROR", "textPayload": "ERROR: permission denied for table users_pii"},
			},
		})
	}))
	defer srv.Close()

	cn, _ := instance.ParseConnectionName("acme-proj:us-central1:prod-pg")
	c := &HTTPClient{
		Endpoint: srv.URL,
		SkipAuth: true,
		Now:      func() time.Time { return time.Date(2026, 12, 14, 10, 5, 0, 0, time.UTC) },
	}

	entries, filter, err := c.List(context.Background(), QueryOptions{
		ConnectionName: cn,
		Severity:       "INFO",
		Since:          time.Hour,
		Limit:          20,
	})
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if !strings.Contains(filter, `resource.labels.database_id="acme-proj:prod-pg"`) {
		t.Fatalf("unexpected logging filter: %s", filter)
	}
	if len(entries) != 5 {
		t.Fatalf("expected 5 log entries, got %d", len(entries))
	}

	anomalies := AnalyzeAnomalies(entries)
	if len(anomalies) != 4 {
		t.Fatalf("expected 4 anomaly groups, got %+v", anomalies)
	}
	if anomalies[0].Code != "TOO_MANY_CLIENTS" || anomalies[0].Count != 2 {
		t.Fatalf("expected TOO_MANY_CLIENTS (count=2) first, got %+v", anomalies[0])
	}
}
