package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/cli"
)

var exportOutput string

func init() {
	exportCmd.Flags().StringVarP(&exportOutput, "output", "o", "", "Output HTML file path (default: san-session-<id>.html)")
	rootCmd.AddCommand(exportCmd)
}

var exportCmd = &cobra.Command{
	Use:   "export [session-id]",
	Short: "Export a session to a standalone HTML file",
	Long: `Export a recorded session from the current project as a self-contained HTML file.

When session-id is omitted, exports the most recent non-empty session.

Examples:
  san export
  san export -o transcript.html
  san export <session-id> -o transcript.html`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getwd: %w", err)
		}
		var sessionID string
		if len(args) == 1 {
			sessionID = args[0]
		}
		written, err := cli.ExportSession(cmd.Context(), cwd, sessionID, exportOutput)
		if err != nil {
			return err
		}
		fmt.Println(written)
		return nil
	},
}
