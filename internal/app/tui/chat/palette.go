package chat

import (
	"hash/fnv"
	"strings"

	"github.com/genai-io/tui-go/theme"
)

// San's canonical palette mirrored across dark and light modes so tui
// preserves San's exact visual identity.

// DarkTheme returns San's canonical dark theme palette.
func DarkTheme() *theme.Theme {
	return &theme.Theme{
		Name:           "dark",
		Appearance:     theme.AppearanceDark,
		Profile:        theme.DetectProfile(),
		Version:        1,
		Text:           theme.Hex("#D8E2F0"),
		TextBright:     theme.Hex("#EDF3FA"),
		Muted:          theme.Hex("#9AAEC4"),
		Dim:            theme.Hex("#64748B"),
		Accent:         theme.Hex("#8BB8FF"),
		Focus:          theme.Hex("#80A8F1"),
		Success:        theme.Hex("#86D9A3"),
		Warning:        theme.Hex("#E8BD70"),
		Error:          theme.Hex("#F59B9B"),
		Border:         theme.Hex("#30445E"),
		BorderFocus:    theme.Hex("#80A8F1"),
		SurfaceBg:      theme.Hex("#142035"),
		SelectionBg:    theme.Hex("#30445E"),
		SelectionFg:    theme.Hex("#EDF3FA"),
		ScrollbarTrack: theme.Hex("#30445E"),
		ScrollbarThumb: theme.Hex("#9AAEC4"),
	}
}

// LightTheme returns San's canonical light theme palette.
func LightTheme() *theme.Theme {
	return &theme.Theme{
		Name:           "light",
		Appearance:     theme.AppearanceLight,
		Profile:        theme.DetectProfile(),
		Version:        2,
		Text:           theme.Hex("#1F2937"),
		TextBright:     theme.Hex("#111827"),
		Muted:          theme.Hex("#57606A"),
		Dim:            theme.Hex("#64748B"),
		Accent:         theme.Hex("#475569"),
		Focus:          theme.Hex("#305C9F"),
		Success:        theme.Hex("#15803D"),
		Warning:        theme.Hex("#9A6700"),
		Error:          theme.Hex("#B91C1C"),
		Border:         theme.Hex("#CFD8E3"),
		BorderFocus:    theme.Hex("#305C9F"),
		SurfaceBg:      theme.Hex("#F1F5F9"),
		SelectionBg:    theme.Hex("#DBEAFE"),
		SelectionFg:    theme.Hex("#111827"),
		ScrollbarTrack: theme.Hex("#CFD8E3"),
		ScrollbarThumb: theme.Hex("#64748B"),
	}
}

// yoloColor returns San's violet YOLO mode color (distinct from Error red).
func yoloColor(th *theme.Theme) theme.Color {
	if isLight(th) {
		return theme.Hex("#6D28D9")
	}
	return theme.Hex("#C4B5FD")
}

// statusModelColor returns the calm neutral ink for the status bar's model
// name — quieter than body Text so the footer recedes behind the composer,
// yet half a step crisper than Dim telemetry so the active model is easy to
// locate at a glance.
func statusModelColor(th *theme.Theme) theme.Color {
	if isLight(th) {
		return theme.Hex("#3B4454")
	}
	return theme.Hex("#9AAEC4")
}

// separatorColor returns San's neutral composer horizontal rule color.
func separatorColor(th *theme.Theme) theme.Color {
	if isLight(th) {
		return theme.Hex("#A1A1AA")
	}
	return theme.Hex("#71717A")
}

// errorSurfaceBg returns a subtle error surface tint for failed shell cards.
func errorSurfaceBg(th *theme.Theme) theme.Color {
	if isLight(th) {
		return theme.Hex("#FEF2F2")
	}
	return theme.Hex("#2D181E")
}

// textDisabledColor returns San's disabled/free-space muted gray.
func textDisabledColor(th *theme.Theme) theme.Color {
	return adaptiveHex(th, "#64748B", "#8A96A5")
}

// logoColors returns the three-tier Daoist emblem hues (begonia rose -> wisteria -> Focus blue).
func logoColors(th *theme.Theme) [3]theme.Color {
	if isLight(th) {
		return [3]theme.Color{
			theme.Hex("#C94E78"),
			theme.Hex("#7A4CE0"),
			th.Focus,
		}
	}
	focus := theme.Hex("#80A8F1")
	if th != nil {
		focus = th.Focus
	}
	return [3]theme.Color{
		theme.Hex("#F29CB8"),
		theme.Hex("#BC9DF9"),
		focus,
	}
}

// AgentDisplay is UI-only identity metadata. ColorKey is a theme-independent
// palette slot assigned when the agent is launched.
type AgentDisplay struct {
	ID, Name string
	ColorKey int
}

// AgentDisplayName disambiguates equal agent names without treating names as routes.
func AgentDisplayName(d AgentDisplay, identities map[string]AgentDisplay) string {
	name := strings.Join(strings.Fields(d.Name), " ")
	if name == "" {
		return shortAgentDisplayID(d.ID)
	}
	for _, other := range identities {
		if other.ID != d.ID && other.ID != "" && strings.EqualFold(strings.Join(strings.Fields(other.Name), " "), name) {
			return name + " · " + shortAgentDisplayID(d.ID)
		}
	}
	return name
}

func shortAgentDisplayID(id string) string {
	runes := []rune(id)
	if len(runes) > 12 {
		return string(runes[:4]) + "…" + string(runes[len(runes)-4:])
	}
	return id
}

type colorPair struct{ dark, light string }

// memberPalette distinguishes group members and background tasks across light
// and dark themes; red is reserved for errors.
var memberPalette = []colorPair{
	{dark: "#93C5FD", light: "#1D4ED8"}, // blue
	{dark: "#F0ABFC", light: "#A21CAF"}, // magenta
	{dark: "#5EEAD4", light: "#0F766E"}, // teal
	{dark: "#FCD34D", light: "#B45309"}, // amber
	{dark: "#C4B5FD", light: "#6D28D9"}, // violet
	{dark: "#67E8F9", light: "#0E7490"}, // cyan
}

func resolveColorPair(th *theme.Theme, p colorPair) theme.Color {
	if isLight(th) {
		return theme.Hex(p.light)
	}
	return theme.Hex(p.dark)
}

func memberColorPair(name string, colors map[string]int) colorPair {
	if i, ok := colors[name]; ok {
		return memberPalette[max(0, i)%len(memberPalette)]
	}
	h := fnv.New32a()
	h.Write([]byte(name))
	return memberPalette[h.Sum32()%uint32(len(memberPalette))]
}

func memberColor(th *theme.Theme, name string, colors map[string]int) theme.Color {
	return resolveColorPair(th, memberColorPair(name, colors))
}

func agentColor(th *theme.Theme, color string) theme.Color {
	if th == nil {
		th = DarkTheme()
	}
	trimmed := strings.TrimSpace(color)
	switch strings.ToLower(trimmed) {
	case "blue":
		return th.Focus
	case "yellow":
		return th.Warning
	case "gray", "grey":
		return th.Muted
	case "accent":
		return th.Accent
	case "ai":
		return th.Muted
	case "green", "":
		return th.Success
	default:
		if strings.HasPrefix(trimmed, "#") {
			if c := theme.Hex(trimmed); c.Set {
				return c
			}
		}
		return th.Success
	}
}

func agentIdentityColor(th *theme.Theme, identity AgentDisplay, configured map[string]string) theme.Color {
	if color := configured[strings.ToLower(identity.Name)]; color != "" {
		return agentColor(th, color)
	}
	return resolveColorPair(th, memberPalette[max(0, identity.ColorKey)%len(memberPalette)])
}

func backgroundIdentityColor(th *theme.Theme, id string) theme.Color {
	if th == nil {
		th = DarkTheme()
	}
	if id == "" {
		return th.Dim
	}
	return memberColor(th, id, nil)
}

// BackgroundIdentityHex returns the resolved hex color string for a background
// task ID under th so launch cards and completion notices share one identity hue.
func BackgroundIdentityHex(th *theme.Theme, id string) string {
	if id == "" {
		if isLight(th) {
			return "#57606A"
		}
		return "#9AAEC4"
	}
	p := memberColorPair(id, nil)
	if isLight(th) {
		return p.light
	}
	return p.dark
}

// isRoutineStopReason recognizes cancellation boilerplate that adds no
// diagnostic value beside a stopped status.
func isRoutineStopReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "context canceled", "context cancelled", "stopped before completion", "task stopped", "user stopped", "stopped by user":
		return true
	default:
		return false
	}
}

// flowLabel renders a neutral Flow heading ("Flow" or "Flow · <title>").
func flowLabel(th *theme.Theme, title string) string {
	if th == nil {
		th = DarkTheme()
	}
	label := th.Style().Fg(th.Text).Bold().Render("Flow")
	if title != "" {
		label += th.Fg(th.Text, " · "+title)
	}
	return label
}
