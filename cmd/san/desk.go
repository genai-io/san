package main

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/deskmcp"
	"github.com/genai-io/san/internal/app/tui"
	"github.com/genai-io/san/internal/infra/log"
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

var deskMCPServeOpts struct {
	agent    string
	cwd      string
	autoJoin bool
}

var deskSetupOpts struct {
	scope       string
	remove      bool
	status      bool
	printConfig bool
	noSkill     bool
	autoJoin    bool
	dryRun      bool
	all         bool
}

func init() {
	deskCmd.Flags().StringVar(&deskCmdOpts.model, "model", "", "Model override for Desk AI")
	deskCmd.Flags().StringVar(&deskCmdOpts.persona, "persona", "", "Activate a persona for Desk")
	deskCmd.Flags().BoolVarP(&deskCmdOpts.cont, "continue", "c", false, "Resume the most recent Desk session")
	deskCmd.Flags().BoolVarP(&deskCmdOpts.resume, "resume", "r", false, "Select and resume a previous Desk session")
	deskCmd.Flags().BoolVar(&deskCmdOpts.noSession, "no-session", false, "Run an ephemeral Desk session in memory without writing to disk")

	deskMCPServeCmd.Flags().StringVar(&deskMCPServeOpts.agent, "agent", "", "External agent label shown on San Desk (auto-detected if omitted)")
	deskMCPServeCmd.Flags().StringVar(&deskMCPServeOpts.cwd, "cwd", "", "Default workspace directory for registered sessions")
	deskMCPServeCmd.Flags().BoolVar(&deskMCPServeOpts.autoJoin, "auto-join", false, "Register a Desk card immediately on startup")
	deskMCPCmd.AddCommand(deskMCPServeCmd)

	deskSetupCmd.Flags().StringVarP(&deskSetupOpts.scope, "scope", "s", deskmcp.ScopeUser, "Configuration scope (user or project)")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.remove, "remove", false, "Uninstall San Desk integration and clean up offline agent state")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.status, "status", false, "Show San Desk connection status across supported external agents")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.printConfig, "print-config", false, "Print a generic mcpServers JSON snippet for any MCP client")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.noSkill, "no-skill", false, "Skip installing or removing the companion SKILL.md")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.autoJoin, "auto-join", false, "Pass --auto-join to the configured MCP server")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.dryRun, "dry-run", false, "Preview planned changes without writing or deleting files")
	deskSetupCmd.Flags().BoolVar(&deskSetupOpts.all, "all", false, "Apply to all detected external agents on this machine")

	deskCmd.AddCommand(deskMCPCmd)
	deskCmd.AddCommand(deskSetupCmd)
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

var deskMCPCmd = &cobra.Command{
	Use:   "mcp",
	Short: "MCP server bridge for connecting external agents to San Desk",
	Long: `Expose San Desk over MCP so external coding agents (Antigravity, Claude Code,
Codex, GitHub Copilot, and any MCP client) can appear on San Desk, report
progress, detect file overlaps, and receive directives.

Run "san desk setup antigravity" to connect an agent automatically, or configure
your MCP client to run "san desk mcp serve".`,
}

var deskMCPServeCmd = &cobra.Command{
	Use:          "serve",
	Short:        "Serve San Desk over MCP on stdin/stdout",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			return fmt.Errorf("san desk mcp serve speaks MCP JSON-RPC over stdio and is meant to be launched by an MCP client.\nConnect an external agent with: san desk setup antigravity (or --print-config)")
		}
		log.Stderr()
		ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return deskmcp.RunStdio(ctx, deskmcp.ServerOptions{
			Agent:    deskMCPServeOpts.agent,
			CWD:      deskMCPServeOpts.cwd,
			AutoJoin: deskMCPServeOpts.autoJoin,
			Version:  version,
		})
	},
}

var deskSetupCmd = &cobra.Command{
	Use:   "setup [antigravity|claude|codex|copilot...]",
	Short: "Connect or disconnect external coding agents from San Desk",
	Long: `Configure external MCP-capable coding agents (Antigravity, Claude Code, Codex,
GitHub Copilot) to appear in San Desk.

Examples:
  san desk setup antigravity                     Connect Antigravity (user scope)
  san desk setup antigravity --scope project     Install project-level Antigravity skill
  san desk setup --all                           Connect all detected agents on this machine
  san desk setup --remove antigravity            Cleanly uninstall and prune offline state
  san desk setup --status                        Inspect connection status
  san desk setup --print-config                  Print standard mcpServers JSON for any client`,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := deskmcp.SetupOptions{
			Scope:    deskSetupOpts.scope,
			NoSkill:  deskSetupOpts.noSkill,
			AutoJoin: deskSetupOpts.autoJoin,
			DryRun:   deskSetupOpts.dryRun,
		}

		if deskSetupOpts.printConfig {
			cfg, err := deskmcp.FormatGenericConfig(opts)
			if err != nil {
				return err
			}
			fmt.Print(cfg)
			return nil
		}

		if deskSetupOpts.status {
			return printDeskSetupStatus(opts)
		}

		if len(args) == 0 && !deskSetupOpts.all && !deskSetupOpts.remove {
			if err := printDeskSetupStatus(opts); err != nil {
				return err
			}
			fmt.Println()
			fmt.Println("Run `san desk setup <client>` (e.g. antigravity, claude, codex, copilot) or `san desk setup --all` to connect.")
			return nil
		}

		targets, err := resolveDeskSetupTargets(args, opts)
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			if deskSetupOpts.remove {
				fmt.Println("No supported external agents detected. Specify a client explicitly, e.g.:")
				fmt.Println("  san desk setup --remove antigravity")
			} else {
				fmt.Println("No supported external agents detected on this machine.")
				fmt.Println("Specify one explicitly (antigravity, claude, codex, copilot) or print generic config:")
				fmt.Println("  san desk setup antigravity")
				fmt.Println("  san desk setup --print-config")
			}
			return nil
		}

		for i, id := range targets {
			if i > 0 {
				fmt.Println()
			}
			var res deskmcp.SetupResult
			if deskSetupOpts.remove {
				res, err = deskmcp.RemoveClient(id, opts)
			} else {
				res, err = deskmcp.InstallClient(id, opts)
			}
			if err != nil {
				return err
			}
			printDeskSetupResult(res, deskSetupOpts.remove, opts.DryRun)
		}
		return nil
	},
}

func resolveDeskSetupTargets(args []string, opts deskmcp.SetupOptions) ([]deskmcp.ClientID, error) {
	if len(args) > 0 {
		seen := make(map[deskmcp.ClientID]bool, len(args))
		out := make([]deskmcp.ClientID, 0, len(args))
		for _, raw := range args {
			id, err := deskmcp.ParseClient(raw)
			if err != nil {
				return nil, err
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		return out, nil
	}
	if deskSetupOpts.all {
		return deskmcp.DetectInstalledClients(opts)
	}
	if deskSetupOpts.remove {
		return nil, fmt.Errorf("specify which client to remove (e.g. `san desk setup --remove antigravity`) or pass --all")
	}
	return nil, fmt.Errorf("specify which client to connect (e.g. `san desk setup antigravity`) or pass --all")
}

func printDeskSetupStatus(opts deskmcp.SetupOptions) error {
	statuses, err := deskmcp.StatusAll(opts)
	if err != nil {
		return err
	}
	fmt.Println("San Desk external agent integrations:")
	for _, st := range statuses {
		detectTag := "not detected"
		if st.Detected {
			detectTag = "detected"
		}
		userState := formatScopeState(st.UserMCPPath != "", st.UserMCPInstalled, st.UserSkillFound)
		projState := formatScopeState(st.ProjMCPPath != "", st.ProjMCPInstalled, st.ProjSkillFound)
		fmt.Printf("  %-12s (%s)  user: %-18s  project: %s\n", st.Client, detectTag, userState, projState)
	}
	return nil
}

func formatScopeState(hasMCP, mcpInstalled, skillFound bool) string {
	var parts []string
	if hasMCP {
		if mcpInstalled {
			parts = append(parts, "mcp:ok")
		} else {
			parts = append(parts, "mcp:-")
		}
	}
	if skillFound {
		parts = append(parts, "skill:ok")
	} else {
		parts = append(parts, "skill:-")
	}
	return strings.Join(parts, " ")
}

func printDeskSetupResult(res deskmcp.SetupResult, removing, dryRun bool) {
	verb := "Connected"
	if removing {
		verb = "Disconnected"
	}
	if dryRun {
		verb = "[dry-run] " + verb
	}
	fmt.Printf("%s %s (%s scope):\n", verb, res.Client, res.Scope)
	for _, ch := range res.Changes {
		glyph := "•"
		switch ch.Action {
		case "created", "updated", "removed", "pruned":
			glyph = "✓"
		case "unchanged":
			glyph = "–"
		case "note":
			glyph = "!"
		}
		if ch.Detail != "" {
			fmt.Printf("  %s %-9s %s (%s)\n", glyph, ch.Action, ch.Path, ch.Detail)
		} else {
			fmt.Printf("  %s %-9s %s\n", glyph, ch.Action, ch.Path)
		}
	}
}
