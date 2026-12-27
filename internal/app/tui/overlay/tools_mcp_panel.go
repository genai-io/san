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

// ToolEntry is one row on the Tools tab of ToolsMCPPanel.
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
	Managed     bool
}

// MCPServerEntry is one server row on the MCP tab of ToolsMCPPanel.
type MCPServerEntry struct {
	ID          string
	Name        string
	Meta        string
	Description string
	Connected   bool
	Connecting  bool
	Error       bool
}

// MCPPolicyItem is one adjustable policy row beneath the MCP server list.
type MCPPolicyItem struct {
	ID          string
	Label       string
	Value       string
	Description string
	Indented    bool
}

// ToolsMCPData is the snapshot rendered by ToolsMCPPanel.
type ToolsMCPData struct {
	ToolsTagline string
	MCPTagline   string
	Tools        []ToolEntry
	Servers      []MCPServerEntry
	Policy       []MCPPolicyItem
}

// ToolsMCPCallbacks handles actions from ToolsMCPPanel.
type ToolsMCPCallbacks struct {
	OnStepTool   func(entry ToolEntry, dir int)
	OnConnectMCP func(srv MCPServerEntry)
	OnDisconnect func(srv MCPServerEntry)
	OnStepPolicy func(id string, dir int)
	OnCancel     func()
}

// ToolsMCPPanel is San's unified two-tab /tools ⇄ /mcp overlay.
// Tab 0 ("Tools") manages built-in and MCP tools with unified three-state badges
// (● direct / ◐ deferred / ○ off). Tab 1 ("MCP") lists servers above a calm
// progressive-disclosure loading policy footer.
type ToolsMCPPanel struct {
	tui.Node
	data         ToolsMCPData
	cb           ToolsMCPCallbacks
	activeTab    int
	query        []rune
	filteredTool []ToolEntry
	toolSel      int
	toolScroll   int
	mcpSel       int
	mcpScroll    int
	focused      bool

	confirmDisconnectID string
	statusText          string
	statusErr           bool
	statusGen           uint64

	tabSpans    []tabSpan
	tabRowY     int
	firstRowY   int
	visibleRows int
	mcpRowMap   []int
}

var toolsMCPTabs = []string{"Tools", "MCP"}

func NewToolsMCPPanel(data ToolsMCPData, initialTab int, cb ToolsMCPCallbacks) *ToolsMCPPanel {
	if initialTab < 0 || initialTab >= len(toolsMCPTabs) {
		initialTab = 0
	}
	p := &ToolsMCPPanel{
		data:      data,
		cb:        cb,
		activeTab: initialTab,
	}
	p.applyToolFilter()
	p.clampSelections()
	return p
}

func (p *ToolsMCPPanel) Focused() bool     { return p.focused }
func (p *ToolsMCPPanel) SetFocused(f bool) { p.focused = f; p.Changed() }
func (p *ToolsMCPPanel) ActiveTab() int    { return p.activeTab }

// Reload replaces the panel snapshot while preserving tab, query, and safe cursor bounds.
func (p *ToolsMCPPanel) Reload(data ToolsMCPData) {
	var prevToolID, prevPolicyID string
	if p.activeTab == 0 && p.toolSel >= 0 && p.toolSel < len(p.filteredTool) {
		prevToolID = p.filteredTool[p.toolSel].ID
	}
	if p.activeTab == 1 && p.mcpSel >= len(p.data.Servers) {
		pi := p.mcpSel - len(p.data.Servers)
		if pi >= 0 && pi < len(p.data.Policy) {
			prevPolicyID = p.data.Policy[pi].ID
		}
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
				p.mcpSel = len(p.data.Servers) + i
				found = true
				break
			}
		}
		if !found && len(p.data.Policy) > 0 {
			p.mcpSel = len(p.data.Servers)
		}
	}
	p.clampSelections()
	p.Changed()
}

func (p *ToolsMCPPanel) SetStatus(text string, isErr bool) {
	p.statusGen++
	p.statusText = text
	p.statusErr = isErr
	p.Changed()
}

func (p *ToolsMCPPanel) StatusGen() uint64 {
	return p.statusGen
}

func (p *ToolsMCPPanel) ClearStatus() {
	if p.statusText == "" && !p.statusErr {
		return
	}
	p.statusGen++
	p.statusText = ""
	p.statusErr = false
	p.Changed()
}

func (p *ToolsMCPPanel) ClearStatusIfGen(gen uint64) {
	if p.statusGen != gen {
		return
	}
	p.ClearStatus()
}

func (p *ToolsMCPPanel) clearStatusSilent() {
	if p.statusText != "" || p.statusErr {
		p.statusGen++
		p.statusText = ""
		p.statusErr = false
	}
}

func (p *ToolsMCPPanel) applyToolFilter() {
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

func (p *ToolsMCPPanel) clampSelections() {
	if len(p.filteredTool) == 0 {
		p.toolSel = 0
		p.toolScroll = 0
	} else {
		p.toolSel = max(0, min(p.toolSel, len(p.filteredTool)-1))
	}
	totalMCP := len(p.data.Servers) + len(p.data.Policy)
	if totalMCP == 0 {
		p.mcpSel = 0
		p.mcpScroll = 0
	} else {
		p.mcpSel = max(0, min(p.mcpSel, totalMCP-1))
	}
}

func (p *ToolsMCPPanel) HandleKey(k term.KeyEvent) bool {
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
		p.clearConfirmStatus()
		p.clearStatusSilent()
		if k.Mod.Has(term.ModShift) {
			p.activeTab = (p.activeTab - 1 + len(toolsMCPTabs)) % len(toolsMCPTabs)
		} else {
			p.activeTab = (p.activeTab + 1) % len(toolsMCPTabs)
		}
		p.Changed()
		return true
	}

	if p.activeTab == 0 {
		return p.handleToolsKey(k)
	}
	return p.handleMCPKey(k)
}

func (p *ToolsMCPPanel) handleToolsKey(k term.KeyEvent) bool {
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
		if k.Rune >= 32 && k.Rune != 127 {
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

func (p *ToolsMCPPanel) clearConfirmStatus() {
	if p.confirmDisconnectID != "" {
		p.confirmDisconnectID = ""
		p.clearStatusSilent()
	}
}

func (p *ToolsMCPPanel) handleMCPKey(k term.KeyEvent) bool {
	total := len(p.data.Servers) + len(p.data.Policy)
	inPolicy := p.mcpSel >= len(p.data.Servers) && p.mcpSel < total
	inServers := p.mcpSel >= 0 && p.mcpSel < len(p.data.Servers)

	switch k.Code {
	case term.KeyUp:
		p.clearConfirmStatus()
		p.clearStatusSilent()
		if total > 0 {
			p.mcpSel = (p.mcpSel - 1 + total) % total
			p.Changed()
		}
	case term.KeyDown:
		p.clearConfirmStatus()
		p.clearStatusSilent()
		if total > 0 {
			p.mcpSel = (p.mcpSel + 1) % total
			p.Changed()
		}
	case term.KeyLeft:
		if inPolicy && p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.mcpSel-len(p.data.Servers)].ID, -1)
		}
	case term.KeyRight:
		if inPolicy && p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.mcpSel-len(p.data.Servers)].ID, 1)
		}
	case term.KeyEnter:
		p.confirmDisconnectID = ""
		if inPolicy && p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.mcpSel-len(p.data.Servers)].ID, 1)
		} else if inServers && p.cb.OnConnectMCP != nil {
			p.cb.OnConnectMCP(p.data.Servers[p.mcpSel])
		}
	case term.KeyRune:
		if k.Rune == ' ' && inPolicy && p.cb.OnStepPolicy != nil {
			p.cb.OnStepPolicy(p.data.Policy[p.mcpSel-len(p.data.Servers)].ID, 1)
			return true
		}
		if k.Mod.Has(term.ModCtrl) && inServers {
			srv := p.data.Servers[p.mcpSel]
			switch k.Rune {
			case 'r', 'R':
				p.confirmDisconnectID = ""
				if p.cb.OnConnectMCP != nil {
					p.cb.OnConnectMCP(srv)
				}
			case 'd', 'D':
				if p.confirmDisconnectID != srv.ID {
					p.confirmDisconnectID = srv.ID
					p.SetStatus(fmt.Sprintf("Press Ctrl+D again to disconnect %s", srv.Name), false)
					return true
				}
				p.confirmDisconnectID = ""
				if p.cb.OnDisconnect != nil {
					p.cb.OnDisconnect(srv)
				}
			}
		}
	}
	return true
}

func (p *ToolsMCPPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if p.activeTab == 0 && len(p.filteredTool) > 0 {
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.toolSel = max(0, p.toolSel-1)
			} else {
				p.toolSel = min(len(p.filteredTool)-1, p.toolSel+1)
			}
			p.Changed()
		} else if p.activeTab == 1 {
			total := len(p.data.Servers) + len(p.data.Policy)
			if total > 0 {
				p.clearConfirmStatus()
				p.clearStatusSilent()
				if e.WheelDelta < 0 {
					p.mcpSel = max(0, p.mcpSel-1)
				} else {
					p.mcpSel = min(total-1, p.mcpSel+1)
				}
				p.Changed()
			}
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					if p.activeTab != i {
						p.activeTab = i
						p.confirmDisconnectID = ""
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
		if p.activeTab == 1 && rel >= 0 && rel < len(p.mcpRowMap) {
			idx := p.mcpRowMap[rel]
			if idx >= 0 {
				if p.mcpSel == idx {
					if idx < len(p.data.Servers) && p.cb.OnConnectMCP != nil {
						p.cb.OnConnectMCP(p.data.Servers[idx])
					} else if idx >= len(p.data.Servers) && p.cb.OnStepPolicy != nil {
						p.cb.OnStepPolicy(p.data.Policy[idx-len(p.data.Servers)].ID, 1)
					}
				} else {
					p.mcpSel = idx
					p.clearConfirmStatus()
					p.clearStatusSilent()
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *ToolsMCPPanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		_, p.tabSpans = layoutTabStrip(th, toolsMCPTabs, p.activeTab, innerW)
		p.tabRowY = cardTabRowY

		if p.activeTab == 0 {
			return p.renderToolsTab(ctx, cols, innerW, th)
		}
		return p.renderMCPTab(ctx, cols, innerW, th)
	})
}

func formatPanelDescLines(th *theme.Theme, desc string, innerW int) []string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return nil
	}
	rail := th.Style().Fg(th.Border).Faint().Render("│ ")
	descStyle := th.Style().Fg(th.Muted).Italic()
	lines := wrapStyled(desc, max(1, innerW-4), func(line string) string {
		return descStyle.Render(line)
	})
	if len(lines) > 2 {
		lines = lines[:2]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  " + rail + l
	}
	return out
}

func buildPanelFooter(th *theme.Theme, desc, statusText string, statusErr bool, innerW int) []string {
	footer := make([]string, 0, 3)
	footer = append(footer, formatPanelDescLines(th, desc, innerW)...)
	for len(footer) < 2 {
		footer = append(footer, "")
	}
	if statusText != "" {
		clr := th.Success
		if statusErr {
			clr = th.Error
		}
		footer = append(footer, "  "+th.Fg(clr, ansi.Truncate(statusText, max(1, innerW-2), "…")))
	} else {
		footer = append(footer, "")
	}
	return footer
}

func (p *ToolsMCPPanel) renderToolsTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, true)
	desc := ""
	if p.toolSel >= 0 && p.toolSel < len(p.filteredTool) {
		desc = p.filteredTool[p.toolSel].Description
	}
	footer := buildPanelFooter(th, desc, p.statusText, p.statusErr, innerW)
	// Reserve a fixed footer budget (divider + 2 description lines + 1 status line)
	// so navigating or toggling states never shifts scroll or resizes the card.
	budget := CardBodyHeight(ctx.Viewport.Height, true, true)
	const fixedFooterNeed = 4
	vis := max(3, budget-fixedFooterNeed)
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
		// Compute stable column widths across the full tool list so scrolling
		// and cycling states never cause horizontal jitter.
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
		stateCellW := stateW + 4 // "‹ " + state + " ›" (or matching spaces)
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
			var dot string
			switch {
			case t.Managed:
				dot = th.Fg(th.Muted, "◆")
			case t.State == ToolStateDirect:
				dot = th.Fg(th.Success, "●")
			case t.State == ToolStateDeferred:
				dot = th.Fg(th.Accent, "◐")
			default:
				dot = th.Fg(th.Dim, "○")
			}
			prefix := "  " + dot + " "
			if isSel {
				prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + " "
			}

			stateText := t.StateLabel
			if t.Pending {
				stateText += "*"
			}
			stateText = ansi.Truncate(stateText, stateW, "…")
			statePad := strings.Repeat(" ", max(0, stateW-ansi.Width(stateText)))
			var stateStyled string
			switch {
			case isSel && !t.Managed:
				stateStyled = th.Fg(th.Focus, "‹ ") + th.Style().Fg(th.TextBright).Bold().Render(stateText) + th.Fg(th.Focus, " ›") + statePad
			case t.State == ToolStateOff:
				stateStyled = "  " + th.Fg(th.Dim, stateText) + "  " + statePad
			case t.Pinned:
				stateStyled = "  " + th.Fg(th.Focus, stateText) + "  " + statePad
			case t.State == ToolStateDeferred:
				stateStyled = "  " + th.Fg(th.Accent, stateText) + "  " + statePad
			case t.Managed:
				stateStyled = "  " + th.Fg(th.Muted, stateText) + "  " + statePad
			default:
				stateStyled = "  " + th.Fg(th.Success, stateText) + "  " + statePad
			}

			var right strings.Builder
			if showSource {
				src := ansi.Truncate(t.Source, sourceW, "…")
				right.WriteString(th.Fg(th.Dim, src+strings.Repeat(" ", max(0, sourceW-ansi.Width(src)))))
				right.WriteString("  ")
			}
			right.WriteString(stateStyled)
			if showTokens {
				tok := ansi.Truncate(t.Tokens, tokW, "…")
				right.WriteString("  ")
				right.WriteString(th.Fg(th.Dim, strings.Repeat(" ", max(0, tokW-ansi.Width(tok)))+tok))
			}

			nameBudget := max(1, innerW-ansi.Width(prefix)-rightW-2)
			nameText := ansi.Truncate(t.Name, nameBudget, "…")
			var nameStyled string
			if isSel {
				nameStyled = th.Style().Fg(th.TextBright).Bold().Render(nameText)
			} else if t.State != ToolStateOff {
				nameStyled = th.Fg(th.Text, nameText)
			} else {
				nameStyled = th.Fg(th.Dim, nameText)
			}
			gap := max(2, innerW-ansi.Width(prefix)-ansi.Width(nameText)-rightW)
			body = append(body, ansi.Truncate(prefix+nameStyled+strings.Repeat(" ", gap)+right.String(), innerW, "…"))
		}
	}

	searchCount := ""
	if len(p.query) > 0 {
		searchCount = fmt.Sprintf("(%d/%d)", len(p.filteredTool), len(p.data.Tools))
	}
	hints := "↑/↓ navigate · ←/→ or Enter adjust · Tab MCP · Esc close"
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⚒",
		Title:         "Tools",
		Tagline:       p.data.ToolsTagline,
		Tabs:          toolsMCPTabs,
		ActiveTab:     0,
		Focused:       p.focused,
		Searchable:    true,
		SearchQuery:   string(p.query),
		SearchHint:    "Type to filter tools...",
		SearchCount:   searchCount,
		ShowCursor:    p.focused,
		Body:          body,
		MinBodyHeight: 8,
		Footer:        footer,
		Hints:         hints,
	})
}

func (p *ToolsMCPPanel) renderMCPTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, false)
	desc := ""
	total := len(p.data.Servers) + len(p.data.Policy)
	if p.mcpSel >= 0 && p.mcpSel < len(p.data.Servers) {
		desc = p.data.Servers[p.mcpSel].Description
	} else if p.mcpSel >= len(p.data.Servers) && p.mcpSel < total {
		desc = p.data.Policy[p.mcpSel-len(p.data.Servers)].Description
	}
	footer := buildPanelFooter(th, desc, p.statusText, p.statusErr, innerW)

	budget := CardBodyHeight(ctx.Viewport.Height, true, false)
	const fixedFooterNeed = 4 // divider + 2 description lines + 1 status line
	policyNeed := len(p.data.Policy)
	if policyNeed > 0 {
		policyNeed++
	}
	serverVis := max(2, budget-fixedFooterNeed-policyNeed)

	if len(p.data.Servers) > serverVis {
		if p.mcpSel < len(p.data.Servers) {
			if p.mcpSel < p.mcpScroll {
				p.mcpScroll = p.mcpSel
			}
			if p.mcpSel >= p.mcpScroll+serverVis {
				p.mcpScroll = p.mcpSel - serverVis + 1
			}
		}
		maxScroll := max(0, len(p.data.Servers)-serverVis)
		if p.mcpScroll > maxScroll {
			p.mcpScroll = maxScroll
		}
	} else {
		p.mcpScroll = 0
	}

	var body []string
	p.mcpRowMap = p.mcpRowMap[:0]

	if len(p.data.Servers) == 0 {
		body = append(body, "  "+th.Fg(th.Dim, "No MCP servers configured"))
		p.mcpRowMap = append(p.mcpRowMap, -1)
	} else {
		end := min(len(p.data.Servers), p.mcpScroll+serverVis)
		for i := p.mcpScroll; i < end; i++ {
			srv := p.data.Servers[i]
			isSel := i == p.mcpSel
			dot := th.Fg(th.Dim, "○")
			if srv.Error {
				dot = th.Fg(th.Error, "●")
			} else if srv.Connecting {
				dot = th.Fg(th.Warning, "●")
			} else if srv.Connected {
				dot = th.Fg(th.Success, "●")
			}
			prefix := "  " + dot + " "
			if isSel {
				prefix = th.Style().Fg(th.Focus).Bold().Render("▸ ") + dot + " "
			}
			metaText := ansi.Truncate(srv.Meta, max(12, innerW*2/3), "…")
			metaStyled := th.Fg(th.Muted, metaText)
			if srv.Error {
				metaStyled = th.Fg(th.Error, metaText)
			}
			metaW := ansi.Width(metaText)
			nameBudget := max(1, innerW-ansi.Width(prefix)-metaW-2)
			nameText := ansi.Truncate(srv.Name, nameBudget, "…")
			var nameStyled string
			if isSel {
				nameStyled = th.Style().Fg(th.TextBright).Bold().Render(nameText)
			} else {
				nameStyled = th.Fg(th.Text, nameText)
			}
			gap := max(2, innerW-ansi.Width(prefix)-ansi.Width(nameText)-metaW)
			body = append(body, ansi.Truncate(prefix+nameStyled+strings.Repeat(" ", gap)+metaStyled, innerW, "…"))
			p.mcpRowMap = append(p.mcpRowMap, i)
		}
	}

	if len(p.data.Policy) > 0 {
		divW := max(1, innerW-2)
		body = append(body, " "+th.Fg(th.Border, strings.Repeat("─", divW)))
		p.mcpRowMap = append(p.mcpRowMap, -1)

		for i, it := range p.data.Policy {
			idx := len(p.data.Servers) + i
			isSel := idx == p.mcpSel
			var val string
			var valW int
			valText := ansi.Truncate(it.Value, max(10, innerW/2), "…")
			if isSel {
				val = th.Fg(th.Focus, "‹ ") + th.Style().Fg(th.TextBright).Bold().Render(valText) + th.Fg(th.Focus, " ›")
				valW = ansi.Width(valText) + 4
			} else {
				val = settingValueStyle(th, valText) + "  "
				valW = ansi.Width(valText) + 2
			}
			indent := ""
			if it.Indented {
				indent = "  ↳ "
			}
			labelBudget := max(1, innerW-2-ansi.Width(indent)-valW-2)
			labelText := ansi.Truncate(it.Label, labelBudget, "…")
			var left string
			if isSel {
				left = th.Style().Fg(th.Focus).Bold().Render("▸ ") + th.Fg(th.Muted, indent) + th.Style().Fg(th.TextBright).Bold().Render(labelText)
			} else {
				left = "  " + th.Fg(th.Dim, indent) + th.Fg(th.Text, labelText)
			}
			gap := max(2, innerW-ansi.Width(left)-valW)
			body = append(body, ansi.Truncate(left+strings.Repeat(" ", gap)+val, innerW, "…"))
			p.mcpRowMap = append(p.mcpRowMap, idx)
		}
	}

	hints := "↑/↓ navigate · Enter/Ctrl+R connect · Ctrl+D disconnect · Tab Tools · Esc close"
	if p.mcpSel >= len(p.data.Servers) {
		hints = "↑/↓ navigate · ←/→ or Enter adjust · Tab Tools · Esc close"
	}

	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⬡",
		Title:         "Tools",
		Tagline:       p.data.MCPTagline,
		Tabs:          toolsMCPTabs,
		ActiveTab:     1,
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: 8,
		Footer:        footer,
		Hints:         hints,
	})
}
