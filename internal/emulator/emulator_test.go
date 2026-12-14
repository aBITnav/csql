package emulator

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

func TestEmulatorEndToEndWithRealSQLAdminClient(t *testing.T) {
	srv, err := Start("127.0.0.1:0", DefaultSeeds("offline-proj"))
	if err != nil {
		t.Fatalf("emulator.Start failed: %v", err)
	}
	defer srv.Close()

	resp, err := http.Get(srv.URL() + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected /healthz 200, got err=%v resp=%v", err, resp)
	}
	resp.Body.Close()

	client, err := gcp.NewSQLAdminClient(context.Background(), gcp.ClientOptions{
		Endpoint:   srv.URL(),
		HTTPClient: &http.Client{Timeout: 5 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewSQLAdminClient against emulator failed: %v", err)
	}

	ctx := context.Background()
	list, err := client.ListInstances(ctx, "offline-proj")
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 seeded instances, got %d err=%v", len(list), err)
	}

	cn, _ := instance.ParseConnectionName("offline-proj:us-central1:dev-pg")
	op, err := client.TriggerBackup(ctx, cn, "ci snapshot")
	if err != nil || op.Status != "DONE" {
		t.Fatalf("TriggerBackup failed: %+v err=%v", op, err)
	}

	backups, err := client.ListBackups(ctx, cn, 10)
	if err != nil || len(backups) < 2 {
		t.Fatalf("expected >=2 backups after TriggerBackup, got %d err=%v", len(backups), err)
	}

	ops, err := client.ListOperations(ctx, cn, 10)
	if err != nil || len(ops) < 2 {
		t.Fatalf("expected >=2 operations, got %d err=%v", len(ops), err)
	}
}
