package overlay

import (
	"fmt"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// ModelChoice describes one selectable provider/model pair with catalog metadata
// matching San's original /model columnar grid.
type ModelChoice struct {
	ProviderID    string
	ProviderName  string
	AuthMethod    string
	ModelID       string
	Display       string
	Description   string
	ContextWindow int
	Effort        string
	Current       bool
}

// ProviderStatus describes one provider row in the Providers tab.
type ProviderStatus struct {
	ID        string
	Name      string
	Connected bool
	Detail    string
}

type modelRow struct {
	isHeader bool
	header   string
	choice   ModelChoice
}

// ModelPicker reproduces San's original /model overlay layout:
// top/bottom hairline rules, "Models" / "Providers" tabs, SurfaceBg search bar,
// provider-grouped columnar model grid (radio mark + aligned name + context
// window + effort), 2-line model description footer, and pagination hints.
type ModelPicker struct {
	tui.Cache
	choices   []ModelChoice
	providers []ProviderStatus
	rows      []modelRow
	activeTab int // 0 = Models, 1 = Providers
	query     []rune
	selected  int
	scrollTop int
	focused   bool
	onPick    func(ModelChoice)
	onCancel  func()
}

func NewModelPicker(choices []ModelChoice, providers []ProviderStatus, onPick func(ModelChoice), onCancel func()) *ModelPicker {
	m := &ModelPicker{
		choices:   choices,
		providers: providers,
		onPick:    onPick,
		onCancel:  onCancel,
	}
	m.rebuildRows()
	return m
}

func (m *ModelPicker) Focused() bool     { return m.focused }
func (m *ModelPicker) SetFocused(f bool) { m.focused = f; m.Invalidate() }

func (m *ModelPicker) rebuildRows() {
	q := strings.ToLower(strings.TrimSpace(string(m.query)))
	var filtered []ModelChoice
	for _, c := range m.choices {
		if q == "" {
			filtered = append(filtered, c)
			continue
		}
		hay := strings.ToLower(c.Display + " " + c.ModelID + " " + c.ProviderName + " " + c.ProviderID + " " + c.Description)
		if strings.Contains(hay, q) {
			filtered = append(filtered, c)
		}
	}

	// Group by provider preserving stable order (active provider first).
	groups := make(map[string][]ModelChoice)
	var groupOrder []string
	activeProvider := ""
	for _, c := range filtered {
		if c.Current {
			activeProvider = c.ProviderID
		}
		if _, ok := groups[c.ProviderID]; !ok {
			groupOrder = append(groupOrder, c.ProviderID)
		}
		groups[c.ProviderID] = append(groups[c.ProviderID], c)
	}
	sort.SliceStable(groupOrder, func(i, j int) bool {
		if groupOrder[i] == activeProvider {
			return true
		}
		if groupOrder[j] == activeProvider {
			return false
		}
		return groupOrder[i] < groupOrder[j]
	})

	m.rows = m.rows[:0]
	currentRowIdx := -1
	firstSelectable := -1
	for _, pid := range groupOrder {
		items := groups[pid]
		header := items[0].ProviderName
		if header == "" {
			header = llm.ProviderDisplayName(llm.ProviderID(pid))
		}
		m.rows = append(m.rows, modelRow{isHeader: true, header: header})
		for _, c := range items {
			idx := len(m.rows)
			if firstSelectable < 0 {
				firstSelectable = idx
			}
			if c.Current && currentRowIdx < 0 {
				currentRowIdx = idx
			}
			m.rows = append(m.rows, modelRow{choice: c})
		}
	}

	if currentRowIdx >= 0 {
		m.selected = currentRowIdx
	} else if firstSelectable >= 0 {
		m.selected = firstSelectable
	} else {
		m.selected = 0
	}
	m.scrollTop = 0
	m.Invalidate()
}

func (m *ModelPicker) moveSelection(step int) {
	if m.activeTab == 1 {
		if len(m.providers) == 0 {
			return
		}
		m.selected = (m.selected + step + len(m.providers)) % len(m.providers)
		m.Invalidate()
		return
	}
	if len(m.rows) == 0 {
		return
	}
	n := len(m.rows)
	for tries := 0; tries < n; tries++ {
		m.selected = (m.selected + step + n) % n
		if !m.rows[m.selected].isHeader {
			m.Invalidate()
			return
		}
	}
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
		m.scrollTop = 0
		if m.activeTab == 0 {
			m.rebuildRows()
		} else {
			m.selected = 0
			m.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyUp:
		m.moveSelection(-1)
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		m.moveSelection(1)
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		if m.activeTab == 0 && m.selected >= 0 && m.selected < len(m.rows) && !m.rows[m.selected].isHeader {
			if m.onPick != nil {
				m.onPick(m.rows[m.selected].choice)
			}
		} else if m.activeTab == 1 && m.selected >= 0 && m.selected < len(m.providers) {
			m.query = []rune(m.providers[m.selected].ID)
			m.activeTab = 0
			m.rebuildRows()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyBackspace:
		if len(m.query) > 0 {
			m.query = m.query[:len(m.query)-1]
			m.rebuildRows()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			m.query = append(m.query, k.Rune)
			m.rebuildRows()
			return tui.KeyResult{Handled: true, Render: true}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if e.WheelDelta < 0 {
			m.moveSelection(-1)
		} else {
			m.moveSelection(1)
		}
		return tui.MouseResult{Handled: true, Render: true}
	}
	return tui.MouseResult{Handled: true}
}

func (m *ModelPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return m.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-4)
		rule := th.Fg(th.Border, strings.Repeat("─", inner))

		// Tab strip matching original San's renderTabs ("Models" / "Providers").
		activePill := th.Style().Fg(th.SelectionFg).Bg(th.Focus).Bold()
		inactiveTab := th.Style().Fg(th.Muted)
		var tabs string
		if m.activeTab == 0 {
			tabs = activePill.Render("  Models  ") + "  " + inactiveTab.Render("  Providers  ")
		} else {
			tabs = inactiveTab.Render("  Models  ") + "  " + activePill.Render("  Providers  ")
		}

		// Search bar matching original San's renderSearchBox (SurfaceBg fill).
		q := string(m.query)
		placeholder := "Type to filter models..."
		if m.activeTab == 1 {
			placeholder = "Type to filter providers..."
		}
		var searchText string
		if q == "" {
			if m.focused {
				searchText = " " + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, placeholder)
			} else {
				searchText = " " + th.Fg(th.Muted, placeholder)
			}
		} else {
			count := ""
			if m.activeTab == 0 {
				filteredCount := 0
				for _, r := range m.rows {
					if !r.isHeader {
						filteredCount++
					}
				}
				count = fmt.Sprintf(" (%d/%d)", filteredCount, len(m.choices))
			}
			if m.focused {
				searchText = " " + th.Fg(th.TextBright, q) + ansi.CursorMarker + ansi.SoftCursor(" ") + th.Fg(th.Muted, count)
			} else {
				searchText = " " + th.Fg(th.TextBright, q) + th.Fg(th.Muted, count)
			}
		}
		searchRow := th.Style().Bg(th.SurfaceBg).Render(ansi.PadRight(searchText, inner))

		// Body height budget: reserve 2 lines for model description + pagination.
		bodyHeight := max(6, min(16, ctx.Viewport.Height-11))
		listLimit := max(3, bodyHeight-3)

		var body []string
		var descLines []string

		if m.activeTab == 0 {
			if len(m.rows) == 0 {
				body = append(body, "  "+th.Fg(th.Muted, "No models match the filter"))
			} else {
				// Compute uniform name column width across visible choices.
				nameColW := 18
				for _, r := range m.rows {
					if !r.isHeader {
						name := r.choice.Display
						if name == "" {
							name = r.choice.ModelID
						}
						if w := ansi.Width(name); w > nameColW {
							nameColW = w
						}
					}
				}
				nameColW = min(nameColW, max(16, inner-24))

				if m.selected < m.scrollTop {
					m.scrollTop = m.selected
				}
				if m.selected >= m.scrollTop+listLimit {
					m.scrollTop = m.selected - listLimit + 1
				}
				if m.scrollTop > 0 && m.rows[m.scrollTop].isHeader == false && m.scrollTop-1 >= 0 && m.rows[m.scrollTop-1].isHeader {
					// Keep provider header visible when landing on its first model.
					if m.selected == m.scrollTop {
						m.scrollTop--
					}
				}

				end := min(len(m.rows), m.scrollTop+listLimit)
				if m.scrollTop > 0 {
					body = append(body, "  "+th.Fg(th.Dim, "↑ more above"))
				}
				for i := m.scrollTop; i < end; i++ {
					row := m.rows[i]
					if row.isHeader {
						body = append(body, th.Style().Fg(th.Muted).Bold().Render(row.header))
						continue
					}
					c := row.choice
					isSel := i == m.selected
					name := c.Display
					if name == "" {
						name = c.ModelID
					}
					paddedName := ansi.PadRight(ansi.Truncate(name, nameColW, "…"), nameColW)

					radio := th.Fg(th.Dim, "○")
					if c.Current {
						radio = th.Fg(th.Focus, "●")
					}
					winStr := formatWindowColumn(c.ContextWindow)
					winStyled := th.Fg(th.Dim, fmt.Sprintf("%5s", winStr))
					if c.ContextWindow == 0 {
						winStyled = th.Fg(th.Warning, "    ⚠")
					}
					effortStr := ""
					if c.Effort != "" && c.Effort != "off" && c.Effort != "none" {
						effortStr = "  " + th.Fg(th.Muted, "("+c.Effort+")")
					}

					var line string
					if isSel {
						prefix := th.Style().Fg(th.Focus).Bold().Render("  ▸ ")
						line = prefix + radio + "  " + th.Style().Fg(th.TextBright).Bold().Render(paddedName) + "  " + winStyled + effortStr
					} else {
						line = "    " + radio + "  " + th.Fg(th.Text, paddedName) + "  " + winStyled + effortStr
					}
					body = append(body, ansi.Truncate(line, inner, "…"))
				}
				if end < len(m.rows) {
					body = append(body, "  "+th.Fg(th.Dim, "↓ more below"))
				}

				// 2-line model description pinned at bottom of body (matching renderModelDescription).
				if m.selected >= 0 && m.selected < len(m.rows) && !m.rows[m.selected].isHeader {
					if desc := strings.TrimSpace(m.rows[m.selected].choice.Description); desc != "" {
						wrapped := ansi.Wrap(th.Fg(th.Muted, desc), max(1, inner-2))
						if len(wrapped) > 2 {
							wrapped = wrapped[:2]
							wrapped[1] = ansi.Truncate(wrapped[1], max(1, inner-3), "…")
						}
						for _, dl := range wrapped {
							descLines = append(descLines, "  "+dl)
						}
					}
				}
			}
		} else {
			if len(m.providers) == 0 {
				body = append(body, "  "+th.Fg(th.Muted, "No providers configured"))
			} else {
				if m.selected < m.scrollTop {
					m.scrollTop = m.selected
				}
				if m.selected >= m.scrollTop+listLimit {
					m.scrollTop = m.selected - listLimit + 1
				}
				end := min(len(m.providers), m.scrollTop+listLimit)
				for i := m.scrollTop; i < end; i++ {
					p := m.providers[i]
					isSel := i == m.selected
					dot := th.Fg(th.Dim, "○")
					status := th.Fg(th.Dim, "not connected")
					if p.Connected {
						dot = th.Fg(th.Success, "●")
						status = th.Fg(th.Success, "connected")
						if p.Detail != "" {
							status += th.Fg(th.Dim, " · "+p.Detail)
						}
					}
					name := p.Name
					if name == "" {
						name = p.ID
					}
					var line string
					if isSel {
						line = th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + "  " + th.Style().Fg(th.TextBright).Bold().Render(name) + "  " + status
					} else {
						line = "  " + dot + "  " + th.Fg(th.Text, name) + "  " + status
					}
					body = append(body, ansi.Truncate(line, inner, "…"))
				}
			}
		}

		// Pad body to keep panel height stable, pinning description at bottom.
		targetBody := bodyHeight - len(descLines)
		for len(body) < targetBody {
			body = append(body, "")
		}
		body = append(body, descLines...)

		hints := th.Fg(th.Muted, "↑/↓ navigate · Tab switch tab · Enter select · Esc close")

		out := make([]string, 0, len(body)+9)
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

func formatWindowColumn(tokens int) string {
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1_000:
		return fmt.Sprintf("%dk", tokens/1_000)
	case tokens > 0:
		return fmt.Sprintf("%d", tokens)
	default:
		return ""
	}
}
