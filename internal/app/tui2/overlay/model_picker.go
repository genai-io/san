package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// ModelChoice describes one selectable provider/model pair.
type ModelChoice struct {
	ProviderID  string
	AuthMethod  string
	ModelID     string
	Display     string
	Description string
	Current     bool
}

// ModelPicker preserves San's original /model selector layout: top/bottom
// hairline rules, tab header ("Models N" / "Providers M"), SurfaceBg search
// input with hardware IME cursor, provider-grouped model rows, model
// description footer, and dim key hints.
type ModelPicker struct {
	tui.Cache
	choices   []ModelChoice
	filtered  []ModelChoice
	providers []string
	activeTab int // 0 = Models, 1 = Providers
	query     []rune
	selected  int
	scrollTop int
	focused   bool
	onPick    func(ModelChoice)
	onCancel  func()
}

func NewModelPicker(choices []ModelChoice, onPick func(ModelChoice), onCancel func()) *ModelPicker {
	seen := make(map[string]bool)
	var providers []string
	for _, c := range choices {
		if !seen[c.ProviderID] {
			seen[c.ProviderID] = true
			providers = append(providers, c.ProviderID)
		}
	}
	m := &ModelPicker{
		choices:   choices,
		providers: providers,
		onPick:    onPick,
		onCancel:  onCancel,
	}
	m.applyFilter()
	return m
}

func (m *ModelPicker) Focused() bool     { return m.focused }
func (m *ModelPicker) SetFocused(f bool) { m.focused = f; m.Invalidate() }

func (m *ModelPicker) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	if q == "" {
		m.filtered = m.choices
	} else {
		out := make([]ModelChoice, 0, len(m.choices))
		for _, c := range m.choices {
			hay := strings.ToLower(c.Display + " " + c.ModelID + " " + c.ProviderID + " " + c.Description)
			if strings.Contains(hay, q) {
				out = append(out, c)
			}
		}
		m.filtered = out
	}
	if m.selected >= len(m.filtered) {
		m.selected = max(0, len(m.filtered)-1)
	}
	m.scrollTop = 0
	m.Invalidate()
}

func (m *ModelPicker) itemCount() int {
	if m.activeTab == 1 {
		return len(m.providers)
	}
	return len(m.filtered)
}

func (m *ModelPicker) HandleKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyEscape:
		if m.onCancel != nil {
			m.onCancel()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		m.activeTab = (m.activeTab + 1) % 2
		m.selected = 0
		m.scrollTop = 0
		m.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		if n := m.itemCount(); n > 0 {
			m.selected = (m.selected - 1 + n) % n
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		if n := m.itemCount(); n > 0 {
			m.selected = (m.selected + 1) % n
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		if m.activeTab == 0 && m.selected >= 0 && m.selected < len(m.filtered) {
			if m.onPick != nil {
				m.onPick(m.filtered[m.selected])
			}
		} else if m.activeTab == 1 && m.selected >= 0 && m.selected < len(m.providers) {
			// Filter Models tab by the selected provider.
			m.query = []rune(m.providers[m.selected])
			m.activeTab = 0
			m.applyFilter()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if len(m.query) > 0 {
			m.query = m.query[:len(m.query)-1]
			m.applyFilter()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.query = append(m.query, k.Rune)
			m.applyFilter()
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		n := m.itemCount()
		if n > 0 {
			if e.WheelDelta < 0 {
				m.selected = max(0, m.selected-1)
			} else {
				m.selected = min(n-1, m.selected+1)
			}
			m.Invalidate()
			return tui.MouseResult{Handled: true, Render: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return m.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-4)
		rule := th.Fg(th.Border, strings.Repeat("─", inner))

		// Tab strip matching San's widgets.RenderPanelTabs.
		activePill := th.Style().Fg(th.SelectionFg).Bg(th.Focus).Bold()
		inactiveTab := th.Style().Fg(th.Muted)
		modelsLabel := fmt.Sprintf("  Models %d  ", len(m.choices))
		providersLabel := fmt.Sprintf("  Providers %d  ", len(m.providers))
		var tabs string
		if m.activeTab == 0 {
			tabs = activePill.Render(modelsLabel) + "  " + inactiveTab.Render(providersLabel)
		} else {
			tabs = inactiveTab.Render(modelsLabel) + "  " + activePill.Render(providersLabel)
		}

		// Search box matching San's widgets.RenderSearchBox (SurfaceBg fill).
		q := string(m.query)
		var searchText string
		if q == "" {
			if m.focused {
				searchText = " " + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, "Type to filter models…")
			} else {
				searchText = " " + th.Fg(th.Muted, "Type to filter models…")
			}
		} else {
			count := fmt.Sprintf(" (%d/%d)", len(m.filtered), len(m.choices))
			if m.focused {
				searchText = " " + th.Fg(th.TextBright, q) + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, count)
			} else {
				searchText = " " + th.Fg(th.TextBright, q) + th.Fg(th.Muted, count)
			}
		}
		searchRow := th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(searchText, inner))

		// Body rows (windowed cleanly to viewport height).
		maxRows := max(4, min(12, ctx.Viewport.Height-11))
		if m.selected < m.scrollTop {
			m.scrollTop = m.selected
		}
		if m.selected >= m.scrollTop+maxRows {
			m.scrollTop = m.selected - maxRows + 1
		}

		var body []string
		if m.activeTab == 0 {
			if len(m.filtered) == 0 {
				body = append(body, "  "+th.Fg(th.Muted, "No models match the filter"))
			} else {
				end := min(len(m.filtered), m.scrollTop+maxRows)
				for i := m.scrollTop; i < end; i++ {
					c := m.filtered[i]
					name := c.Display
					if name == "" {
						name = c.ModelID
					}
					prefix := "  "
					if i == m.selected {
						prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ")
					}
					badge := ""
					if c.Current {
						badge = " " + th.Fg(th.Success, "● current")
					}
					left := prefix
					if i == m.selected {
						left += th.Style().Fg(th.TextBright).Bold().Render(name)
					} else {
						left += th.Fg(th.Text, name)
					}
					left += badge
					right := th.Fg(th.Dim, c.ProviderID)
					gap := max(2, inner-ansi.Width(left)-ansi.Width(right))
					row := ansi.Truncate(left+strings.Repeat(" ", gap)+right, inner, "…")
					body = append(body, row)
				}
			}
		} else {
			end := min(len(m.providers), m.scrollTop+maxRows)
			for i := m.scrollTop; i < end; i++ {
				p := m.providers[i]
				prefix := "  "
				if i == m.selected {
					prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ")
				}
				label := th.Fg(th.Text, p)
				if i == m.selected {
					label = th.Style().Fg(th.TextBright).Bold().Render(p)
				}
				body = append(body, prefix+label+th.Fg(th.Muted, "  ·  Enter to filter models"))
			}
		}

		// Pad body to keep panel height stable when filtering.
		for len(body) < maxRows {
			body = append(body, "")
		}

		hints := th.Fg(th.Muted, "↑/↓ navigate · Tab switch tab · Enter select · Esc close")

		// Assemble inside San's clean padded panel (opaque SurfaceBg framing kept subtle).
		out := make([]string, 0, len(body)+10)
		pad := "  "
		out = append(out, pad+rule)
		out = append(out, pad+tabs)
		out = append(out, "")
		out = append(out, pad+searchRow)
		out = append(out, "")
		for _, b := range body {
			out = append(out, pad+ansi.PadRight(b, inner))
		}
		out = append(out, "")
		out = append(out, pad+rule)
		out = append(out, pad+ansi.Truncate(hints, inner, "…"))
		return out
	})
}
