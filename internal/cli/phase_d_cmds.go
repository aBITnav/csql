package cli

import (
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/diff"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/logs"
	"github.com/aBITnav/csql/internal/schema"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

// ExitCodeDriftDetected is returned by `csql diff --strict` when schema drift is found.
const ExitCodeDriftDetected = 5

func newDiffCmd(app *App) *cobra.Command {
	var (
		fromFlag   string
		toFlag     string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		format     string
		strict     bool
	)

	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Compare schemas between two Cloud SQL environments and generate a linted zero-downtime migration plan",
		Example: `  csql diff --from my-proj:us-central1:staging-pg --to my-proj:us-central1:prod-pg --format sql
  csql diff --from staging-pg --to prod-pg --strict --agent`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(fromFlag) == "" || strings.TrimSpace(toFlag) == "" {
				return fmt.Errorf("both --from and --to targets are required")
			}

			loadSchema := func(target string) ([]schema.TableDef, error) {
				if app.Deps.SchemaByTargetFn != nil {
					return app.Deps.SchemaByTargetFn(ctx, target)
				}
				if app.Deps.SchemaFn != nil {
					return app.Deps.SchemaFn(ctx)
				}
				client, err := app.Deps.AdminFactory(ctx)
				if err != nil {
					return nil, err
				}
				// Allow profile name or explicit project:region:instance
				instTarget := target
				if app.Cfg != nil {
					if prof, ok := app.Cfg.Profiles[target]; ok && prof.Instance != "" {
						instTarget = prof.Instance
					}
				}
				res, err := app.ResolveTarget(ctx, client, instTarget, dbFlag, userFlag, ipTypeFlag, iamFlag, cmd.Flags().Changed("iam"), 0, true, false)
				if err != nil {
					return nil, err
				}
				info, err := client.GetInstance(ctx, res.ConnectionName)
				if err != nil {
					return nil, err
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
				srv, err := tunnel.Start(ctx, tunnel.Options{
					ConnectionName: res.ConnectionName,
					Port:           0,
					IPType:         res.IPType,
					IAMAuth:        res.IAMAuth,
					LazyRefresh:    true,
					Logger:         app.Logger,
					DialOverride:   app.Deps.DialOverride,
				})
				if err != nil {
					return nil, err
				}
				defer srv.Close()

				rawDB, err := dbinspect.OpenRaw(ctx, dbinspect.OpenParams{
					Engine:   info.Engine,
					Host:     srv.Host(),
					Port:     srv.Port(),
					User:     user,
					Password: passFlag,
					Database: dbName,
					IAMAuth:  res.IAMAuth,
				})
				if err != nil {
					return nil, err
				}
				defer rawDB.Close()
				return schema.LoadLiveTables(ctx, rawDB, info.Engine)
			}

			srcTables, err := loadSchema(fromFlag)
			if err != nil {
				return fmt.Errorf("loading source schema %q: %w", fromFlag, err)
			}
			tgtTables, err := loadSchema(toFlag)
			if err != nil {
				return fmt.Errorf("loading target schema %q: %w", toFlag, err)
			}

			rep := diff.Compare(fromFlag, srcTables, toFlag, tgtTables)
			fmtMode := strings.ToLower(strings.TrimSpace(format))

			if app.AgentMode {
				if err := app.EmitAgentSuccess("diff", rep); err != nil {
					return err
				}
				if strict && rep.HasDrift {
					return &ExitError{Code: ExitCodeDriftDetected}
				}
				return nil
			}
			if app.JSONOutput || fmtMode == "json" {
				if err := app.Printer.PrintJSON(rep); err != nil {
					return err
				}
				if strict && rep.HasDrift {
					return &ExitError{Code: ExitCodeDriftDetected}
				}
				return nil
			}
			if fmtMode == "sql" {
				if rep.MigrationSQL == "" {
					fmt.Fprintln(app.Deps.Stdout, "-- No schema drift detected.")
				} else {
					fmt.Fprint(app.Deps.Stdout, rep.MigrationSQL)
				}
				if strict && rep.HasDrift {
					return &ExitError{Code: ExitCodeDriftDetected}
				}
				return nil
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s -> %s\n\n", app.Printer.Bold("Schema Drift Report:"), toFlag, fromFlag)
			if !rep.HasDrift {
				fmt.Fprintf(app.Deps.Stdout, "  %s Schemas are structurally identical.\n", app.Printer.Badge("PASS"))
				return nil
			}
			if len(rep.AddedTables) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "  %s Missing tables in %s: %s\n", app.Printer.Badge("WARN"), toFlag, strings.Join(rep.AddedTables, ", "))
			}
			if len(rep.DroppedTables) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "  %s Extra tables in %s:   %s\n", app.Printer.Badge("WARN"), toFlag, strings.Join(rep.DroppedTables, ", "))
			}
			for _, td := range rep.TableDiffs {
				fmt.Fprintf(app.Deps.Stdout, "\n  Table %s.%s:\n", td.Schema, td.Table)
				for _, cc := range td.ColumnChanges {
					fmt.Fprintf(app.Deps.Stdout, "    • [%s] column %s (%s -> %s)\n", cc.Kind, cc.Column, dashEmpty(cc.TargetDetail), dashEmpty(cc.SourceDetail))
				}
				for _, idx := range td.AddedIndexes {
					fmt.Fprintf(app.Deps.Stdout, "    • [MISSING_INDEX] %s\n", idx)
				}
				for _, idx := range td.DroppedIndexes {
					fmt.Fprintf(app.Deps.Stdout, "    • [EXTRA_INDEX] %s\n", idx)
				}
			}
			if rep.LintReport != nil {
				status := "PASS"
				if !rep.LintReport.Safe {
					status = "WARN"
				}
				fmt.Fprintf(app.Deps.Stdout, "\n  %s Generated migration lint: %d errors, %d warnings (run with --format sql to export)\n",
					app.Printer.Badge(status), rep.LintReport.ErrorCount, rep.LintReport.WarnCount)
			}
			if strict && rep.HasDrift {
				return &ExitError{Code: ExitCodeDriftDetected}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&fromFlag, "from", "", "Desired/source Cloud SQL instance or .csql.yaml profile (e.g. staging)")
	f.StringVar(&toFlag, "to", "", "Current/target Cloud SQL instance or .csql.yaml profile (e.g. prod)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.StringVar(&format, "format", "text", "Output format: text, sql, json")
	f.BoolVar(&strict, "strict", false, "Exit with code 5 if any schema drift is detected (ideal for CI gates)")
	return cmd
}

func newLogsCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		severity   string
		since      time.Duration
		filterText string
		limit      int
		follow     bool
	)

	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Tail Cloud SQL slow-query & error logs from Cloud Logging with automated anomaly clustering",
		Example: `  csql logs -i my-proj:us-central1:prod-pg --since 1h --severity WARNING
  csql logs -p prod --filter deadlock --agent`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			adminClient, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(ctx, adminClient, instFlag, "", "", "", false, false, 0, false, true)
			if err != nil {
				return err
			}

			logClient := app.Deps.LogClient
			if logClient == nil {
				ep := strings.TrimSpace(os.Getenv("CSQL_LOGGING_ENDPOINT"))
				skipAuth := false
				if ep == "" {
					if emuEp := strings.TrimSpace(os.Getenv("CSQL_ADMIN_ENDPOINT")); emuEp != "" {
						ep = emuEp
						skipAuth = true
					}
				} else {
					skipAuth = strings.HasPrefix(ep, "http://127.0.0.1") || strings.HasPrefix(ep, "http://localhost")
				}
				logClient = &logs.HTTPClient{
					Endpoint: ep,
					HTTP:     &http.Client{Timeout: 15 * time.Second},
					Admin:    adminClient,
					SkipAuth: skipAuth,
				}
			}

			fetchAndPrint := func() error {
				entries, filter, err := logClient.List(ctx, logs.QueryOptions{
					ConnectionName: res.ConnectionName,
					Severity:       severity,
					Since:          since,
					FilterText:     filterText,
					Limit:          limit,
				})
				if err != nil {
					return err
				}
				anomalies := logs.AnalyzeAnomalies(entries)
				rep := logs.Report{
					Instance:   res.ConnectionName.String(),
					Filter:     filter,
					Entries:    entries,
					Anomalies:  anomalies,
					EntryCount: len(entries),
				}

				if app.AgentMode {
					return app.EmitAgentSuccess("logs", rep)
				}
				if app.JSONOutput {
					return app.Printer.PrintJSON(rep)
				}

				fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%d entries, window=%s)\n\n",
					app.Printer.Bold("Cloud SQL Logs:"), res.ConnectionName.String(), len(entries), since)
				if len(anomalies) > 0 {
					fmt.Fprintf(app.Deps.Stdout, "%s\n", app.Printer.Bold("Detected Log Anomalies:"))
					for _, a := range anomalies {
						fmt.Fprintf(app.Deps.Stdout, "  %s [%s] ×%d — %s\n         Fix: %s\n",
							app.Printer.Badge("WARN"), a.Code, a.Count, a.Sample, a.Recommendation)
					}
					fmt.Fprintln(app.Deps.Stdout)
				}
				if len(entries) == 0 {
					fmt.Fprintln(app.Deps.Stdout, "  No matching Cloud SQL log entries found.")
					return nil
				}
				rows := make([][]string, 0, len(entries))
				for _, e := range entries {
					rows = append(rows, []string{
						e.Timestamp.UTC().Format("15:04:05"),
						e.Severity,
						dbinspect.TruncateQuery(e.Message, 96),
					})
				}
				app.Printer.PrintTable([]string{"TIME (UTC)", "SEVERITY", "MESSAGE"}, rows)
				return nil
			}

			if err := fetchAndPrint(); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					if err := fetchAndPrint(); err != nil {
						return err
					}
				}
			}
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVar(&severity, "severity", "", "Minimum log severity (INFO, WARNING, ERROR, CRITICAL)")
	f.DurationVar(&since, "since", time.Hour, "Lookback window (e.g. 15m, 1h, 24h)")
	f.StringVar(&filterText, "filter", "", "Optional substring filter on log message (e.g. deadlock, duration:)")
	f.IntVar(&limit, "limit", 50, "Maximum log entries to fetch")
	f.BoolVarP(&follow, "follow", "f", false, "Continuously poll Cloud Logging every 5s")
	return cmd
}
