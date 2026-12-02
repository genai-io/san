package widgets

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// Cursor is the two-column lead of a list row: the FocusBar and a space on
// the focused row, two spaces otherwise. Every selectable surface uses it so
// focus reads the same everywhere.
func Cursor(focused bool) string {
	if focused {
		return FocusBarStyle().Render(FocusBar) + " "
	}
	return "  "
}

// RadioMark is the single-choice indicator: ● for the chosen option, ○ for
// the rest. Multi-select lists keep [ ] / [x] checkboxes instead.
func RadioMark(chosen bool) string {
	if chosen {
		return lipgloss.NewStyle().Foreground(CurrentTheme.Focus).Render("●")
	}
	return lipgloss.NewStyle().Foreground(CurrentTheme.TextDim).Render("○")
}

// ToolDisplayName turns registry tool names into what a reader recognizes:
// MCP tools ("mcp__codegraph__explore") become "codegraph · explore"; other
// names pass through.
func ToolDisplayName(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server == "" || tool == "" {
		return name
	}
	return server + " · " + tool
}

// IsMCPToolName reports whether name follows the mcp__<server>__<tool> form.
func IsMCPToolName(name string) bool {
	return ToolDisplayName(name) != name
}
