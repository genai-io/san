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
	model   string
	persona string
}

func init() {
	deskCmd.Flags().StringVar(&deskCmdOpts.model, "model", "", "Model override for Desk AI")
	deskCmd.Flags().StringVar(&deskCmdOpts.persona, "persona", "", "Activate a persona for Desk")
}

var deskCmd = &cobra.Command{
	Use:   "desk",
	Short: "Open San Desk to manage and orchestrate active sessions",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		opts := setting.RunOptions{
			Model:     deskCmdOpts.model,
			PluginDir: cliOpts.pluginDir,
			Persona:   deskCmdOpts.persona,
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
