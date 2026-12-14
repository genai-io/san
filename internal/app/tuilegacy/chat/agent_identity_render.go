package chat

import (
	"strings"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

func shortAgentDisplayID(id string) string {
	if len(id) > 12 {
		return id[:4] + "…" + id[len(id)-4:]
	}
	return id
}

func agentIdentityColor(identity AgentDisplay, configured map[string]string) widgets.AdaptiveColor {
	if color := configured[strings.ToLower(identity.Name)]; color != "" {
		return agentColor(color)
	}
	return memberPalette[max(0, identity.ColorKey)%len(memberPalette)]
}

func renderAgentMessageLine(icon, dir, id, subject string, width int, identities map[string]AgentDisplay, configured map[string]string, members map[string]int, notes ...string) string {
	if identity, ok := identities[id]; ok {
		return renderIdentityMessageLine(icon, dir, AgentDisplayName(identity, identities), subject, width, agentIdentityColor(identity, configured), notes...)
	}
	if _, member := members[id]; member || id == "main" {
		return renderMemberLine(icon, dir, id, subject, width, members, notes...)
	}
	return renderIdentityMessageLine(icon, dir, shortAgentDisplayID(id), subject, width, memberColor(id, members), notes...)
}
