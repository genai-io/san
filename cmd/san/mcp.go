package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/setting/trust"
	"github.com/spf13/cobra"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Manage MCP (Model Context Protocol) servers",
	Long: `Manage MCP servers for extending San with external tools.

MCP servers provide additional tools, resources, and prompts that can be used
by the LLM during conversations.

Configuration files are stored at:
  ~/.san/mcp.json           User-level (global)
  ./.san/mcp.json           Project-level (team shared)
  ./.san/mcp.local.json     Local-level (personal, git-ignored)`,
}

var (
	mcpToolsSchema  bool
	mcpToolsJSON    bool
	mcpToolsTimeout time.Duration
	mcpCallStdin    bool
	mcpCallJSON     bool
	mcpCallTimeout  time.Duration
)

func init() {
	// Add subcommands
	mcpCmd.AddCommand(newMCPAddCmd())
	mcpCmd.AddCommand(newMCPAddJSONCmd())
	mcpCmd.AddCommand(mcpEditCmd)
	mcpCmd.AddCommand(newMCPListCmd())
	mcpCmd.AddCommand(mcpGetCmd)
	mcpCmd.AddCommand(mcpRemoveCmd)
	mcpCmd.AddCommand(mcpToolsCmd)
	mcpCmd.AddCommand(mcpCallCmd)

	// Add flags
	mcpToolsCmd.Flags().BoolVar(&mcpToolsSchema, "schema", false, "Include JSON input schemas")
	mcpToolsCmd.Flags().BoolVar(&mcpToolsJSON, "json", false, "Output machine-readable JSON")
	mcpToolsCmd.Flags().DurationVar(&mcpToolsTimeout, "timeout", 20*time.Second, "Per-server connection timeout")

	mcpCallCmd.Flags().BoolVar(&mcpCallStdin, "stdin", false, "Read JSON arguments from stdin")
	mcpCallCmd.Flags().BoolVar(&mcpCallJSON, "json", false, "Output raw JSON ToolResult")
	mcpCallCmd.Flags().DurationVar(&mcpCallTimeout, "timeout", 30*time.Second, "Connection and call timeout")
}

func newMCPAddCmd() *cobra.Command {
	var (
		transportRaw string
		scopeRaw     string
		envVars      []string
		headers      []string
	)
	cmd := &cobra.Command{
		Use:   "add <name> [-- <command> [args...]] or add <name> <url>",
		Short: "Add an MCP server",
		Long: `Add an MCP server configuration.

For STDIO transport (default):
  san mcp add <name> [-s scope] [-e KEY=value]... -- <command> [args...]

For HTTP transport:
  san mcp add --transport http <name> [-s scope] [-H "Key: Value"]... <url>

For SSE transport:
  san mcp add --transport sse <name> [-s scope] [-H "Key: Value"]... <url>

Examples:
  san mcp add filesystem -- npx -y @modelcontextprotocol/server-filesystem .
  san mcp add github -e GITHUB_PERSONAL_ACCESS_TOKEN=ghp_xxx -- npx -y @modelcontextprotocol/server-github
  san mcp add github --transport http -H "Authorization: Bearer ghp_xxx" https://api.githubcopilot.com/mcp/
  san mcp add sentry --transport sse -H "Authorization: Bearer sntry_xxx" https://mcp.sentry.dev/mcp`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			dash := cmd.ArgsLenAtDash()

			var cmdArgs []string
			var url string
			transport, err := mcp.ParseTransport(transportRaw)
			if err != nil {
				return err
			}

			switch transport {
			case mcp.TransportSTDIO:
				if dash >= 0 {
					if dash == 0 {
						return fmt.Errorf("STDIO transport requires a server name before '--': san mcp add <name> -- <command> [args...]")
					}
					if dash > 1 {
						return fmt.Errorf("unexpected arguments before '--': %s", strings.Join(args[1:dash], " "))
					}
					cmdArgs = args[dash:]
				} else if len(args) > 1 {
					cmdArgs = args[1:]
				}
				if len(cmdArgs) == 0 {
					return fmt.Errorf("STDIO transport requires: san mcp add <name> -- <command> [args...]")
				}

			case mcp.TransportHTTP, mcp.TransportSSE:
				if dash >= 0 {
					return fmt.Errorf("%s transport requires a URL, not '-- <command>'", transport)
				}
				if len(args) < 2 {
					return fmt.Errorf("%s transport requires a URL: san mcp add --transport %s <name> <url>", transportRaw, transportRaw)
				}
				if len(args) > 2 {
					return fmt.Errorf("unexpected extra arguments: %s", strings.Join(args[2:], " "))
				}
				url = args[1]
			}

			spec, err := mcp.BuildAddConfig(name, transportRaw, scopeRaw, cmdArgs, url, envVars, headers)
			if err != nil {
				return err
			}

			cwd, _ := os.Getwd()
			loader := mcp.NewConfigLoader(cwd)

			if err := loader.SaveServer(spec.Name, spec.Config, spec.Scope); err != nil {
				return fmt.Errorf("failed to save server: %w", err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Added MCP server '%s' to %s scope\n", spec.Name, spec.Scope)
			return nil
		},
	}
	cmd.Flags().StringVarP(&transportRaw, "transport", "t", "stdio", "Transport type (stdio, http, sse)")
	cmd.Flags().StringVarP(&scopeRaw, "scope", "s", "local", "Config scope (user, project, local)")
	cmd.Flags().StringArrayVarP(&envVars, "env", "e", nil, "Environment variables (KEY=value)")
	cmd.Flags().StringArrayVarP(&headers, "header", "H", nil, "HTTP headers (Key: Value)")
	return cmd
}

func newMCPAddJSONCmd() *cobra.Command {
	var scopeRaw string
	cmd := &cobra.Command{
		Use:   "add-json <name> <json>",
		Short: "Add an MCP server from JSON configuration",
		Long: `Add an MCP server using a JSON configuration.

Example:
  san mcp add-json filesystem '{"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","."]}'`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := mcp.ValidateServerName(name); err != nil {
				return err
			}
			jsonStr := args[1]

			var config mcp.ServerConfig
			if err := json.Unmarshal([]byte(jsonStr), &config); err != nil {
				return fmt.Errorf("invalid JSON: %w", err)
			}
			if config.Type != "" {
				normalized, err := mcp.ParseTransport(string(config.Type))
				if err != nil {
					return fmt.Errorf("invalid config: %w", err)
				}
				config.Type = normalized
			}
			if err := mcp.ValidateServerConfig(config); err != nil {
				return fmt.Errorf("invalid config: %w", err)
			}

			scope, err := mcp.ParseScopeStrict(scopeRaw)
			if err != nil {
				return err
			}

			cwd, _ := os.Getwd()
			loader := mcp.NewConfigLoader(cwd)

			if err := loader.SaveServer(name, config, scope); err != nil {
				return fmt.Errorf("failed to save server: %w", err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Added MCP server '%s' to %s scope\n", name, scope)
			return nil
		},
	}
	cmd.Flags().StringVarP(&scopeRaw, "scope", "s", "local", "Config scope (user, project, local)")
	return cmd
}

var mcpEditCmd = &cobra.Command{
	Use:   "edit <name>",
	Short: "Edit an MCP server's configuration in $EDITOR",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		cwd, _ := os.Getwd()

		if err := mcp.Initialize(mcp.Options{CWD: cwd}); err != nil {
			return fmt.Errorf("failed to load MCP configs: %w", err)
		}

		info, err := mcp.PrepareServerEdit(mcp.Default(), name)
		if err != nil {
			return err
		}

		editorCmd := launcher.EditorCommand(info.TempFile)
		editorCmd.Stdin = os.Stdin
		editorCmd.Stdout = os.Stdout
		editorCmd.Stderr = os.Stderr

		if err := editorCmd.Run(); err != nil {
			_ = os.Remove(info.TempFile)
			return fmt.Errorf("editor failed: %w", err)
		}

		if err := mcp.ApplyServerEdit(mcp.Default(), info); err != nil {
			return err
		}

		fmt.Printf("Updated MCP server '%s'\n", name)
		return nil
	},
}

func newMCPListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured MCP servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, _ := os.Getwd()
			loader := mcp.NewConfigLoader(cwd)
			configs, err := loader.LoadAll()
			if err != nil {
				return fmt.Errorf("failed to load configs: %w", err)
			}

			if len(configs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No MCP servers configured.")
				fmt.Fprintln(cmd.OutOrStdout(), "\nAdd a server with:")
				fmt.Fprintln(cmd.OutOrStdout(), "  san mcp add <name> [-e KEY=value] -- <command> [args...]")
				fmt.Fprintln(cmd.OutOrStdout(), "  san mcp add --transport http <name> [-H \"Key: Value\"] <url>")
				return nil
			}

			names := make([]string, 0, len(configs))
			for name := range configs {
				names = append(names, name)
			}
			sort.Strings(names)

			fmt.Fprintf(cmd.OutOrStdout(), "MCP Servers (%d configured):\n\n", len(configs))
			for _, name := range names {
				config := configs[name]
				transportType := config.GetType()
				var location string
				switch transportType {
				case mcp.TransportSTDIO:
					location = mcp.FormatCommandArgs(config.Command, config.Args)
				case mcp.TransportHTTP, mcp.TransportSSE:
					location = config.URL
				}

				var extras []string
				if len(config.Env) > 0 {
					extras = append(extras, fmt.Sprintf("%d env", len(config.Env)))
				}
				if len(config.Headers) > 0 {
					extras = append(extras, fmt.Sprintf("%d headers", len(config.Headers)))
				}
				suffix := ""
				if len(extras) > 0 {
					suffix = " [" + strings.Join(extras, ", ") + "]"
				}

				fmt.Fprintf(cmd.OutOrStdout(), "  %s [%s] (%s)%s\n", name, transportType, config.Scope, suffix)
				fmt.Fprintf(cmd.OutOrStdout(), "    %s\n", location)
			}

			return nil
		},
	}
}

var mcpGetCmd = &cobra.Command{
	Use:   "get <name>",
	Short: "Get details of an MCP server",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]

		cwd, _ := os.Getwd()
		loader := mcp.NewConfigLoader(cwd)
		configs, err := loader.LoadAll()
		if err != nil {
			return fmt.Errorf("failed to load configs: %w", err)
		}

		config, ok := configs[name]
		if !ok {
			return fmt.Errorf("server not found: %s", name)
		}

		// Pretty print the configuration
		data, _ := json.MarshalIndent(config, "", "  ")
		fmt.Printf("Server: %s\n", name)
		fmt.Printf("Scope: %s\n", config.Scope)
		fmt.Printf("Config:\n%s\n", string(data))

		return nil
	},
}

var mcpRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove an MCP server",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]

		cwd, _ := os.Getwd()
		loader := mcp.NewConfigLoader(cwd)

		if err := loader.RemoveServerFromAll(name); err != nil {
			return fmt.Errorf("failed to remove server: %w", err)
		}

		fmt.Printf("Removed MCP server '%s'\n", name)
		return nil
	},
}

type mcpInspectOutput struct {
	Server        string            `json:"server"`
	Transport     mcp.TransportType `json:"transport"`
	Scope         mcp.Scope         `json:"scope,omitempty"`
	Error         string            `json:"error,omitempty"`
	EstimatedToks int               `json:"estimatedTokens,omitempty"`
	Tools         []mcp.MCPTool     `json:"tools,omitempty"`
	Skills        []mcp.MCPSkill    `json:"skills,omitempty"`
	Prompts       []mcp.MCPPrompt   `json:"prompts,omitempty"`
	ResourceCount int               `json:"resourceCount,omitempty"`
}

const maxMCPCallStdinBytes = 4 << 20 // 4 MiB cap on --stdin JSON arguments

func loadCLIMCPConfigs(ctx context.Context, cwd string, errW io.Writer) (map[string]mcp.ServerConfig, error) {
	if findings := trust.ReviewAndTrustIfClean(cwd); len(findings) > 0 && errW != nil {
		fmt.Fprintf(errW, "san: %s is not trusted, so project MCP configuration was skipped:\n  - %s\n",
			setting.TrustKey(cwd), strings.Join(findings, "\n  - "))
	}
	plugins := plugin.NewRegistry()
	_ = plugins.Load(ctx, cwd)
	source := ext.Plugin{Registry: plugins}
	if err := mcp.Initialize(mcp.Options{CWD: cwd, PluginServers: source.MCPServers}); err != nil {
		return nil, fmt.Errorf("failed to load MCP configs: %w", err)
	}
	list := mcp.Default().List()
	configs := make(map[string]mcp.ServerConfig, len(list))
	for _, srv := range list {
		configs[srv.Config.Name] = srv.Config
	}
	return configs, nil
}

var mcpToolsCmd = &cobra.Command{
	Use:          "tools [server]",
	Short:        "Connect to MCP server(s) and list live tools, skills, and prompts",
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if mcpToolsTimeout <= 0 {
			return fmt.Errorf("--timeout must be positive")
		}
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to determine working directory: %w", err)
		}
		configs, err := loadCLIMCPConfigs(cmd.Context(), cwd, cmd.ErrOrStderr())
		if err != nil {
			return err
		}

		var targets []string
		if len(args) == 1 {
			if _, ok := configs[args[0]]; !ok {
				return fmt.Errorf("MCP server not found: %s", args[0])
			}
			targets = []string{args[0]}
		} else {
			if len(configs) == 0 {
				if mcpToolsJSON {
					fmt.Fprintln(cmd.OutOrStdout(), "[]")
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "No MCP servers configured.")
				}
				return nil
			}
			for name := range configs {
				targets = append(targets, name)
			}
			sort.Strings(targets)
		}

		results := make([]mcpInspectOutput, 0, len(targets))
		failed := 0
		for _, name := range targets {
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			cfg := configs[name]
			cfg.Name = name
			cfg.CWD = cwd
			ctx, cancel := context.WithTimeout(cmd.Context(), mcpToolsTimeout)
			client := mcp.NewClient(cfg)
			connErr := client.Connect(ctx)
			cancel()

			out := mcpInspectOutput{
				Server:    name,
				Transport: cfg.GetType(),
				Scope:     cfg.Scope,
			}
			if connErr != nil {
				out.Error = connErr.Error()
				failed++
			} else {
				srv := client.ToServer()
				out.Tools = srv.Tools
				out.Skills = srv.Skills
				out.Prompts = srv.Prompts
				out.ResourceCount = srv.ResourceCount
				out.EstimatedToks = mcp.EstimateServerTokens(name, srv.Tools)
				_ = client.Disconnect()
			}
			results = append(results, out)
		}

		if mcpToolsJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			if err := enc.Encode(results); err != nil {
				return err
			}
		} else {
			formatMCPInspectText(cmd.OutOrStdout(), results, mcpToolsSchema)
		}
		if failed > 0 {
			return fmt.Errorf("failed to connect to %d of %d MCP server(s)", failed, len(results))
		}
		return nil
	},
}

var mcpCallCmd = &cobra.Command{
	Use:          "call <server> <tool> [json-args]",
	Short:        "Invoke a tool on a configured MCP server",
	SilenceUsage: true,
	Long: `Connect to a configured MCP server and call one of its tools directly.

Examples:
  san mcp call github list_prs '{"repo":"genai-io/san","state":"open"}'
  echo '{"query":"auth"}' | san mcp call codegraph explore --stdin`,
	Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if mcpCallTimeout <= 0 {
			return fmt.Errorf("--timeout must be positive")
		}
		serverName, toolName := args[0], args[1]
		rawArg := ""
		if len(args) == 3 {
			rawArg = args[2]
		}
		callArgs, err := parseMCPCallArgs(rawArg, mcpCallStdin, cmd.InOrStdin())
		if err != nil {
			return err
		}

		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to determine working directory: %w", err)
		}
		configs, err := loadCLIMCPConfigs(cmd.Context(), cwd, cmd.ErrOrStderr())
		if err != nil {
			return err
		}
		cfg, ok := configs[serverName]
		if !ok {
			return fmt.Errorf("MCP server not found: %s", serverName)
		}
		cfg.Name = serverName
		cfg.CWD = cwd

		ctx, cancel := context.WithTimeout(cmd.Context(), mcpCallTimeout)
		defer cancel()

		client := mcp.NewClient(cfg)
		if err := client.Connect(ctx); err != nil {
			return fmt.Errorf("failed to connect to %s: %w", serverName, err)
		}
		defer func() { _ = client.Disconnect() }()

		res, err := client.CallTool(ctx, toolName, callArgs)
		if err != nil {
			return err
		}
		if mcpCallJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			if err := enc.Encode(res); err != nil {
				return err
			}
		} else {
			for _, block := range res.Content {
				switch block.Type {
				case "text":
					fmt.Fprintln(cmd.OutOrStdout(), block.Text)
				case "image":
					fmt.Fprintf(cmd.OutOrStdout(), "[image %s, %d bytes base64]\n", block.MimeType, len(block.Data))
				default:
					fmt.Fprintf(cmd.OutOrStdout(), "[%s]\n", block.Type)
				}
			}
		}
		if res.IsError {
			return fmt.Errorf("tool %s on %s returned an error", toolName, serverName)
		}
		return nil
	},
}

func parseMCPCallArgs(raw string, useStdin bool, stdin io.Reader) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if useStdin && trimmed != "" && trimmed != "-" {
		return nil, fmt.Errorf("cannot specify both positional JSON arguments and --stdin")
	}
	if useStdin || trimmed == "-" {
		data, err := io.ReadAll(io.LimitReader(stdin, maxMCPCallStdinBytes+1))
		if err != nil {
			return nil, fmt.Errorf("reading stdin arguments: %w", err)
		}
		if len(data) > maxMCPCallStdinBytes {
			return nil, fmt.Errorf("stdin arguments exceed %d byte limit", maxMCPCallStdinBytes)
		}
		trimmed = strings.TrimSpace(string(data))
	}
	if trimmed == "" {
		return map[string]any{}, nil
	}
	if trimmed == "null" {
		return nil, fmt.Errorf("invalid JSON object arguments: expected object, got null")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, fmt.Errorf("invalid JSON object arguments: %w", err)
	}
	if out == nil {
		return nil, fmt.Errorf("invalid JSON object arguments: expected object")
	}
	return out, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n")
	return line
}

func formatMCPInspectText(w io.Writer, results []mcpInspectOutput, showSchema bool) {
	for i, r := range results {
		if i > 0 {
			fmt.Fprintln(w)
		}
		if r.Error != "" {
			fmt.Fprintf(w, "%s [%s] — error: %s\n", r.Server, r.Transport, r.Error)
			continue
		}
		var parts []string
		parts = append(parts, fmt.Sprintf("%d tools (~%d tok)", len(r.Tools), r.EstimatedToks))
		if len(r.Skills) > 0 {
			parts = append(parts, fmt.Sprintf("%d skills", len(r.Skills)))
		}
		if len(r.Prompts) > 0 {
			parts = append(parts, fmt.Sprintf("%d prompts", len(r.Prompts)))
		}
		if r.ResourceCount > 0 {
			parts = append(parts, fmt.Sprintf("%d resources", r.ResourceCount))
		}
		fmt.Fprintf(w, "%s [%s] (%s)\n", r.Server, r.Transport, strings.Join(parts, ", "))
		for _, t := range r.Tools {
			tok := core.EstimateToolSchemaTokens(core.ToolSchema{
				Name:        fmt.Sprintf("mcp__%s__%s", r.Server, t.Name),
				Description: t.Description,
				Definition:  t.InputSchema,
			})
			desc := firstLine(t.Description)
			if desc != "" {
				fmt.Fprintf(w, "  %-28s (~%d tok)  %s\n", t.Name, tok, desc)
			} else {
				fmt.Fprintf(w, "  %-28s (~%d tok)\n", t.Name, tok)
			}
			if showSchema && t.InputSchema != nil {
				if raw, err := json.MarshalIndent(t.InputSchema, "    ", "  "); err == nil {
					fmt.Fprintf(w, "    %s\n", string(raw))
				}
			}
		}
		for _, sk := range r.Skills {
			fmt.Fprintf(w, "  skill  %s:%s  %s\n", r.Server, sk.Name, firstLine(sk.Description))
		}
		for _, pr := range r.Prompts {
			fmt.Fprintf(w, "  prompt /%s  %s\n", mcp.FormatPromptCommand(r.Server, pr.Name), firstLine(pr.Description))
		}
	}
}
