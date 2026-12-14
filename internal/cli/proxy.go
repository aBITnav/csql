package cli

import (
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newProxyCmd(app *App) *cobra.Command {
	var (
		instFlag     string
		bindAddr     string
		portFlag     int
		ipTypeFlag   string
		iamFlag      bool
		lazyFlag     bool
		healthAddr   string
		drainTimeout time.Duration
	)

	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "Run a managed local or Kubernetes sidecar mTLS+IAM tunnel with /healthz & /readyz probes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			var clientErr error
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				clientErr = err
			}

			res, err := app.ResolveTarget(
				ctx, client, instFlag, "", "", ipTypeFlag,
				iamFlag, cmd.Flags().Changed("iam"), portFlag, lazyFlag, clientErr == nil,
			)
			if err != nil {
				return err
			}

			srv, err := tunnel.Start(ctx, tunnel.Options{
				ConnectionName: res.ConnectionName,
				BindAddr:       bindAddr,
				Port:           res.Port,
				IPType:         res.IPType,
				IAMAuth:        res.IAMAuth,
				LazyRefresh:    res.LazyRefresh,
				DrainTimeout:   drainTimeout,
				HealthAddr:     healthAddr,
				Logger:         app.Logger,
				DialOverride:   app.Deps.DialOverride,
			})
			if err != nil {
				return err
			}

			dbURL := instance.BuildDatabaseURL(instance.EnginePostgres, srv.Host(), srv.Port(), res.User, "", res.Database)
			if app.JSONOutput {
				_ = app.Printer.PrintJSON(map[string]any{
					"status":         "listening",
					"instance":       res.ConnectionName.String(),
					"listenAddr":     srv.Addr(),
					"healthAddr":     healthAddr,
					"iamAuth":        res.IAMAuth,
					"ipType":         res.IPType,
					"exampleConnURI": dbURL,
				})
			} else {
				fmt.Fprintf(app.Deps.Stdout, "%s Cloud SQL proxy listening on %s -> %s (iam=%v, ip=%s)\n",
					app.Printer.Badge("OK"), app.Printer.Bold(srv.Addr()), res.ConnectionName.String(), res.IAMAuth, res.IPType)
				if healthAddr != "" {
					fmt.Fprintf(app.Deps.Stdout, "     Health probes: http://%s/healthz  /readyz  /stats\n", healthAddr)
				}
				fmt.Fprintf(app.Deps.Stdout, "     Press Ctrl+C to drain and shut down gracefully.\n")
			}

			<-ctx.Done()
			fmt.Fprintf(app.Deps.Stderr, "\nDraining active connections (timeout %s)...\n", drainTimeout)
			return srv.Close()
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Cloud SQL connection name (project:region:instance)")
	f.StringVar(&bindAddr, "bind", "127.0.0.1", "Local listen IP address")
	f.IntVar(&portFlag, "port", 0, "Local listen TCP port (0 = auto-select free port)")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", false, "Enable Cloud SQL IAM Database Authentication")
	f.BoolVar(&lazyFlag, "lazy-refresh", false, "Use lazy certificate refresh (ideal for Cloud Run / serverless)")
	f.StringVar(&healthAddr, "health-addr", "", "Optional HTTP probe bind address (e.g. :9090 for /healthz, /readyz, /stats)")
	f.DurationVar(&drainTimeout, "drain-timeout", 5*time.Second, "Graceful connection drain timeout on SIGINT/SIGTERM")

	return cmd
}
