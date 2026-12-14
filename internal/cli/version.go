package cli

import (
	"fmt"

	"github.com/aBITnav/csql/internal/version"
	"github.com/spf13/cobra"
)

func newVersionCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print csql build version, commit, and platform information",
		RunE: func(_ *cobra.Command, _ []string) error {
			info := version.Get()
			if app.JSONOutput {
				return app.Printer.PrintJSON(info)
			}
			fmt.Fprintln(app.Deps.Stdout, info.String())
			return nil
		},
	}
}
