package cli

import (
	"fmt"
	"os/signal"
	"syscall"

	"github.com/aBITnav/csql/internal/emulator"
	"github.com/spf13/cobra"
)

func newEmulatorCmd(app *App) *cobra.Command {
	var (
		bindAddr string
		project  string
	)

	cmd := &cobra.Command{
		Use:   "emulator",
		Short: "Start an offline local Cloud SQL Admin API emulator for zero-GCP local testing & CI",
		Long: `Runs an in-memory HTTP emulator implementing Cloud SQL Admin API v1 endpoints
(instances, backupRuns, operations) so developers and CI pipelines can test csql commands
offline without GCP credentials or real Cloud SQL instances.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			seeds := emulator.DefaultSeeds(project)
			srv, err := emulator.Start(bindAddr, seeds)
			if err != nil {
				return err
			}
			defer srv.Close()

			if app.JSONOutput {
				_ = app.Printer.PrintJSON(map[string]any{
					"status":    "running",
					"endpoint":  srv.URL(),
					"project":   project,
					"instances": seeds,
				})
			} else {
				fmt.Fprintf(app.Deps.Stdout, "%s Offline Cloud SQL Admin API Emulator running at %s\n", app.Printer.Badge("OK"), app.Printer.Bold(srv.URL()))
				fmt.Fprintf(app.Deps.Stdout, "     Seeded project: %s (dev-pg [POSTGRES_16], dev-mysql [MYSQL_8_4])\n\n", project)
				fmt.Fprintf(app.Deps.Stdout, "     Point csql at the emulator in another terminal:\n")
				fmt.Fprintf(app.Deps.Stdout, "       export CSQL_ADMIN_ENDPOINT=%s\n", srv.URL())
				fmt.Fprintf(app.Deps.Stdout, "       csql ls -P %s\n", project)
				fmt.Fprintf(app.Deps.Stdout, "       csql backup status -i %s:us-central1:dev-pg\n", project)
				fmt.Fprintf(app.Deps.Stdout, "       csql ops -i %s:us-central1:dev-pg\n", project)
				fmt.Fprintf(app.Deps.Stdout, "\n     Press Ctrl+C to stop.\n")
			}

			<-ctx.Done()
			return nil
		},
	}

	cmd.Flags().StringVar(&bindAddr, "bind", "127.0.0.1:8099", "Emulator HTTP bind address")
	cmd.Flags().StringVar(&project, "project-id", "local-dev", "Seeded GCP project ID")
	return cmd
}
