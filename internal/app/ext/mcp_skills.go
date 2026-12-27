package ext

import (
	"context"
	"time"

	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/skill"
)

const mcpSkillFetchTimeout = 15 * time.Second

// SyncMCPSkills bridges SEP-2640 skills advertised by connected MCP servers
// into the skill registry as ScopeMCP entries (namespaced as <server>:<name>,
// active by default via the skills-directory reminder, lazily verified via
// SHA-256 on invocation). Returns true if the effective MCP skill set changed.
func SyncMCPSkills(servers *mcp.ServerSet, skills *skill.Registry) bool {
	if skills == nil {
		return false
	}
	if servers == nil {
		return skills.SyncMCPSkills(nil)
	}
	raw := servers.Skills()
	converted := make([]*skill.Skill, 0, len(raw))
	for _, entry := range raw {
		serverName := entry.Server
		mcpSkill := entry.MCPSkill
		var refs []string
		for _, r := range mcpSkill.Resources {
			if r.URI != "" && r.URI != mcpSkill.URI {
				refs = append(refs, r.URI)
			}
		}
		converted = append(converted, &skill.Skill{
			Name:         mcpSkill.Name,
			Namespace:    serverName,
			Description:  mcpSkill.Description,
			AllowedTools: append([]string(nil), mcpSkill.AllowedTools...),
			ArgumentHint: mcpSkill.ArgumentHint,
			Origin:       "mcp:" + serverName,
			Scope:        skill.ScopeMCP,
			ResourceURIs: refs,
			LoadInstructions: func(ctx context.Context) (string, error) {
				if ctx == nil {
					ctx = context.Background()
				}
				fetchCtx, cancel := context.WithTimeout(ctx, mcpSkillFetchTimeout)
				defer cancel()
				return servers.ReadSkillInstructions(fetchCtx, serverName, mcpSkill)
			},
		})
	}
	return skills.SyncMCPSkills(converted)
}
