package cli

import (
	"fmt"

	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/launcher"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newConnectCmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		ipTypeFlag string
		iamFlag    bool
		portFlag   int
		clientFlag string
		lazyFlag   bool
	)

	cmd := &cobra.Command{
		Use:     "connect [-- extra-client-args...]",
		Aliases: []string{"c", "shell"},
		Short:   "Open an ephemeral mTLS+IAM tunnel and launch psql, mysql, pgcli, mycli, or sqlcmd",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}

			res, err := app.ResolveTarget(
				ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), portFlag, lazyFlag, true,
			)
			if err != nil {
				return err
			}
			if err := app.EnforceProtectedGuard(res); err != nil {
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

			db := res.Database
			if db == "" {
				db = info.Engine.DefaultDatabase()
			}

			srv, err := tunnel.Start(ctx, tunnel.Options{
				ConnectionName: res.ConnectionName,
				Port:           res.Port,
				IPType:         res.IPType,
				IAMAuth:        res.IAMAuth,
				LazyRefresh:    res.LazyRefresh,
				Logger:         app.Logger,
				DialOverride:   app.Deps.DialOverride,
			})
			if err != nil {
				return err
			}
			defer srv.Close()

			spec, err := launcher.BuildCLISpec(launcher.Target{
				Engine:   info.Engine,
				Host:     srv.Host(),
				Port:     srv.Port(),
				User:     user,
				Database: db,
				IAMAuth:  res.IAMAuth,
				Client:   clientFlag,
				Extra:    args,
			})
			if err != nil {
				return err
			}

			fmt.Fprintf(app.Deps.Stderr, "%s Tunnel active on %s -> %s (%s, iam=%v)\n",
				app.Printer.Badge("OK"), srv.Addr(), res.ConnectionName.String(), info.DatabaseVersion, res.IAMAuth)

			code, err := launcher.ExecCLI(ctx, spec, app.Deps.Stdin, app.Deps.Stdout, app.Deps.Stderr)
			if err != nil {
				return err
			}
			if code != 0 {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username (auto-derived from GCP identity when --iam is set)")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", false, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&portFlag, "port", 0, "Local loopback port (0 = auto-select free port)")
	f.StringVar(&clientFlag, "client", "", "Database CLI binary (psql, pgcli, mysql, mycli, sqlcmd)")
	f.BoolVar(&lazyFlag, "lazy-refresh", false, "Use lazy cert refresh (recommended for serverless/short-lived jobs)")

	return cmd
}
