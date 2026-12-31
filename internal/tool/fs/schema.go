package fs

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/core"
	infrashell "github.com/genai-io/san/internal/infra/shell"
	"github.com/genai-io/san/internal/tool"
)

var _ tool.ImageAwareTool = (*ReadTool)(nil)

// Schema returns the model-facing tool definition for Read. The limits and
// the truncation marker are formatted from the same constants read.go
// enforces, so the model's instructions can't drift from the behavior.
func (t *ReadTool) Schema() core.ToolSchema {
	return t.SchemaWithImages(true)
}

// SchemaWithImages returns the Read schema with image-file support advertised
// only when image input is enabled.
func (t *ReadTool) SchemaWithImages(enabled bool) core.ToolSchema {
	desc := fmt.Sprintf(`Reads a file from the local filesystem.

- Prefer relative paths for files inside the session working directory; absolute for targets outside it
- Reads up to %d lines from the start by default and caps every read at %dKB; when you already know which part of a large file you need, read just that part with offset/limit
- Read output has a line-number and tab prefix; strip it for Edit and preserve the rest exactly
- Lines over %d characters end with “%s” and cannot be copied into an Edit
- Do not re-read a file to verify your own Edit/Write — a failed change errors, and successful results keep your view current`, maxReadLines, maxReadBytes/1024, maxLineLen, lineTruncationMarker)
	if enabled {
		desc += "\n- Supports image files (png, jpg, jpeg, gif, webp); images are returned directly as visual attachments"
	}
	return core.ToolSchema{
		Name:        "Read",
		Description: desc,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{
					"type":        "string",
					"description": "Path to the file to read. Relative paths are resolved from the current session working directory.",
				},
				"offset": map[string]any{
					"type":        "integer",
					"description": "The line number to start reading from (1-based). Only provide if the file is too large to read at once.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "The number of lines to read. Only provide if the file is too large to read at once.",
				},
			},
			"required": []string{"file_path"},
		},
	}
}

// Schema returns the model-facing tool definition for Edit.
func (t *EditTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "Edit",
		Description: `Exact string replacement in a single file; batch disjoint edits in one call.

- Read the file first (unless already Read/Write/Edited this session). Do not Read and Edit the same file in one message.
- Every edits[].old_string matches the original file uniquely (preserve indentation, strip Read's line-number prefix) unless replace_all is true.
- Edits must not overlap; merge nearby changes into one edit instead of spanning large unchanged regions.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{
					"type":        "string",
					"description": "Path to the file (relative paths resolve from the current working directory).",
				},
				"edits": map[string]any{
					"type":        "array",
					"minItems":    1,
					"description": "Non-overlapping replacements matched against the original file.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"old_string": map[string]any{
								"type":        "string",
								"description": "Exact text to replace.",
							},
							"new_string": map[string]any{
								"type":        "string",
								"description": "Replacement text (must differ from old_string; empty string deletes).",
							},
							"replace_all": map[string]any{
								"type":        "boolean",
								"description": "Replace every occurrence of old_string (default false).",
							},
						},
						"required": []string{"old_string", "new_string"},
					},
				},
			},
			"required": []string{"file_path", "edits"},
		},
	}
}

// Schema returns the model-facing tool definition for Write.
func (t *WriteTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "Write",
		Description: `Writes a file to the local filesystem, overwriting any existing content.

- To overwrite, Read the file first unless successful Write/Edit already observed it this session; re-read after external changes.
- Use Edit for every existing-file change; reserve Write for new files or wholesale regeneration.
- Create documentation only when requested or required by the task or repository instructions.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{
					"type":        "string",
					"description": "Path to the file to write. Relative paths are resolved from the current session working directory.",
				},
				"content": map[string]any{
					"type":        "string",
					"description": "The content to write to the file",
				},
			},
			"required": []string{"file_path", "content"},
		},
	}
}

var _ tool.ShellDirectoryAwareTool = (*ShellTool)(nil)

// Schema describes the selected interpreter with the host's default cwd behavior.
func (t *ShellTool) Schema() core.ToolSchema {
	return t.SchemaWithDirectoryHelp("")
}

// SchemaWithDirectoryHelp keeps host-specific guidance local to this schema.
func (t *ShellTool) SchemaWithDirectoryHelp(help string) core.ToolSchema {
	if help == "" {
		help = "A successful cd updates the session working directory"
	}
	name := t.Name()
	shell, err := t.resolve()
	if err != nil {
		shell = infrashell.Shell{Kind: infrashell.ShellBash}
	}
	description := formatShellDescription(shell, name, help, shell.DiscoveryTools())
	// The second shell is only in play once the user turns it on, so the
	// division of labour is written there and never names a missing tool.
	if t.second {
		description += "\n\n" + secondShellNote(name)
	}
	description += "\n\nRun in the foreground by default. Use background_job only when requested or when you have an independent next step. Use background_service for persistent servers and verify readiness. Services stop when San exits, not on session changes; any self-exit (even code 0) is a failure."
	return core.ToolSchema{
		Name:        name,
		Description: description,
		Definition:  shellParameters(),
	}
}

func formatShellDescription(shell infrashell.Shell, name, help string, tools infrashell.DiscoveryTools) string {
	if name == tool.ToolPowerShell {
		syntax := "Use PowerShell syntax: $env:NAME and backtick escaping."
		if shell.IsPowerShell51() {
			syntax += ` On 5.1, no && or ||; use ";" or "if ($?) { ... }".`
		}
		commands := make([]string, 0, len(tools.Files)+len(tools.Search))
		commands = append(commands, tools.Files...)
		commands = append(commands, tools.Search...)
		discovery := formatDiscoveryHint(commands, tools.HasRipgrep)
		limit := "keep output bounded"
		if len(tools.Bounds) > 0 {
			limit = "limit output with " + strings.Join(tools.Bounds, "/")
		}
		return fmt.Sprintf(powerShellDescription, shell, syntax, help, discovery, limit)
	}

	commands := make([]string, 0, len(tools.Search)+len(tools.Files))
	commands = append(commands, tools.Search...)
	commands = append(commands, tools.Files...)
	discovery := formatDiscoveryHint(commands, tools.HasRipgrep)
	bound := "keep output bounded"
	if len(tools.Bounds) > 0 {
		bound = "bound large output with " + strings.Join(tools.Bounds, "/")
	}
	description := fmt.Sprintf(unixShellDescription, shell, help, discovery, bound)
	if shell.Kind == infrashell.ShellZsh {
		description += "\n\nUses zsh -f (no user startup files) and inherited environment. Complex or native syntax requires review; Autopilot can review it. Tool/rule name stays Bash."
	}
	return description
}

func formatDiscoveryHint(commands []string, hasRipgrep bool) string {
	joined := strings.Join(commands, "/")
	if hasRipgrep {
		return joined
	}
	if joined == "" {
		return "rg is not on PATH"
	}
	return joined + "; rg is not on PATH"
}

const unixShellDescription = `Executes a %s command and returns its output.

- Starts in the session cwd; do not prepend cd to it. %s; other shell state does not persist.
- Use for discovery (%s); %s. Use Read/Edit/Write for file contents.
- No TTY or interactive stdin: use non-interactive flags or heredocs. Read-only commands may run without approval.
- Background processes detach; results include the process-group ID and stop commands.`

const powerShellDescription = `Executes a %s command and returns its output.

- %s
- Starts in the session cwd; do not prepend Set-Location to it. %s; other shell state does not persist.
- Use for discovery (%s); %s. Use Read/Edit/Write for file contents.
- No interactive console: use non-interactive flags. Simple read-only pipelines may run without approval.`

func shellParameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "The command to execute",
			},
			"description": map[string]any{
				"type":        []string{"string", "null"},
				"description": "Short action label for approvals/tasks; omit or null to show the command.",
			},
			"timeout_ms": map[string]any{
				"type":        []string{"integer", "null"},
				"minimum":     1,
				"maximum":     maxShellTimeoutMS,
				"description": fmt.Sprintf("Execution deadline in ms (default %d, max %d), not a backgrounding threshold. Omit or null for background_service.", defaultShellTimeoutMS, maxShellTimeoutMS),
			},
			"execution_mode": map[string]any{
				"type":        []string{"string", "null"},
				"enum":        []any{shellForeground, shellBackgroundJob, shellBackgroundService, nil},
				"description": "foreground (default/null) waits for completion; background_job returns a task ID immediately; background_service runs a managed service without a deadline.",
			},
		},
		"required": []string{"command"},
	}
}

// secondShellNote divides work between the two Windows shells.
func secondShellNote(name string) string {
	if name == tool.ToolPowerShell {
		return "Bash (Git for Windows) is also available for POSIX tools/scripts; use PowerShell for Windows-specific work."
	}
	return "PowerShell is also available for Windows-specific work; use Bash for POSIX tools/scripts."
}
