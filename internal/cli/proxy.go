package cli

import (
	"context"
	"fmt"
	"net"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"cloud.google.com/go/cloudsqlconn"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/tunnel"
	"github.com/spf13/cobra"
)

func newProxyCmd(app *App) *cobra.Command {
	var (
		instFlag     string
		replicas     []string
		bindAddr     string
		portFlag     int
		replicaPort  int
		ipTypeFlag   string
		iamFlag      bool
		lazyFlag     bool
		healthAddr   string
		drainTimeout time.Duration
		poolSize     int
		poolWait     time.Duration
		rwSplit      bool
	)

	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "Run a managed local/sidecar mTLS+IAM tunnel with /healthz, /readyz, /metrics & read-replica routing",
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
				ConnectionName:  res.ConnectionName,
				BindAddr:        bindAddr,
				Port:            res.Port,
				IPType:          res.IPType,
				IAMAuth:         res.IAMAuth,
				LazyRefresh:     res.LazyRefresh,
				DrainTimeout:    drainTimeout,
				MaxPoolSize:     poolSize,
				PoolWaitTimeout: poolWait,
				HealthAddr:      healthAddr,
				Logger:          app.Logger,
				DialOverride:    app.Deps.DialOverride,
			})
			if err != nil {
				return err
			}

			// Optional read-replica round-robin listener (closes AWS Advanced Wrapper / RDS Proxy read-routing gap).
			var replicaSrv *tunnel.Server
			var replicaDialer *cloudsqlconn.Dialer
			if len(replicas) > 0 {
				var dialers []tunnel.DialFunc
				if app.Deps.DialOverride != nil {
					for range replicas {
						dialers = append(dialers, app.Deps.DialOverride)
					}
				} else {
					var dOpts []cloudsqlconn.Option
					if res.IAMAuth {
						dOpts = append(dOpts, cloudsqlconn.WithIAMAuthN())
					}
					if res.LazyRefresh {
						dOpts = append(dOpts, cloudsqlconn.WithLazyRefresh())
					}
					d, dErr := cloudsqlconn.NewDialer(ctx, dOpts...)
					if dErr != nil {
						_ = srv.Close()
						return fmt.Errorf("initializing read-replica dialer: %w", dErr)
					}
					replicaDialer = d
					var callOpts []cloudsqlconn.DialOption
					switch res.IPType {
					case instance.IPTypePublic:
						callOpts = append(callOpts, cloudsqlconn.WithPublicIP())
					case instance.IPTypePrivate:
						callOpts = append(callOpts, cloudsqlconn.WithPrivateIP())
					case instance.IPTypePSC:
						callOpts = append(callOpts, cloudsqlconn.WithPSC())
					}
					for _, rawRep := range replicas {
						rcn, pErr := instance.ParseConnectionName(rawRep)
						if pErr != nil {
							_ = srv.Close()
							_ = d.Close()
							return fmt.Errorf("invalid --replica %q: %w", rawRep, pErr)
						}
						target := rcn.String()
						dialers = append(dialers, func(dialCtx context.Context) (net.Conn, error) {
							return d.Dial(dialCtx, target, callOpts...)
						})
					}
				}

				rrDial, rrErr := tunnel.NewRoundRobinDialer(dialers...)
				if rrErr != nil {
					_ = srv.Close()
					if replicaDialer != nil {
						_ = replicaDialer.Close()
					}
					return rrErr
				}
				replicaSrv, err = tunnel.Start(ctx, tunnel.Options{
					ConnectionName:  res.ConnectionName,
					BindAddr:        bindAddr,
					Port:            replicaPort,
					DrainTimeout:    drainTimeout,
					MaxPoolSize:     poolSize,
					PoolWaitTimeout: poolWait,
					Logger:          app.Logger,
					DialOverride:    rrDial,
				})
				if err != nil {
					_ = srv.Close()
					if replicaDialer != nil {
						_ = replicaDialer.Close()
					}
					return err
				}
			}

			dbURL := instance.BuildDatabaseURL(instance.EnginePostgres, srv.Host(), srv.Port(), res.User, "", res.Database)
			if app.JSONOutput {
				payload := map[string]any{
					"status":         "listening",
					"instance":       res.ConnectionName.String(),
					"listenAddr":     srv.Addr(),
					"healthAddr":     healthAddr,
					"iamAuth":        res.IAMAuth,
					"ipType":         res.IPType,
					"poolSize":       poolSize,
					"rwSplit":        rwSplit,
					"exampleConnURI": dbURL,
				}
				if replicaSrv != nil {
					payload["replicaListenAddr"] = replicaSrv.Addr()
					payload["replicas"] = replicas
				}
				_ = app.Printer.PrintJSON(payload)
			} else {
				fmt.Fprintf(app.Deps.Stdout, "%s Primary proxy listening on %s -> %s (iam=%v, ip=%s)\n",
					app.Printer.Badge("OK"), app.Printer.Bold(srv.Addr()), res.ConnectionName.String(), res.IAMAuth, res.IPType)
				if replicaSrv != nil {
					mode := "round-robin + failover"
					if rwSplit {
						mode = "SQL-aware RW split + round-robin failover"
					}
					fmt.Fprintf(app.Deps.Stdout, "     Read-Replica pool on  %s -> [%s] (%s)\n",
						app.Printer.Bold(replicaSrv.Addr()), strings.Join(replicas, ", "), mode)
				}
				if poolSize > 0 {
					fmt.Fprintf(app.Deps.Stdout, "     Connection pool cap:  max %d upstream slots (wait timeout %s)\n", poolSize, poolWait)
				}
				if healthAddr != "" {
					fmt.Fprintf(app.Deps.Stdout, "     Health & Prometheus:  http://%s/healthz  /readyz  /stats  /metrics\n", healthAddr)
				}
				fmt.Fprintf(app.Deps.Stdout, "     Press Ctrl+C to drain and shut down gracefully.\n")
			}

			<-ctx.Done()
			fmt.Fprintf(app.Deps.Stderr, "\nDraining active connections (timeout %s)...\n", drainTimeout)
			if replicaSrv != nil {
				_ = replicaSrv.Close()
			}
			if replicaDialer != nil {
				_ = replicaDialer.Close()
			}
			return srv.Close()
		},
	}

	f := cmd.Flags()
	f.StringVarP(&instFlag, "instance", "i", "", "Primary Cloud SQL connection name (project:region:instance)")
	f.StringSliceVar(&replicas, "replica", nil, "Optional read-replica connection name(s) for round-robin failover read routing")
	f.StringVar(&bindAddr, "bind", "127.0.0.1", "Local listen IP address")
	f.IntVar(&portFlag, "port", 0, "Primary local listen TCP port (0 = auto-select free port)")
	f.IntVar(&replicaPort, "replica-port", 0, "Read-replica pool local TCP port (0 = auto-select free port)")
	f.StringVar(&ipTypeFlag, "ip-type", "", "IP routing mode: auto, public, private, psc")
	f.BoolVar(&iamFlag, "iam", false, "Enable Cloud SQL IAM Database Authentication")
	f.BoolVar(&lazyFlag, "lazy-refresh", false, "Use lazy certificate refresh (ideal for Cloud Run / serverless)")
	f.StringVar(&healthAddr, "health-addr", "", "Optional HTTP probe bind address (e.g. :9090 for /healthz, /readyz, /stats, /metrics)")
	f.DurationVar(&drainTimeout, "drain-timeout", 5*time.Second, "Graceful connection drain timeout on SIGINT/SIGTERM")
	f.IntVar(&poolSize, "pool-size", 0, "Optional bounded upstream connection pool cap (0 = unlimited)")
	f.DurationVar(&poolWait, "pool-wait", 5*time.Second, "Max time to wait for a connection pool slot when --pool-size is set")
	f.BoolVar(&rwSplit, "rw-split", false, "Enable SQL-aware read/write classification telemetry for replica pools")

	return cmd
}
