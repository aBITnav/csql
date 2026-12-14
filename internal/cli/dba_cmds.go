package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/migrate"
	"github.com/aBITnav/csql/internal/pool"
	"github.com/aBITnav/csql/internal/schema"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

// ExitCodeLintFailed is returned when `csql lint-migration` finds blocking lock/safety ERRORs.
const ExitCodeLintFailed = 4

func newLintMigrationCmd(app *App) *cobra.Command {
	var (
		instFlag         string
		dbFlag           string
		userFlag         string
		passFlag         string
		ipTypeFlag       string
		iamFlag          bool
		allowDestructive bool
		largeCutoff      int64
	)

	cmd := &cobra.Command{
		Use:     "lint-migration <file.sql>",
		Aliases: []string{"lint"},
		Short:   "Lint SQL migrations for zero-downtime lock safety (CONCURRENTLY, NOT VALID, lock_timeout, live row counts & active ops)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("reading migration %s: %w", args[0], err)
			}

			opts := migrate.Options{
				LargeTableCutoff: largeCutoff,
				AllowDestructive: allowDestructive,
			}

			// Optionally enrich with live Cloud SQL ops queue & table row counts if instance/profile is available.
			if instFlag != "" || app.Profile != "" {
				ctx := cmd.Context()
				if client, cErr := app.Deps.AdminFactory(ctx); cErr == nil {
					if res, rErr := app.ResolveTarget(ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag, iamFlag, cmd.Flags().Changed("iam"), 0, true, false); rErr == nil {
						if ops, oErr := client.ListOperations(ctx, res.ConnectionName, 5); oErr == nil {
							opts.ActiveOperations = ops
						}
						if app.Deps.SchemaFn != nil {
							if tables, sErr := app.Deps.SchemaFn(ctx); sErr == nil {
								counts := make(map[string]int64, len(tables))
								for _, t := range tables {
									counts[strings.ToLower(t.Name)] = t.ApproxRows
								}
								opts.TableRowCounts = counts
							}
						}
					}
				}
			}

			rep := migrate.Lint(string(raw), opts)
			if app.AgentMode {
				if err := app.EmitAgentSuccess("lint-migration", rep); err != nil {
					return err
				}
				if !rep.Safe {
					return &ExitError{Code: ExitCodeLintFailed}
				}
				return nil
			}
			if app.JSONOutput {
				if err := app.Printer.PrintJSON(rep); err != nil {
					return err
				}
				if !rep.Safe {
					return &ExitError{Code: ExitCodeLintFailed}
				}
				return nil
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%d statements, liveTableLookup=%v)\n\n",
				app.Printer.Bold("Migration Lint:"), args[0], rep.StatementCount, rep.LiveTableLookup)
			if len(rep.Findings) == 0 {
				fmt.Fprintf(app.Deps.Stdout, "  %s Zero lock or safety issues detected.\n", app.Printer.Badge("PASS"))
				return nil
			}
			for _, f := range rep.Findings {
				badge := "WARN"
				if f.Severity == migrate.SeverityError {
					badge = "FAIL"
				}
				fmt.Fprintf(app.Deps.Stdout, "  %s [%s] stmt #%d: %s\n", app.Printer.Badge(badge), f.Rule, f.Statement, f.Message)
				if f.Snippet != "" {
					fmt.Fprintf(app.Deps.Stdout, "         SQL: %s\n", f.Snippet)
				}
				fmt.Fprintf(app.Deps.Stdout, "         Fix: %s\n", f.Remediation)
			}
			fmt.Fprintf(app.Deps.Stdout, "\nSummary: %d errors, %d warnings\n", rep.ErrorCount, rep.WarnCount)
			if !rep.Safe {
				return &ExitError{Code: ExitCodeLintFailed}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Optional Cloud SQL instance to enrich linting with live row counts & ops queue")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")
	f.BoolVar(&iamFlag, "iam", true, "Use IAM auth when checking live table counts")
	f.BoolVar(&allowDestructive, "allow-destructive", false, "Allow DROP TABLE / DROP COLUMN / TRUNCATE statements")
	f.Int64Var(&largeCutoff, "large-table-rows", 100000, "Row threshold above which blocking DDL escalates to ERROR")
	return cmd
}

func newExplainCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		analyze    bool
	)

	cmd := &cobra.Command{
		Use:   "explain <sql>",
		Short: "Analyze a SQL query execution plan (EXPLAIN FORMAT JSON) with seq-scan, disk-sort & index advice",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			sqlText := strings.Join(args, " ")

			var rep explain.Report
			var err error
			if app.Deps.ExplainFn != nil {
				rep, err = app.Deps.ExplainFn(ctx, sqlText, analyze)
			} else {
				client, cErr := app.Deps.AdminFactory(ctx)
				if cErr != nil {
					return cErr
				}
				res, rErr := app.ResolveTarget(ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag, iamFlag, cmd.Flags().Changed("iam"), 0, true, true)
				if rErr != nil {
					return rErr
				}
				info, iErr := client.GetInstance(ctx, res.ConnectionName)
				if iErr != nil {
					return iErr
				}
				if info.Engine != instance.EnginePostgres {
					return fmt.Errorf("structured EXPLAIN JSON analyzer currently supports PostgreSQL (got %s)", info.Engine)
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
				rawDB, dErr := dbinspect.OpenRaw(ctx, dbinspect.OpenParams{
					Engine: info.Engine, Host: srv.Host(), Port: srv.Port(), User: user, Password: passFlag, Database: dbName, IAMAuth: res.IAMAuth,
				})
				if dErr != nil {
					return dErr
				}
				defer rawDB.Close()
				rep, err = explain.RunPostgresExplain(ctx, rawDB, sqlText, analyze)
			}
			if err != nil {
				return err
			}
			rep.RawPlanJSON = ""

			if app.AgentMode {
				return app.EmitAgentSuccess("explain", rep)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(rep)
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s totalCost=%.2f analyzed=%v execTime=%.2fms\n\n",
				app.Printer.Bold("EXPLAIN Analysis:"), rep.TotalCost, rep.Analyzed, rep.ExecutionTimeMs)
			rows := make([][]string, 0, len(rep.Nodes))
			for _, n := range rep.Nodes {
				rows = append(rows, []string{
					n.NodeType, dashEmpty(n.Relation), dashEmpty(n.IndexName),
					fmt.Sprintf("%.1f", n.TotalCost), fmt.Sprintf("%.0f", n.PlanRows), dashEmpty(n.Filter),
				})
			}
			app.Printer.PrintTable([]string{"NODE", "RELATION", "INDEX", "COST", "EST ROWS", "FILTER"}, rows)

			if len(rep.Issues) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("Detected Bottlenecks:"))
				for _, iss := range rep.Issues {
					fmt.Fprintf(app.Deps.Stdout, "  %s [%s] %s\n         Fix: %s\n", app.Printer.Badge("WARN"), iss.Code, iss.Message, iss.Recommendation)
				}
			}
			if len(rep.CandidateIndexes) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("Candidate Indexes:"))
				for _, idx := range rep.CandidateIndexes {
					fmt.Fprintf(app.Deps.Stdout, "  %s\n", idx)
				}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.BoolVar(&analyze, "analyze", false, "Run EXPLAIN (ANALYZE, BUFFERS) inside a rolled-back READ ONLY transaction")
	return cmd
}

func newAdviseCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		limit      int
		useHypoPG  bool
	)

	cmd := &cobra.Command{
		Use:   "advise",
		Short: "Correlate slow queries, unused indexes & dead-tuple bloat into actionable DBA tuning recommendations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			slow, slowNote, err := insp.SlowQueries(ctx, limit)
			if err != nil {
				return err
			}
			sch, err := insp.SchemaStats(ctx, limit)
			if err != nil {
				return err
			}

			var recs []string
			for _, t := range sch.Tables {
				if t.DeadRatioPct >= 15 && t.DeadRows >= 1000 {
					recs = append(recs, fmt.Sprintf("VACUUM ANALYZE %s.%s; -- %.1f%% dead tuples (%d rows)", t.Schema, t.Table, t.DeadRatioPct, t.DeadRows))
				}
			}
			for _, idx := range sch.UnusedIndexes {
				recs = append(recs, fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s.%s; -- 0 scans, saves %s", idx.Schema, idx.Index, idx.SizeHuman))
			}
			for _, sq := range slow {
				if sq.MeanTimeMs >= 100 {
					recs = append(recs, fmt.Sprintf("Inspect slow query (mean=%.1fms, calls=%d): csql explain -i %s %q", sq.MeanTimeMs, sq.Calls, res.ConnectionName.String(), sq.Query))
				}
			}

			out := map[string]any{
				"instance":        res.ConnectionName.String(),
				"slowQueries":     slow,
				"slowNote":        slowNote,
				"unusedIndexes":   sch.UnusedIndexes,
				"hypoPGEnabled":   useHypoPG,
				"recommendations": recs,
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("advise", out)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(out)
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s\n\n", app.Printer.Bold("Cloud SQL Performance Advisor:"), res.ConnectionName.String())
			if len(recs) == 0 {
				fmt.Fprintf(app.Deps.Stdout, "  %s No high-impact bloat, unused index, or >100ms query bottlenecks detected.\n", app.Printer.Badge("PASS"))
				if slowNote != "" {
					fmt.Fprintf(app.Deps.Stdout, "  Note: %s\n", slowNote)
				}
				return nil
			}
			for i, r := range recs {
				fmt.Fprintf(app.Deps.Stdout, "  %d. %s\n", i+1, r)
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&limit, "limit", 10, "Top N slow queries / tables / indexes to analyze")
	f.BoolVar(&useHypoPG, "hypopg", false, "Simulate candidate indexes with PostgreSQL hypopg extension when available")
	return cmd
}

func newPoolAuditCmd(app *App) *cobra.Command {
	var (
		instFlag       string
		dbFlag         string
		userFlag       string
		passFlag       string
		ipTypeFlag     string
		iamFlag        bool
		maxReplicas    int
		poolPerReplica int
	)

	cmd := &cobra.Command{
		Use:   "pool-audit",
		Short: "Audit Cloud Run/GKE connection pool saturation vs max_connections and detect idle-in-tx leaks",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			h, err := insp.Health(ctx)
			if err != nil {
				return err
			}
			active, err := insp.ActiveQueries(ctx, 200, true)
			if err != nil {
				return err
			}

			rep := pool.Evaluate(pool.AuditInput{
				Health:             h,
				ActiveQueries:      active,
				MaxAppReplicas:     maxReplicas,
				PoolSizePerReplica: poolPerReplica,
			})

			if app.AgentMode {
				return app.EmitAgentSuccess("pool-audit", rep)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(rep)
			}

			badge := "PASS"
			if rep.Status == "CRITICAL" {
				badge = "FAIL"
			} else if rep.Status == "WARN" {
				badge = "WARN"
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s %s\n\n", app.Printer.Bold("Connection Pool Audit:"), res.ConnectionName.String(), app.Printer.Badge(badge))
			rows := [][]string{
				{"max_connections", fmt.Sprintf("%d (reserved admin: %d, available: %d)", rep.MaxConnections, rep.ReservedAdminConns, rep.AvailableForApps)},
				{"Current Connections", fmt.Sprintf("%d (%.1f%%)", rep.CurrentTotalConns, rep.CurrentUsagePct)},
				{"Idle-in-Transaction Leaks", fmt.Sprintf("%d", rep.IdleInTxLeaks)},
			}
			if rep.MaxAppReplicas > 0 {
				rows = append(rows, []string{"Recommended Pool / Replica", fmt.Sprintf("%d (for %d max replicas)", rep.RecommendedPoolPerInst, rep.MaxAppReplicas)})
			}
			if rep.WorstCaseAppConns > 0 {
				rows = append(rows, []string{"Worst-Case Fleet Demand", fmt.Sprintf("%d (oversubscribed by: %d)", rep.WorstCaseAppConns, rep.OversubscribedBy)})
			}
			app.Printer.PrintTable([]string{"METRIC", "VALUE"}, rows)

			fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("Recommendations:"))
			for _, rec := range rep.Recommendations {
				fmt.Fprintf(app.Deps.Stdout, "  • %s\n", rec)
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&maxReplicas, "max-replicas", 0, "Maximum Cloud Run / GKE app replicas")
	f.IntVar(&poolPerReplica, "pool-size", 0, "Configured DB pool size per app replica")
	return cmd
}

// Keep unused import check satisfied cleanly if schema helper is referenced in lint-migration.
var _ = schema.TableDef{}
var _ = errors.New
