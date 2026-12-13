package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/cli"
)

func init() {
	rootCmd.AddCommand(exportCmd)
}

var exportCmd = &cobra.Command{
	Use:   "export [session-id] [output.html]",
	Short: "Export a session to a standalone HTML file",
	Args:  cobra.MaximumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getwd: %w", err)
		}
		var sessionID, outPath string
		if len(args) >= 1 {
			sessionID = args[0]
		}
		if len(args) == 2 {
			outPath = args[1]
		}
		written, err := cli.ExportSession(cmd.Context(), cwd, sessionID, outPath)
		if err != nil {
			return err
		}
		fmt.Println(written)
		return nil
	},
}
