package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/tui"
	"github.com/genai-io/san/internal/setting"
	tuigo "github.com/genai-io/tui-go"
)

var deskCmdOpts struct {
	model     string
	persona   string
	cont      bool
	resume    bool
	noSession bool
}

func init() {
	deskCmd.Flags().StringVar(&deskCmdOpts.model, "model", "", "Model override for Desk AI")
	deskCmd.Flags().StringVar(&deskCmdOpts.persona, "persona", "", "Activate a persona for Desk")
	deskCmd.Flags().BoolVarP(&deskCmdOpts.cont, "continue", "c", false, "Resume the most recent Desk session")
	deskCmd.Flags().BoolVarP(&deskCmdOpts.resume, "resume", "r", false, "Select and resume a previous Desk session")
	deskCmd.Flags().BoolVar(&deskCmdOpts.noSession, "no-session", false, "Run an ephemeral Desk session in memory without writing to disk")
}

var deskCmd = &cobra.Command{
	Use:   "desk [session-id]",
	Short: "Open San Desk to manage and orchestrate active sessions",
	Args:  cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		var resumeID string
		if deskCmdOpts.resume && len(args) > 0 {
			resumeID = args[0]
		} else if len(args) > 0 {
			fmt.Fprintf(os.Stderr, "Error: unexpected argument %q (use -r %s to resume a Desk session)\n", args[0], args[0])
			os.Exit(1)
		}
		opts := setting.RunOptions{
			Model:     deskCmdOpts.model,
			PluginDir: cliOpts.pluginDir,
			Persona:   deskCmdOpts.persona,
			Continue:  deskCmdOpts.cont,
			Resume:    deskCmdOpts.resume,
			ResumeID:  resumeID,
			NoSession: deskCmdOpts.noSession,
			DeskMode:  setting.DeskModeHost,
			Version:   version,
		}
		warnShellFallback()
		if err := tui.Run(tui.Options{Run: opts, Mode: tuigo.ModeFullscreen}); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	},
}
