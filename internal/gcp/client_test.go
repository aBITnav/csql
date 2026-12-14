package gcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

func TestSQLAdminClientMockHTTP(t *testing.T) {
	var opPolls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-proj/instances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"connectionName":  "my-proj:us-central1:prod-pg",
						"project":         "my-proj",
						"region":          "us-central1",
						"name":            "prod-pg",
						"databaseVersion": "POSTGRES_16",
						"state":           "RUNNABLE",
						"ipAddresses": []map[string]any{
							{"type": "PRIMARY", "ipAddress": "34.1.2.3"},
							{"type": "PRIVATE", "ipAddress": "10.0.0.5"},
						},
						"settings": map[string]any{
							"tier":             "db-custom-4-16384",
							"availabilityType": "REGIONAL",
							"ipConfiguration": map[string]any{
								"requireSsl": true,
								"sslMode":    "TRUSTED_CLIENT_CERTIFICATE_REQUIRED",
								"pscConfig":  map[string]any{"pscEnabled": true},
							},
							"backupConfiguration": map[string]any{
								"enabled":                    true,
								"pointInTimeRecoveryEnabled": true,
								"transactionLogRetentionDays": 7,
								"backupRetentionSettings":    map[string]any{"retainedBackups": 14},
							},
							"databaseFlags": []map[string]any{
								{"name": "cloudsql.iam_authentication", "value": "on"},
							},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-proj/instances/prod-pg/backupRuns":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id":          "101",
						"status":      "SUCCESSFUL",
						"type":        "AUTOMATED",
						"startTime":   "2026-12-13T10:00:00Z",
						"endTime":     "2026-12-13T10:05:00Z",
						"description": "nightly",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/my-proj/instances/prod-pg/backupRuns":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":          "op-bkp-1",
				"operationType": "BACKUP_VOLUME",
				"status":        "RUNNING",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-proj/operations/op-bkp-1":
			status := "RUNNING"
			if opPolls.Add(1) >= 2 {
				status = "DONE"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":          "op-bkp-1",
				"operationType": "BACKUP_VOLUME",
				"status":        status,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewSQLAdminClient(context.Background(), ClientOptions{
		Endpoint:   srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewSQLAdminClient failed: %v", err)
	}

	ctx := context.Background()
	instances, err := client.ListInstances(ctx, "my-proj")
	if err != nil {
		t.Fatalf("ListInstances failed: %v", err)
	}
	if len(instances) != 1 {
		t.Fatalf("got %d instances, want 1", len(instances))
	}
	inst := instances[0]
	if inst.Engine != instance.EnginePostgres || !inst.IAMAuthEnabled || !inst.PITREnabled || !inst.PSCEnabled || inst.PrivateIP != "10.0.0.5" {
		t.Fatalf("unexpected mapped instance: %+v", inst)
	}

	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	backups, err := client.ListBackups(ctx, cn, 5)
	if err != nil || len(backups) != 1 || backups[0].ID != 101 {
		t.Fatalf("ListBackups failed: %+v, err=%v", backups, err)
	}

	op, err := client.TriggerBackup(ctx, cn, "pre-migrate")
	if err != nil || op.Name != "op-bkp-1" {
		t.Fatalf("TriggerBackup failed: %+v, err=%v", op, err)
	}

	done, err := client.WaitOperation(ctx, "my-proj", op.Name, 10*time.Millisecond)
	if err != nil || done.Status != "DONE" {
		t.Fatalf("WaitOperation failed: %+v, err=%v", done, err)
	}
}
