// Command san is an open-source, model-agnostic AI terminal coding agent
// distributed as a single native Go binary.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/genai-io/san/internal/app/cli"
	"github.com/genai-io/san/internal/app/tui"
	"github.com/genai-io/san/internal/infra/log"
	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	tuigo "github.com/genai-io/tui-go"
)

var version = "1.26.2"

// buildTime and commit are set at build time via -X ldflags.
// When built directly with go build (without ldflags), they remain empty.
var (
	buildTime string
	commit    string
)

// cliOpts holds all CLI flag values in one place.
var cliOpts struct {
	print     string // -p/--print: non-interactive print mode
	output    string // --output: text or json (with --print)
	cont      bool   // --continue
	resume    bool   // --resume
	noSession bool   // --no-session

	pluginDir string
	model     string // --model: model override (model, provider/model, or provider:auth/model)
	persona   string // --persona: persona name to activate on startup
	tuiMode   string // --tui-mode: fullscreen|inline
	desk      bool   // --desk: join Desk on startup
	noDesk    bool   // --no-desk: skip Desk auto-join
	deskAs    string // --desk-as: preferred member name in Desk
}

func init() {
	if cwd, err := os.Getwd(); err == nil {
		setting.LoadWorkingDirEnv(cwd)
	}
	// Initialize logging (enabled via SAN_DEBUG=1)
	_ = log.Init()

	// Register flags
	rootCmd.Flags().StringVarP(&cliOpts.print, "print", "p", "", "Non-interactive print mode with prompt")
	rootCmd.Flags().StringVar(&cliOpts.output, "output", "text", "Output format for --print mode: text or json")
	rootCmd.Flags().BoolVarP(&cliOpts.cont, "continue", "c", false, "Resume the most recent session")
	rootCmd.Flags().BoolVarP(&cliOpts.resume, "resume", "r", false, "Select and resume a previous session")
	rootCmd.Flags().BoolVar(&cliOpts.noSession, "no-session", false, "Run an ephemeral session in memory without writing to disk")
	rootCmd.Flags().StringVar(&cliOpts.tuiMode, "tui-mode", "fullscreen", "Screen mode for the interactive TUI (fullscreen or inline)")
	rootCmd.PersistentFlags().StringVar(&cliOpts.pluginDir, "plugin-dir", "", "Load plugins from a specific directory")
	rootCmd.Flags().StringVar(&cliOpts.model, "model", "", "Model override (model, provider/model, or provider:auth/model)")
	rootCmd.Flags().StringVar(&cliOpts.persona, "persona", "", "Activate a persona on startup")
	rootCmd.Flags().BoolVar(&cliOpts.desk, "desk", false, "Join San Desk on startup")
	rootCmd.Flags().BoolVar(&cliOpts.noDesk, "no-desk", false, "Skip San Desk auto-join for this session")
	rootCmd.Flags().StringVar(&cliOpts.deskAs, "desk-as", "", "Preferred member name in San Desk")

	// Register flags on version subcommand
	versionCmd.Flags().Bool("json", false, "Output version information in JSON format")

	// Register subcommands
	rootCmd.AddCommand(versionCmd)
	rootCmd.AddCommand(helpCmd)
	rootCmd.SetHelpCommand(helpCmd)
	rootCmd.AddCommand(mcpCmd)
	rootCmd.AddCommand(updateCmd)
	rootCmd.AddCommand(deskCmd)
}

func main() {
	defer func() { _ = log.Sync() }()

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var rootCmd = &cobra.Command{
	Use:   "san [message]",
	Short: "San - fast, open agent harness for the terminal",
	Long: `San is a fast, open agent harness for the terminal.
Bring your model, tools, skills, plugins, MCP servers, and subagents.

Non-interactive mode:
  san -p "your prompt"               Print response and exit
  san -p "your prompt" --output json Stream JSONL events and exit
  echo "msg" | san -p ""             Pipe stdin in print mode`,
	Args: cobra.ArbitraryArgs,
	Run: func(cmd *cobra.Command, args []string) {
		printPrompt := cliOpts.print
		if printPrompt == "" {
			var err error
			printPrompt, err = readStdin()
			if err != nil {
				fmt.Fprintln(os.Stderr, "Error reading stdin:", err)
				os.Exit(1)
			}
		}
		if cmd.Flags().Changed("print") && strings.TrimSpace(printPrompt) == "" {
			fmt.Fprintln(os.Stderr, "Error: --print requires a prompt or non-empty stdin")
			os.Exit(1)
		}
		outFormat, err := cli.ParsePrintFormat(cliOpts.output)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if printPrompt == "" && outFormat != cli.PrintFormatText {
			fmt.Fprintf(os.Stderr, "Error: --output %q is only supported with --print\n", cliOpts.output)
			os.Exit(1)
		}

		// When -r is used with an argument, treat it as a session ID
		var resumeID string
		if cliOpts.resume && len(args) > 0 {
			resumeID = args[0]
			args = args[1:]
		}

		prompt := strings.Join(args, " ")

		deskMode := setting.DeskModeAuto
		if cliOpts.noDesk {
			deskMode = setting.DeskModeOff
		} else if cliOpts.desk || strings.TrimSpace(cliOpts.deskAs) != "" {
			deskMode = setting.DeskModeJoin
		}
		opts := setting.RunOptions{
			Prompt:    prompt,
			Model:     cliOpts.model,
			PluginDir: cliOpts.pluginDir,
			Persona:   cliOpts.persona,
			Continue:  cliOpts.cont,
			Resume:    cliOpts.resume,
			ResumeID:  resumeID,
			NoSession: cliOpts.noSession,
			DeskMode:  deskMode,
			DeskAs:    strings.TrimSpace(cliOpts.deskAs),
			Version:   version,
		}
		if err := run(printPrompt, outFormat, opts); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	},
}

func warnShellFallback() {
	if shell, err := infrashell.DefaultShell(); err == nil && shell.FallbackReason != "" {
		fmt.Fprintln(os.Stderr, "san: "+shell.FallbackReason)
	}
}

func run(printPrompt string, outFormat cli.PrintFormat, opts setting.RunOptions) error {
	warnShellFallback()
	if opts.Persona != "" {
		cwd, _ := os.Getwd()
		persona.Initialize(cwd)
		if err := persona.Default().Validate(opts.Persona); err != nil {
			return errors.Join(err, task.Default().Shutdown())
		}
	}
	if printPrompt != "" {
		return cli.Print(printPrompt, cli.PrintOptions{
			Model:     opts.Model,
			Persona:   opts.Persona,
			Format:    outFormat,
			NoSession: opts.NoSession,
		})
	}
	mode := tuigo.ModeFullscreen
	if strings.EqualFold(cliOpts.tuiMode, "inline") {
		mode = tuigo.ModeInline
	}
	return tui.Run(tui.Options{Run: opts, Mode: mode})
}

// readStdin returns piped stdin data, or empty string if stdin is a terminal.
func readStdin() (string, error) {
	stat, err := os.Stdin.Stat()
	if err != nil || stat.Mode()&os.ModeCharDevice != 0 {
		return "", err
	}
	data, err := io.ReadAll(os.Stdin)
	return strings.TrimSpace(string(data)), err
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version and build information",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		jsonOutput, _ := cmd.Flags().GetBool("json")

		if jsonOutput {
			info := map[string]string{
				"version":    version,
				"build_time": buildTime,
				"go_version": runtime.Version(),
				"commit":     commit,
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(info); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}

		fmt.Printf("san version %s\n", version)
		if buildTime != "" {
			fmt.Printf("build: %s\n", buildTime)
		}
		fmt.Printf("go:    %s\n", runtime.Version())
	},
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Check for san updates and install if available",
	Long: `Check for available san version updates and install the latest version.

Checks the latest release on GitHub and upgrades the san binary if a newer
version is available.

The current installed version is read from the binary itself. If a newer
release is found, the binary is automatically downloaded and replaced.

Example:
  san update`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runUpdate(cmd.Context())
	},
}

var helpCmd = &cobra.Command{
	Use:   "help",
	Short: "Show help information",
	Long:  "Display help information about San and its commands.",
	Run: func(cmd *cobra.Command, args []string) {
		printHelp()
	},
}

func printHelp() {
	help := `
San - fast, open agent harness for the terminal

Usage:
  san                        Start interactive chat mode
  san "message"              Interactive mode with initial prompt
  san -p "prompt"            Non-interactive print mode
  san [command]              Run a command

Print Mode (non-interactive):
  san -p "your prompt"               Print response and exit
  san -p "your prompt" --output json Stream JSONL events and exit
  echo "data" | san -p ""            Use piped stdin as the prompt

Interactive Mode:
  san                        Start chat
  san "Explain this code"    Start chat with initial prompt

Session:
  san -c, --continue         Resume the most recent session
  san -r, --resume           Select and resume a previous session
  san -r <session-id>        Resume a specific session by ID
  san --plugin-dir <path>    Load plugins from a specific directory
  san --persona <name>       Activate a persona on startup

Commands:
  desk         Open San Desk to manage and orchestrate active sessions
  version      Print version and build information
  agent run    Run a headless agent
  export       Export a session to a standalone HTML file
  update       Check for san updates and install if available
  help         Show this help message

Keybindings:
  Enter        Send message
  Alt+Enter    Insert newline
  Up/Down      Navigate input history
  Esc          Stop AI response
  Ctrl+T       Cycle thinking effort
  Alt+T        Toggle task list display
  Ctrl+C       Clear input / Quit

Slash Commands:
  /models      Select model and manage provider connections
  /clear       Clear chat history
  /help        Show help

Examples:
  san                        Start interactive chat
  san "Explain this code"    Interactive with initial prompt
  san -p "Explain this code" Print response and exit
  san -c                     Resume previous session
  san version                Show version

For more information, visit: https://github.com/genai-io/san
`
	fmt.Println(help)
}
