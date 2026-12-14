package cli

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newOpsCmd(app *App) *cobra.Command {
	var (
		instFlag string
		limit    int64
	)

	cmd := &cobra.Command{
		Use:     "ops",
		Aliases: []string{"events", "operations"},
		Short:   "List recent Cloud SQL Admin operations (failovers, backups, maintenance, patches)",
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
			ops, err := client.ListOperations(ctx, res.ConnectionName, limit)
			if err != nil {
				return err
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(ops)
			}
			if len(ops) == 0 {
				fmt.Fprintf(app.Deps.Stdout, "No recent operations found for %s.\n", res.ConnectionName.String())
				return nil
			}
			rows := make([][]string, 0, len(ops))
			for _, op := range ops {
				ts := ""
				if !op.InsertTime.IsZero() {
					ts = op.InsertTime.UTC().Format(time.RFC3339)
				}
				dur := "—"
				if !op.StartTime.IsZero() && !op.EndTime.IsZero() {
					dur = op.EndTime.Sub(op.StartTime).Round(time.Second).String()
				}
				rows = append(rows, []string{
					op.Name,
					op.OperationType,
					app.Printer.Badge(op.Status),
					ts,
					dur,
					op.User,
				})
			}
			app.Printer.PrintTable([]string{"OPERATION", "TYPE", "STATUS", "INSERTED (UTC)", "DURATION", "USER"}, rows)
			return nil
		},
	}

	cmd.Flags().StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	cmd.Flags().Int64Var(&limit, "limit", 15, "Maximum operations to display")
	return cmd
}

func newInspectCmd(app *App) *cobra.Command {
	var instFlag string

	cmd := &cobra.Command{
		Use:     "inspect",
		Aliases: []string{"describe"},
		Short:   "Inspect Cloud SQL topology, HA, read replicas, CMEK, storage, maintenance window & DB flags",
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
			info, err := client.GetInstance(ctx, res.ConnectionName)
			if err != nil {
				return err
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(info)
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s\n\n", app.Printer.Bold("Cloud SQL Instance:"), info.ConnectionName)
			rows := [][]string{
				{"State", app.Printer.Badge(info.State)},
				{"Engine / Version", fmt.Sprintf("%s (%s)", info.Engine, info.DatabaseVersion)},
				{"Tier / Edition", fmt.Sprintf("%s %s", info.Tier, info.Edition)},
				{"Availability", info.AvailabilityType},
				{"Public IP", dashEmpty(info.PublicIP)},
				{"Private IP", dashEmpty(info.PrivateIP)},
				{"PSC Enabled", fmt.Sprintf("%v (%s)", info.PSCEnabled, dashEmpty(info.PSCDnsName))},
				{"IAM Auth Flag", fmt.Sprintf("%v", info.IAMAuthEnabled)},
				{"SSL / TLS", fmt.Sprintf("requireSSL=%v sslMode=%s", info.RequireSSL, dashEmpty(info.SSLMode))},
				{"Storage", fmt.Sprintf("%d GB %s (autoResize=%v)", info.DiskSizeGB, info.DiskType, info.DiskAutoResize)},
				{"CMEK KMS Key", dashEmpty(info.CMEKKeyName)},
				{"Backups & PITR", fmt.Sprintf("auto=%v pitr=%v retained=%d logDays=%d", info.BackupsEnabled, info.PITREnabled, info.BackupRetentionCount, info.TransactionLogDays)},
				{"Read Replicas", dashEmpty(strings.Join(info.ReplicaNames, ", "))},
				{"Primary Instance", dashEmpty(info.MasterInstanceName)},
				{"Maintenance Window", dashEmpty(info.MaintenanceWindow)},
			}
			app.Printer.PrintTable([]string{"PROPERTY", "VALUE"}, rows)

			if len(info.DatabaseFlags) > 0 {
				fmt.Fprintf(app.Deps.Stdout, "\n%s\n", app.Printer.Bold("Database Flags:"))
				keys := make([]string, 0, len(info.DatabaseFlags))
				for k := range info.DatabaseFlags {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				flagRows := make([][]string, 0, len(keys))
				for _, k := range keys {
					flagRows = append(flagRows, []string{k, info.DatabaseFlags[k]})
				}
				app.Printer.PrintTable([]string{"FLAG", "VALUE"}, flagRows)
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	return cmd
}

func dashEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
