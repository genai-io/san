package chat

import (
	"maps"
	"strings"

	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/tui-go"
)

// AgentEnvelope renders an inbound background-task completion or subagent
// message envelope using San's canonical Bubble Tea identity-colored notice
// layout (e.g. "● Run go version · Completed"), supporting Ctrl+O expansion.
type AgentEnvelope struct {
	tui.Cache
	content    string
	expanded   bool
	identities map[string]oldchat.AgentDisplay
	colors     map[string]string
	md         *oldchat.MDRenderer
	mdWidth    int
}

func NewAgentEnvelope(content string, identities map[string]oldchat.AgentDisplay, colors map[string]string) *AgentEnvelope {
	return &AgentEnvelope{
		content:    content,
		identities: maps.Clone(identities),
		colors:     maps.Clone(colors),
	}
}

func (a *AgentEnvelope) SetExpanded(expanded bool) {
	if a.expanded == expanded {
		return
	}
	a.expanded = expanded
	a.Invalidate()
}

func (a *AgentEnvelope) SetAgentContext(identities map[string]oldchat.AgentDisplay, colors map[string]string) {
	a.identities = maps.Clone(identities)
	a.colors = maps.Clone(colors)
	a.Invalidate()
}

func (a *AgentEnvelope) mdRenderer(width int) *oldchat.MDRenderer {
	if a.md == nil || a.mdWidth != width {
		a.md = oldchat.NewMDRenderer(width)
		a.mdWidth = width
	}
	return a.md
}

func (a *AgentEnvelope) Render(ctx tui.RenderContext, width int) tui.Lines {
	return a.Cache.Render(ctx, width, func(cols int) []string {
		if cols <= 0 {
			cols = 80
		}
		th := ctx.ThemeOrDefault()
		syncWidgetsTheme(th)

		rendered := oldchat.RenderAgentEnvelope(a.content, oldchat.RenderContext{
			Width:           cols,
			AgentIdentities: a.identities,
			AgentColors:     a.colors,
			MDRenderer:      a.mdRenderer(cols),
		}, a.expanded)
		rendered = strings.TrimRight(rendered, "\n")
		if rendered == "" {
			return []string{}
		}
		rows := strings.Split(rendered, "\n")
		rows = append(rows, "")
		return rows
	})
}
