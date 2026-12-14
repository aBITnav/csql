package cli

import (
	"fmt"
	"os"

	"github.com/aBITnav/csql/internal/config"
	"github.com/spf13/cobra"
)

func newInitCmd(app *App) *cobra.Command {
	var (
		outputPath string
		force      bool
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Scaffold a starter .csql.yaml multi-environment profile configuration",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !force {
				if _, err := os.Stat(outputPath); err == nil {
					return fmt.Errorf("%s already exists (pass --force to overwrite)", outputPath)
				}
			}
			proj := app.ResolveProject(cmd.Context())
			content := config.ExampleYAML(proj)
			if err := os.WriteFile(outputPath, []byte(content), 0o644); err != nil {
				return fmt.Errorf("writing %s: %w", outputPath, err)
			}
			fmt.Fprintf(app.Deps.Stdout, "%s Created %s\n", app.Printer.Badge("OK"), outputPath)
			return nil
		},
	}

	cmd.Flags().StringVarP(&outputPath, "output", "o", config.DefaultConfigFileName, "Output config path")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite existing config file")
	return cmd
}
