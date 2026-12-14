package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/agent"
	"github.com/aBITnav/csql/internal/config"
	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/logs"
	"github.com/aBITnav/csql/internal/schema"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/aBITnav/csql/internal/ui"
	"github.com/spf13/cobra"
)

// ExitError carries a specific POSIX exit code to main().
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

func (e *ExitError) Unwrap() error { return e.Err }

// Deps allows injecting mock GCP clients, DB inspectors, dialers, and I/O streams in tests.
type Deps struct {
	AdminFactory     func(ctx context.Context) (gcp.AdminClient, error)
	InspectorFactory func(ctx context.Context, p dbinspect.OpenParams) (dbinspect.Inspector, error)
	SchemaFn         func(ctx context.Context) ([]schema.TableDef, error)
	SchemaByTargetFn func(ctx context.Context, target string) ([]schema.TableDef, error)
	ExplainFn        func(ctx context.Context, sqlText string, analyze bool) (explain.Report, error)
	LogClient        logs.Client
	DialOverride     tunnel.DialFunc
	Stdin            io.Reader
	Stdout           io.Writer
	Stderr           io.Writer
}

// App holds shared root flags, loaded config, logger, and dependency factories.
type App struct {
	Deps Deps

	// Persistent flags
	ConfigPath string
	Project    string
	Profile    string
	JSONOutput bool
	AgentMode  bool
	MaxTokens  int
	NoColor    bool
	LogLevel   string
	Yes        bool

	// Resolved runtime state
	Cfg     *config.Config
	Logger  *slog.Logger
	Printer *ui.Printer
}

// EmitAgentSuccess writes a deterministic `--agent` JSON success envelope bounded by MaxTokens.
func (a *App) EmitAgentSuccess(command string, data any) error {
	return agent.WriteEnvelope(a.Deps.Stdout, agent.Envelope{
		OK:      true,
		Command: command,
		Data:    data,
	}, a.MaxTokens)
}

// NewRootCmd constructs the complete `csql` Cobra command tree.
func NewRootCmd(deps Deps) *cobra.Command {
	if deps.Stdin == nil {
		deps.Stdin = os.Stdin
	}
	if deps.Stdout == nil {
		deps.Stdout = os.Stdout
	}
	if deps.Stderr == nil {
		deps.Stderr = os.Stderr
	}
	if deps.AdminFactory == nil {
		deps.AdminFactory = func(ctx context.Context) (gcp.AdminClient, error) {
			opts := gcp.ClientOptions{}
			if ep := strings.TrimSpace(os.Getenv("CSQL_ADMIN_ENDPOINT")); ep != "" {
				opts.Endpoint = ep
				opts.HTTPClient = &http.Client{Timeout: 10 * time.Second}
			}
			return gcp.NewSQLAdminClient(ctx, opts)
		}
	}

	app := &App{Deps: deps}

	root := &cobra.Command{
		Use:   "csql",
		Short: "Zero-config Cloud SQL developer CLI, diagnostic engine & backup-verified migration runner",
		Long: `csql is an enterprise-grade, single-binary CLI for Google Cloud SQL (PostgreSQL, MySQL, SQL Server).

It embeds Google's official Cloud SQL Go Connector in-process (mTLS 1.3 + IAM AuthN) so you never have to
manage background proxy binaries, port collisions, or manual connection strings:

  • csql ls              Discover Cloud SQL instances, IPs, IAM flags, and backup/PITR posture
  • csql connect         1-command ephemeral tunnel + interactive psql/mysql/pgcli/mycli shell
  • csql query           One-shot SQL runner (table/json/csv) with --read-only & --mask-pii
  • csql stat / top      Live internal DB health, active queries (--tui dashboard), lock chains & slow queries
  • csql schema / diff   Table sizes, bloat ratios, unused indexes & cross-env schema drift migration generator
  • csql context         Token-efficient FK-graph schema digest & Mermaid ER diagram for AI agents
  • csql mcp / skill     Built-in guardrailed stdio MCP server & 1-command Agent Skill installer
  • csql lint-migration  Zero-downtime SQL migration lock linter (CONCURRENTLY, NOT VALID, ops queue)
  • csql explain/advise  Safe rolled-back EXPLAIN ANALYZE diagnostics & HypoPG index advisor
  • csql pool-audit      Fleet connection-pool oversubscription math & idle-in-transaction leak audit
  • csql logs            Cloud Logging slow-query & error tail with automated anomaly clustering
  • csql iam / branch    Role-preset IAM DB provisioning & TTL-labeled Fast Clone ephemeral branches
  • csql run -- <cmd>    Inject DATABASE_URL with --verify-backup, --lint-file & --wait-ops-queue
  • csql doctor          9-point connectivity, IAM, network, TLS & live mTLS dial diagnostics
  • csql token           Mint short-lived Cloud SQL IAM OAuth2 token (aws rds generate-db-auth-token parity)
  • csql gui <tool>      Launch TablePlus, DBeaver, DataGrip, or VS Code against a live tunnel
  • csql proxy           Production local/sidecar TCP proxy with --replica, --rw-split, --pool-size & /metrics
  • csql backup / ops    Inspect backup/PITR health, trigger snapshots, and view Admin operations log
  • csql emulator        Offline local Cloud SQL Admin API emulator for zero-GCP CI testing`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if app.AgentMode {
				app.JSONOutput = true
				app.NoColor = true
			}
			app.Logger = buildLogger(app.LogLevel, app.Deps.Stderr)
			app.Printer = ui.NewPrinter(app.Deps.Stdout, app.Deps.Stderr, app.Deps.Stdin, app.JSONOutput, app.NoColor)

			// Load .csql.yaml if specified explicitly or discovered in parent directories.
			cfgFile := strings.TrimSpace(app.ConfigPath)
			if cfgFile == "" {
				if discovered, err := config.Discover(""); err == nil {
					cfgFile = discovered
				}
			}
			if cfgFile != "" {
				cfg, err := config.Load(cfgFile)
				if err != nil {
					return err
				}
				app.Cfg = cfg
				app.Logger.Debug("loaded config", "path", cfgFile)
			}
			return nil
		},
	}

	root.SetIn(deps.Stdin)
	root.SetOut(deps.Stdout)
	root.SetErr(deps.Stderr)

	pf := root.PersistentFlags()
	pf.StringVar(&app.ConfigPath, "config", "", "Path to .csql.yaml config file (auto-discovered by default)")
	pf.StringVarP(&app.Project, "project", "P", "", "GCP project ID (overrides GOOGLE_CLOUD_PROJECT and .csql.yaml)")
	pf.StringVarP(&app.Profile, "profile", "p", "", "Named profile from .csql.yaml (e.g., dev, staging, prod)")
	pf.BoolVar(&app.JSONOutput, "json", false, "Emit structured JSON output")
	pf.BoolVar(&app.AgentMode, "agent", false, "Agent-optimized mode: compact deterministic JSON envelopes, structured error codes, no ANSI colors")
	pf.IntVar(&app.MaxTokens, "max-tokens", 0, "Optional approximate token budget ceiling for agent output (0 = unlimited)")
	pf.BoolVar(&app.NoColor, "no-color", false, "Disable ANSI colors")
	pf.StringVar(&app.LogLevel, "log-level", "warn", "Log verbosity: debug, info, warn, error")
	pf.BoolVarP(&app.Yes, "yes", "y", false, "Skip interactive confirmation prompts (for CI / automation)")

	root.AddCommand(
		newLsCmd(app),
		newInspectCmd(app),
		newConnectCmd(app),
		newQueryCmd(app),
		newStatCmd(app),
		newTopCmd(app),
		newSchemaCmd(app),
		newDiffCmd(app),
		newContextCmd(app),
		newExplainCmd(app),
		newAdviseCmd(app),
		newPoolAuditCmd(app),
		newLintMigrationCmd(app),
		newLogsCmd(app),
		newMCPCmd(app),
		newSkillCmd(app),
		newIAMCmd(app),
		newBranchCmd(app),
		newProxyCmd(app),
		newRunCmd(app),
		newDoctorCmd(app),
		newTokenCmd(app),
		newGUICmd(app),
		newBackupCmd(app),
		newOpsCmd(app),
		newEmulatorCmd(app),
		newInitCmd(app),
		newVersionCmd(app),
	)

	return root
}

// TargetResolution holds merged target settings resolved from CLI flags -> .csql.yaml profile -> interactive discovery.
type TargetResolution struct {
	ConnectionName instance.ConnectionName
	ProfileName    string
	Profile        config.Profile
	Database       string
	User           string
	IAMAuth        bool
	IPType         instance.IPType
	Port           int
	LazyRefresh    bool
	Protected      bool
}

// ResolveTarget merges explicit CLI flags with an optional `.csql.yaml` profile and validates everything.
func (a *App) ResolveTarget(ctx context.Context, client gcp.AdminClient, instFlag, dbFlag, userFlag, ipTypeFlag string, iamFlag, iamChanged bool, portFlag int, lazyFlag bool, allowInteractive bool) (TargetResolution, error) {
	var res TargetResolution

	// 1. Load profile defaults if --profile was provided OR no --instance was given and default_profile exists.
	if a.Cfg != nil && (a.Profile != "" || (instFlag == "" && a.Cfg.DefaultProfile != "")) {
		pName, prof, err := a.Cfg.ResolveProfile(a.Profile)
		if err != nil {
			return res, err
		}
		res.ProfileName = pName
		res.Profile = prof
		res.Database = prof.Database
		res.User = prof.User
		res.IAMAuth = prof.IAMAuth
		res.Port = prof.Port
		res.LazyRefresh = prof.LazyRefresh
		res.Protected = prof.Protected
		if prof.IPType != "" {
			ipt, err := instance.ParseIPType(prof.IPType)
			if err != nil {
				return res, err
			}
			res.IPType = ipt
		}
		if instFlag == "" {
			instFlag = prof.Instance
		}
	}

	// 2. Apply explicit CLI flag overrides.
	if dbFlag != "" {
		res.Database = dbFlag
	}
	if userFlag != "" {
		res.User = userFlag
	}
	if iamChanged {
		res.IAMAuth = iamFlag
	}
	if ipTypeFlag != "" {
		ipt, err := instance.ParseIPType(ipTypeFlag)
		if err != nil {
			return res, err
		}
		res.IPType = ipt
	}
	if res.IPType == "" {
		res.IPType = instance.IPTypeAuto
	}
	if portFlag != 0 {
		res.Port = portFlag
	}
	if lazyFlag {
		res.LazyRefresh = true
	}

	// 3. Interactive instance discovery if still unspecified.
	if strings.TrimSpace(instFlag) == "" {
		if !allowInteractive || client == nil {
			return res, errors.New("instance required: pass --instance project:region:instance or configure a profile in .csql.yaml")
		}
		proj := a.ResolveProject(ctx)
		if proj == "" {
			return res, errors.New("no --instance or --project specified (run `csql init` or pass `-i project:region:instance`)")
		}
		list, err := client.ListInstances(ctx, proj)
		if err != nil {
			return res, err
		}
		chosen, err := a.Printer.SelectInstance(list)
		if err != nil {
			return res, err
		}
		instFlag = chosen.ConnectionName
	}

	cn, err := instance.ParseConnectionName(instFlag)
	if err != nil {
		return res, err
	}
	res.ConnectionName = cn
	return res, nil
}

// ResolveProject returns the active GCP project from --project -> env -> .csql.yaml -> gcloud.
func (a *App) ResolveProject(ctx context.Context) string {
	cfgDefault := ""
	if a.Cfg != nil {
		cfgDefault = a.Cfg.DefaultProject
	}
	return gcp.DetectDefaultProject(ctx, a.Project, cfgDefault)
}

// EnforceProtectedGuard asks for explicit confirmation if the resolved profile is marked `protected: true`.
func (a *App) EnforceProtectedGuard(res TargetResolution) error {
	if !res.Protected || a.Yes {
		return nil
	}
	name := res.ProfileName
	if name == "" {
		name = res.ConnectionName.Instance
	}
	ok, err := a.Printer.ConfirmProtected(name, res.ConnectionName.String())
	if err != nil {
		return err
	}
	if !ok {
		return &ExitError{Code: 1, Err: errors.New("aborted protected profile confirmation")}
	}
	return nil
}

func buildLogger(levelStr string, w io.Writer) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelWarn
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl}))
}
