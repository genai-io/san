package chat

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

// Identity colors link a launch to its return; only the status conveys severity.
func backgroundIdentityColor(id string) widgets.AdaptiveColor {
	if id == "" {
		return widgets.CurrentTheme.TextDim
	}
	return memberColor(id, nil)
}

// BackgroundIdentityHex returns the resolved hex color string for a background
// task ID under the active theme so tui-go components (e.g. shell cards) echo
// the exact same identity hue as the completion notice.
func BackgroundIdentityHex(id string) string {
	c := backgroundIdentityColor(id)
	if widgets.IsDarkBackground() {
		return c.Dark
	}
	return c.Light
}

func backgroundLaunchDetail(name string, result ToolResultData, params ToolCallsParams) string {
	if result.IsError || params.ToolCallsExpanded || result.Expanded || result.Decision != nil {
		return ""
	}
	return compactOutcome(name, "Background", params.Width)
}

func renderBackgroundShellCall(toolName, input, taskID string, width int, detail string) string {
	if width <= 0 {
		width = 80
	}
	iconStyle := toolCallStyle.Foreground(backgroundIdentityColor(taskID))
	if detail != "" {
		return renderStyledShellCall(iconStyle, toolCallStyle, toolName, input, width, "●", detail)
	}
	// Expanded, judged, and failed launches keep the command block for the result below.
	command, description := extractBashCommand(input)
	return renderShellCommandBlock(iconStyle, toolCallStyle, toolName, command, description, width, "●", "")
}

func backgroundStatusStyle(status string) lipgloss.Style {
	color := widgets.CurrentTheme.Text
	switch status {
	case "completed", "succeeded":
		color = widgets.CurrentTheme.Success
	case "failed":
		color = widgets.CurrentTheme.Error
	case "interrupted", "timeout", "timed_out":
		color = widgets.CurrentTheme.Warning
	}
	return lipgloss.NewStyle().Foreground(color)
}

func backgroundStatusLabel(status string) string {
	switch status {
	case "completed", "succeeded":
		return "Completed"
	case "failed":
		return "Failed"
	case "stopped", "killed":
		return "Stopped"
	case "interrupted":
		return "Interrupted"
	case "timeout", "timed_out":
		return "Timed out"
	case "":
		return "Updated"
	default:
		return status
	}
}

func (e agentEnvelope) renderTaskNotice(width int, name, description string, color widgets.AdaptiveColor, tintName bool) string {
	if width <= 0 {
		width = 80
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "Background task"
	}
	status := strings.Join(strings.Fields(e.status), " ")
	state := backgroundStatusStyle(e.status).Render(backgroundStatusLabel(status))
	suffix := toolResultStyle.Render(" · ") + state

	outcome := e
	outcome.description = ""
	outcome.status = status
	tail := outcome.summary(width)
	if reason, ok := strings.CutPrefix(tail, status); ok && status != "" && reason != "" {
		// On failures, keep identity and genuine diagnostics before task prose.
		room := max(0, width-widgets.ToolIconWidth-ansi.StringWidth(suffix))
		nameBudget := min(ansi.StringWidth(name), room/2)
		suffix += toolCallStyle.Render(ansi.Truncate(reason, max(0, room-nameBudget), "…"))
	}

	identity := lipgloss.NewStyle().Foreground(color)
	budget := width - widgets.ToolIconWidth - ansi.StringWidth(suffix)
	if budget <= 0 {
		line := identity.Render("● ") + state
		if ansi.StringWidth(line) > width {
			line = state
		}
		return ansi.Truncate(line, max(1, width), "…") + "\n"
	}
	nameStyle := toolCallStyle
	if tintName {
		nameStyle = identity
	}
	label := nameStyle.Render(ansi.Truncate(name, budget, "…"))
	description = strings.Join(strings.Fields(description), " ")
	if room := budget - ansi.StringWidth(name) - 2; description != "" && room > 0 {
		label += toolResultStyle.Render(": " + ansi.Truncate(description, room, "…"))
	}
	line := identity.Render("●") + " " + label + suffix
	return ansi.Truncate(line, max(1, width), "…") + "\n"
}
