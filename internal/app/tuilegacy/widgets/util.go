// Package widgets provides utility functions and styles used across UI packages.
package widgets

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/infra/secret"
)

func FuzzyMatch(str, pattern string) bool {
	for _, r := range pattern {
		var found bool
		_, str, found = strings.Cut(str, string(r))
		if !found {
			return false
		}
	}
	return true
}

func CalculateToolBoxWidth(screenWidth int) int {
	boxWidth := screenWidth * 80 / 100
	return max(60, boxWidth)
}

// TruncateText shortens text to at most maxLen display columns, ending in "…"
// when it cuts, so wide glyphs never overflow the slot. maxLen <= 0 returns
// text unchanged.
func TruncateText(text string, maxLen int) string {
	if maxLen <= 0 {
		return text
	}
	return ansi.Truncate(text, maxLen, "…")
}

// TruncateKeepEnd trims text to maxLen display columns keeping its tail, with
// a leading ellipsis — the mirror of TruncateText, for values whose end
// identifies them (a path's filename, a long id). Measured in columns and cut
// on rune boundaries, so CJK neither overflows the slot nor splits.
func TruncateKeepEnd(text string, maxLen int) string {
	if maxLen <= 0 || lipgloss.Width(text) <= maxLen {
		return text
	}
	if maxLen == 1 {
		return "…"
	}
	budget := maxLen - 1
	runes := []rune(text)
	width := 0
	i := len(runes)
	for i > 0 {
		rw := lipgloss.Width(string(runes[i-1]))
		if width+rw > budget {
			break
		}
		width += rw
		i--
	}
	return "…" + string(runes[i:])
}

func ShortenPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	home = filepath.Clean(home)
	clean := filepath.Clean(path)
	if clean == home {
		return "~"
	}
	prefix := home + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return "~" + string(filepath.Separator) + strings.TrimPrefix(clean, prefix)
	}
	return path
}

func ShortenPathForProject(path, cwd string) string {
	if after, ok := strings.CutPrefix(path, cwd); ok {
		rel := after
		rel = strings.TrimPrefix(rel, "/")
		if rel != "" {
			return rel
		}
	}
	return ShortenPath(path)
}

// RenderSelectableRow renders a list row, prefixing the focused one with the
// FocusBar (the label aligns at the same column as unselected rows).
func RenderSelectableRow(line string, isSelected bool) string {
	if isSelected {
		return "  " + FocusBarStyle().Render(FocusBar) + " " + SelectorSelectedLabelStyle().Render(line)
	}
	return SelectorItemStyle().Render("  " + line)
}

// RenderPanelRow is RenderSelectableRow for the expansive full-screen panels
// (skills, agents): both variants right-pad to width so the row edges line up
// with the panel separators, and the focused row gets the FocusBar.
func RenderPanelRow(line string, isSelected bool, width int) string {
	if isSelected {
		bar := FocusBarStyle().Render(FocusBar)
		label := SelectorSelectedLabelStyle().Width(max(1, width-1)).Render(" " + line)
		return bar + label
	}
	return SelectorItemLabelStyle().Width(width).Render("  " + line)
}

// AlignedRowMinGap is the minimum spacing kept between the name and info
// columns, so names longer than colWidth never collide with the info column.
const AlignedRowMinGap = 2

// FormatAlignedRow formats "icon  name<padding>info" with name padded to
// colWidth and always separated from info by at least AlignedRowMinGap spaces.
func FormatAlignedRow(icon, name string, colWidth int, info string) string {
	gap := max(
		// display width, ANSI/Unicode safe
		colWidth-lipgloss.Width(name), AlignedRowMinGap)
	return fmt.Sprintf("%s  %s%s%s", icon, name, strings.Repeat(" ", gap), info)
}

// RenderEnvVarStatus returns a styled "ENVVAR ✓" or "ENVVAR ✗" indicator.
func RenderEnvVarStatus(envVar string) string {
	if envVar == "" {
		return ""
	}
	// The env-var name is secondary reference info (kept dim); the check mark
	// carries the signal — green ✓ when configured, dim ✗ when not.
	name := DimStyle().Render(envVar)
	if secret.Resolve(envVar) != "" {
		return name + " " + SelectorStatusConnected().Render("✓")
	}
	return name + " " + SelectorStatusNone().Render("✗")
}
