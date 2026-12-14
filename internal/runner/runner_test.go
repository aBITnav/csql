package runner

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

type stubAdmin struct {
	info    gcp.InstanceInfo
	backups []gcp.BackupInfo
}

func (s *stubAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return []gcp.InstanceInfo{s.info}, nil
}
func (s *stubAdmin) GetInstance(context.Context, instance.ConnectionName) (gcp.InstanceInfo, error) {
	return s.info, nil
}
func (s *stubAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return s.backups, nil
}
func (s *stubAdmin) ListOperations(context.Context, instance.ConnectionName, int64) ([]gcp.OperationInfo, error) {
	return nil, nil
}
func (s *stubAdmin) AccessToken(context.Context) (gcp.TokenInfo, error) {
	return gcp.TokenInfo{AccessToken: "tok", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}, nil
}
func (s *stubAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-1", Status: "DONE"}, nil
}
func (s *stubAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-1", Status: "DONE"}, nil
}
func (s *stubAdmin) CloneInstance(context.Context, instance.ConnectionName, gcp.CloneRequest) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-clone", Status: "DONE"}, nil
}
func (s *stubAdmin) PatchInstance(context.Context, instance.ConnectionName, string, map[string]string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-patch", Status: "DONE"}, nil
}
func (s *stubAdmin) DeleteInstance(context.Context, instance.ConnectionName) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-del", Status: "DONE"}, nil
}
func (s *stubAdmin) CreateIAMUser(context.Context, instance.ConnectionName, string, bool) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-user", Status: "DONE"}, nil
}
func (s *stubAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return gcp.IdentityInfo{Principal: "dev@example.com", TokenValid: true}, nil
}

func TestExecuteInjectsDatabaseURLAndPropagatesExitCode(t *testing.T) {
	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	var out bytes.Buffer

	res, err := Execute(context.Background(), Options{
		ConnectionName: cn,
		Engine:         instance.EnginePostgres,
		Database:       "orders",
		User:           "app@my-proj.iam",
		Command:        []string{"/bin/sh", "-c", "printf '%s|%s' \"$DATABASE_URL\" \"$PGPORT\""},
		Stdout:         &out,
		Stderr:         &bytes.Buffer{},
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("got exit code %d, want 0", res.ExitCode)
	}
	if !strings.HasPrefix(out.String(), "postgresql://app%40my-proj.iam@127.0.0.1:") || !strings.Contains(out.String(), "/orders") {
		t.Fatalf("unexpected injected env output: %q", out.String())
	}

	// Verify exact non-zero child exit code propagation.
	res2, err := Execute(context.Background(), Options{
		ConnectionName: cn,
		Engine:         instance.EnginePostgres,
		Command:        []string{"/bin/sh", "-c", "exit 42"},
		Stdout:         &bytes.Buffer{},
		Stderr:         &bytes.Buffer{},
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	})
	if err != nil {
		t.Fatalf("unexpected error on child exit 42: %v", err)
	}
	if res2.ExitCode != 42 {
		t.Fatalf("got exit code %d, want 42", res2.ExitCode)
	}
}

func TestExecuteBlocksUnsafeMigrationWhenVerifyBackupFails(t *testing.T) {
	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	admin := &stubAdmin{
		info: gcp.InstanceInfo{
			ConnectionName: cn.String(),
			Engine:         instance.EnginePostgres,
			BackupsEnabled: false, // unsafe!
			PITREnabled:    false,
		},
	}

	var out bytes.Buffer
	res, err := Execute(context.Background(), Options{
		ConnectionName: cn,
		Engine:         instance.EnginePostgres,
		VerifyBackup:   true,
		BackupPolicy:   backup.DefaultPolicy(),
		AdminClient:    admin,
		Command:        []string{"/bin/echo", "SHOULD_NOT_RUN"},
		Stdout:         &out,
		Stderr:         &bytes.Buffer{},
	})
	if err == nil || res.ExitCode != ExitCodeBackupGuardFailed {
		t.Fatalf("expected backup guard failure exit code 2, got code=%d err=%v", res.ExitCode, err)
	}
	if strings.Contains(out.String(), "SHOULD_NOT_RUN") {
		t.Fatal("child command should NOT have executed when backup guard failed")
	}
}
