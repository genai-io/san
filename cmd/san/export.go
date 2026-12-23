package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/cli"
	"github.com/genai-io/san/internal/session"
)

var (
	exportOutput   string
	exportFormat   string
	exportSeq      uint64
	exportFullTree bool
)

func init() {
	exportCmd.Flags().StringVarP(&exportOutput, "output", "o", "", "Output file path (default: san-session-<id>.<ext>)")
	exportCmd.Flags().StringVar(&exportFormat, "format", "html", "Export format: html or jsonl")
	exportCmd.Flags().Uint64Var(&exportSeq, "seq", 0, "Export branch up to event sequence number (default: active head)")
	exportCmd.Flags().BoolVar(&exportFullTree, "full-tree", false, "Include all session branches (HTML and JSONL)")
	rootCmd.AddCommand(exportCmd)
}

var exportCmd = &cobra.Command{
	Use:   "export [session-id[@seq]]",
	Short: "Export a session to HTML or JSONL",
	Long: `Export a recorded session from the current project as a self-contained HTML
transcript (with history changes and optional interactive branch tree) or
portable JSONL event stream (active branch by default, or all branches with
--full-tree).

When session-id is omitted, exports the most recent non-empty session.

Examples:
  san export
  san export --full-tree -o tree.html
  san export <session-id>@12 -o branch.html
  san export --format jsonl -o branch.jsonl
  san export --format jsonl --full-tree <session-id>`,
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
		written, err := cli.Export(cmd.Context(), cwd, sessionID, cli.ExportOptions{
			Format:   session.ExportFormat(exportFormat),
			Seq:      exportSeq,
			FullTree: exportFullTree,
			OutPath:  exportOutput,
		})
		if err != nil {
			return err
		}
		fmt.Println(written)
		return nil
	},
}
