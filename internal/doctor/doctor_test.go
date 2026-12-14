package doctor

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

type mockDoctorAdmin struct {
	ident    gcp.IdentityInfo
	identErr error
	info     gcp.InstanceInfo
	infoErr  error
	backups  []gcp.BackupInfo
}

func (m *mockDoctorAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return []gcp.InstanceInfo{m.info}, nil
}
func (m *mockDoctorAdmin) GetInstance(context.Context, instance.ConnectionName) (gcp.InstanceInfo, error) {
	return m.info, m.infoErr
}
func (m *mockDoctorAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return m.backups, nil
}
func (m *mockDoctorAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	return nil, nil
}
func (m *mockDoctorAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{AccessToken: "tok", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}, nil
}
func (m *mockDoctorAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (m *mockDoctorAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{}, nil
}
func (m *mockDoctorAdmin) CloneInstance(context.Context, instance.ConnectionName, gcp.CloneRequest) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-clone", Status: "DONE"}, nil
}
func (m *mockDoctorAdmin) PatchInstance(context.Context, instance.ConnectionName, string, map[string]string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-patch", Status: "DONE"}, nil
}
func (m *mockDoctorAdmin) DeleteInstance(context.Context, instance.ConnectionName) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-del", Status: "DONE"}, nil
}
func (m *mockDoctorAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-user", Status: "DONE"}, nil
}
func (m *mockDoctorAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return m.ident, m.identErr
}

func TestDoctorHealthyEndToEnd(t *testing.T) {
	now := time.Now().UTC()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	admin := &mockDoctorAdmin{
		ident: gcp.IdentityInfo{
			Principal:   "app-sa@my-proj.iam.gserviceaccount.com",
			Source:      "adc",
			TokenValid:  true,
			TokenExpiry: now.Add(45 * time.Minute),
		},
		info: gcp.InstanceInfo{
			ConnectionName:   "my-proj:us-central1:prod-pg",
			Project:          "my-proj",
			Name:             "prod-pg",
			DatabaseVersion:  "POSTGRES_16",
			Engine:           instance.EnginePostgres,
			State:            "RUNNABLE",
			Tier:             "db-custom-4-16384",
			AvailabilityType: "REGIONAL",
			PublicIP:         "34.1.2.3",
			PrivateIP:        "10.0.0.5",
			RequireSSL:       true,
			IAMAuthEnabled:   true,
			BackupsEnabled:   true,
			PITREnabled:      true,
		},
		backups: []gcp.BackupInfo{
			{ID: 5, Status: "SUCCESSFUL", Type: "AUTOMATED", EndTime: now.Add(-2 * time.Hour)},
		},
	}

	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	r := NewRunner(admin)
	rep := r.Run(context.Background(), Options{
		ConnectionName: cn,
		IPType:         instance.IPTypePrivate,
		IAMAuth:        true,
		LookPath:       func(f string) (string, error) { return "/usr/local/bin/" + f, nil },
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		},
	})

	if !rep.Healthy || rep.FailCount != 0 || rep.PassCount < 8 {
		t.Fatalf("expected healthy report with >=8 passes, got %+v", rep)
	}
}

func TestDoctorCatchesIAMAndPrivateIPFailures(t *testing.T) {
	admin := &mockDoctorAdmin{
		ident: gcp.IdentityInfo{Principal: "dev@example.com", Source: "adc", TokenValid: true},
		info: gcp.InstanceInfo{
			ConnectionName:  "my-proj:us-central1:dev-mysql",
			Project:         "my-proj",
			Name:            "dev-mysql",
			DatabaseVersion: "MYSQL_8_4",
			Engine:          instance.EngineMySQL,
			State:           "RUNNABLE",
			PublicIP:        "34.1.2.3",
			IAMAuthEnabled:  false,
		},
	}
	cn, _ := instance.ParseConnectionName("my-proj:us-central1:dev-mysql")
	r := NewRunner(admin)
	rep := r.Run(context.Background(), Options{
		ConnectionName: cn,
		IPType:         instance.IPTypePrivate, // missing private IP!
		IAMAuth:        true,                   // IAM flag off!
		SkipDialProbe:  true,
		LookPath:       func(string) (string, error) { return "", errors.New("not found") },
	})

	if rep.Healthy || rep.FailCount < 2 {
		t.Fatalf("expected at least 2 failures (IAM flag + missing private IP), got %+v", rep)
	}
}
