package cli

import (
	"fmt"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/launcher"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newGUICmd(app *App) *cobra.Command {
	var (
		instFlag   string
		dbFlag     string
		userFlag   string
		ipTypeFlag string
		iamFlag    bool
		portFlag   int
		noOpen     bool
	)

	cmd := &cobra.Command{
		Use:   "gui <tableplus|dbeaver|datagrip|vscode>",
		Short: "Start an ephemeral tunnel and launch TablePlus, DBeaver, DataGrip, or VS Code",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}

			res, err := app.ResolveTarget(
				ctx, client, instFlag, dbFlag, userFlag, ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), portFlag, false, true,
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
				Logger:         app.Logger,
				DialOverride:   app.Deps.DialOverride,
			})
			if err != nil {
				return err
			}
			defer srv.Close()

			guiInst, err := launcher.BuildGUIInstruction(launcher.GUITool(args[0]), launcher.Target{
				Engine:   info.Engine,
				Host:     srv.Host(),
				Port:     srv.Port(),
				User:     user,
				Database: db,
				IAMAuth:  res.IAMAuth,
			}, runtime.GOOS)
			if err != nil {
				return err
			}

			if !noOpen {
				if binPath, lpErr := exec.LookPath(guiInst.Command); lpErr == nil {
					_ = exec.CommandContext(ctx, binPath, guiInst.Args...).Start()
				}
			}

			if app.JSONOutput {
				return app.Printer.PrintJSON(guiInst)
			}

			fmt.Fprintf(app.Deps.Stdout, "%s Tunnel active on %s -> %s (%s)\n",
				app.Printer.Badge("OK"), app.Printer.Bold(srv.Addr()), res.ConnectionName.String(), info.DatabaseVersion)
			fmt.Fprintf(app.Deps.Stdout, "     GUI Tool:       %s\n", guiInst.Tool)
			fmt.Fprintf(app.Deps.Stdout, "     Connection URI: %s\n", guiInst.ConnectionURI)
			fmt.Fprintf(app.Deps.Stdout, "     Note:           %s\n", guiInst.Notes)
			fmt.Fprintf(app.Deps.Stdout, "     Press Ctrl+C when finished to close the tunnel.\n")

			<-ctx.Done()
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVarP(&dbFlag, "database", "d", "", "Database name")
	f.StringVarP(&userFlag, "user", "u", "", "Database username")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", true, "Use Cloud SQL IAM Database Authentication")
	f.IntVar(&portFlag, "port", 0, "Local loopback port (0 = auto-select free port)")
	f.BoolVar(&noOpen, "no-open", false, "Print connection URI & keep tunnel open without spawning the GUI app")

	return cmd
}
