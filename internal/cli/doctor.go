package cli

import (
	"fmt"

	"github.com/aBITnav/csql/internal/doctor"
	"github.com/spf13/cobra"
)

// ExitCodeDoctorFailed is returned when `csql doctor` detects one or more FAIL checks.
const ExitCodeDoctorFailed = 3

func newDoctorCmd(app *App) *cobra.Command {
	var (
		instFlag      string
		ipTypeFlag    string
		iamFlag       bool
		skipDialProbe bool
	)

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose Cloud SQL ADC auth, IAM flags, VPC/Private IP routing, TLS, backups & live mTLS handshake",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}

			res, err := app.ResolveTarget(
				ctx, client, instFlag, "", "", ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), 0, true, true,
			)
			if err != nil {
				return err
			}

			runner := doctor.NewRunner(client)
			rep := runner.Run(ctx, doctor.Options{
				ConnectionName: res.ConnectionName,
				IPType:         res.IPType,
				IAMAuth:        res.IAMAuth,
				SkipDialProbe:  skipDialProbe,
				DialOverride:   app.Deps.DialOverride,
			})

			if app.JSONOutput {
				if err := app.Printer.PrintJSON(rep); err != nil {
					return err
				}
				if !rep.Healthy {
					return &ExitError{Code: ExitCodeDoctorFailed}
				}
				return nil
			}

			fmt.Fprintf(app.Deps.Stdout, "\n%s %s\n\n", app.Printer.Bold("Cloud SQL Doctor:"), rep.Instance)
			for _, c := range rep.Checks {
				fmt.Fprintf(app.Deps.Stdout, "  %s %s\n", app.Printer.Badge(string(c.Status)), app.Printer.Bold(c.Title))
				fmt.Fprintf(app.Deps.Stdout, "         %s\n", c.Detail)
				if c.Remediation != "" {
					fmt.Fprintf(app.Deps.Stdout, "         %s %s\n", app.Printer.Dim("Fix:"), c.Remediation)
				}
			}
			fmt.Fprintf(app.Deps.Stdout, "\nSummary: %d passed, %d warnings, %d failed\n",
				rep.PassCount, rep.WarnCount, rep.FailCount)

			if !rep.Healthy {
				return &ExitError{Code: ExitCodeDoctorFailed}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode to verify: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Verify IAM Database Authentication readiness")
	f.BoolVar(&skipDialProbe, "skip-dial-probe", false, "Skip live TCP/mTLS port 3307 dial test")

	return cmd
}
