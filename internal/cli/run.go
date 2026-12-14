package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/migrate"
	"github.com/aBITnav/csql/internal/runner"
	"github.com/spf13/cobra"
)

func newRunCmd(app *App) *cobra.Command {
	var (
		instFlag       string
		dbFlag         string
		userFlag       string
		passwordFlag   string
		ipTypeFlag     string
		iamFlag        bool
		portFlag       int
		lazyFlag       bool
		verifyBackup   bool
		takeBackup     bool
		maxBackupAge   time.Duration
		requirePITR    bool
		backupDesc     string
		engineOverride string
		lintFile       string
		waitOpsQueue   bool
	)

	cmd := &cobra.Command{
		Use:   "run [flags] -- <command> [args...]",
		Short: "Run any migration or app command with an ephemeral mTLS+IAM tunnel & DATABASE_URL injected",
		Long: `Starts an ephemeral loopback mTLS+IAM tunnel, injects DATABASE_URL, PG*/MYSQL* environment
variables into the child command, streams output, propagates the exact exit code, and tears down cleanly.

Pass --verify-backup (or --take-backup) before running schema migrations to enforce Cloud SQL Data Protection
checks (automated backups, PITR, and backup freshness RPO) — exiting with code 2 if unsafe.`,
		Example: `  csql run -i my-proj:us-central1:prod-pg --iam --verify-backup -- npx prisma migrate deploy
  csql run -p staging --take-backup -- alembic upgrade head
  csql run -p dev -- npm run dev`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("missing command after '--' (example: csql run -i proj:reg:inst -- npx prisma migrate deploy)")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}

			res, err := app.ResolveTarget(
				ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), portFlag, lazyFlag, false,
			)
			if err != nil {
				return err
			}
			if err := app.EnforceProtectedGuard(res); err != nil {
				return err
			}

			// Wait for any active Cloud SQL Admin operations if --wait-ops-queue is set.
			if waitOpsQueue {
				ops, oErr := client.ListOperations(ctx, res.ConnectionName, 10)
				if oErr != nil {
					return fmt.Errorf("checking Cloud SQL operations queue: %w", oErr)
				}
				for _, op := range ops {
					st := strings.ToUpper(op.Status)
					if st == "RUNNING" || st == "PENDING" {
						fmt.Fprintf(app.Deps.Stderr, "%s Waiting for active Cloud SQL operation %s (%s)...\n",
							app.Printer.Badge("WAIT"), op.Name, op.OperationType)
						if _, wErr := client.WaitOperation(ctx, res.ConnectionName.Project, op.Name, 3*time.Second); wErr != nil {
							return fmt.Errorf("waiting for operation %s: %w", op.Name, wErr)
						}
					}
				}
			}

			// Run zero-downtime migration linter pre-flight if --lint-file is specified.
			if strings.TrimSpace(lintFile) != "" {
				rawSQL, rErr := os.ReadFile(lintFile)
				if rErr != nil {
					return fmt.Errorf("reading --lint-file %s: %w", lintFile, rErr)
				}
				lintOpts := migrate.Options{}
				if ops, oErr := client.ListOperations(ctx, res.ConnectionName, 5); oErr == nil {
					lintOpts.ActiveOperations = ops
				}
				if app.Deps.SchemaFn != nil {
					if tables, sErr := app.Deps.SchemaFn(ctx); sErr == nil {
						counts := make(map[string]int64, len(tables))
						for _, t := range tables {
							counts[strings.ToLower(t.Name)] = t.ApproxRows
						}
						lintOpts.TableRowCounts = counts
					}
				}
				lrep := migrate.Lint(string(rawSQL), lintOpts)
				if !lrep.Safe {
					for _, finding := range lrep.Findings {
						if finding.Severity == migrate.SeverityError {
							fmt.Fprintf(app.Deps.Stderr, "%s [%s] stmt #%d: %s\n       Fix: %s\n",
								app.Printer.Badge("FAIL"), finding.Rule, finding.Statement, finding.Message, finding.Remediation)
						}
					}
					return &ExitError{
						Code: ExitCodeLintFailed,
						Err:  fmt.Errorf("migration lint failed for %s (%d blocking errors)", lintFile, lrep.ErrorCount),
					}
				}
			}

			// Determine engine & IAM username from instance metadata.
			eng := instance.EnginePostgres
			if engineOverride != "" {
				eng = instance.NormalizeEngine(engineOverride)
			} else if info, infoErr := client.GetInstance(ctx, res.ConnectionName); infoErr == nil {
				eng = info.Engine
			}

			user := res.User
			if res.IAMAuth && user == "" {
				if ident, idErr := client.DetectIdentity(ctx); idErr == nil && ident.Principal != "" {
					user = instance.FormatIAMUsername(ident.Principal, eng)
				}
			}

			db := res.Database
			if db == "" {
				db = eng.DefaultDatabase()
			}

			// Merge backup policy from profile + flags.
			policy := backup.DefaultPolicy()
			if res.Profile.BackupPolicy.MaxBackupAge != "" {
				if d, dErr := res.Profile.BackupPolicy.ParsedMaxBackupAge(); dErr == nil {
					policy.MaxBackupAge = d
				}
				policy.RequireAutomatedBackups = res.Profile.BackupPolicy.RequireAutomatedBackups
				policy.RequirePITR = res.Profile.BackupPolicy.RequirePITR
			}
			if cmd.Flags().Changed("max-backup-age") {
				policy.MaxBackupAge = maxBackupAge
			}
			if cmd.Flags().Changed("require-pitr") {
				policy.RequirePITR = requirePITR
			}

			runRes, err := runner.Execute(ctx, runner.Options{
				ConnectionName: res.ConnectionName,
				Engine:         eng,
				Database:       db,
				User:           user,
				Password:       passwordFlag,
				IPType:         res.IPType,
				IAMAuth:        res.IAMAuth,
				LazyRefresh:    res.LazyRefresh || true, // short-lived commands benefit from lazy refresh
				Port:           res.Port,
				VerifyBackup:   verifyBackup,
				TakeBackup:     takeBackup,
				BackupPolicy:   policy,
				BackupDesc:     backupDesc,
				Command:        args,
				Stdin:          app.Deps.Stdin,
				Stdout:         app.Deps.Stdout,
				Stderr:         app.Deps.Stderr,
				Logger:         app.Logger,
				AdminClient:    client,
				DialOverride:   app.Deps.DialOverride,
			})

			if runRes.BackupReport != nil && !app.JSONOutput {
				for _, c := range runRes.BackupReport.Checks {
					fmt.Fprintf(app.Deps.Stderr, "%s %s: %s\n", app.Printer.Badge(string(c.Status)), c.Name, c.Detail)
					if c.Remediation != "" {
						fmt.Fprintf(app.Deps.Stderr, "       Fix: %s\n", c.Remediation)
					}
				}
			}

			if err != nil {
				return &ExitError{Code: runRes.ExitCode, Err: err}
			}
			if runRes.ExitCode != 0 {
				return &ExitError{Code: runRes.ExitCode}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username (auto-derived from GCP identity when --iam is set)")
	f.StringVar(&passwordFlag, "password", "", "Optional database password (prefer --iam or env vars)")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", false, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&portFlag, "port", 0, "Local loopback port (0 = auto-select free port)")
	f.BoolVar(&lazyFlag, "lazy-refresh", true, "Use lazy cert refresh for short-lived commands")
	f.BoolVar(&verifyBackup, "verify-backup", false, "Verify automated backups, PITR & RPO freshness before executing command (exit 2 on failure)")
	f.BoolVar(&takeBackup, "take-backup", false, "Trigger and wait for an on-demand Cloud SQL backup before executing command")
	f.DurationVar(&maxBackupAge, "max-backup-age", 24*time.Hour, "Maximum allowed age of latest successful backup when --verify-backup is set")
	f.BoolVar(&requirePITR, "require-pitr", true, "Require Point-in-Time Recovery (PITR) when --verify-backup is set")
	f.StringVar(&backupDesc, "backup-description", "", "Optional description when --take-backup is set")
	f.StringVar(&engineOverride, "engine", "", "Override engine detection (postgres, mysql, sqlserver)")
	f.StringVar(&lintFile, "lint-file", "", "Optional SQL migration file to lint for zero-downtime lock safety before execution (exit 4 on errors)")
	f.BoolVar(&waitOpsQueue, "wait-ops-queue", false, "Wait for any RUNNING/PENDING Cloud SQL Admin operations to finish before executing")

	return cmd
}
