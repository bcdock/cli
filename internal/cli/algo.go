package cli

import (
	"fmt"

	"github.com/bcdock/cli/internal/algo"
	"github.com/spf13/cobra"
)

var algoCmd = &cobra.Command{
	Use:     "al-go",
	GroupID: "utility",
	Short:   "Run AL-Go for GitHub builds on BCDock",
	Long: `Support for running AL-Go for GitHub builds on BCDock environments.
The setup guide is https://docs.bcdock.io/guides/al-go/.

Exit codes:
  0   ok
  1   general error`,
	Example: `  bcdock al-go export --out ./bcdock-al-go`,
}

var algoExportCmd = &cobra.Command{
	Use:   "export",
	Short: "Write the AL-Go build scripts to a folder",
	Long: `Write the PowerShell scripts that run an AL-Go for GitHub build on a BCDock
environment to a folder. They ship inside the CLI, so they always match its
version. The BCDock file in your repo's .AL-Go folder calls this during a
build; run it yourself to read the scripts.

Files of the same name in the folder are replaced. This command never checks
auth or calls the API.

Exit codes:
  0   ok
  1   general error (the folder cannot be written)`,
	Example: `  bcdock al-go export --out ./bcdock-al-go`,
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, _ := cmd.Flags().GetString("out")
		names, err := algo.Export(dir)
		if err != nil {
			return err
		}
		if !flagQuiet {
			fmt.Fprintln(cmd.ErrOrStderr(), bcdockWordmark+"  AL-Go for GitHub")
			fmt.Fprintf(cmd.ErrOrStderr(), "Wrote %d files to %s\n", len(names), dir)
		}
		return nil
	},
}

func init() {
	algoExportCmd.Flags().String("out", "", "Folder to write the scripts to")
	_ = algoExportCmd.MarkFlagRequired("out")
	// No auth and no API call, as for version.
	algoExportCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error { return nil }
	algoCmd.AddCommand(algoExportCmd)
	RootCmd.AddCommand(algoCmd)
}
