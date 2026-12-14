package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/runner"
)

type cliMockAdmin struct {
	instances []gcp.InstanceInfo
	backups   []gcp.BackupInfo
	ident     gcp.IdentityInfo
}

func (m *cliMockAdmin) ListInstances(context.Context, string) ([]gcp.InstanceInfo, error) {
	return m.instances, nil
}
func (m *cliMockAdmin) GetInstance(_ context.Context, cn instance.ConnectionName) (gcp.InstanceInfo, error) {
	for _, inst := range m.instances {
		if inst.ConnectionName == cn.String() {
			return inst, nil
		}
	}
	return gcp.InstanceInfo{}, errors.New("instance not found")
}
func (m *cliMockAdmin) ListBackups(context.Context, instance.ConnectionName, int64) ([]gcp.BackupInfo, error) {
	return m.backups, nil
}
func (m *cliMockAdmin) TriggerBackup(context.Context, instance.ConnectionName, string) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-cli-1", Status: "DONE"}, nil
}
func (m *cliMockAdmin) WaitOperation(context.Context, string, string, time.Duration) (gcp.OperationInfo, error) {
	return gcp.OperationInfo{Name: "op-cli-1", Status: "DONE"}, nil
}
func (m *cliMockAdmin) DetectIdentity(context.Context) (gcp.IdentityInfo, error) {
	return m.ident, nil
}

func newTestMock() *cliMockAdmin {
	now := time.Now().UTC()
	return &cliMockAdmin{
		ident: gcp.IdentityInfo{
			Principal:   "engineer@example.com",
			Source:      "adc",
			TokenValid:  true,
			TokenExpiry: now.Add(time.Hour),
		},
		instances: []gcp.InstanceInfo{
			{
				ConnectionName:  "acme-proj:us-central1:prod-pg",
				Project:         "acme-proj",
				Region:          "us-central1",
				Name:            "prod-pg",
				DatabaseVersion: "POSTGRES_16",
				Engine:          instance.EnginePostgres,
				State:           "RUNNABLE",
				Tier:            "db-custom-4-16384",
				PublicIP:        "34.10.20.30",
				PrivateIP:       "10.1.0.4",
				RequireSSL:      true,
				IAMAuthEnabled:  true,
				BackupsEnabled:  true,
				PITREnabled:     true,
			},
		},
		backups: []gcp.BackupInfo{
			{ID: 77, Status: "SUCCESSFUL", Type: "AUTOMATED", EndTime: now.Add(-1 * time.Hour)},
		},
	}
}

func TestCLIEndToEndCommands(t *testing.T) {
	mock := newTestMock()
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

	runCmd := func(args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		root := NewRootCmd(Deps{
			AdminFactory: func(context.Context) (gcp.AdminClient, error) { return mock, nil },
			DialOverride: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", ln.Addr().String())
			},
			Stdin:  strings.NewReader(""),
			Stdout: &stdout,
			Stderr: &stderr,
		})
		root.SetArgs(args)
		err := root.ExecuteContext(context.Background())
		return stdout.String(), stderr.String(), err
	}

	// 1. csql ls --json
	out, _, err := runCmd("ls", "-P", "acme-proj", "--json")
	if err != nil {
		t.Fatalf("csql ls failed: %v", err)
	}
	var list []gcp.InstanceInfo
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 {
		t.Fatalf("expected 1 instance JSON, got %q err=%v", out, err)
	}

	// 2. csql doctor --json
	out, _, err = runCmd("doctor", "-i", "acme-proj:us-central1:prod-pg", "--iam", "--json")
	if err != nil {
		t.Fatalf("csql doctor failed: %v\noutput=%s", err, out)
	}
	if !strings.Contains(out, `"healthy": true`) {
		t.Fatalf("expected healthy doctor output: %s", out)
	}

	// 3. csql backup status
	out, _, err = runCmd("backup", "status", "-i", "acme-proj:us-central1:prod-pg", "--no-color")
	if err != nil {
		t.Fatalf("csql backup status failed: %v", err)
	}
	if !strings.Contains(out, "[PASS] Point-in-Time Recovery") {
		t.Fatalf("unexpected backup status output: %s", out)
	}

	// 4. csql run --verify-backup -- /bin/sh -c 'echo $DATABASE_URL'
	out, _, err = runCmd("run", "-i", "acme-proj:us-central1:prod-pg", "--iam", "--verify-backup", "--", "/bin/sh", "-c", "printf '%s' \"$DATABASE_URL\"")
	if err != nil {
		t.Fatalf("csql run failed: %v", err)
	}
	if !strings.HasPrefix(out, "postgresql://engineer%40example.com@127.0.0.1:") {
		t.Fatalf("unexpected DATABASE_URL from csql run: %q", out)
	}

	// 5. csql init writes a valid .csql.yaml
	tmpCfg := filepath.Join(t.TempDir(), ".csql.yaml")
	_, _, err = runCmd("init", "-P", "acme-proj", "-o", tmpCfg)
	if err != nil {
		t.Fatalf("csql init failed: %v", err)
	}
	if _, err := os.Stat(tmpCfg); err != nil {
		t.Fatalf("expected %s to exist: %v", tmpCfg, err)
	}

	// 6. Verify backup guard returns ExitCodeBackupGuardFailed (2) on unsafe instance
	mock.instances[0].PITREnabled = false
	_, _, err = runCmd("backup", "status", "-i", "acme-proj:us-central1:prod-pg")
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != runner.ExitCodeBackupGuardFailed {
		t.Fatalf("expected ExitError code 2, got %v", err)
	}
}
