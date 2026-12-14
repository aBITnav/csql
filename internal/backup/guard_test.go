package backup

import (
	"context"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

func TestEvaluateDataHealthy(t *testing.T) {
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	info := gcp.InstanceInfo{
		ConnectionName:       "my-proj:us-central1:prod-pg",
		Project:              "my-proj",
		Name:                 "prod-pg",
		Engine:               instance.EnginePostgres,
		BackupsEnabled:       true,
		PITREnabled:          true,
		BackupRetentionCount: 14,
		TransactionLogDays:   7,
	}
	backups := []gcp.BackupInfo{
		{ID: 1, Status: "FAILED", Type: "AUTOMATED", StartTime: now.Add(-1 * time.Hour)},
		{ID: 2, Status: "SUCCESSFUL", Type: "AUTOMATED", StartTime: now.Add(-4 * time.Hour), EndTime: now.Add(-3*time.Hour - 50*time.Minute)},
	}

	rep := EvaluateData(info, backups, DefaultPolicy(), now)
	if !rep.Passed {
		t.Fatalf("expected backup policy to pass: %+v", rep)
	}
	if rep.LatestBackup == nil || rep.LatestBackup.ID != 2 {
		t.Fatalf("expected latest successful backup #2, got %+v", rep.LatestBackup)
	}
}

func TestEvaluateDataFailsOnStaleRPOAndMissingPITR(t *testing.T) {
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	info := gcp.InstanceInfo{
		ConnectionName: "my-proj:us-central1:prod-mysql",
		Project:        "my-proj",
		Name:           "prod-mysql",
		Engine:         instance.EngineMySQL,
		BackupsEnabled: true,
		PITREnabled:    false,
	}
	backups := []gcp.BackupInfo{
		{ID: 9, Status: "SUCCESSFUL", Type: "AUTOMATED", EndTime: now.Add(-36 * time.Hour)},
	}

	rep := EvaluateData(info, backups, DefaultPolicy(), now)
	if rep.Passed {
		t.Fatalf("expected policy failure for stale backup & missing PITR: %+v", rep)
	}
	foundBinlogHint := false
	for _, c := range rep.Checks {
		if c.Name == "Point-in-Time Recovery (PITR)" && c.Status == StatusFail {
			if c.Remediation != "" {
				foundBinlogHint = true
			}
		}
	}
	if !foundBinlogHint {
		t.Fatalf("expected MySQL PITR remediation command in report: %+v", rep.Checks)
	}
}

type fakeBackupAdmin struct {
	info      gcp.InstanceInfo
	backups   []gcp.BackupInfo
	triggered bool
}

func (f *fakeBackupAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return []gcp.InstanceInfo{f.info}, nil
}
func (f *fakeBackupAdmin) GetInstance(context.Context, instance.ConnectionName) (gcp.InstanceInfo, error) {
	return f.info, nil
}
func (f *fakeBackupAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return f.backups, nil
}
func (f *fakeBackupAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	return nil, nil
}
func (f *fakeBackupAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{AccessToken: "tok", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}, nil
}
func (f *fakeBackupAdmin) TriggerBackup(_ context.Context, _ instance.ConnectionName, desc string) (gcp.OperationInfo, error) {
	f.triggered = true
	f.backups = append(f.backups, gcp.BackupInfo{
		ID:          999,
		Status:      "SUCCESSFUL",
		Type:        "ON_DEMAND",
		Description: desc,
		EndTime:     time.Now().UTC(),
	})
	return gcp.OperationInfo{Name: "op-999", Status: "RUNNING"}, nil
}
func (f *fakeBackupAdmin) WaitOperation(_ context.Context, _, opName string, _ time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: opName, Status: "DONE"}, nil
}
func (f *fakeBackupAdmin) CloneInstance(context.Context, instance.ConnectionName, gcp.CloneRequest) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-clone", Status: "DONE"}, nil
}
func (f *fakeBackupAdmin) PatchInstance(context.Context, instance.ConnectionName, string, map[string]string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-patch", Status: "DONE"}, nil
}
func (f *fakeBackupAdmin) DeleteInstance(context.Context, instance.ConnectionName) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-del", Status: "DONE"}, nil
}
func (f *fakeBackupAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-user", Status: "DONE"}, nil
}
func (f *fakeBackupAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return gcp.IdentityInfo{Principal: "dev@example.com", TokenValid: true}, nil
}

func TestGuardEnsureSafeTakesOnDemandBackup(t *testing.T) {
	fake := &fakeBackupAdmin{
		info: gcp.InstanceInfo{
			ConnectionName: "my-proj:us-central1:prod-pg",
			Engine:         instance.EnginePostgres,
			BackupsEnabled: true,
			PITREnabled:    true,
		},
		backups: nil, // no backups initially
	}
	g := NewGuard(fake)
	g.PollInterval = time.Millisecond

	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	rep, err := g.EnsureSafe(context.Background(), cn, DefaultPolicy(), true, "before prisma migrate")
	if err != nil {
		t.Fatalf("EnsureSafe failed: %v", err)
	}
	if !fake.triggered || !rep.Passed || rep.TriggeredBackup == nil || rep.TriggeredBackup.Status != "DONE" {
		t.Fatalf("expected triggered backup & passing report, got %+v", rep)
	}
}
