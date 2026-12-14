package cli

import (
	"fmt"
	"strconv"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/runner"
	"github.com/spf13/cobra"
)

func newBackupCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Inspect Cloud SQL backup & PITR health, list recent backups, or trigger on-demand snapshots",
	}

	cmd.AddCommand(
		newBackupStatusCmd(app),
		newBackupListCmd(app),
		newBackupCreateCmd(app),
	)
	return cmd
}

func newBackupStatusCmd(app *App) *cobra.Command {
	var (
		instFlag     string
		maxBackupAge time.Duration
		requirePITR  bool
	)

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Verify automated backups, PITR, and RPO freshness (exit code 2 if policy fails)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(ctx, client, instFlag, "", "", "", false, false, 0, false, true)
			if err != nil {
				return err
			}

			policy := backup.Policy{
				RequireAutomatedBackups: true,
				RequirePITR:             requirePITR,
				MaxBackupAge:            maxBackupAge,
			}
			guard := backup.NewGuard(client)
			rep, err := guard.Evaluate(ctx, res.ConnectionName, policy)
			if err != nil {
				return err
			}

			if app.JSONOutput {
				if err := app.Printer.PrintJSON(rep); err != nil {
					return err
				}
				if !rep.Passed {
					return &ExitError{Code: runner.ExitCodeBackupGuardFailed}
				}
				return nil
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s\n\n", app.Printer.Bold("Data Protection Status:"), rep.Instance)
			for _, c := range rep.Checks {
				fmt.Fprintf(app.Deps.Stdout, "  %s %s — %s\n", app.Printer.Badge(string(c.Status)), app.Printer.Bold(c.Name), c.Detail)
				if c.Remediation != "" {
					fmt.Fprintf(app.Deps.Stdout, "         %s %s\n", app.Printer.Dim("Fix:"), c.Remediation)
				}
			}
			if !rep.Passed {
				return &ExitError{Code: runner.ExitCodeBackupGuardFailed}
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	cmd.Flags().DurationVar(&maxBackupAge, "max-backup-age", 24*time.Hour, "Maximum allowed age of latest successful backup")
	cmd.Flags().BoolVar(&requirePITR, "require-pitr", true, "Require Point-in-Time Recovery (PITR)")
	return cmd
}

func newBackupListCmd(app *App) *cobra.Command {
	var (
		instFlag string
		limit    int64
	)

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List recent Cloud SQL backup runs for an instance",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(ctx, client, instFlag, "", "", "", false, false, 0, false, true)
			if err != nil {
				return err
			}
			backups, err := client.ListBackups(ctx, res.ConnectionName, limit)
			if err != nil {
				return err
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(backups)
			}
			rows := make([][]string, 0, len(backups))
			for _, b := range backups {
				ts := ""
				if !b.StartTime.IsZero() {
					ts = b.StartTime.UTC().Format(time.RFC3339)
				}
				rows = append(rows, []string{
					strconv.FormatInt(b.ID, 10),
					app.Printer.Badge(b.Status),
					b.Type,
					ts,
					b.Description,
				})
			}
			app.Printer.PrintTable([]string{"ID", "STATUS", "TYPE", "START TIME (UTC)", "DESCRIPTION"}, rows)
			return nil
		},
	}

	cmd.Flags().StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	cmd.Flags().Int64Var(&limit, "limit", 10, "Maximum number of backup runs to list")
	return cmd
}

func newBackupCreateCmd(app *App) *cobra.Command {
	var (
		instFlag    string
		description string
		wait        bool
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Trigger an on-demand Cloud SQL backup snapshot",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			res, err := app.ResolveTarget(ctx, client, instFlag, "", "", "", false, false, 0, false, true)
			if err != nil {
				return err
			}
			op, err := client.TriggerBackup(ctx, res.ConnectionName, description)
			if err != nil {
				return err
			}
			if wait {
				op, err = client.WaitOperation(ctx, res.ConnectionName.Project, op.Name, 3*time.Second)
				if err != nil {
					return err
				}
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(op)
			}
			fmt.Fprintf(app.Deps.Stdout, "%s Backup operation %s status: %s\n", app.Printer.Badge(op.Status), op.Name, op.Status)
			return nil
		},
	}

	cmd.Flags().StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	cmd.Flags().StringVar(&description, "description", "", "Backup description")
	cmd.Flags().BoolVar(&wait, "wait", true, "Wait for backup operation to reach DONE")
	return cmd
}
