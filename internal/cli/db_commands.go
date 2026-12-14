package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/redact"
	"github.com/aBITnav/csql/internal/tui"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

// openInspector spins up an ephemeral tunnel and opens an engine-aware dbinspect.Inspector.
func (a *App) openInspector(ctx context.Context, cmd *cobra.Command, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag string, iamFlag bool) (dbinspect.Inspector, func(), TargetResolution, error) {
	client, err := a.Deps.AdminFactory(ctx)
	if err != nil {
		return nil, nil, TargetResolution{}, err
	}
	res, err := a.ResolveTarget(
		ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
		iamFlag, cmd.Flags().Changed("iam"), 0, true, true,
	)
	if err != nil {
		return nil, nil, res, err
	}
	info, err := client.GetInstance(ctx, res.ConnectionName)
	if err != nil {
		return nil, nil, res, err
	}

	user := res.User
	if res.IAMAuth && user == "" {
		if ident, idErr := client.DetectIdentity(ctx); idErr == nil && ident.Principal != "" {
			user = instance.FormatIAMUsername(ident.Principal, info.Engine)
		}
	}
	db := res.Database
	if db == "" {
		db = info.Engine.DefaultDatabase()
	}

	if a.Deps.InspectorFactory != nil {
		insp, err := a.Deps.InspectorFactory(ctx, dbinspect.OpenParams{
			Engine:   info.Engine,
			Host:     "127.0.0.1",
			Port:     info.Engine.DefaultPort(),
			User:     user,
			Password: passFlag,
			Database: db,
			IAMAuth:  res.IAMAuth,
		})
		if err != nil {
			return nil, nil, res, err
		}
		return insp, func() { _ = insp.Close() }, res, nil
	}

	srv, err := tunnel.Start(ctx, tunnel.Options{
		ConnectionName: res.ConnectionName,
		Port:           0,
		IPType:         res.IPType,
		IAMAuth:        res.IAMAuth,
		LazyRefresh:    true,
		Logger:         a.Logger,
		DialOverride:   a.Deps.DialOverride,
	})
	if err != nil {
		return nil, nil, res, err
	}

	insp, err := dbinspect.Open(ctx, dbinspect.OpenParams{
		Engine:   info.Engine,
		Host:     srv.Host(),
		Port:     srv.Port(),
		User:     user,
		Password: passFlag,
		Database: db,
		IAMAuth:  res.IAMAuth,
	})
	if err != nil {
		_ = srv.Close()
		return nil, nil, res, err
	}

	cleanup := func() {
		_ = insp.Close()
		_ = srv.Close()
	}
	return insp, cleanup, res, nil
}

func newQueryCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		fileFlag   string
		format     string
		readOnly   bool
		maskPII    bool
		maxRows    int
		timeout    time.Duration
	)

	cmd := &cobra.Command{
		Use:     "query [sql]",
		Aliases: []string{"q", "exec"},
		Short:   "Execute a one-shot SQL query over embedded mTLS+IAM (table, json, or csv output)",
		Example: `  csql query -i my-proj:us-central1:prod-pg --iam --read-only "SELECT version(), now()"
  csql query -p staging --format csv -f report.sql > out.csv`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			var sqlText string
			switch {
			case fileFlag != "":
				raw, err := os.ReadFile(fileFlag)
				if err != nil {
					return fmt.Errorf("reading SQL file %s: %w", fileFlag, err)
				}
				sqlText = string(raw)
			case len(args) > 0:
				sqlText = strings.Join(args, " ")
			default:
				raw, err := io.ReadAll(app.Deps.Stdin)
				if err != nil {
					return err
				}
				sqlText = string(raw)
			}
			if strings.TrimSpace(sqlText) == "" {
				return errors.New("provide SQL as an argument, via --file, or on stdin")
			}

			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			// Default to read-only on protected profiles unless explicitly overridden.
			if res.Protected && !cmd.Flags().Changed("read-only") {
				readOnly = true
			}
			if !readOnly {
				if err := app.EnforceProtectedGuard(res); err != nil {
					return err
				}
			}

			qr, err := insp.ExecuteQuery(ctx, sqlText, dbinspect.QueryOptions{
				ReadOnly: readOnly,
				MaxRows:  maxRows,
				Timeout:  timeout,
			})
			if err != nil {
				return err
			}

			var piiStats redact.Stats
			if maskPII {
				qr, piiStats = redact.New(true).RedactQueryResult(qr)
			}

			fmtMode := strings.ToLower(strings.TrimSpace(format))
			if app.AgentMode {
				return app.EmitAgentSuccess("query", map[string]any{"result": qr, "piiRedacted": piiStats})
			}
			if app.JSONOutput || fmtMode == "json" {
				return app.Printer.PrintJSON(qr)
			}
			if fmtMode == "csv" {
				return dbinspect.WriteCSV(app.Deps.Stdout, qr)
			}

			app.Printer.PrintTable(qr.Columns, qr.Rows)
			trunc := ""
			if qr.Truncated {
				trunc = fmt.Sprintf(" (truncated at %d rows; pass --max-rows)", maxRows)
			}
			fmt.Fprintf(app.Deps.Stderr, "\n(%d rows in %.2f ms, readOnly=%v)%s\n", qr.RowCount, qr.DurationMs, qr.ReadOnly, trunc)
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
	f.StringVarP(&fileFlag, "file", "f", "", "Read SQL query from file")
	f.StringVar(&format, "format", "table", "Output format: table, json, csv")
	f.BoolVar(&readOnly, "read-only", false, "Enforce server-side READ ONLY transaction (default true on protected profiles)")
	f.BoolVar(&maskPII, "mask-pii", false, "Redact and pseudonymize PII/secret columns and values before output")
	f.IntVar(&maxRows, "max-rows", 1000, "Maximum rows to fetch")
	f.DurationVar(&timeout, "timeout", 30*time.Second, "Query execution timeout")
	return cmd
}

func newStatCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		watch      time.Duration
	)

	cmd := &cobra.Command{
		Use:     "stat",
		Aliases: []string{"status", "health"},
		Short:   "Inspect live internal DB health: connections, cache hit ratio, DB size, locks & replica lag",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			renderOnce := func() error {
				h, err := insp.Health(ctx)
				if err != nil {
					return err
				}
				if app.JSONOutput {
					return app.Printer.PrintJSON(h)
				}
				lagStr := "primary (n/a)"
				if h.IsReplica {
					if h.ReplicationLagSec != nil {
						lagStr = fmt.Sprintf("%.2fs", *h.ReplicationLagSec)
					} else {
						lagStr = "replica (unknown)"
					}
				}
				fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%s)\n\n",
					app.Printer.Bold("Internal DB Health:"), res.ConnectionName.String(), h.CollectedAt.Format(time.RFC3339))
				app.Printer.PrintTable([]string{"METRIC", "VALUE"}, [][]string{
					{"Engine / Version", fmt.Sprintf("%s (%s)", h.Engine, h.ServerVersion)},
					{"Database", fmt.Sprintf("%s (%s)", h.CurrentDatabase, dashEmpty(h.DatabaseSizeHuman))},
					{"Uptime", (time.Duration(h.UptimeSeconds) * time.Second).String()},
					{"Connections", fmt.Sprintf("%d / %d (%.1f%%)", h.TotalConnections, h.MaxConnections, h.ConnectionPct)},
					{"Active / Idle / Idle-in-Tx", fmt.Sprintf("%d active | %d idle | %d idle-in-tx", h.ActiveConnections, h.IdleConnections, h.IdleInTx)},
					{"Waiting on Locks", strconv.Itoa(h.WaitingOnLocks)},
					{"Buffer Cache Hit Ratio", fmt.Sprintf("%.2f%%", h.CacheHitRatioPct)},
					{"Replication Lag", lagStr},
				})
				return nil
			}

			if err := renderOnce(); err != nil {
				return err
			}
			if watch <= 0 {
				return nil
			}
			ticker := time.NewTicker(watch)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					if err := renderOnce(); err != nil {
						return err
					}
				}
			}
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.DurationVarP(&watch, "watch", "w", 0, "Refresh interval (e.g. 2s, 5s)")
	return cmd
}

func newTopCmd(app *App) *cobra.Command {
	var (
		instFlag    string
		dbFlag      string
		userFlag    string
		passFlag    string
		ipTypeFlag  string
		iamFlag     bool
		limit       int
		includeIdle bool
		includeSlow bool
		tuiMode     bool
		watch       time.Duration
	)

	cmd := &cobra.Command{
		Use:   "top",
		Short: "Live DB activity monitor: active queries, blocking lock chains & slow query digests",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			fetchSnap := func() (dbinspect.TopSnapshot, error) {
				h, err := insp.Health(ctx)
				if err != nil {
					return dbinspect.TopSnapshot{}, err
				}
				active, err := insp.ActiveQueries(ctx, limit, includeIdle)
				if err != nil {
					return dbinspect.TopSnapshot{}, err
				}
				locks, err := insp.Locks(ctx)
				if err != nil {
					return dbinspect.TopSnapshot{}, err
				}
				var slow []dbinspect.SlowQuery
				var slowNote string
				if includeSlow {
					slow, slowNote, err = insp.SlowQueries(ctx, 10)
					if err != nil {
						return dbinspect.TopSnapshot{}, err
					}
				}
				return dbinspect.TopSnapshot{
					Health:        h,
					ActiveQueries: active,
					Locks:         locks,
					SlowQueries:   slow,
					SlowNote:      slowNote,
				}, nil
			}

			if tuiMode {
				initial, err := fetchSnap()
				if err != nil {
					return err
				}
				model := tui.NewModel(res.ConnectionName.String(), initial)
				var expFn func(context.Context, string) (explain.Report, error)
				if app.Deps.ExplainFn != nil {
					expFn = func(ectx context.Context, q string) (explain.Report, error) {
						return app.Deps.ExplainFn(ectx, q, false)
					}
				}
				cancelFn := func(cctx context.Context, pid string) error {
					var cancelSQL string
					switch initial.Health.Engine {
					case instance.EngineMySQL:
						cancelSQL = fmt.Sprintf("KILL QUERY %s", pid)
					case instance.EngineSQLServer:
						cancelSQL = fmt.Sprintf("KILL %s", pid)
					default:
						cancelSQL = fmt.Sprintf("SELECT pg_cancel_backend(%s)", pid)
					}
					_, err := insp.ExecuteQuery(cctx, cancelSQL, dbinspect.QueryOptions{ReadOnly: false, MaxRows: 1, Timeout: 5 * time.Second})
					return err
				}
				interval := watch
				if interval <= 0 {
					interval = 3 * time.Second
				}
				return tui.Run(ctx, model, app.Deps.Stdin, app.Deps.Stdout, interval, tui.Actions{
					Refresh: func(context.Context) (dbinspect.TopSnapshot, error) { return fetchSnap() },
					Explain: expFn,
					Cancel:  cancelFn,
				})
			}

			renderOnce := func() error {
				snap, err := fetchSnap()
				if err != nil {
					return err
				}
				h, active, locks, slow, slowNote := snap.Health, snap.ActiveQueries, snap.Locks, snap.SlowQueries, snap.SlowNote
				if app.JSONOutput {
					return app.Printer.PrintJSON(snap)
				}

				fmt.Fprintf(app.Deps.Stdout, "\n%s %s  |  Conns: %d/%d (%.1f%%)  |  Cache Hit: %.2f%%  |  Lock Waits: %d\n\n",
					app.Printer.Bold("csql top:"), res.ConnectionName.String(),
					h.TotalConnections, h.MaxConnections, h.ConnectionPct, h.CacheHitRatioPct, h.WaitingOnLocks)

				fmt.Fprintf(app.Deps.Stdout, "%s (%d)\n", app.Printer.Bold("Active Queries"), len(active))
				if len(active) == 0 {
					fmt.Fprintln(app.Deps.Stdout, "  No active queries right now.")
				} else {
					rows := make([][]string, 0, len(active))
					for _, q := range active {
						rows = append(rows, []string{
							q.PID, q.User, q.State, fmt.Sprintf("%.2fs", q.DurationSec), dashEmpty(q.BlockedBy), q.Query,
						})
					}
					app.Printer.PrintTable([]string{"PID", "USER", "STATE", "DURATION", "BLOCKED BY", "QUERY"}, rows)
				}

				if len(locks) > 0 {
					fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%d)\n", app.Printer.Badge("WARN"), app.Printer.Bold("Lock Contention Chains"), len(locks))
					lRows := make([][]string, 0, len(locks))
					for _, l := range locks {
						lRows = append(lRows, []string{
							l.BlockedPID, l.BlockingPID, fmt.Sprintf("%.1fs", l.WaitSeconds), l.BlockedQuery, l.BlockingQuery,
						})
					}
					app.Printer.PrintTable([]string{"BLOCKED PID", "BLOCKER PID", "WAIT", "BLOCKED QUERY", "BLOCKER QUERY"}, lRows)
				}

				if includeSlow {
					fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("Top Slow Query Digests"))
					if len(slow) == 0 {
						fmt.Fprintf(app.Deps.Stdout, "  %s\n", dashEmpty(slowNote))
					} else {
						sRows := make([][]string, 0, len(slow))
						for _, s := range slow {
							sRows = append(sRows, []string{
								strconv.FormatInt(s.Calls, 10),
								fmt.Sprintf("%.1f ms", s.TotalTimeMs),
								fmt.Sprintf("%.2f ms", s.MeanTimeMs),
								strconv.FormatInt(s.Rows, 10),
								s.Query,
							})
						}
						app.Printer.PrintTable([]string{"CALLS", "TOTAL TIME", "MEAN TIME", "ROWS", "QUERY"}, sRows)
					}
				}
				return nil
			}

			if err := renderOnce(); err != nil {
				return err
			}
			if watch <= 0 {
				return nil
			}
			ticker := time.NewTicker(watch)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					if err := renderOnce(); err != nil {
						return err
					}
				}
			}
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&passFlag, "password", "", "Optional database password")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&limit, "limit", 20, "Maximum active queries to show")
	f.BoolVar(&includeIdle, "idle", false, "Include idle sessions")
	f.BoolVar(&includeSlow, "slow", true, "Include historical top slow query digests (pg_stat_statements / performance_schema)")
	f.BoolVar(&tuiMode, "tui", false, "Launch interactive full-screen keyboard dashboard (tabs, EXPLAIN drill-down, safe cancel)")
	f.DurationVarP(&watch, "watch", "w", 0, "Refresh interval (e.g. 2s)")
	return cmd
}

func newSchemaCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		passFlag   string
		ipTypeFlag string
		iamFlag    bool
		limit      int
	)

	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Inspect table sizes, row counts, dead-tuple bloat ratios, and unused indexes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			insp, cleanup, res, err := app.openInspector(ctx, cmd, instFlag, dbFlag, userFlag, passFlag, ipTypeFlag, iamFlag)
			if err != nil {
				return err
			}
			defer cleanup()

			snap, err := insp.SchemaStats(ctx, limit)
			if err != nil {
				return err
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(snap)
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%s)\n\n", app.Printer.Bold("Schema & Storage Health:"), res.ConnectionName.String(), snap.Engine)
			if len(snap.Tables) == 0 {
				fmt.Fprintln(app.Deps.Stdout, "  No user tables found.")
			} else {
				rows := make([][]string, 0, len(snap.Tables))
				for _, t := range snap.Tables {
					rows = append(rows, []string{
						t.Schema + "." + t.Table,
						strconv.FormatInt(t.LiveRows, 10),
						fmt.Sprintf("%d (%.1f%%)", t.DeadRows, t.DeadRatioPct),
						t.TotalHuman,
						t.IndexHuman,
					})
				}
				app.Printer.PrintTable([]string{"TABLE", "LIVE ROWS", "DEAD TUPLES", "TOTAL SIZE", "INDEX SIZE"}, rows)
			}

			if len(snap.UnusedIndexes) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "\n%s %s (%d)\n", app.Printer.Badge("WARN"), app.Printer.Bold("Unused Indexes (0 Scans)"), len(snap.UnusedIndexes))
				iRows := make([][]string, 0, len(snap.UnusedIndexes))
				for _, idx := range snap.UnusedIndexes {
					iRows = append(iRows, []string{idx.Schema + "." + idx.Table, idx.Index, idx.SizeHuman})
				}
				app.Printer.PrintTable([]string{"TABLE", "INDEX", "SIZE"}, iRows)
			}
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
	f.IntVar(&limit, "limit", 20, "Maximum tables and unused indexes to list")
	return cmd
}
