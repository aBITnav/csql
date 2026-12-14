package cli

import (
	"fmt"
	"time"

	"github.com/aBITnav/csql/internal/instance"
	"github.com/spf13/cobra"
)

func newTokenCmd(app *App) *cobra.Command {
	var (
		raw        bool
		engineFlag string
	)

	cmd := &cobra.Command{
		Use:   "token",
		Short: "Mint a short-lived Cloud SQL IAM OAuth2 token (parity with aws rds generate-db-auth-token)",
		Long: `Mints a fresh short-lived OAuth2 access token scoped to sqlservice.login and prints
the derived Cloud SQL IAM database username for PostgreSQL and MySQL.

Examples:
  export PGPASSWORD=$(csql token --raw)
  csql token --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := app.Deps.AdminFactory(ctx)
			if err != nil {
				return err
			}
			tok, err := client.AccessToken(ctx)
			if err != nil {
				return err
			}

			if raw {
				fmt.Fprint(app.Deps.Stdout, tok.AccessToken)
				return nil
			}

			pgUser := instance.FormatIAMUsername(tok.Principal, instance.EnginePostgres)
			mysqlUser := instance.FormatIAMUsername(tok.Principal, instance.EngineMySQL)

			payload := map[string]any{
				"accessToken":  tok.AccessToken,
				"tokenType":    tok.TokenType,
				"expiry":       tok.Expiry.UTC().Format(time.RFC3339),
				"expiresInSec": int64(time.Until(tok.Expiry).Seconds()),
				"principal":    tok.Principal,
				"postgresUser": pgUser,
				"mysqlUser":    mysqlUser,
			}
			if app.JSONOutput {
				return app.Printer.PrintJSON(payload)
			}

			fmt.Fprintf(app.Deps.Stdout, "%s Minted Cloud SQL IAM Login Token\n", app.Printer.Badge("OK"))
			if tok.Principal != "" {
				fmt.Fprintf(app.Deps.Stdout, "  Principal:     %s\n", tok.Principal)
				if engineFlag == "" || engineFlag == "postgres" {
					fmt.Fprintf(app.Deps.Stdout, "  Postgres User: %s\n", pgUser)
				}
				if engineFlag == "" || engineFlag == "mysql" {
					fmt.Fprintf(app.Deps.Stdout, "  MySQL User:    %s\n", mysqlUser)
				}
			}
			if !tok.Expiry.IsZero() {
				fmt.Fprintf(app.Deps.Stdout, "  Expires:       %s (in %s)\n", tok.Expiry.UTC().Format(time.RFC3339), time.Until(tok.Expiry).Round(time.Second))
			}
			fmt.Fprintf(app.Deps.Stdout, "  Token:         %s\n", tok.AccessToken)
			fmt.Fprintf(app.Deps.Stdout, "\nTip: pipe cleanly with `export PGPASSWORD=$(csql token --raw)`\n")
			return nil
		},
	}

	cmd.Flags().BoolVar(&raw, "raw", false, "Print only the raw OAuth2 token without newline (for shell piping)")
	cmd.Flags().StringVar(&engineFlag, "engine", "", "Filter displayed IAM username format (postgres or mysql)")
	return cmd
}
