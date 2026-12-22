package agent

import (
	"maps"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
)

var _ tool.AgentCatalogAwareTool = (*AgentTool)(nil)

// Schema returns the single model-facing Agent tool definition.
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
		sb.WriteString("\n\nAfter deciding to delegate, use name to select a predefined agent or omit it for the default Agent. Catalog matches describe suitability, not invocation requirements.\n\n")
	}
	sb.WriteString("Brief the agent with only task-local context: the goal, relevant paths, constraints, and known findings. Include the validation plan in the brief. Do not retry permission-denied commands; report the failed tool and reason to the parent.\n\n")
	sb.WriteString("When delegating multiple independent tasks, launch them concurrently. For new work, use foreground execution when you need the result to proceed, and background execution when you can continue independent work. Do not duplicate delegated work. Verify the result before reporting it.\n\n")
	sb.WriteString("Use SendMessage with the returned Task ID for follow-up; it keeps the original session and policy. Check uncertain side effects before retrying failed work.")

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
			"required":   agentToolParameters["required"],
		}
	}

	return core.ToolSchema{
		Name:        "Agent",
		Description: sb.String(),
		Definition:  params,
	}
}

var agentToolParameters = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"prompt": map[string]any{
			"type":        "string",
			"description": "A self-contained task brief with the goal, relevant paths, constraints, known findings, and validation plan.",
		},
		"description": map[string]any{
			"type":        "string",
			"description": "A short (3-5 word) description of the task",
		},
		"name": map[string]any{
			"type":        "string",
			"description": "Optional name for this agent. New names label the task; an existing custom definition supplies its configuration.",
		},
		"allow_tools": map[string]any{
			"type": "array", "items": map[string]any{"type": "string", "pattern": exactToolNamePattern}, "uniqueItems": true,
			"description": "Limit tools by exact name, e.g. [\"Read\", \"mcp__codegraph__codegraph_explore\"], to keep unused tools out of the worker's context. Omit to inherit; [] selects none.",
		},
		"deny_tools": map[string]any{
			"type": "array", "items": map[string]any{"type": "string", "pattern": exactToolNamePattern}, "uniqueItems": true,
			"description": "Exclude tools by exact name. Overrides allow_tools.",
		},
		"run_in_background": map[string]any{
			"type":        "boolean",
			"description": "Defaults to false for new work: foreground calls in the same batch run concurrently, and the batch waits for all results before your next inference. Set true when you can continue useful independent work without this result; background completion will be notified separately.",
		},
		"max_steps": map[string]any{
			"type":        "number",
			"description": "Maximum number of LLM inference steps. A positive value overrides the execution budget. New work defaults to the selected agent's configured budget (500 unless configured otherwise).",
		},
	},
	"required": []string{"description", "prompt"},
}

// Schema returns the model-facing tool definition for AgentStop.
func (t *AgentStopTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: t.Name(),
		Description: `Stop a running or idle agent. Later messages cannot restart it.

Only use the exact task_id returned when that agent was started. This tool cannot stop background Bash commands; use the process-group command reported by Bash instead.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task_id": map[string]any{
					"type":        "string",
					"description": "The exact Task ID of the agent to stop.",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "Optional concise reason for stopping the agent.",
				},
			},
			"required": []string{"task_id"},
		},
	}
}

// Schema returns the model-facing tool definition for SendMessage.
func (t *SendMessageTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "SendMessage",
		Description: `Send a message to an agent's exact Task ID, "main", or a group member's name.
- Running agents queue messages between steps. Only the owning main conversation can continue an idle or recoverable failed agent, after permission checks. Continuation runs in the background with the original history, tools, model, permissions, and step budget.
- Stopped/killed agents, exhausted recovery budgets, missing history, and unknown IDs return errors; no replacement is created. Task IDs remain usable until process exit.
- Acceptance is not acknowledgment or completion. Verify the result before relying on it.
- Background Bash processes have no agent inbox; inspect their output and use shell tools to manage them.
- Group members appear in the <group> reminder. The result explains whether delivery waits for a step, user input, or session resume.
- Keep messages brief, self-contained, and actionable: send only what the recipient needs to decide or act, or explicitly requested. Messages are from you, not the recipient's user.
- No routine progress, test-pass updates, repeated blockers, acknowledgment/reply loops, or pre-sent final results; completion delivers the final result automatically.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to": map[string]any{
					"type":        "string",
					"description": "An existing agent's exact task ID, \"main\", \"desk\" (when joined to Desk), or a group member's name without \"@\".",
				},
				"subject": map[string]any{
					"type":        "string",
					"description": "Optional: one line, under ten words, on what the message is about. The recipient's user sees it; without it they see only who wrote.",
				},
				"message": map[string]any{
					"type":        "string",
					"description": "The message body: just what you have to say.",
				},
				"broadcast_id": map[string]any{
					"type":        "string",
					"description": "Optional: broadcast_id echoed back when replying to a Desk broadcast that requests a report.",
				},
			},
			"required": []string{"to", "message"},
		},
	}
}
