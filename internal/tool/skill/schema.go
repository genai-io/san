package skill

import "github.com/genai-io/san/internal/core"

// Schema returns the model-facing tool definition for Skill.
func (t *SkillTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "Skill",
		Description: `Invoke a skill by exact name (no leading slash; plugin skills as "plugin:skill").

- Available skills are listed in <system-reminder> messages; only invoke one that appears there. A "/name" (slash command) in a user message refers to a skill — but not built-in CLI commands like /help or /clear.
- When a skill matches the task, follow its instructions before responding unless the user explicitly opts out. Invoke this tool only if the full instructions aren't already in the conversation or the skill has changed.
- Reuse full instructions from a prior Skill result or an inlined slash command. A skill listing or a summary is not enough.`,
		Definition: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"skill": map[string]any{
					"type":        "string",
					"description": "The skill name (e.g., 'commit', 'git:pr', 'pdf')",
				},
				"args": map[string]any{
					"type":        "string",
					"description": "Optional arguments for the skill",
				},
			},
			"required": []string{"skill"},
		},
	}
}
