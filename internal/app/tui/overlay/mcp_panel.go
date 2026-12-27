package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// MCPCapabilityItem is one tool, skill, prompt, or resource shown when
// expanding a server inside MCPPanel.
type MCPCapabilityItem struct {
	Kind        string // "Tools", "Skills", "Prompts", "Resources"
	Name        string
	Meta        string
	Description string
	Glyph       string // "●", "◐", "○", "◆", "⌘", "◇"
	State       ToolState
	Pinned      bool
}

// MCPServerEntry is one server row on the Servers tab of MCPPanel.
type MCPServerEntry struct {
	ID           string
	Name         string
	Scope        string
	Meta         string
	Endpoint     string
	Detail       string
	DetailErr    bool
	ErrorDetail  string
	Description  string // fallback single-line description when Endpoint/Detail are empty
	Connected    bool
	Connecting   bool
	Error        bool
	Removable    bool
	Capabilities []MCPCapabilityItem
}

// MCPAddRequest holds validated fields submitted from the Add tab of MCPPanel.
type MCPAddRequest struct {
	Name      string
	Transport string // "stdio", "http", "sse"
	Command   string
	Args      []string
	URL       string
	Scope     string // "project", "local", "user"
}

// MCPData is the snapshot rendered by MCPPanel.
type MCPData struct {
	Tagline    string
	Servers    []MCPServerEntry
	EmptyTitle string
	EmptyHint  string
}

// MCPCallbacks handles actions from MCPPanel.
type MCPCallbacks struct {
	OnConnect    func(srv MCPServerEntry)
	OnDisconnect func(srv MCPServerEntry)
	OnRemove     func(srv MCPServerEntry)
	OnAdd        func(req MCPAddRequest) error
	OnCancel     func()
}

const (
	mcpCardMaxHeightPct = 88
	mcpCardMaxBodyRows  = 18

	mcpAddFieldName      = 0
	mcpAddFieldTransport = 1
	mcpAddFieldTarget    = 2
	mcpAddFieldScope     = 3
	mcpAddFieldSubmit    = 4
	mcpAddFieldCount     = 5
)

var (
	mcpPanelTabs      = []string{"Servers", "Add"}
	mcpAddTransports  = []string{"stdio", "http", "sse"}
	mcpAddScopes      = []string{"project", "local", "user"}
	mcpAddScopeLabels = map[string]string{
		"project": "project (.san/mcp.json)",
		"local":   "local (.san/mcp.local.json)",
		"user":    "user (~/.san/mcp.json)",
	}
)

// MCPPanel is San's standalone /mcp overlay for managing MCP server
// connections, inspecting exposed tools/skills/prompts/resources, and adding
// or removing servers.
type MCPPanel struct {
	tui.Node
	data      MCPData
	cb        MCPCallbacks
	activeTab int
	query     []rune
	filtered  []MCPServerEntry
	sel       int
	scroll    int
	focused   bool

	statusText    string
	statusErr     bool
	statusGen     uint64
	confirmAction string // "disconnect" or "remove"
	confirmID     string

	addSel       int
	addScroll    int
	addName      []rune
	addTransport int
	addTarget    []rune
	addScope     int

	detailID     string
	detailSel    int
	detailScroll int
	detailRowMap []int // visible row index -> capability index (-1 for non-selectable rows)

	tabSpans    []tabSpan
	tabRowY     int
	firstRowY   int
	visibleRows int
}

func NewMCPPanel(data MCPData, cb MCPCallbacks) *MCPPanel {
	p := &MCPPanel{
		data: data,
		cb:   cb,
	}
	p.applyFilter()
	p.clampSelection()
	return p
}

func (p *MCPPanel) Focused() bool     { return p.focused }
func (p *MCPPanel) SetFocused(f bool) { p.focused = f; p.Changed() }
func (p *MCPPanel) ActiveTab() int    { return p.activeTab }
func (p *MCPPanel) InDetail() bool    { return p.detailID != "" }

func (p *MCPPanel) detailServer() (MCPServerEntry, bool) {
	if p.detailID == "" {
		return MCPServerEntry{}, false
	}
	for _, s := range p.data.Servers {
		if s.ID == p.detailID {
			return s, true
		}
	}
	return MCPServerEntry{}, false
}

func (p *MCPPanel) openDetail(id string) {
	p.clearConfirm()
	p.clearStatusSilent()
	p.detailID = id
	p.detailSel = 0
	p.detailScroll = 0
	p.Changed()
}

func (p *MCPPanel) closeDetail() {
	p.clearConfirm()
	p.clearStatusSilent()
	p.detailID = ""
	p.detailSel = 0
	p.detailScroll = 0
	p.detailRowMap = nil
	p.Changed()
}

func (p *MCPPanel) SelectServer(id string) {
	p.detailID = ""
	p.detailSel = 0
	p.detailScroll = 0
	p.activeTab = 0
	p.query = nil
	p.applyFilter()
	for i, s := range p.filtered {
		if s.ID == id {
			p.sel = i
			break
		}
	}
	p.clampSelection()
	p.Changed()
}

func (p *MCPPanel) Reload(data MCPData) {
	var prevID string
	if p.sel >= 0 && p.sel < len(p.filtered) {
		prevID = p.filtered[p.sel].ID
	}
	p.data = data
	p.applyFilter()
	if prevID != "" {
		for i, s := range p.filtered {
			if s.ID == prevID {
				p.sel = i
				break
			}
		}
	}
	p.clampSelection()
	p.Changed()
}

func (p *MCPPanel) SetStatus(text string, isErr bool) {
	p.clearConfirm()
	p.statusGen++
	p.statusText = text
	p.statusErr = isErr
	p.Changed()
}

func (p *MCPPanel) setConfirmStatus(action, id, text string) {
	p.confirmAction = action
	p.confirmID = id
	p.statusGen++
	p.statusText = text
	p.statusErr = false
	p.Changed()
}

func (p *MCPPanel) StatusGen() uint64 { return p.statusGen }

func (p *MCPPanel) ClearStatus() {
	if p.statusText == "" && !p.statusErr && p.confirmID == "" {
		return
	}
	p.clearConfirm()
	p.statusGen++
	p.statusText = ""
	p.statusErr = false
	p.Changed()
}

func (p *MCPPanel) ClearStatusIfGen(gen uint64) {
	if p.statusGen != gen {
		return
	}
	p.ClearStatus()
}

func (p *MCPPanel) clearStatusSilent() {
	if p.statusText != "" || p.statusErr {
		p.statusGen++
		p.statusText = ""
		p.statusErr = false
	}
}

func (p *MCPPanel) clearConfirm() {
	p.confirmAction = ""
	p.confirmID = ""
}

func (p *MCPPanel) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	if q == "" {
		p.filtered = append(p.filtered[:0], p.data.Servers...)
		return
	}
	out := p.filtered[:0]
	for _, s := range p.data.Servers {
		if strings.Contains(strings.ToLower(s.Name), q) ||
			strings.Contains(strings.ToLower(s.Scope), q) ||
			strings.Contains(strings.ToLower(s.Meta), q) ||
			strings.Contains(strings.ToLower(s.Endpoint), q) ||
			strings.Contains(strings.ToLower(s.Detail), q) ||
			strings.Contains(strings.ToLower(s.Description), q) {
			out = append(out, s)
		}
	}
	p.filtered = out
}

func (p *MCPPanel) clampSelection() {
	if p.detailID != "" {
		srv, ok := p.detailServer()
		if !ok {
			p.detailID = ""
			p.detailSel = 0
			p.detailScroll = 0
			p.detailRowMap = nil
		} else if len(srv.Capabilities) == 0 {
			p.detailSel = 0
			p.detailScroll = 0
		} else {
			p.detailSel = max(0, min(p.detailSel, len(srv.Capabilities)-1))
		}
	}
	if len(p.filtered) == 0 {
		p.sel = 0
		p.scroll = 0
		p.clearConfirm()
		return
	}
	p.sel = max(0, min(p.sel, len(p.filtered)-1))
	if p.confirmID != "" && p.detailID == "" && p.filtered[p.sel].ID != p.confirmID {
		p.clearConfirm()
	}
}

func (p *MCPPanel) HandleKey(k term.KeyEvent) bool {
	if k.Code == term.KeyEscape {
		if p.confirmID != "" {
			p.clearConfirm()
			p.clearStatusSilent()
			p.Changed()
			return true
		}
		if p.detailID != "" {
			p.closeDetail()
			return true
		}
		if p.activeTab == 0 && len(p.query) > 0 {
			p.clearStatusSilent()
			p.query = nil
			p.applyFilter()
			p.clampSelection()
			p.Changed()
			return true
		}
		if p.cb.OnCancel != nil {
			p.cb.OnCancel()
		}
		return true
	}

	if p.detailID != "" {
		return p.handleDetailKey(k)
	}

	if k.Code == term.KeyTab {
		p.clearConfirm()
		p.clearStatusSilent()
		if k.Mod.Has(term.ModShift) {
			p.activeTab = (p.activeTab - 1 + len(mcpPanelTabs)) % len(mcpPanelTabs)
		} else {
			p.activeTab = (p.activeTab + 1) % len(mcpPanelTabs)
		}
		p.Changed()
		return true
	}

	if p.activeTab == 0 {
		return p.handleServersKey(k)
	}
	return p.handleAddKey(k)
}

func (p *MCPPanel) handleDetailKey(k term.KeyEvent) bool {
	srv, ok := p.detailServer()
	if !ok {
		p.closeDetail()
		return true
	}
	total := len(srv.Capabilities)
	switch k.Code {
	case term.KeyLeft, term.KeyBackspace:
		p.closeDetail()
	case term.KeyUp:
		if total > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.detailSel = (p.detailSel - 1 + total) % total
			p.Changed()
		}
	case term.KeyDown:
		if total > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.detailSel = (p.detailSel + 1) % total
			p.Changed()
		}
	case term.KeyEnter:
		if !srv.Connected && !srv.Connecting && p.cb.OnConnect != nil {
			p.clearConfirm()
			p.cb.OnConnect(srv)
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 'r', 'R':
				p.clearConfirm()
				if p.cb.OnConnect != nil {
					p.cb.OnConnect(srv)
				}
			case 'd', 'D':
				if !srv.Connected && !srv.Connecting {
					p.clearConfirm()
					p.SetStatus(fmt.Sprintf("%s is not connected", srv.Name), false)
					return true
				}
				if p.confirmAction != "disconnect" || p.confirmID != srv.ID {
					p.setConfirmStatus("disconnect", srv.ID, fmt.Sprintf("Press Ctrl+D again to disconnect %s · Esc cancel", srv.Name))
					return true
				}
				p.clearConfirm()
				if p.cb.OnDisconnect != nil {
					p.cb.OnDisconnect(srv)
				}
			case 'x', 'X':
				if !srv.Removable {
					p.clearConfirm()
					p.SetStatus(fmt.Sprintf("%s is managed by a plugin (disable via /plugin)", srv.Name), true)
					return true
				}
				if p.confirmAction != "remove" || p.confirmID != srv.ID {
					p.setConfirmStatus("remove", srv.ID, fmt.Sprintf("Press Ctrl+X again to remove %s from config · Esc cancel", srv.Name))
					return true
				}
				p.clearConfirm()
				if p.cb.OnRemove != nil {
					p.cb.OnRemove(srv)
				}
			}
		}
	}
	return true
}

func (p *MCPPanel) handleServersKey(k term.KeyEvent) bool {
	total := len(p.filtered)
	switch k.Code {
	case term.KeyUp:
		if total > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.sel = (p.sel - 1 + total) % total
			p.Changed()
		}
	case term.KeyDown:
		if total > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.sel = (p.sel + 1) % total
			p.Changed()
		}
	case term.KeyRight:
		if total > 0 {
			p.openDetail(p.filtered[p.sel].ID)
		}
	case term.KeyEnter:
		if total > 0 {
			srv := p.filtered[p.sel]
			if srv.Connected {
				p.openDetail(srv.ID)
			} else {
				p.clearConfirm()
				if p.cb.OnConnect != nil {
					p.cb.OnConnect(srv)
				}
			}
		}
	case term.KeyBackspace:
		if len(p.query) > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.query = p.query[:len(p.query)-1]
			p.applyFilter()
			p.sel = 0
			p.scroll = 0
			p.Changed()
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 'u', 'U':
				p.clearConfirm()
				p.clearStatusSilent()
				p.query = nil
				p.applyFilter()
				p.sel = 0
				p.scroll = 0
				p.Changed()
			case 'r', 'R':
				if total > 0 {
					p.clearConfirm()
					if p.cb.OnConnect != nil {
						p.cb.OnConnect(p.filtered[p.sel])
					}
				}
			case 'd', 'D':
				if total == 0 {
					return true
				}
				srv := p.filtered[p.sel]
				if !srv.Connected && !srv.Connecting {
					p.clearConfirm()
					p.SetStatus(fmt.Sprintf("%s is not connected", srv.Name), false)
					return true
				}
				if p.confirmAction != "disconnect" || p.confirmID != srv.ID {
					p.setConfirmStatus("disconnect", srv.ID, fmt.Sprintf("Press Ctrl+D again to disconnect %s · Esc cancel", srv.Name))
					return true
				}
				p.clearConfirm()
				if p.cb.OnDisconnect != nil {
					p.cb.OnDisconnect(srv)
				}
			case 'x', 'X':
				if total == 0 {
					return true
				}
				srv := p.filtered[p.sel]
				if !srv.Removable {
					p.clearConfirm()
					p.SetStatus(fmt.Sprintf("%s is managed by a plugin (disable via /plugin)", srv.Name), true)
					return true
				}
				if p.confirmAction != "remove" || p.confirmID != srv.ID {
					p.setConfirmStatus("remove", srv.ID, fmt.Sprintf("Press Ctrl+X again to remove %s from config · Esc cancel", srv.Name))
					return true
				}
				p.clearConfirm()
				if p.cb.OnRemove != nil {
					p.cb.OnRemove(srv)
				}
			}
			return true
		}
		if !k.Mod.Has(term.ModAlt) && k.Rune >= 32 && k.Rune != 127 {
			p.clearConfirm()
			p.clearStatusSilent()
			p.query = append(p.query, k.Rune)
			p.applyFilter()
			p.sel = 0
			p.scroll = 0
			p.Changed()
		}
	}
	return true
}

func (p *MCPPanel) HandlePaste(ev term.PasteEvent) bool {
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(ev.Text))
	if clean == "" {
		return true
	}
	p.clearConfirm()
	p.clearStatusSilent()
	if p.activeTab == 0 {
		p.query = append(p.query, []rune(clean)...)
		p.applyFilter()
		p.sel = 0
		p.scroll = 0
		p.Changed()
		return true
	}
	switch p.addSel {
	case mcpAddFieldName:
		for _, r := range clean {
			if r != ' ' && r != '\t' {
				p.addName = append(p.addName, r)
			}
		}
		p.Changed()
	case mcpAddFieldTarget:
		p.addTarget = append(p.addTarget, []rune(clean)...)
		p.Changed()
	}
	return true
}

func (p *MCPPanel) handleAddKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyUp:
		p.clearStatusSilent()
		p.addSel = (p.addSel - 1 + mcpAddFieldCount) % mcpAddFieldCount
		p.Changed()
	case term.KeyDown:
		p.clearStatusSilent()
		p.addSel = (p.addSel + 1) % mcpAddFieldCount
		p.Changed()
	case term.KeyLeft:
		p.stepAddSelector(-1)
	case term.KeyRight:
		p.stepAddSelector(1)
	case term.KeyEnter:
		switch p.addSel {
		case mcpAddFieldName:
			p.addSel = mcpAddFieldTarget
			p.clearStatusSilent()
			p.Changed()
		case mcpAddFieldTransport, mcpAddFieldScope:
			p.stepAddSelector(1)
		case mcpAddFieldTarget:
			p.addSel = mcpAddFieldSubmit
			p.clearStatusSilent()
			p.Changed()
		case mcpAddFieldSubmit:
			p.submitAdd()
		}
	case term.KeyBackspace:
		switch p.addSel {
		case mcpAddFieldName:
			if len(p.addName) > 0 {
				p.clearStatusSilent()
				p.addName = p.addName[:len(p.addName)-1]
				p.Changed()
			}
		case mcpAddFieldTarget:
			if len(p.addTarget) > 0 {
				p.clearStatusSilent()
				p.addTarget = p.addTarget[:len(p.addTarget)-1]
				p.Changed()
			}
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			switch k.Rune {
			case 's', 'S':
				p.submitAdd()
			case 'u', 'U':
				p.clearStatusSilent()
				if p.addSel == mcpAddFieldName {
					p.addName = nil
					p.Changed()
				} else if p.addSel == mcpAddFieldTarget {
					p.addTarget = nil
					p.Changed()
				}
			}
			return true
		}
		if k.Rune == ' ' {
			switch p.addSel {
			case mcpAddFieldTransport, mcpAddFieldScope:
				p.stepAddSelector(1)
				return true
			case mcpAddFieldSubmit:
				p.submitAdd()
				return true
			}
		}
		if !k.Mod.Has(term.ModAlt) && k.Rune >= 32 && k.Rune != 127 {
			switch p.addSel {
			case mcpAddFieldName:
				if k.Rune != ' ' {
					p.clearStatusSilent()
					p.addName = append(p.addName, k.Rune)
					p.Changed()
				}
			case mcpAddFieldTarget:
				p.clearStatusSilent()
				p.addTarget = append(p.addTarget, k.Rune)
				p.Changed()
			}
		}
	}
	return true
}

func (p *MCPPanel) stepAddSelector(dir int) {
	switch p.addSel {
	case mcpAddFieldTransport:
		p.clearStatusSilent()
		p.addTransport = (p.addTransport + dir + len(mcpAddTransports)) % len(mcpAddTransports)
		p.Changed()
	case mcpAddFieldScope:
		p.clearStatusSilent()
		p.addScope = (p.addScope + dir + len(mcpAddScopes)) % len(mcpAddScopes)
		p.Changed()
	}
}

func (p *MCPPanel) submitAdd() {
	name := strings.TrimSpace(string(p.addName))
	if name == "" {
		p.addSel = mcpAddFieldName
		p.SetStatus("Server name is required", true)
		return
	}
	if !isValidMCPServerName(name) {
		p.addSel = mcpAddFieldName
		p.SetStatus("Server name must use letters, digits, '-' or '_' (no '__')", true)
		return
	}
	transport := mcpAddTransports[p.addTransport]
	target := strings.TrimSpace(string(p.addTarget))
	req := MCPAddRequest{
		Name:      name,
		Transport: transport,
		Scope:     mcpAddScopes[p.addScope],
	}
	if transport == "stdio" {
		parts, err := splitCommandArgs(target)
		if err != nil {
			p.addSel = mcpAddFieldTarget
			p.SetStatus(err.Error(), true)
			return
		}
		if len(parts) == 0 {
			p.addSel = mcpAddFieldTarget
			p.SetStatus("Command is required (e.g. npx -y @modelcontextprotocol/server-filesystem .)", true)
			return
		}
		req.Command = parts[0]
		req.Args = parts[1:]
	} else {
		if target == "" {
			p.addSel = mcpAddFieldTarget
			p.SetStatus("Server URL is required (e.g. https://example.com/mcp)", true)
			return
		}
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			p.addSel = mcpAddFieldTarget
			p.SetStatus("URL must start with http:// or https://", true)
			return
		}
		req.URL = target
	}
	if p.cb.OnAdd == nil {
		return
	}
	if err := p.cb.OnAdd(req); err != nil {
		p.SetStatus(err.Error(), true)
		return
	}
	p.addName = nil
	p.addTarget = nil
	p.addSel = mcpAddFieldName
	p.activeTab = 0
	p.Changed()
}

func isValidMCPServerName(name string) bool {
	if name == "" || strings.Contains(name, "__") {
		return false
	}
	for _, r := range name {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isAlpha && !isDigit && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func splitCommandArgs(raw string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false
	inToken := false
	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			inToken = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
			inToken = true
		case ' ', '\t':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in command")
	}
	if escaped {
		cur.WriteRune('\\')
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func (p *MCPPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if p.detailID != "" {
		srv, ok := p.detailServer()
		if !ok {
			p.closeDetail()
			return tui.MouseResult{Handled: true}
		}
		if e.Type == term.MouseWheel && len(srv.Capabilities) > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.detailSel = max(0, p.detailSel-1)
			} else {
				p.detailSel = min(len(srv.Capabilities)-1, p.detailSel+1)
			}
			p.Changed()
			return tui.MouseResult{Handled: true}
		}
		if e.Type == term.MousePress && e.Button == term.MouseLeft {
			rel := e.Y - p.firstRowY
			if rel >= 0 && rel < len(p.detailRowMap) {
				if capIdx := p.detailRowMap[rel]; capIdx >= 0 && capIdx < len(srv.Capabilities) {
					p.clearConfirm()
					p.clearStatusSilent()
					p.detailSel = capIdx
					p.Changed()
				}
			}
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MouseWheel {
		if p.activeTab == 0 && len(p.filtered) > 0 {
			p.clearConfirm()
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.sel = max(0, p.sel-1)
			} else {
				p.sel = min(len(p.filtered)-1, p.sel+1)
			}
			p.Changed()
		} else if p.activeTab == 1 {
			p.clearStatusSilent()
			if e.WheelDelta < 0 {
				p.addSel = max(0, p.addSel-1)
			} else {
				p.addSel = min(mcpAddFieldCount-1, p.addSel+1)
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
						p.clearConfirm()
						p.clearStatusSilent()
						p.Changed()
					}
					return tui.MouseResult{Handled: true}
				}
			}
		}
		rel := e.Y - p.firstRowY
		if p.activeTab == 0 && rel >= 0 && rel < p.visibleRows {
			idx := p.scroll + rel
			if idx >= 0 && idx < len(p.filtered) {
				if p.sel == idx {
					srv := p.filtered[idx]
					if srv.Connected {
						p.openDetail(srv.ID)
					} else {
						p.clearConfirm()
						if p.cb.OnConnect != nil {
							p.cb.OnConnect(srv)
						}
					}
				} else {
					p.sel = idx
					p.clearConfirm()
					p.clearStatusSilent()
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
		if p.activeTab == 1 && rel >= 0 && rel < p.visibleRows {
			idx := p.addScroll + rel
			if idx >= 0 && idx < mcpAddFieldCount {
				if p.addSel == idx {
					switch idx {
					case mcpAddFieldTransport, mcpAddFieldScope:
						p.stepAddSelector(1)
					case mcpAddFieldSubmit:
						p.submitAdd()
					}
				} else {
					p.addSel = idx
					p.clearStatusSilent()
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *MCPPanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		if srv, ok := p.detailServer(); ok {
			p.tabSpans = nil
			p.tabRowY = -1
			return p.renderDetailView(ctx, cols, innerW, th, srv)
		}
		_, p.tabSpans = layoutTabStrip(th, mcpPanelTabs, p.activeTab, innerW)
		p.tabRowY = cardTabRowY

		if p.activeTab == 0 {
			return p.renderServersTab(ctx, cols, innerW, th)
		}
		return p.renderAddTab(ctx, cols, innerW, th)
	})
}

func buildMCPDetailFooter(th *theme.Theme, line1, line2 string, line2Err bool, innerW int) []string {
	divider := th.Style().Fg(th.Border).Faint().Render(strings.Repeat("┄", innerW))
	footer := []string{divider, "", ""}
	w := max(1, innerW-2)
	if line1 = strings.TrimSpace(line1); line1 != "" {
		footer[1] = "  " + th.Style().Fg(th.Muted).Italic().Render(ansi.Truncate(line1, w, "…"))
	}
	if line2 = strings.TrimSpace(line2); line2 != "" {
		style := th.Style().Fg(th.Dim).Italic()
		if line2Err {
			style = th.Style().Fg(th.Error)
		}
		footer[2] = "  " + style.Render(ansi.Truncate(line2, w, "…"))
	}
	return footer
}

func (p *MCPPanel) renderServersTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, true)

	var line1, line2 string
	var line2Err bool
	if p.sel >= 0 && p.sel < len(p.filtered) {
		sel := p.filtered[p.sel]
		if sel.Endpoint != "" || sel.Detail != "" {
			line1 = sel.Endpoint
			line2 = sel.Detail
			line2Err = sel.DetailErr
		} else {
			line1 = sel.Description
		}
	}
	footer := buildMCPDetailFooter(th, line1, line2, line2Err, innerW)

	budget := CardBodyHeightFor(ctx.Viewport.Height, mcpCardMaxHeightPct, mcpCardMaxBodyRows, true, true)
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++
	}
	vis := max(1, budget-footerNeed)
	if len(p.filtered) > vis {
		if p.sel < p.scroll {
			p.scroll = p.sel
		}
		if p.sel >= p.scroll+vis {
			p.scroll = p.sel - vis + 1
		}
		maxScroll := max(0, len(p.filtered)-vis)
		if p.scroll > maxScroll {
			p.scroll = maxScroll
		}
	} else {
		p.scroll = 0
	}

	var body []string
	if len(p.data.Servers) == 0 {
		emptyTitle := p.data.EmptyTitle
		if emptyTitle == "" {
			emptyTitle = "No MCP servers configured"
		}
		emptyHint := p.data.EmptyHint
		if emptyHint == "" {
			emptyHint = "Press Tab to add a server, edit .san/mcp.json, or run: san mcp add …"
		}
		body = append(body,
			"  "+th.Fg(th.Dim, emptyTitle),
			"  "+th.Style().Fg(th.Dim).Italic().Render(ansi.Truncate(emptyHint, max(1, innerW-2), "…")),
		)
		p.visibleRows = 0
	} else if len(p.filtered) == 0 {
		body = append(body, "  "+th.Fg(th.Dim, "No matching MCP servers"))
		p.visibleRows = 0
	} else {
		nameW, scopeW := 8, 0
		for _, srv := range p.data.Servers {
			if w := ansi.Width(srv.Name); w > nameW {
				nameW = w
			}
			if w := ansi.Width(srv.Scope); w > scopeW {
				scopeW = w
			}
		}
		maxNameCol := max(12, innerW/3)
		if nameW > maxNameCol {
			nameW = maxNameCol
		}
		showScope := scopeW > 0 && innerW >= 54

		end := min(len(p.filtered), p.scroll+vis)
		p.visibleRows = end - p.scroll
		for i := p.scroll; i < end; i++ {
			srv := p.filtered[i]
			isSel := i == p.sel
			dotChar := "○"
			dotStyle := th.Style().Fg(th.Dim)
			metaStyle := th.Style().Fg(th.Muted)
			if srv.Error {
				dotChar = "●"
				dotStyle = th.Style().Fg(th.Error)
				metaStyle = th.Style().Fg(th.Error)
			} else if srv.Connecting {
				dotChar = "●"
				dotStyle = th.Style().Fg(th.Warning)
				metaStyle = th.Style().Fg(th.Warning)
			} else if srv.Connected {
				dotChar = "●"
				dotStyle = th.Style().Fg(th.Success)
			} else {
				metaStyle = th.Style().Fg(th.Dim)
			}

			nameText := ansi.Truncate(srv.Name, nameW, "…")
			leftExtraW := 0
			scopePadded := ""
			if showScope {
				sc := ansi.Truncate(srv.Scope, scopeW, "…")
				scopePadded = sc + strings.Repeat(" ", max(0, scopeW-ansi.Width(sc)))
				nameText = nameText + strings.Repeat(" ", max(0, nameW-ansi.Width(nameText)))
				leftExtraW = 2 + scopeW
			}
			metaBudget := max(10, innerW-4-ansi.Width(nameText)-leftExtraW-2-1)
			metaText := ansi.Truncate(srv.Meta, metaBudget, "…")
			metaW := ansi.Width(metaText)
			gap := max(2, innerW-4-ansi.Width(nameText)-leftExtraW-metaW-1)

			if isSel {
				spans := []surfaceSpan{
					{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					{text: " ", style: th.Style()},
					{text: dotChar, style: dotStyle},
					{text: " ", style: th.Style()},
					{text: nameText, style: th.Style().Fg(th.TextBright).Bold()},
				}
				if showScope {
					spans = append(spans,
						surfaceSpan{text: "  ", style: th.Style()},
						surfaceSpan{text: scopePadded, style: th.Style().Fg(th.Dim)},
					)
				}
				spans = append(spans,
					surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
					surfaceSpan{text: metaText, style: metaStyle},
					surfaceSpan{text: " ", style: th.Style()},
				)
				body = append(body, renderSurfaceRow(th, innerW, spans...))
				continue
			}

			var left strings.Builder
			left.WriteString("  ")
			left.WriteString(dotStyle.Render(dotChar))
			left.WriteString(" ")
			left.WriteString(th.Fg(th.Text, nameText))
			if showScope {
				left.WriteString("  ")
				left.WriteString(th.Fg(th.Dim, scopePadded))
			}
			body = append(body, ansi.Truncate(left.String()+strings.Repeat(" ", gap)+metaStyle.Render(metaText)+" ", innerW, "…"))
		}
	}

	hints := "Tab Add · Esc close"
	if len(p.filtered) > 0 {
		sel := p.filtered[p.sel]
		var parts []string
		if sel.Connected {
			parts = append(parts, "Enter inspect", "Ctrl+R reconnect", "Ctrl+D disconnect")
		} else if sel.Connecting {
			parts = append(parts, "→ inspect", "Ctrl+D disconnect")
		} else {
			parts = append(parts, "Enter connect", "→ inspect")
		}
		if sel.Removable {
			parts = append(parts, "Ctrl+X remove")
		}
		parts = append(parts, "Tab Add", "Esc close")
		hints = strings.Join(parts, " · ")
	}

	searchCount := ""
	if len(p.query) > 0 {
		searchCount = fmt.Sprintf("(%d/%d)", len(p.filtered), len(p.data.Servers))
	}
	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⬡",
		Title:         "MCP Servers",
		Tagline:       p.data.Tagline,
		Tabs:          mcpPanelTabs,
		ActiveTab:     0,
		Focused:       p.focused,
		Searchable:    true,
		SearchQuery:   string(p.query),
		SearchHint:    "Type to filter servers...",
		SearchCount:   searchCount,
		ShowCursor:    p.focused,
		Body:          body,
		MinBodyHeight: vis,
		MaxBodyHeight: budget,
		Footer:        footer,
		Toast:         p.statusText,
		ToastErr:      p.statusErr,
		ToastWarn:     p.confirmID != "",
		Hints:         hints,
	})
}

func (p *MCPPanel) renderAddTab(ctx tui.RenderContext, cols, innerW int, th *theme.Theme) []string {
	p.firstRowY = CardBodyStartY(true, false)

	transport := mcpAddTransports[p.addTransport]
	scopeKey := mcpAddScopes[p.addScope]
	scopeLabel := mcpAddScopeLabels[scopeKey]

	var line1, line2 string
	switch p.addSel {
	case mcpAddFieldName:
		line1 = "Unique server identifier used in mcp.json and mcp__<name>__* tool names."
		line2 = "Example: github, filesystem, linear"
	case mcpAddFieldTransport:
		line1 = "Transport protocol used to talk to the MCP server (←/→ to switch)."
		line2 = "stdio runs a local subprocess; http / sse connects to a remote endpoint."
	case mcpAddFieldTarget:
		if transport == "stdio" {
			line1 = "Command and arguments to launch the local stdio MCP server."
			line2 = "Example: npx -y @modelcontextprotocol/server-filesystem ."
		} else {
			line1 = "Remote MCP server endpoint URL (http:// or https://)."
			line2 = "Example: https://api.githubcopilot.com/mcp/"
		}
	case mcpAddFieldScope:
		line1 = "Where to save this server configuration (←/→ to switch)."
		line2 = "project: .san/mcp.json · local: .san/mcp.local.json · user: ~/.san/mcp.json"
	case mcpAddFieldSubmit:
		line1 = "Save the server configuration and connect immediately."
		line2 = "Press Enter (or Ctrl+S from any field) to save & connect."
	}
	footer := buildMCPDetailFooter(th, line1, line2, false, innerW)

	// Match Servers tab's exact outer card height (+1 body row compensates for no search bar).
	serversBudget := CardBodyHeightFor(ctx.Viewport.Height, mcpCardMaxHeightPct, mcpCardMaxBodyRows, true, true)
	addBudget := serversBudget + 1
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++
	}
	addBodyHeight := max(1, addBudget-footerNeed)

	targetLabel := "Command"
	targetPlaceholder := "npx -y @modelcontextprotocol/server-filesystem ."
	if transport != "stdio" {
		targetLabel = "URL"
		targetPlaceholder = "https://api.githubcopilot.com/mcp/"
	}

	const labelW = 13
	renderTextField := func(idx int, label, val, placeholder string) string {
		isSel := p.addSel == idx
		lbl := ansi.PadRight(label, labelW)
		valBudget := max(8, innerW-2-labelW-4-1)
		if isSel {
			spans := []surfaceSpan{
				{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
				{text: " ", style: th.Style()},
				{text: lbl, style: th.Style().Fg(th.TextBright).Bold()},
			}
			if val == "" {
				if p.focused {
					spans = append(spans,
						surfaceSpan{text: "   ", style: th.Style()},
						surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")},
					)
				} else {
					spans = append(spans, surfaceSpan{text: "    ", style: th.Style()})
				}
				spans = append(spans, surfaceSpan{text: ansi.Truncate(placeholder, valBudget, "…"), style: th.Style().Fg(th.Dim).Italic()})
			} else {
				shown := clipInputTail(val, max(1, valBudget-1))
				spans = append(spans,
					surfaceSpan{text: "    ", style: th.Style()},
					surfaceSpan{text: shown, style: th.Style().Fg(th.TextBright)},
				)
				if p.focused {
					spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
				}
			}
			return renderSurfaceRow(th, innerW, spans...)
		}
		var valStyled string
		if val == "" {
			valStyled = th.Style().Fg(th.Dim).Italic().Render(ansi.Truncate(placeholder, valBudget, "…"))
		} else {
			valStyled = th.Fg(th.Text, ansi.Truncate(val, valBudget, "…"))
		}
		return ansi.Truncate("  "+th.Fg(th.Muted, lbl)+"    "+valStyled, innerW, "…")
	}

	renderSelectorField := func(idx int, label, val string) string {
		isSel := p.addSel == idx
		lbl := ansi.PadRight(label, labelW)
		valText := ansi.Truncate(val, max(10, innerW-2-labelW-8), "…")
		if isSel {
			return renderSurfaceRow(th, innerW,
				surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
				surfaceSpan{text: " ", style: th.Style()},
				surfaceSpan{text: lbl, style: th.Style().Fg(th.TextBright).Bold()},
				surfaceSpan{text: "  ", style: th.Style()},
				surfaceSpan{text: "‹ ", style: th.Style().Fg(th.Focus)},
				surfaceSpan{text: valText, style: th.Style().Fg(th.TextBright).Bold()},
				surfaceSpan{text: " ›", style: th.Style().Fg(th.Focus)},
			)
		}
		return ansi.Truncate("  "+th.Fg(th.Muted, lbl)+"    "+th.Fg(th.Text, valText), innerW, "…")
	}

	var submitRow string
	if p.addSel == mcpAddFieldSubmit {
		submitRow = renderSurfaceRow(th, innerW,
			surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
			surfaceSpan{text: " ", style: th.Style()},
			surfaceSpan{text: "+ Save & Connect", style: th.Style().Fg(th.Focus).Bold()},
		)
	} else {
		submitRow = "  " + th.Style().Fg(th.Focus).Render("+ Save & Connect")
	}

	allRows := []string{
		renderTextField(mcpAddFieldName, "Name", string(p.addName), "e.g. github, filesystem"),
		renderSelectorField(mcpAddFieldTransport, "Transport", transport),
		renderTextField(mcpAddFieldTarget, targetLabel, string(p.addTarget), targetPlaceholder),
		renderSelectorField(mcpAddFieldScope, "Scope", scopeLabel),
		submitRow,
	}
	if len(allRows) > addBodyHeight {
		if p.addSel < p.addScroll {
			p.addScroll = p.addSel
		}
		if p.addSel >= p.addScroll+addBodyHeight {
			p.addScroll = p.addSel - addBodyHeight + 1
		}
		maxScroll := max(0, len(allRows)-addBodyHeight)
		if p.addScroll > maxScroll {
			p.addScroll = maxScroll
		}
	} else {
		p.addScroll = 0
	}
	end := min(len(allRows), p.addScroll+addBodyHeight)
	p.visibleRows = end - p.addScroll
	body := allRows[p.addScroll:end]

	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⬡",
		Title:         "MCP Servers",
		Tagline:       "add server to mcp.json",
		Tabs:          mcpPanelTabs,
		ActiveTab:     1,
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: addBodyHeight,
		MaxBodyHeight: addBudget,
		Footer:        footer,
		Toast:         p.statusText,
		ToastErr:      p.statusErr,
		Hints:         "↑/↓ field · ←/→ switch · Enter next/save · Ctrl+S save · Tab Servers · Esc close",
	})
}

func (p *MCPPanel) renderDetailView(ctx tui.RenderContext, cols, innerW int, th *theme.Theme, srv MCPServerEntry) []string {
	p.firstRowY = CardBodyStartY(false, false)

	var footLine1, footLine2 string
	footErr := false
	if p.detailSel >= 0 && p.detailSel < len(srv.Capabilities) {
		it := srv.Capabilities[p.detailSel]
		footLine1 = it.Kind + " · " + it.Name
		if it.Meta != "" {
			footLine1 += "  (" + it.Meta + ")"
		}
		footLine2 = it.Description
		if footLine2 == "" {
			footLine2 = "No description provided by server."
		}
	} else if srv.ErrorDetail != "" {
		footLine1 = srv.Endpoint
		footLine2 = "Error: " + srv.ErrorDetail
		footErr = true
	} else {
		footLine1 = srv.Endpoint
		footLine2 = srv.Detail
		footErr = srv.DetailErr
	}
	footer := buildMCPDetailFooter(th, footLine1, footLine2, footErr, innerW)

	// Breadcrumb hides the tab strip and search bar (-3 top rows vs Servers tab),
	// so +3 body rows keeps the exact same outer card height.
	serversBudget := CardBodyHeightFor(ctx.Viewport.Height, mcpCardMaxHeightPct, mcpCardMaxBodyRows, true, true)
	detailBudget := serversBudget + 3
	footerNeed := len(footer)
	if footerNeed > 0 {
		footerNeed++
	}
	detailBodyHeight := max(3, detailBudget-footerNeed)

	dotChar, statusLabel := "○", "disconnected"
	dotStyle := th.Style().Fg(th.Dim)
	statusStyle := th.Style().Fg(th.Dim)
	switch {
	case srv.Error:
		dotChar, statusLabel = "●", "error"
		dotStyle = th.Style().Fg(th.Error)
		statusStyle = th.Style().Fg(th.Error)
	case srv.Connecting:
		dotChar, statusLabel = "●", "connecting"
		dotStyle = th.Style().Fg(th.Warning)
		statusStyle = th.Style().Fg(th.Warning)
	case srv.Connected:
		dotChar, statusLabel = "●", "connected"
		dotStyle = th.Style().Fg(th.Success)
		statusStyle = th.Style().Fg(th.Success)
	}
	var hdrParts []string
	if srv.Scope != "" {
		hdrParts = append(hdrParts, srv.Scope)
	}
	if srv.Endpoint != "" {
		hdrParts = append(hdrParts, srv.Endpoint)
	}
	summaryLine := "  " + dotStyle.Render(dotChar) + " " + statusStyle.Render(statusLabel)
	if len(hdrParts) > 0 {
		summaryLine += th.Fg(th.Dim, "  ·  ") + th.Fg(th.Muted, strings.Join(hdrParts, "  ·  "))
	}
	summaryLine = ansi.Truncate(summaryLine, innerW, "…")

	type detailRow struct {
		text     string
		capIdx   int // -1 for non-selectable rows
		isHeader bool
	}

	var rows []detailRow
	if len(srv.Capabilities) == 0 {
		if srv.ErrorDetail != "" {
			for _, l := range wrapStyled("Error: "+srv.ErrorDetail, max(1, innerW-4), func(line string) string {
				return th.Fg(th.Error, line)
			}) {
				rows = append(rows, detailRow{text: "  " + l, capIdx: -1})
			}
		} else if srv.Connecting {
			rows = append(rows, detailRow{text: "  " + th.Fg(th.Warning, "Connecting to server…"), capIdx: -1})
		} else if srv.Connected {
			rows = append(rows, detailRow{text: "  " + th.Fg(th.Dim, "Server connected (no tools, skills, prompts, or resources advertised)"), capIdx: -1})
		} else {
			rows = append(rows, detailRow{text: "  " + th.Fg(th.Dim, "Server is disconnected — press Enter to connect"), capIdx: -1})
		}
	} else {
		// Count items per section in order of appearance.
		counts := make(map[string]int)
		for _, c := range srv.Capabilities {
			counts[c.Kind]++
		}
		lastKind := ""
		for i, c := range srv.Capabilities {
			if c.Kind != lastKind {
				lastKind = c.Kind
				header := fmt.Sprintf("  %s (%d)", strings.ToUpper(c.Kind), counts[c.Kind])
				rows = append(rows, detailRow{
					text:     th.Style().Fg(th.Muted).Bold().Render(header),
					capIdx:   -1,
					isHeader: true,
				})
			}
			isSel := i == p.detailSel
			glyph := c.Glyph
			if glyph == "" {
				glyph = "·"
			}
			glyphStyle := th.Style().Fg(th.Muted)
			switch c.Kind {
			case "Tools":
				switch {
				case c.State == ToolStateOff:
					glyphStyle = th.Style().Fg(th.Dim)
				case c.Pinned:
					glyphStyle = th.Style().Fg(th.Focus)
				case c.State == ToolStateDeferred:
					glyphStyle = th.Style().Fg(th.Accent)
				default:
					glyphStyle = th.Style().Fg(th.Success)
				}
			case "Skills":
				glyphStyle = th.Style().Fg(th.Focus)
			case "Prompts":
				glyphStyle = th.Style().Fg(th.Accent)
			case "Resources":
				glyphStyle = th.Style().Fg(th.Dim)
			}

			metaText := ansi.Truncate(c.Meta, max(12, innerW/2), "…")
			metaW := ansi.Width(metaText)
			// Prefix is "  " (or "▎ ") + "  " + glyph + " " = 6 cols.
			nameBudget := max(1, innerW-6-metaW-2-1)
			nameText := ansi.Truncate(c.Name, nameBudget, "…")
			gap := max(2, innerW-6-ansi.Width(nameText)-metaW-1)

			var line string
			if isSel {
				line = renderSurfaceRow(th, innerW,
					surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
					surfaceSpan{text: "   ", style: th.Style()},
					surfaceSpan{text: glyph, style: glyphStyle},
					surfaceSpan{text: " ", style: th.Style()},
					surfaceSpan{text: nameText, style: th.Style().Fg(th.TextBright).Bold()},
					surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
					surfaceSpan{text: metaText, style: th.Style().Fg(th.Muted)},
					surfaceSpan{text: " ", style: th.Style()},
				)
			} else {
				nameStyle := th.Style().Fg(th.Text)
				if c.Kind == "Tools" && c.State == ToolStateOff {
					nameStyle = th.Style().Fg(th.Dim)
				}
				line = ansi.Truncate("    "+glyphStyle.Render(glyph)+" "+nameStyle.Render(nameText)+strings.Repeat(" ", gap)+th.Fg(th.Dim, metaText)+" ", innerW, "…")
			}
			rows = append(rows, detailRow{text: line, capIdx: i})
		}
	}

	listVis := max(1, detailBodyHeight-2)
	selRowIdx := -1
	for idx, r := range rows {
		if r.capIdx == p.detailSel && p.detailSel >= 0 {
			selRowIdx = idx
			break
		}
	}
	if len(rows) > listVis {
		if selRowIdx >= 0 {
			topTarget := selRowIdx
			if topTarget > 0 && rows[topTarget-1].isHeader {
				topTarget--
			}
			if topTarget < p.detailScroll {
				p.detailScroll = topTarget
			}
			if selRowIdx >= p.detailScroll+listVis {
				p.detailScroll = selRowIdx - listVis + 1
			}
		}
		maxScroll := max(0, len(rows)-listVis)
		p.detailScroll = max(0, min(p.detailScroll, maxScroll))
	} else {
		p.detailScroll = 0
	}

	end := min(len(rows), p.detailScroll+listVis)
	body := make([]string, 0, 2+(end-p.detailScroll))
	body = append(body, summaryLine, "")
	p.detailRowMap = make([]int, 0, len(body)+(end-p.detailScroll))
	p.detailRowMap = append(p.detailRowMap, -1, -1)
	for i := p.detailScroll; i < end; i++ {
		body = append(body, rows[i].text)
		p.detailRowMap = append(p.detailRowMap, rows[i].capIdx)
	}
	p.visibleRows = len(body)

	var hintParts []string
	if len(srv.Capabilities) > 0 {
		hintParts = append(hintParts, "↑/↓ browse")
	}
	if srv.Connected {
		hintParts = append(hintParts, "Ctrl+R reconnect", "Ctrl+D disconnect")
	} else if srv.Connecting {
		hintParts = append(hintParts, "Ctrl+D disconnect")
	} else {
		hintParts = append(hintParts, "Enter connect")
	}
	if srv.Removable {
		hintParts = append(hintParts, "Ctrl+X remove")
	}
	hintParts = append(hintParts, "←/Esc back")

	return RenderCard(ctx, cols, CardFrame{
		Glyph:         "⬡",
		Title:         "MCP Servers",
		Breadcrumb:    srv.Name,
		Focused:       p.focused,
		Body:          body,
		MinBodyHeight: detailBodyHeight,
		MaxBodyHeight: detailBudget,
		Footer:        footer,
		Toast:         p.statusText,
		ToastErr:      p.statusErr,
		ToastWarn:     p.confirmID != "",
		Hints:         strings.Join(hintParts, " · "),
	})
}
