package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/mcp"
	"github.com/aBITnav/csql/internal/schema"
	"github.com/aBITnav/csql/internal/skill"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newMCPCmd(app *App) *cobra.Command {
	var (
		instFlag     string
		dbFlag       string
		userFlag     string
		passFlag     string
		ipTypeFlag   string
		iamFlag      bool
		readOnly     bool
		maskPII      bool
		maxRows      int
		maxCost      float64
		queryTimeout time.Duration
		auditLog     string
	)

	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Start a built-in guardrailed stdio MCP server (READ ONLY, EXPLAIN cost gate, PII redaction & audit log)",
		Long: `Starts a zero-dependency JSON-RPC 2.0 Model Context Protocol (MCP) server over stdin/stdout
embedding Cloud SQL mTLS 1.3 + IAM AuthN. Designed for Antigravity, Claude Code, Cursor, and Gemini CLI.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(
				ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), 0, true, false,
			)
			if err != nil {
				return err
			}
			info, err := client.GetInstance(ctx, res.ConnectionName)
			if err != nil {
				return err
			}
			user := res.User
			if res.IAMAuth && user == "" {
				if ident, idErr := client.DetectIdentity(ctx); idErr == nil && ident.Principal != "" {
					user = instance.FormatIAMUsername(ident.Principal, info.Engine)
				}
			}
			dbName := res.Database
			if dbName == "" {
				dbName = info.Engine.DefaultDatabase()
			}

			var (
				insp      dbinspect.Inspector
				rawDB     *sql.DB
				cleanupFn func()
			)
			if app.Deps.InspectorFactory != nil {
				insp, err = app.Deps.InspectorFactory(ctx, dbinspect.OpenParams{
					Engine: info.Engine, User: user, Password: passFlag, Database: dbName, IAMAuth: res.IAMAuth,
				})
				if err != nil {
					return err
				}
				cleanupFn = func() { _ = insp.Close() }
			} else {
				srv, tErr := tunnel.Start(ctx, tunnel.Options{
					ConnectionName: res.ConnectionName,
					Port:           0,
					IPType:         res.IPType,
					IAMAuth:        res.IAMAuth,
					LazyRefresh:    true,
					Logger:         app.Logger,
					DialOverride:   app.Deps.DialOverride,
				})
				if tErr != nil {
					return tErr
				}
				db, dErr := openRawSQLDB(ctx, dbinspect.OpenParams{
					Engine:   info.Engine,
					Host:     srv.Host(),
					Port:     srv.Port(),
					User:     user,
					Password: passFlag,
					Database: dbName,
					IAMAuth:  res.IAMAuth,
				})
				if dErr != nil {
					_ = srv.Close()
					return dErr
				}
				rawDB = db
				insp = dbinspect.NewFromSQLDB(db, info.Engine, dbName)
				cleanupFn = func() {
					_ = insp.Close()
					_ = srv.Close()
				}
			}
			defer cleanupFn()

			schemaFn := app.Deps.SchemaFn
			if schemaFn == nil && rawDB != nil {
				schemaFn = func(sctx context.Context) ([]schema.TableDef, error) {
					return schema.LoadLiveTables(sctx, rawDB, info.Engine)
				}
			}
			explainFn := app.Deps.ExplainFn
			if explainFn == nil && rawDB != nil && info.Engine == instance.EnginePostgres {
				explainFn = func(ectx context.Context, sqlText string, analyze bool) (explain.Report, error) {
					return explain.RunPostgresExplain(ectx, rawDB, sqlText, analyze)
				}
			}

			mcpSrv, err := mcp.NewServer(mcp.Options{
				ConnectionName: res.ConnectionName,
				ReadOnly:       readOnly,
				MaskPII:        maskPII,
				MaxRows:        maxRows,
				MaxCost:        maxCost,
				QueryTimeout:   queryTimeout,
				AuditLogPath:   auditLog,
				AdminClient:    client,
				Inspector:      insp,
				SchemaFn:       schemaFn,
				ExplainFn:      explainFn,
			})
			if err != nil {
				return err
			}
			defer mcpSrv.Close()

			return mcpSrv.Serve(ctx, app.Deps.Stdin, app.Deps.Stdout)
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.BoolVar(&readOnly, "read-only", true, "Enforce server-side READ ONLY transactions and block writes/DDL")
	f.BoolVar(&maskPII, "mask-pii", true, "Enable streaming PII redaction & pseudonymization before results enter LLM context")
	f.IntVar(&maxRows, "max-rows", 100, "Hard ceiling on rows returned by csql_safe_query")
	f.Float64Var(&maxCost, "max-cost", 50000, "Maximum EXPLAIN planner total cost allowed (0 = disable cost gate)")
	f.DurationVar(&queryTimeout, "timeout", 15*time.Second, "Per-query execution timeout")
	f.StringVar(&auditLog, "audit-log", "", "Optional path to write redacted JSONL MCP tool audit trail")
	return cmd
}

func newContextCmd(app *App) *cobra.Command {
	var (
		instFlag    string
		dbFlag      string
		userFlag    string
		passFlag    string
		ipTypeFlag  string
		iamFlag     bool
		tables      []string
		fromGitDiff bool
		depth       int
		format      string
	)

	cmd := &cobra.Command{
		Use:   "context",
		Short: "Export a compact, token-efficient FK-graph schema digest for AI coding agents",
		Example: `  csql context -p dev --from-git-diff --depth 1 --max-tokens 4000
  csql context -p prod --tables orders,users --format mermaid`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(
				ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), 0, true, true,
			)
			if err != nil {
				return err
			}
			info, err := client.GetInstance(ctx, res.ConnectionName)
			if err != nil {
				return err
			}
			dbName := res.Database
			if dbName == "" {
				dbName = info.Engine.DefaultDatabase()
			}

			var allTables []schema.TableDef
			if app.Deps.SchemaFn != nil {
				allTables, err = app.Deps.SchemaFn(ctx)
				if err != nil {
					return err
				}
			} else {
				user := res.User
				if res.IAMAuth && user == "" {
					if ident, idErr := client.DetectIdentity(ctx); idErr == nil && ident.Principal != "" {
						user = instance.FormatIAMUsername(ident.Principal, info.Engine)
					}
				}
				srv, tErr := tunnel.Start(ctx, tunnel.Options{
					ConnectionName: res.ConnectionName,
					Port:           0,
					IPType:         res.IPType,
					IAMAuth:        res.IAMAuth,
					LazyRefresh:    true,
					Logger:         app.Logger,
					DialOverride:   app.Deps.DialOverride,
				})
				if tErr != nil {
					return tErr
				}
				defer srv.Close()

				db, dErr := openRawSQLDB(ctx, dbinspect.OpenParams{
					Engine: info.Engine, Host: srv.Host(), Port: srv.Port(), User: user, Password: passFlag, Database: dbName, IAMAuth: res.IAMAuth,
				})
				if dErr != nil {
					return dErr
				}
				defer db.Close()
				allTables, err = schema.LoadLiveTables(ctx, db, info.Engine)
				if err != nil {
					return err
				}
			}

			seeds := append([]string(nil), tables...)
			if fromGitDiff {
				diffTables, gErr := schema.ExtractTablesFromGitDiff(ctx, "")
				if gErr == nil {
					seeds = append(seeds, diffTables...)
				}
			}

			filtered := schema.FilterNeighborhood(allTables, seeds, depth)
			g := schema.Graph{
				Engine:       info.Engine,
				Database:     dbName,
				TotalTables:  len(allTables),
				SelectedSeed: seeds,
				Depth:        depth,
				Tables:       filtered,
			}

			fmtMode := strings.ToLower(strings.TrimSpace(format))
			if app.AgentMode {
				return app.EmitAgentSuccess("context", g)
			}
			if app.JSONOutput || fmtMode == "json" {
				return app.Printer.PrintJSON(g)
			}
			if fmtMode == "mermaid" {
				fmt.Fprint(app.Deps.Stdout, schema.RenderMermaid(g))
				return nil
			}
			text, _ := schema.RenderCompact(g, app.MaxTokens)
			fmt.Fprint(app.Deps.Stdout, text)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.StringSliceVar(&tables, "tables", nil, "Seed table names to anchor FK neighborhood traversal")
	f.BoolVar(&fromGitDiff, "from-git-diff", false, "Auto-extract referenced table names from `git diff HEAD`")
	f.IntVar(&depth, "depth", 1, "Foreign-key traversal hop depth from seed tables")
	f.StringVar(&format, "format", "compact", "Output format: compact, mermaid, json")
	return cmd
}

func newSkillCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:   "skill",
		Short: "Install drop-in Agent Skills and MCP server configs for Antigravity, Claude Code, Cursor & Codex",
	}

	var (
		targetFlag string
		dirFlag    string
		instFlag   string
		readOnly   bool
		maskPII    bool
		maxCost    float64
	)

	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Generate MCP server config and Agent Skill instructions for your coding agent",
		Example: `  csql skill install --target antigravity -p prod
  csql skill install --target claude -i my-proj:us-central1:prod-pg`,
		RunE: func(_ *cobra.Command, _ []string) error {
			tgt, err := skill.ParseTarget(targetFlag)
			if err != nil {
				return err
			}
			files, err := skill.Install(skill.InstallOptions{
				Target:   tgt,
				BaseDir:  dirFlag,
				Profile:  app.Profile,
				Instance: instFlag,
				ReadOnly: readOnly,
				MaskPII:  maskPII,
				MaxCost:  maxCost,
			})
			if err != nil {
				return err
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("skill install", files)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(files)
			}
			for _, f := range files {
				fmt.Fprintf(app.Deps.Stdout, "%s Wrote %s (%s)\n", app.Printer.Badge("OK"), f.Path, f.Description)
			}
			return nil
		},
	}

	f := installCmd.Flags()
	f.StringVar(&targetFlag, "target", "antigravity", "Agent platform: antigravity, claude, cursor, codex")
	f.StringVar(&dirFlag, "dir", "", "Target workspace directory (defaults to current working directory)")
	f.StringVarP(&instFlag, "instance", "i", "", "Optional explicit Cloud SQL instance for MCP config")
	f.BoolVar(&readOnly, "read-only", true, "Configure MCP server in read-only mode")
	f.BoolVar(&maskPII, "mask-pii", true, "Configure MCP server with streaming PII redaction")
	f.Float64Var(&maxCost, "max-cost", 50000, "EXPLAIN planner cost ceiling for MCP server")

	root.AddCommand(installCmd)
	return root
}

// openRawSQLDB opens a raw *sql.DB connection over the loopback tunnel (for schema/EXPLAIN/IAM DDL).
func openRawSQLDB(ctx context.Context, p dbinspect.OpenParams) (*sql.DB, error) {
	return dbinspect.OpenRaw(ctx, p)
}
