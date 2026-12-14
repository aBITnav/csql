package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func newLsCmd(app *App) *cobra.Command {
	var filterEngine string

	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List Cloud SQL instances with engine, state, IPs, IAM & backup/PITR status",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			project := app.ResolveProject(ctx)
			instances, err := client.ListInstances(ctx, project)
			if err != nil {
				return err
			}

			if filterEngine != "" {
				fe := strings.ToLower(strings.TrimSpace(filterEngine))
				filtered := instances[:0]
				for _, inst := range instances {
					if string(inst.Engine) == fe {
						filtered = append(filtered, inst)
					}
				}
				instances = filtered
			}

			if app.JSONOutput {
				return app.Printer.PrintJSON(instances)
			}

			if len(instances) == 0 {
				fmt.Fprintf(app.Deps.Stdout, "No Cloud SQL instances found in project %q.\n", project)
				return nil
			}

			rows := make([][]string, 0, len(instances))
			for _, inst := range instances {
				ips := []string{}
				if inst.PublicIP != "" {
					ips = append(ips, "pub:"+inst.PublicIP)
				}
				if inst.PrivateIP != "" {
					ips = append(ips, "priv:"+inst.PrivateIP)
				}
				if inst.PSCEnabled {
					ips = append(ips, "psc")
				}
				iamStr := "off"
				if inst.IAMAuthEnabled {
					iamStr = "on"
				}
				bkpStr := "off"
				if inst.BackupsEnabled && inst.PITREnabled {
					bkpStr = "auto+PITR"
				} else if inst.BackupsEnabled {
					bkpStr = "auto"
				}
				rows = append(rows, []string{
					inst.ConnectionName,
					inst.DatabaseVersion,
					app.Printer.Badge(inst.State),
					strings.Join(ips, ", "),
					iamStr,
					bkpStr,
				})
			}

			app.Printer.PrintTable(
				[]string{"CONNECTION NAME", "ENGINE", "STATE", "ENDPOINTS", "IAM", "BACKUPS"},
				rows,
			)
			return nil
		},
	}

	cmd.Flags().StringVar(&filterEngine, "engine", "", "Filter by engine: postgres, mysql, sqlserver")
	return cmd
}
