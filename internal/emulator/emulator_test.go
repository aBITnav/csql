package emulator

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/logs"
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

	// Verify v0.3.0 Clone -> Patch (labels + tier) -> CreateIAMUser -> Delete lifecycle
	cloneOp, err := client.CloneInstance(ctx, cn, gcp.CloneRequest{DestinationName: "csql-br-pr-99"})
	if err != nil || cloneOp.Status != "DONE" {
		t.Fatalf("CloneInstance failed: %+v err=%v", cloneOp, err)
	}

	cloneCN, _ := instance.ParseConnectionName("offline-proj:us-central1:csql-br-pr-99")
	patchOp, err := client.PatchInstance(ctx, cloneCN, "db-custom-2-8192", map[string]string{
		"csql-ephemeral":  "true",
		"csql-branch":     "pr-99",
		"csql-expires-at": "4102444800",
	})
	if err != nil || patchOp.Status != "DONE" {
		t.Fatalf("PatchInstance failed: %+v err=%v", patchOp, err)
	}

	clonedInst, err := client.GetInstance(ctx, cloneCN)
	if err != nil || clonedInst.Tier != "db-custom-2-8192" || clonedInst.Labels["csql-ephemeral"] != "true" {
		t.Fatalf("expected patched clone tier & labels, got %+v err=%v", clonedInst, err)
	}

	userOp, err := client.CreateIAMUser(ctx, cloneCN, "agent@offline-proj.iam", true)
	if err != nil || userOp.Status != "DONE" {
		t.Fatalf("CreateIAMUser failed: %+v err=%v", userOp, err)
	}

	delOp, err := client.DeleteInstance(ctx, cloneCN)
	if err != nil || delOp.Status != "DONE" {
		t.Fatalf("DeleteInstance failed: %+v err=%v", delOp, err)
	}
	if _, err := client.GetInstance(ctx, cloneCN); err == nil {
		t.Fatal("expected deleted clone to return 404")
	}

	// Verify Cloud Logging v2 offline endpoint (/v2/entries:list)
	logCli := &logs.HTTPClient{Endpoint: srv.URL(), SkipAuth: true}
	entries, _, err := logCli.List(ctx, logs.QueryOptions{ConnectionName: cn, Since: time.Hour})
	if err != nil || len(entries) < 3 {
		t.Fatalf("emulator logging entries:list failed: len=%d err=%v", len(entries), err)
	}
}
