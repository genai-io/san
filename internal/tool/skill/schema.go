package skill

import "github.com/genai-io/san/internal/core"

// Schema returns the model-facing tool definition for Skill.
func (t *SkillTool) Schema() core.ToolSchema {
	return core.ToolSchema{
		Name: "Skill",
		Description: `Load a skill's instructions by exact name from the skills directory.

When a skill applies, follow its instructions before acting unless the user explicitly opts out.
Reuse the full instructions already in context. Call Skill only if they are missing,
known to have changed, or the user asks to reload.`,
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
