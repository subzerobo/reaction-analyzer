package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "naturconsult",
	Short: "CLI to download and analyze Internetconsultatie reactions",
	Long:  "Download reactions from overheid.nl and analyze them with OpenAI to extract categories, sentiment, and suggestions.",
}

func Execute() {
	addSubcommands()
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func addSubcommands() {
	rootCmd.AddCommand(
		CreateDownloadCmd(),
	)
}
