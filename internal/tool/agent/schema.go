package agent

import (
	"maps"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
)

var _ tool.AgentCatalogAwareTool = (*AgentTool)(nil)

// Schema returns the single model-facing Subagent tool definition.
func (t *AgentTool) Schema() core.ToolSchema {
	return agentSchema("", t.supportsAutoModelSelection())
}

// SchemaWithAgentCatalog adds predefined-agent discovery metadata.
func (t *AgentTool) SchemaWithAgentCatalog(agentCatalog string) core.ToolSchema {
	return agentSchema(agentCatalog, t.supportsAutoModelSelection())
}

func agentSchema(agentCatalog string, allowAutoModel ...bool) core.ToolSchema {
	withAutoModel := len(allowAutoModel) > 0 && allowAutoModel[0]
	var sb strings.Builder
	sb.WriteString("Delegate when the user requests it, or when it clearly helps and needs little prior context; otherwise work directly.\n\n")
	if catalog := strings.TrimSpace(agentCatalog); catalog != "" {
		sb.WriteString(catalog)
		sb.WriteString("\n\nMatching an existing predefined agent name loads its configuration; any other unique name creates a standard agent.\n\n")
	}
	sb.WriteString("Brief the agent with only task-local context: the goal, relevant paths, constraints, and known findings. Include the validation plan in the brief. Do not retry permission-denied commands; report the failed tool and reason to the parent.\n\n")
	sb.WriteString("When delegating multiple independent tasks, launch them concurrently with distinct names. Use foreground execution when you need the result to proceed, and background execution when you can continue independent work. Do not duplicate delegated work. Verify the result before reporting it.\n\n")
	sb.WriteString("Each agent is addressed solely by its unique name in this session: action=\"start\" (default) launches a new agent, action=\"continue\" steers a running agent with new instructions or resumes an idle one, action=\"inspect\" reads one agent's status/output, action=\"list\" lists all session agents, and action=\"kill\" permanently terminates an agent. Check uncertain side effects before retrying failed work.")

	params := agentToolParameters
	if withAutoModel {
		baseProps := agentToolParameters["properties"].(map[string]any)
		props := make(map[string]any, len(baseProps)+2)
		maps.Copy(props, baseProps)
		props["model"] = map[string]any{
			"type":        "string",
			"description": "Optional model from the Subagent Auto model pool reminder. Omit to let San pick automatically.",
		}
		props["effort"] = map[string]any{
			"type":        "string",
			"description": "Optional thinking effort allowed for the chosen model in the Subagent Auto model pool.",
		}
		params = map[string]any{
			"type":       "object",
			"properties": props,
		}
	}

	return core.ToolSchema{
		Name:        tool.ToolSubagent,
		Description: sb.String(),
		Definition:  params,
	}
}

var agentToolParameters = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"start", "continue", "inspect", "list", "kill"},
			"description": "Lifecycle operation: \"start\" (default: launch a new agent), \"continue\" (steer a running agent with new instructions or resume an idle one), \"inspect\" (read one agent's status and output), \"list\" (list all agents in this session), \"kill\" (permanently terminate an agent).",
		},
		"name": map[string]any{
			"type":        "string",
			"description": "Unique name identifying this agent in the current session (required for start, continue, inspect, and kill; omitted for list). Matching a predefined agent name loads its configuration.",
		},
		"prompt": map[string]any{
			"type":        "string",
			"description": "Self-contained task brief (for \"start\") or steering/follow-up instructions (for \"continue\").",
		},
		"description": map[string]any{
			"type":        "string",
			"description": "Short (3-5 word) task description (for \"start\") or optional subject line (for \"continue\").",
		},
		"allow_tools": map[string]any{
			"type": "array", "items": map[string]any{"type": "string", "pattern": agentToolSelectorPattern}, "uniqueItems": true,
			"description": "Limit tools by exact name or MCP server wildcard (e.g. [\"Read\", \"mcp__github__*\"]). Omit to inherit direct core tools; [] selects none.",
		},
		"deny_tools": map[string]any{
			"type": "array", "items": map[string]any{"type": "string", "pattern": agentToolSelectorPattern}, "uniqueItems": true,
			"description": "Exclude tools by exact name or MCP server wildcard (e.g. \"mcp__github__*\"). Overrides allow_tools.",
		},
		"run_in_background": map[string]any{
			"type":        "boolean",
			"description": "Defaults to false for new work: foreground calls run concurrently and wait for results. Set true when you can continue independent work.",
		},
		"max_steps": map[string]any{
			"type":        "number",
			"description": "Maximum LLM inference steps for a new agent (defaults to agent budget, 500).",
		},
	},
}

// Schema returns the model-facing tool definition for Peer.
func (t *PeerTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "Peer",
		Description: `Collaborate with online peer San sessions in the same repo/worktree or group tag, or report to San Desk ("desk").
- action="list": read-only list of online peers in your repo/group (active first; long-idle folded) and Desk status.
- action="inspect": read-only summary of one online peer in your repo/group (state, branch, recent files, recap).
- action="send": send a brief, self-contained, actionable message to an online peer or "desk".
- Send only what the recipient needs to decide or act, or explicitly requested. Acceptance is not acknowledgment or completion.
- No routine progress, test-pass updates, repeated blockers, or acknowledgment/reply loops.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type":        "string",
					"enum":        []string{"list", "inspect", "send"},
					"description": "Operation: \"list\" (list online peer sessions), \"inspect\" (read one peer's status/recap), or \"send\" (message a peer or \"desk\").",
				},
				"name": map[string]any{
					"type":        "string",
					"description": "Peer session name without \"@\" (required for action=\"inspect\").",
				},
				"to": map[string]any{
					"type":        "string",
					"description": "Peer session name without \"@\", or \"desk\" when reporting to San Desk (required for action=\"send\").",
				},
				"subject": map[string]any{
					"type":        "string",
					"description": "Optional one-line subject under ten words (for action=\"send\").",
				},
				"message": map[string]any{
					"type":        "string",
					"description": "The message body (required for action=\"send\").",
				},
				"broadcast_id": map[string]any{
					"type":        "string",
					"description": "Optional broadcast_id echoed when replying to a Desk broadcast (for action=\"send\" to \"desk\").",
				},
			},
			"required": []string{"action"},
		},
	}
}
