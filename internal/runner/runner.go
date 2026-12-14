package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/launcher"
	"github.com/aBITnav/csql/internal/tunnel"
)

// ExitCodeBackupGuardFailed is returned when --verify-backup detects an unsafe backup posture.
const ExitCodeBackupGuardFailed = 2

// Options configures an ephemeral `csql run -- <cmd>` execution.
type Options struct {
	ConnectionName instance.ConnectionName
	Engine         instance.Engine
	Database       string
	User           string
	Password       string
	IPType         instance.IPType
	IAMAuth        bool
	LazyRefresh    bool
	Port           int

	VerifyBackup bool
	TakeBackup   bool
	BackupPolicy backup.Policy
	BackupDesc   string

	Command []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Logger  *slog.Logger

	AdminClient  gcp.AdminClient
	DialOverride tunnel.DialFunc
}

// Result captures the outcome of an ephemeral `csql run` execution.
type Result struct {
	ExitCode     int            `json:"exitCode"`
	TunnelAddr   string         `json:"tunnelAddr"`
	Duration     time.Duration  `json:"duration"`
	BackupReport *backup.Report `json:"backupReport,omitempty"`
}

// Execute optionally verifies/takes a Cloud SQL backup, spins up an ephemeral mTLS+IAM tunnel,
// injects DATABASE_URL & engine env vars into the child command, runs it, and tears down cleanly.
func Execute(ctx context.Context, opts Options) (Result, error) {
	if len(opts.Command) == 0 {
		return Result{ExitCode: 1}, errors.New("no command provided after '--' (example: csql run -i proj:reg:inst -- npx prisma migrate deploy)")
	}
	start := time.Now()
	var res Result

	// 1. Optional Pre-Migration Data Protection Guard
	if opts.VerifyBackup || opts.TakeBackup {
		if opts.AdminClient == nil {
			return Result{ExitCode: 1}, errors.New("AdminClient is required for --verify-backup / --take-backup")
		}
		guard := backup.NewGuard(opts.AdminClient)
		bRep, err := guard.EnsureSafe(ctx, opts.ConnectionName, opts.BackupPolicy, opts.TakeBackup, opts.BackupDesc)
		res.BackupReport = &bRep
		if err != nil {
			res.ExitCode = ExitCodeBackupGuardFailed
			res.Duration = time.Since(start)
			return res, fmt.Errorf("pre-migration backup guard failed: %w", err)
		}
		if opts.VerifyBackup && !bRep.Passed {
			res.ExitCode = ExitCodeBackupGuardFailed
			res.Duration = time.Since(start)
			return res, fmt.Errorf("backup safety policy check failed for %s (use --take-backup to snapshot first)", opts.ConnectionName.String())
		}
	}

	// 2. Start Ephemeral Loopback Tunnel
	srv, err := tunnel.Start(ctx, tunnel.Options{
		ConnectionName: opts.ConnectionName,
		Port:           opts.Port,
		IPType:         opts.IPType,
		IAMAuth:        opts.IAMAuth,
		LazyRefresh:    opts.LazyRefresh,
		Logger:         opts.Logger,
		DialOverride:   opts.DialOverride,
	})
	if err != nil {
		res.ExitCode = 1
		res.Duration = time.Since(start)
		return res, err
	}
	defer func() {
		_ = srv.Close()
	}()
	res.TunnelAddr = srv.Addr()

	// 3. Build Sanitized Child Process Environment
	childEnv := instance.BuildChildEnv(opts.Engine, srv.Host(), srv.Port(), opts.User, opts.Password, opts.Database)

	cmd := exec.CommandContext(ctx, opts.Command[0], opts.Command[1:]...)
	cmd.Stdin = opts.Stdin
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	cmd.Env = launcher.MergeEnv(os.Environ(), childEnv)

	runErr := cmd.Run()
	res.Duration = time.Since(start)

	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		res.ExitCode = 1
		return res, fmt.Errorf("executing %q: %w", opts.Command[0], runErr)
	}

	res.ExitCode = 0
	return res, nil
}
