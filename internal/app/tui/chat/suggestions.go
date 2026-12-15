package chat

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// CommandSuggestion is one candidate shown above the composer when typing "/"
// or "@file" path references.
type CommandSuggestion struct {
	Name        string
	Description string
	Insert      string // optional full composer replacement text (defaults to Name)
	KeepEditing bool   // when true, Enter inserts the candidate without submitting
}

// Suggestions renders San's upward-growing slash command candidate list right
// above the composer's top separator so opening candidates never moves input.
type Suggestions struct {
	tui.Cache
	items    []CommandSuggestion
	selected int
}

func NewSuggestions() *Suggestions { return &Suggestions{} }

func (s *Suggestions) Visible() bool { return len(s.items) > 0 }

func (s *Suggestions) SetItems(items []CommandSuggestion) {
	s.items = items
	if s.selected >= len(items) {
		s.selected = 0
	}
	s.Invalidate()
}

func (s *Suggestions) Clear() {
	if len(s.items) == 0 {
		return
	}
	s.items = nil
	s.selected = 0
	s.Invalidate()
}

func (s *Suggestions) Move(delta int) {
	if len(s.items) == 0 {
		return
	}
	s.selected = (s.selected + delta + len(s.items)) % len(s.items)
	s.Invalidate()
}

func (s *Suggestions) Selected() (CommandSuggestion, bool) {
	if s.selected < 0 || s.selected >= len(s.items) {
		return CommandSuggestion{}, false
	}
	return s.items[s.selected], true
}

func (s *Suggestions) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.Cache.Render(ctx, width, func(cols int) []string {
		if len(s.items) == 0 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()
		const maxVisible = 6
		start := 0
		if s.selected >= maxVisible {
			start = s.selected - maxVisible + 1
		}
		end := min(len(s.items), start+maxVisible)
		visible := s.items[start:end]
		effectiveW := max(1, cols-1)

		maxName := 0
		for _, it := range visible {
			if w := ansi.Width(it.Name); w > maxName {
				maxName = w
			}
		}

		out := make([]string, 0, len(visible))
		for offset, it := range visible {
			i := start + offset
			pad := strings.Repeat(" ", max(2, maxName-ansi.Width(it.Name)+2))
			var row string
			if i == s.selected {
				prefix := th.Style().Fg(th.Focus).Bold().Render("▸ ")
				name := th.Style().Fg(th.TextBright).Bold().Render(it.Name)
				row = prefix + name + pad + th.Fg(th.Muted, it.Description)
			} else {
				row = "  " + th.Fg(th.Text, it.Name) + pad + th.Fg(th.Dim, it.Description)
			}
			out = append(out, ansi.Truncate(row, effectiveW, "…"))
		}
		return out
	})
}
