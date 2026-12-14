package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/branch"
	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/iam"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newIAMCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:   "iam",
		Short: "Provision least-privilege Cloud SQL IAM users & database GRANTs (agent-readonly, dev-readonly, app-readwrite, migrator)",
	}

	var (
		instFlag      string
		dbFlag        string
		adminUser     string
		adminPass     string
		ipTypeFlag    string
		memberFlag    string
		presetFlag    string
		schemasFlag   []string
		excludeTables []string
		applyFlag     bool
		createUser    bool
	)

	grantCmd := &cobra.Command{
		Use:     "grant",
		Aliases: []string{"check", "plan"},
		Short:   "Generate (or --apply) least-privilege GCP IAM bindings, Cloud SQL IAM user & SQL GRANT/REVOKE statements",
		Example: `  # Dry-run least-privilege read-only agent role (excluding PII tables):
  csql iam grant -i my-proj:us-central1:prod-pg \
    --member serviceAccount:agent@my-proj.iam.gserviceaccount.com \
    --preset agent-readonly --exclude-tables users_pii,oauth_tokens`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			preset, err := iam.ParsePreset(presetFlag)
			if err != nil {
				return err
			}
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(ctx, client, instFlag, dbFlag, "", ipTypeFlag, true, false, 0, true, true)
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

			plan, err := iam.BuildGrantPlan(iam.GrantSpec{
				ConnectionName: res.ConnectionName,
				Engine:         info.Engine,
				Database:       dbName,
				Member:         memberFlag,
				Preset:         preset,
				Schemas:        schemasFlag,
				ExcludeTables:  excludeTables,
			})
			if err != nil {
				return err
			}

			applied := false
			if applyFlag {
				if err := app.EnforceProtectedGuard(res); err != nil {
					return err
				}
				if createUser {
					op, cErr := client.CreateIAMUser(ctx, res.ConnectionName, plan.DBUser, plan.IsServiceAccount)
					if cErr == nil && op.Name != "" {
						_, _ = client.WaitOperation(ctx, res.ConnectionName.Project, op.Name, 2*time.Second)
					}
				}
				srv, tErr := tunnel.Start(ctx, tunnel.Options{
					ConnectionName: res.ConnectionName,
					Port:           0,
					IPType:         res.IPType,
					IAMAuth:        adminPass == "",
					LazyRefresh:    true,
					Logger:         app.Logger,
					DialOverride:   app.Deps.DialOverride,
				})
				if tErr != nil {
					return tErr
				}
				defer srv.Close()

				rawDB, dErr := dbinspect.OpenRaw(ctx, dbinspect.OpenParams{
					Engine:   info.Engine,
					Host:     srv.Host(),
					Port:     srv.Port(),
					User:     adminUser,
					Password: adminPass,
					Database: dbName,
					IAMAuth:  adminPass == "",
				})
				if dErr != nil {
					return dErr
				}
				defer rawDB.Close()

				for _, stmt := range plan.SQLStatements {
					if _, eErr := rawDB.ExecContext(ctx, stmt); eErr != nil {
						return fmt.Errorf("executing grant %q: %w", stmt, eErr)
					}
				}
				applied = true
			}

			out := map[string]any{
				"plan":    plan,
				"applied": applied,
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("iam grant", out)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(out)
			}

			mode := "DRY-RUN (pass --apply to execute SQL grants)"
			if applied {
				mode = "APPLIED"
			}
			fmt.Fprintf(app.Deps.Stdout, "\n%s %s -> DB User `%s` (preset=%s) [%s]\n\n",
				app.Printer.Bold("Cloud SQL IAM Grant Plan:"), plan.Member, plan.DBUser, plan.Preset, mode)
			fmt.Fprintf(app.Deps.Stdout, "%s\n", app.Printer.Bold("1. Required GCP IAM Bindings:"))
			for _, g := range plan.GCloudCommands {
				fmt.Fprintf(app.Deps.Stdout, "   %s\n", g)
			}
			fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("2. Least-Privilege Database SQL Grants:"))
			for _, s := range plan.SQLStatements {
				fmt.Fprintf(app.Deps.Stdout, "   %s\n", s)
			}
			for _, n := range plan.Notes {
				fmt.Fprintf(app.Deps.Stdout, "\nNote: %s\n", n)
			}
			return nil
		},
	}

	f := grantCmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Target database name")
	f.StringVar(&memberFlag, "member", "", "GCP principal (serviceAccount:...|user:...)")
	f.StringVar(&presetFlag, "preset", "agent-readonly", "Role preset: agent-readonly, dev-readonly, app-readwrite, migrator")
	f.StringSliceVar(&schemasFlag, "schemas", []string{"public"}, "Schemas to grant access to (PostgreSQL)")
	f.StringSliceVar(&excludeTables, "exclude-tables", nil, "Sensitive tables to REVOKE/exclude from grants")
	f.BoolVar(&applyFlag, "apply", false, "Execute SQL GRANT/REVOKE statements directly over the tunnel")
	f.BoolVar(&createUser, "create-user", true, "Create the Cloud SQL IAM login user via Admin API when --apply is set")
	f.StringVar(&adminUser, "admin-user", "postgres", "Admin DB username used when --apply is set")
	f.StringVar(&adminPass, "admin-password", "", "Optional admin DB password when --apply is set")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode")

	root.AddCommand(grantCmd)
	return root
}

func newBranchCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:   "branch",
		Short: "Ephemeral Cloud SQL Fast Clone branching with TTL expiry labels and automated cost reaper",
	}

	// 1. csql branch create <name> --from <instance> --ttl 4h
	var (
		fromFlag    string
		ttlFlag     time.Duration
		tierFlag    string
		pitrFlag    string
		sanitizeSQL string
		waitFlag    bool
	)
	createCmd := &cobra.Command{
		Use:   "create <branch-name>",
		Short: "Create an ephemeral Cloud SQL Fast Clone (or PITR clone) tagged with TTL expiry labels",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			srcCN, err := instance.ParseConnectionName(fromFlag)
			if err != nil {
				return fmt.Errorf("--from must be a valid project:region:instance: %w", err)
			}
			var pitrTime *time.Time
			if strings.TrimSpace(pitrFlag) != "" {
				t, pErr := time.Parse(time.RFC3339, strings.TrimSpace(pitrFlag))
				if pErr != nil {
					return fmt.Errorf("invalid --pitr timestamp (expected RFC3339, e.g. 2026-12-13T18:00:00Z): %w", pErr)
				}
				pitrTime = &t
			}

			mgr := branch.NewManager(client)
			bi, err := mgr.Create(ctx, branch.CreateOptions{
				BranchName:  args[0],
				Source:      srcCN,
				TTL:         ttlFlag,
				Tier:        tierFlag,
				PointInTime: pitrTime,
				Wait:        waitFlag,
			})
			if err != nil {
				return err
			}

			// Optional post-clone PII sanitization SQL verification notice
			if sanitizeSQL != "" {
				if _, sErr := os.Stat(sanitizeSQL); sErr != nil {
					return fmt.Errorf("branch created (%s), but --sanitize-sql file not found: %w", bi.ConnectionName, sErr)
				}
			}

			if app.AgentMode {
				return app.EmitAgentSuccess("branch create", bi)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(bi)
			}
			fmt.Fprintf(app.Deps.Stdout, "%s Created ephemeral branch %q -> %s (expires %s)\n",
				app.Printer.Badge("OK"), bi.BranchName, app.Printer.Bold(bi.ConnectionName), bi.ExpiresAt.Format(time.RFC3339))
			if sanitizeSQL != "" {
				fmt.Fprintf(app.Deps.Stdout, "     Run sanitization: csql query -i %s -f %s\n", bi.ConnectionName, sanitizeSQL)
			}
			fmt.Fprintf(app.Deps.Stdout, "     Destroy anytime:  csql branch destroy %s -P %s\n", bi.BranchName, srcCN.Project)
			return nil
		},
	}
	cf := createCmd.Flags()
	cf.StringVar(&fromFlag, "from", "", "Source Cloud SQL connection name (project:region:instance)")
	cf.DurationVar(&ttlFlag, "ttl", 4*time.Hour, "Time-to-live before `csql branch reap` deletes the clone")
	cf.StringVar(&tierFlag, "tier", "", "Optional right-sized compute tier (e.g. db-custom-2-8192)")
	cf.StringVar(&pitrFlag, "pitr", "", "Optional RFC3339 Point-in-Time Recovery timestamp for the clone")
	cf.StringVar(&sanitizeSQL, "sanitize-sql", "", "Optional SQL script path to mask PII on the cloned branch")
	cf.BoolVar(&waitFlag, "wait", true, "Wait for clone and labeling operations to finish")
	_ = createCmd.MarkFlagRequired("from")

	// 2. csql branch list
	listCmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List active ephemeral Cloud SQL branches and their remaining TTL",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			proj := app.ResolveProject(ctx)
			mgr := branch.NewManager(client)
			list, err := mgr.List(ctx, proj)
			if err != nil {
				return err
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("branch list", list)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(list)
			}
			if len(list) == 0 {
				fmt.Fprintf(app.Deps.Stdout, "No ephemeral csql branches found in project %q.\n", proj)
				return nil
			}
			rows := make([][]string, 0, len(list))
			for _, b := range list {
				rem := b.Remaining
				if b.Expired {
					rem = app.Printer.Badge("FAIL") + " EXPIRED"
				}
				rows = append(rows, []string{b.BranchName, b.ConnectionName, b.SourceInstance, b.Tier, rem})
			}
			app.Printer.PrintTable([]string{"BRANCH", "CONNECTION NAME", "SOURCE", "TIER", "TTL REMAINING"}, rows)
			return nil
		},
	}

	// 3. csql branch destroy <name>
	destroyCmd := &cobra.Command{
		Use:     "destroy <branch-name>",
		Aliases: []string{"rm", "delete"},
		Short:   "Delete an ephemeral branch (safety-checked: refuses non-ephemeral instances)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			proj := app.ResolveProject(ctx)
			mgr := branch.NewManager(client)
			deleted, err := mgr.Destroy(ctx, proj, args[0])
			if err != nil {
				return err
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("branch destroy", deleted)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(deleted)
			}
			fmt.Fprintf(app.Deps.Stdout, "%s Destroyed ephemeral branch %q (%s)\n", app.Printer.Badge("OK"), deleted.BranchName, deleted.ConnectionName)
			return nil
		},
	}

	// 4. csql branch reap [--dry-run]
	var dryRun bool
	reapCmd := &cobra.Command{
		Use:   "reap",
		Short: "Automatically delete all expired ephemeral branches (ideal for hourly GitHub Actions cron)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			proj := app.ResolveProject(ctx)
			mgr := branch.NewManager(client)
			res, err := mgr.Reap(ctx, proj, dryRun)
			if err != nil {
				return err
			}
			if app.AgentMode {
				return app.EmitAgentSuccess("branch reap", res)
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(res)
			}
			fmt.Fprintf(app.Deps.Stdout, "%s Checked %d ephemeral branch(es); reaped %d (dryRun=%v)\n",
				app.Printer.Badge("OK"), res.Checked, len(res.Reaped), res.DryRun)
			return nil
		},
	}
	reapCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Report expired branches without deleting them")

	root.AddCommand(createCmd, listCmd, destroyCmd, reapCmd)
	return root
}
