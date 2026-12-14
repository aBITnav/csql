package branch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

type fakeBranchAdmin struct {
	instances map[string]gcp.InstanceInfo
	ops       []gcp.OperationInfo
}

func (f *fakeBranchAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	out := make([]gcp.InstanceInfo, 0, len(f.instances))
	for _, v := range f.instances {
		out = append(out, v)
	}
	return out, nil
}
func (f *fakeBranchAdmin) GetInstance(_ context.Context, cn instance.ConnectionName) (gcp.InstanceInfo, error) {
	if inst, ok := f.instances[cn.Instance]; ok {
		return inst, nil
	}
	return gcp.InstanceInfo{}, errors.New("not found")
}
func (f *fakeBranchAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return nil, nil
}
func (f *fakeBranchAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	return f.ops, nil
}
func (f *fakeBranchAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-b", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) CloneInstance(_ context.Context, src instance.ConnectionName, req gcp.CloneRequest) (gcp.OperationInfo, error) {
	srcInst := f.instances[src.Instance]
	clone := srcInst
	clone.Name = req.DestinationName
	clone.ConnectionName = src.Project + ":" + src.Region + ":" + req.DestinationName
	clone.Labels = map[string]string{}
	f.instances[clone.Name] = clone
	return gcp.OperationInfo{Name: "op-clone", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) PatchInstance(_ context.Context, cn instance.ConnectionName, tier string, labels map[string]string) (gcp.OperationInfo, error) {
	inst, ok := f.instances[cn.Instance]
	if !ok {
		return gcp.OperationInfo{}, errors.New("not found")
	}
	if tier != "" {
		inst.Tier = tier
	}
	if inst.Labels == nil {
		inst.Labels = map[string]string{}
	}
	for k, v := range labels {
		inst.Labels[k] = v
	}
	f.instances[cn.Instance] = inst
	return gcp.OperationInfo{Name: "op-patch", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) DeleteInstance(_ context.Context, cn instance.ConnectionName) (gcp.OperationInfo, error) {
	delete(f.instances, cn.Instance)
	return gcp.OperationInfo{Name: "op-del", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-user", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-done", Status: "DONE"}, nil
}
func (f *fakeBranchAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return gcp.IdentityInfo{}, nil
}
func (f *fakeBranchAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{}, nil
}

func TestBranchLifecycleCreateListReapAndDestroySafety(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	admin := &fakeBranchAdmin{
		instances: map[string]gcp.InstanceInfo{
			"prod-pg": {
				ConnectionName:  "acme-proj:us-central1:prod-pg",
				Project:         "acme-proj",
				Region:          "us-central1",
				Name:            "prod-pg",
				DatabaseVersion: "POSTGRES_16",
				Tier:            "db-custom-8-32768",
				State:           "RUNNABLE",
			},
		},
	}

	mgr := NewManager(admin)
	mgr.Now = func() time.Time { return now }
	mgr.PollInterval = time.Millisecond

	srcCN, err := instance.ParseConnectionName("acme-proj:us-central1:prod-pg")
	if err != nil {
		t.Fatalf("ParseConnectionName failed: %v", err)
	}

	// 1. Refuse clone if an active Cloud SQL operation is in progress on source
	admin.ops = []gcp.OperationInfo{{Name: "op-busy", OperationType: "BACKUP_VOLUME", Status: "RUNNING"}}
	if _, err := mgr.Create(context.Background(), CreateOptions{BranchName: "pr-42", Source: srcCN}); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("expected op-in-progress error, got %v", err)
	}
	admin.ops = nil

	// 2. Create two ephemeral branches: one with 2h TTL and one with 6h TTL
	b1, err := mgr.Create(context.Background(), CreateOptions{
		BranchName: "feat/PR_42",
		Source:     srcCN,
		TTL:        2 * time.Hour,
		Tier:       "db-custom-2-8192",
		Wait:       true,
	})
	if err != nil {
		t.Fatalf("Create b1 failed: %v", err)
	}
	if b1.BranchName != "feat-pr-42" || b1.InstanceName != "csql-br-feat-pr-42" {
		t.Fatalf("unexpected sanitized branch: %+v", b1)
	}

	_, err = mgr.Create(context.Background(), CreateOptions{
		BranchName: "agent-exp",
		Source:     srcCN,
		TTL:        6 * time.Hour,
		Wait:       true,
	})
	if err != nil {
		t.Fatalf("Create b2 failed: %v", err)
	}

	// 3. Safety check: Destroy MUST refuse to delete non-ephemeral `prod-pg`
	if _, err := mgr.Destroy(context.Background(), "acme-proj", "prod-pg"); err == nil {
		t.Fatal("Destroy should NEVER delete non-ephemeral production instance")
	}

	// 4. Advance clock by 3 hours -> feat-pr-42 is EXPIRED, agent-exp is still active
	mgr.Now = func() time.Time { return now.Add(3 * time.Hour) }

	dryReap, err := mgr.Reap(context.Background(), "acme-proj", true)
	if err != nil || dryReap.Checked != 2 || len(dryReap.Reaped) != 1 || dryReap.Reaped[0].BranchName != "feat-pr-42" {
		t.Fatalf("unexpected dry-run reap result: %+v err=%v", dryReap, err)
	}
	if _, stillExists := admin.instances["csql-br-feat-pr-42"]; !stillExists {
		t.Fatal("dry-run reap should not delete instance")
	}

	liveReap, err := mgr.Reap(context.Background(), "acme-proj", false)
	if err != nil || len(liveReap.Reaped) != 1 {
		t.Fatalf("unexpected live reap result: %+v err=%v", liveReap, err)
	}
	if _, exists := admin.instances["csql-br-feat-pr-42"]; exists {
		t.Fatal("expired branch should have been deleted by Reap")
	}

	// 5. Explicitly destroy remaining ephemeral branch
	destroyed, err := mgr.Destroy(context.Background(), "acme-proj", "agent-exp")
	if err != nil || destroyed.BranchName != "agent-exp" {
		t.Fatalf("Destroy agent-exp failed: %+v err=%v", destroyed, err)
	}
	remaining, _ := mgr.List(context.Background(), "acme-proj")
	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining ephemeral branches, got %d", len(remaining))
	}
}
