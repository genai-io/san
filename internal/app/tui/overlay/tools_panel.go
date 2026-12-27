package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// ToolState represents the unified three-state exposure of any built-in or MCP tool.
type ToolState int

const (
	ToolStateDirect ToolState = iota
	ToolStateDeferred
	ToolStateOff
)

// ToolEntry is one row on the Tools tab of ToolsPanel.
type ToolEntry struct {
	ID          string
	Name        string
	Source      string
	StateLabel  string
	Tokens      string
	Pending     bool
	Description string
	State       ToolState
	IsMCP       bool
	Pinned      bool
}

// ToolPolicyItem is one adjustable row on the Policy tab of ToolsPanel.
type ToolPolicyItem struct {
	ID          string
	Label       string
	Value       string
	Description string
	Indented    bool
}

// ToolsData is the snapshot rendered by ToolsPanel.
type ToolsData struct {
	ToolsTagline  string
	PolicyTagline string
	Tools         []ToolEntry
	Policy        []ToolPolicyItem
}

// ToolsCallbacks handles actions from ToolsPanel.
type ToolsCallbacks struct {
	OnStepTool   func(entry ToolEntry, dir int)
	OnStepPolicy func(id string, dir int)
	OnCancel     func()
}

// ToolsPanel is San's /tools overlay with two tabs:
//   - Tab 0 ("Tools"): built-in and MCP tools with unified 3-state exposure
//   - Tab 1 ("Policy"): loading and execution policy (MCP auto-defer, proxy/promote, ToolScript)
type ToolsPanel struct {
	tui.Node
	data         ToolsData
	cb           ToolsCallbacks
	activeTab    int
	query        []rune
	filteredTool []ToolEntry
	toolSel      int
	toolScroll   int
	policySel    int
	policyScroll int
	focused      bool

	statusText string
	statusErr  bool
	statusGen  uint64

	tabSpans    []tabSpan
	tabRowY     int
	firstRowY   int
	visibleRows int
}

var toolsPanelTabs = []string{"Tools", "Policy"}

func NewToolsPanel(data ToolsData, cb ToolsCallbacks) *ToolsPanel {
	p := &ToolsPanel{
		data: data,
		cb:   cb,
	}
	p.applyToolFilter()
	p.clampSelections()
	return p
}

func (p *ToolsPanel) Focused() bool     { return p.focused }
func (p *ToolsPanel) SetFocused(f bool) { p.focused = f; p.Changed() }
func (p *ToolsPanel) ActiveTab() int    { return p.activeTab }

// Reload replaces the panel snapshot while preserving tab, query, and safe cursor bounds.
func (p *ToolsPanel) Reload(data ToolsData) {
	var prevToolID, prevPolicyID string
	if p.activeTab == 0 && p.toolSel >= 0 && p.toolSel < len(p.filteredTool) {
		prevToolID = p.filteredTool[p.toolSel].ID
	}
	if p.activeTab == 1 && p.policySel >= 0 && p.policySel < len(p.data.Policy) {
		prevPolicyID = p.data.Policy[p.policySel].ID
	}
	p.data = data
	p.applyToolFilter()
	if prevToolID != "" {
		for i, t := range p.filteredTool {
			if t.ID == prevToolID {
				p.toolSel = i
				break
			}
		}
	}
	if prevPolicyID != "" {
		found := false
		for i, item := range p.data.Policy {
			if item.ID == prevPolicyID {
				p.policySel = i
				found = true
				break
			}
		}
		if !found {
			p.policySel = 0
		}
	}
	p.clampSelections()
	p.Changed()
}

func (p *ToolsPanel) SetStatus(text string, isErr bool) {
	p.statusGen++
	p.statusText = text
	p.statusErr = isErr
	p.Changed()
}

func (p *ToolsPanel) StatusGen() uint64 { return p.statusGen }

func (p *ToolsPanel) ClearStatus() {
	if p.statusText == "" && !p.statusErr {
		return
	}
	p.statusGen++
	p.statusText = ""
	p.statusErr = false
	p.Changed()
}

func (p *ToolsPanel) ClearStatusIfGen(gen uint64) {
	if p.statusGen != gen {
		return
	}
	p.ClearStatus()
}

func (p *ToolsPanel) clearStatusSilent() {
	if p.statusText != "" || p.statusErr {
		p.statusGen++
		p.statusText = ""
		p.statusErr = false
	}
}

func (p *ToolsPanel) applyToolFilter() {
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	if q == "" {
		p.filteredTool = append(p.filteredTool[:0], p.data.Tools...)
		return
	}
	out := p.filteredTool[:0]
	for _, t := range p.data.Tools {
		if strings.Contains(strings.ToLower(t.Name), q) ||
			strings.Contains(strings.ToLower(t.Source), q) ||
			strings.Contains(strings.ToLower(t.StateLabel), q) ||
			strings.Contains(strings.ToLower(t.Description), q) {
			out = append(out, t)
		}
	}
	p.filteredTool = out
}

func (p *ToolsPanel) clampSelections() {
	if len(p.filteredTool) == 0 {
		p.toolSel = 0
		p.toolScroll = 0
	} else {
		p.toolSel = max(0, min(p.toolSel, len(p.filteredTool)-1))
	}
	if len(p.data.Policy) == 0 {
		p.policySel = 0
	} else {
		p.policySel = max(0, min(p.policySel, len(p.data.Policy)-1))
	}
}

func (p *ToolsPanel) HandleKey(k term.KeyEvent) bool {
	if k.Code == term.KeyEscape {
		if p.activeTab == 0 && len(p.query) > 0 {
			p.clearStatusSilent()
			p.query = nil
			p.applyToolFilter()
			p.clampSelections()
			p.Changed()
			return true
		}
		if p.cb.OnCancel != nil {
			p.cb.OnCancel()
		}
		return true
	}

	if k.Code == term.KeyTab {
		p.clearStatusSilent()
		if k.Mod.Has(term.ModShift) {
			p.activeTab = (p.activeTab - 1 + len(toolsPanelTabs)) % len(toolsPanelTabs)
		} else {
			p.activeTab = (p.activeTab + 1) % len(toolsPanelTabs)
		}
		p.Changed()
		return true
	}

	if p.activeTab == 0 {
		return p.handleToolsKey(k)
	}
	return p.handlePolicyKey(k)
}

func (p *ToolsPanel) handleToolsKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyUp:
		if len(p.filteredTool) > 0 {
			p.clearStatusSilent()
			p.toolSel = (p.toolSel - 1 + len(p.filteredTool)) % len(p.filteredTool)
			p.Changed()
		}
	case term.KeyDown:
		if len(p.filteredTool) > 0 {
			p.clearStatusSilent()
			p.toolSel = (p.toolSel + 1) % len(p.filteredTool)
			p.Changed()
		}
	case term.KeyLeft:
		if p.toolSel >= 0 && p.toolSel < len(p.filteredTool) && p.cb.OnStepTool != nil {
			p.cb.OnStepTool(p.filteredTool[p.toolSel], -1)
		}
	case term.KeyRight, term.KeyEnter:
		if p.toolSel >= 0 && p.toolSel < len(p.filteredTool) && p.cb.OnStepTool != nil {
			p.cb.OnStepTool(p.filteredTool[p.toolSel], 1)
		}
	case term.KeyBackspace:
		if len(p.query) > 0 {
			p.clearStatusSilent()
			p.query = p.query[:len(p.query)-1]
			p.applyToolFilter()
			p.toolSel = 0
			p.toolScroll = 0
			p.Changed()
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 'p', 'P':
				if p.toolSel >= 0 && p.toolSel < len(p.filteredTool) && p.cb.OnStepTool != nil {
					p.cb.OnStepTool(p.filteredTool[p.toolSel], 1)
				}
			case 'u':
				p.clearStatusSilent()
				p.query = nil
				p.applyToolFilter()
				p.toolSel = 0
				p.toolScroll = 0
				p.Changed()
			}
			return true
		}
		if !k.Mod.Has(term.ModAlt) && k.Rune >= 32 && k.Rune != 127 {
			p.clearStatusSilent()
			p.query = append(p.query, k.Rune)
			p.applyToolFilter()
			p.toolSel = 0
			p.toolScroll = 0
			p.Changed()
		}
	}
	return true
}

func (p *ToolsPanel) HandlePaste(ev term.PasteEvent) bool {
	if p.activeTab != 0 {
		return true
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
	if clean == "" {
		return true
	}
	p.clearStatusSilent()
	p.query = append(p.query, []rune(clean)...)
	p.applyToolFilter()
	p.toolSel = 0
	p.toolScroll = 0
	p.Changed()
	return true
}

func (p *ToolsPanel) handlePolicyKey(k term.KeyEvent) bool {
	total := len(p.data.Policy)
	if total == 0 {
		return true
	}
	switch k.Code {
	case term.KeyUp:
		p.clearStatusSilent()
		p.policySel = (p.policySel - 1 + total) % total
		p.Changed()
	case term.KeyDown:
		p.clearStatusSilent()
		p.policySel = (p.policySel + 1) % total
		p.Changed()
	case term.KeyLeft:
		if p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.policySel].ID, -1)
		}
	case term.KeyRight, term.KeyEnter:
		if p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.policySel].ID, 1)
		}
	case term.KeyRune:
		if k.Rune == ' ' && p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.policySel].ID, 1)
		}
	}
	return true
}

func (p *ToolsPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if p.activeTab == 0 && len(p.filteredTool) > 0 {
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.toolSel = max(0, p.toolSel-1)
			} else {
				p.toolSel = min(len(p.filteredTool)-1, p.toolSel+1)
			}
			p.Changed()
		} else if p.activeTab == 1 && len(p.data.Policy) > 0 {
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.policySel = max(0, p.policySel-1)
			} else {
				p.policySel = min(len(p.data.Policy)-1, p.policySel+1)
			}
			p.Changed()
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					if p.activeTab != i {
						p.activeTab = i
						p.clearStatusSilent()
						p.Changed()
					}
					return tui.MouseResult{Handled: true}
				}
			}
		}
		rel := e.Y - p.firstRowY
		if p.activeTab == 0 && rel >= 0 && rel < p.visibleRows {
			idx := p.toolScroll + rel
			if idx >= 0 && idx < len(p.filteredTool) {
				if p.toolSel == idx && p.cb.OnStepTool != nil {
					p.cb.OnStepTool(p.filteredTool[idx], 1)
				} else {
					p.clearStatusSilent()
					p.toolSel = idx
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
		if p.activeTab == 1 && rel >= 0 && rel < p.visibleRows {
			idx := p.policyScroll + rel
			if idx >= 0 && idx < len(p.data.Policy) {
				if p.policySel == idx {
					if p.cb.OnStepPolicy != nil {
						p.cb.OnStepPolicy(p.data.Policy[idx].ID, 1)
					}
				} else {
					p.clearStatusSilent()
					p.policySel = idx
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *ToolsPanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		_, p.tabSpans = layoutTabStrip(th, toolsPanelTabs, p.activeTab, innerW)
		p.tabRowY = cardTabRowY

		if p.activeTab == 0 {
			return p.renderToolsTab(ctx, cols, innerW, th)
		}
		return p.renderPolicyTab(ctx, cols, innerW, th)
	})
}

func formatPanelDescLines(th *theme.Theme, desc string, innerW int) []string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return nil
	}
	descStyle := th.Style().Fg(th.Muted).Italic()
	lines := wrapStyled(desc, max(1, innerW-2), func(line string) string {
		return descStyle.Render(line)
	})
	if len(lines) > 2 {
		lines = lines[:2]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  " + l
	}
	return out
}

func buildPanelFooter(th *theme.Theme, desc string, innerW int) []string {
	divider := th.Style().Fg(th.Border).Faint().Render(strings.Repeat("┄", innerW))
	footer := make([]string, 0, 3)
	footer = append(footer, divider)
	footer = append(footer, formatPanelDescLines(th, desc, innerW)...)
	for len(footer) < 3 {
		footer = append(footer, "")
	}
	return footer
}

const (
	toolsCardMaxHeightPct = 92
	toolsCardMaxBodyRows  = 26
)

func (p *ToolsPanel) renderToolsTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, true)
	desc := ""
	if p.toolSel >= 0 && p.toolSel < len(p.filteredTool) {
		desc = p.filteredTool[p.toolSel].Description
	}
	footer := buildPanelFooter(th, desc, innerW)

	budget := CardBodyHeightFor(ctx.Viewport.Height, toolsCardMaxHeightPct, toolsCardMaxBodyRows, true, true)
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++
	}
	vis := max(1, budget-footerNeed)
	if len(p.filteredTool) > vis {
		if p.toolSel < p.toolScroll {
			p.toolScroll = p.toolSel
		}
		if p.toolSel >= p.toolScroll+vis {
			p.toolScroll = p.toolSel - vis + 1
		}
		maxScroll := max(0, len(p.filteredTool)-vis)
		if p.toolScroll > maxScroll {
			p.toolScroll = maxScroll
		}
	} else {
		p.toolScroll = 0
	}

	var body []string
	if len(p.filteredTool) == 0 {
		body = append(body, "  "+th.Fg(th.Dim, "No matching tools"))
		p.visibleRows = 0
	} else {
		sourceW, stateW, tokW := 8, 9, 4
		for _, t := range p.data.Tools {
			if w := ansi.Width(t.Source); w > sourceW {
				sourceW = w
			}
			lbl := t.StateLabel
			if t.Pending {
				lbl += "*"
			}
			if w := ansi.Width(lbl); w > stateW {
				stateW = w
			}
			if w := ansi.Width(t.Tokens); w > tokW {
				tokW = w
			}
		}
		stateCellW := stateW + 4
		showSource := innerW >= 46
		showTokens := innerW >= 36

		rightW := stateCellW
		if showSource {
			rightW += sourceW + 2
		}
		if showTokens {
			rightW += tokW + 2
		}

		end := min(len(p.filteredTool), p.toolScroll+vis)
		p.visibleRows = end - p.toolScroll
		for i := p.toolScroll; i < end; i++ {
			t := p.filteredTool[i]
			isSel := i == p.toolSel
			dotChar := "○"
			dotStyle := th.Style().Fg(th.Dim)
			switch t.State {
			case ToolStateDirect:
				dotChar = "●"
				dotStyle = th.Style().Fg(th.Success)
			case ToolStateDeferred:
				dotChar = "◐"
				dotStyle = th.Style().Fg(th.Accent)
			}

			stateText := t.StateLabel
			if t.Pending {
				stateText += "*"
			}
			stateText = ansi.Truncate(stateText, stateW, "…")
			statePad := strings.Repeat(" ", max(0, stateW-ansi.Width(stateText)))

			var srcPadded, tokPadded string
			if showSource {
				src := ansi.Truncate(t.Source, sourceW, "…")
				srcPadded = src + strings.Repeat(" ", max(0, sourceW-ansi.Width(src)))
			}
			if showTokens {
				tok := ansi.Truncate(t.Tokens, tokW, "…")
				tokPadded = strings.Repeat(" ", max(0, tokW-ansi.Width(tok))) + tok
			}

			nameBudget := max(1, innerW-4-rightW-1-2)
			nameText := ansi.Truncate(t.Name, nameBudget, "…")
			gap := max(2, innerW-4-ansi.Width(nameText)-rightW-1)

			if isSel {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: " ", style: th.Style()},
					{text: dotChar, style: dotStyle},
					{text: " ", style: th.Style()},
					{text: nameText, style: th.Style().Fg(th.TextBright).Bold()},
					{text: strings.Repeat(" ", gap), style: th.Style()},
				}
				if showSource {
					spans = append(spans,
						surfaceSpan{text: srcPadded, style: th.Style().Fg(th.Dim)},
						surfaceSpan{text: "  ", style: th.Style()},
					)
				}
				spans = append(spans,
					surfaceSpan{text: "‹ ", style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: stateText, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: " ›", style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: statePad, style: th.Style()},
				)
				if showTokens {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: tokPadded, style: th.Style().Fg(th.Dim)},
					)
				}
				spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
				body = append(body, renderSurfaceRow(th, innerW, spans...))
				continue
			}

			var stateStyled string
			switch {
			case t.State == ToolStateOff:
				stateStyled = "  " + th.Fg(th.Dim, stateText) + "  " + statePad
			case t.Pinned:
				stateStyled = "  " + th.Fg(th.Focus, stateText) + "  " + statePad
			case t.State == ToolStateDeferred:
				stateStyled = "  " + th.Fg(th.Accent, stateText) + "  " + statePad
			default:
				stateStyled = "  " + th.Fg(th.Success, stateText) + "  " + statePad
			}

			var right strings.Builder
			if showSource {
				right.WriteString(th.Fg(th.Dim, srcPadded))
				right.WriteString("  ")
			}
			right.WriteString(stateStyled)
			if showTokens {
				right.WriteString("  ")
				right.WriteString(th.Fg(th.Dim, tokPadded))
			}

			var nameStyled string
			if t.State != ToolStateOff {
				nameStyled = th.Fg(th.Text, nameText)
			} else {
				nameStyled = th.Fg(th.Dim, nameText)
			}
			prefix := "  " + dotStyle.Render(dotChar) + " "
			body = append(body, ansi.Truncate(prefix+nameStyled+strings.Repeat(" ", gap)+right.String()+" ", innerW, "…"))
		}
	}

	searchCount := ""
	if len(p.query) > 0 {
		searchCount = fmt.Sprintf("(%d/%d)", len(p.filteredTool), len(p.data.Tools))
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⚒",
		Title:         "Tools",
		Tagline:       p.data.ToolsTagline,
		Tabs:          toolsPanelTabs,
		ActiveTab:     0,
		Focused:       p.focused,
		Searchable:    true,
		SearchQuery:   string(p.query),
		SearchHint:    "Type to filter tools...",
		SearchCount:   searchCount,
		ShowCursor:    p.focused,
		Body:          body,
		MinBodyHeight: vis,
		MaxBodyHeight: budget,
		Footer:        footer,
		Toast:         p.statusText,
		ToastErr:      p.statusErr,
		Hints:         "↑/↓ navigate · ←/→ or Enter adjust · Tab Policy · Esc close",
	})
}

func (p *ToolsPanel) renderPolicyTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, false)
	desc := ""
	if p.policySel >= 0 && p.policySel < len(p.data.Policy) {
		desc = p.data.Policy[p.policySel].Description
	}
	footer := buildPanelFooter(th, desc, innerW)

	// Match Tools tab's exact outer card height (+1 body row compensates for no search bar).
	toolsBudget := CardBodyHeightFor(ctx.Viewport.Height, toolsCardMaxHeightPct, toolsCardMaxBodyRows, true, true)
	policyBudget := toolsBudget + 1
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++
	}
	policyBodyHeight := max(1, policyBudget-footerNeed)

	var body []string
	if len(p.data.Policy) == 0 {
		body = append(body, "  "+th.Fg(th.Dim, "No tool policy options"))
		p.visibleRows = 0
	} else {
		if len(p.data.Policy) > policyBodyHeight {
			if p.policySel < p.policyScroll {
				p.policyScroll = p.policySel
			}
			if p.policySel >= p.policyScroll+policyBodyHeight {
				p.policyScroll = p.policySel - policyBodyHeight + 1
			}
			maxScroll := max(0, len(p.data.Policy)-policyBodyHeight)
			if p.policyScroll > maxScroll {
				p.policyScroll = maxScroll
			}
		} else {
			p.policyScroll = 0
		}
		end := min(len(p.data.Policy), p.policyScroll+policyBodyHeight)
		p.visibleRows = end - p.policyScroll
		for i := p.policyScroll; i < end; i++ {
			it := p.data.Policy[i]
			isSel := i == p.policySel
			valText := ansi.Truncate(it.Value, max(10, innerW/2), "…")
			indent := ""
			if it.Indented {
				indent = "  ↳ "
			}
			indentW := ansi.Width(indent)

			if isSel {
				valW := ansi.Width(valText) + 5 // "‹ " + val + " › "
				labelBudget := max(1, innerW-2-indentW-valW-2)
				labelText := ansi.Truncate(it.Label, labelBudget, "…")
				gap := max(2, innerW-2-indentW-ansi.Width(labelText)-valW)
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: " ", style: th.Style()},
				}
				if indent != "" {
					spans = append(spans, surfaceSpan{text: indent, style: th.Style().Fg(th.Muted)})
				}
				spans = append(spans,
					surfaceSpan{text: labelText, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
					surfaceSpan{text: "‹ ", style: th.Style().Fg(th.Focus)},
					surfaceSpan{text: valText, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: " › ", style: th.Style().Fg(th.Focus)},
				)
				body = append(body, renderSurfaceRow(th, innerW, spans...))
				continue
			}

			val := settingValueStyle(th, valText) + "   "
			valW := ansi.Width(valText) + 3
			labelBudget := max(1, innerW-2-indentW-valW-2)
			labelText := ansi.Truncate(it.Label, labelBudget, "…")
			left := "  " + th.Fg(th.Dim, indent) + th.Fg(th.Text, labelText)
			gap := max(2, innerW-ansi.Width(left)-valW)
			body = append(body, ansi.Truncate(left+strings.Repeat(" ", gap)+val, innerW, "…"))
		}
	}

	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⚒",
		Title:         "Tools",
		Tagline:       p.data.PolicyTagline,
		Tabs:          toolsPanelTabs,
		ActiveTab:     1,
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: policyBodyHeight,
		MaxBodyHeight: policyBudget,
		Footer:        footer,
		Toast:         p.statusText,
		ToastErr:      p.statusErr,
		Hints:         "↑/↓ navigate · ←/→ or Enter adjust · Tab Tools · Esc close",
	})
}
