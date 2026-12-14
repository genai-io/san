package input

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
)

func pendingImageStyle() lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(widgets.CurrentTheme.Primary)
}

func selectedImageStyle() lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(widgets.CurrentTheme.TextBright).
		Background(widgets.CurrentTheme.Primary).
		Bold(true)
}

// RenderTextarea renders the textarea with styled inline image tokens.
func (m *Model) RenderTextarea() string {
	view := strings.TrimRight(m.Textarea.View(), " ")
	if len(m.Images.Pending) == 0 {
		return view
	}

	selectedPendingIdx := -1
	if match, ok := m.SelectedImageMatch(); ok {
		selectedPendingIdx = match.PendingIdx
	}

	for _, match := range m.PendingImageMatches() {
		style := pendingImageStyle()
		if match.PendingIdx == selectedPendingIdx {
			style = selectedImageStyle()
		}
		view = strings.Replace(view, match.Label, style.Render(match.Label), 1)
	}

	return view
}
