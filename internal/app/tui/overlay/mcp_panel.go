package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

// MCPServerEntry is one server row in MCPPanel.
type MCPServerEntry struct {
	ID          string
	Name        string
	Meta        string
	Description string
	Connected   bool
	Connecting  bool
	Error       bool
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
	OnCancel     func()
}

// MCPPanel is San's standalone /mcp overlay for managing MCP server
// connections and inspecting exposed tools, skills, prompts, and resources.
type MCPPanel struct {
	tui.Node
	data    MCPData
	cb      MCPCallbacks
	sel     int
	scroll  int
	focused bool

	confirmDisconnectID string
	statusText          string
	statusErr           bool
	statusGen           uint64

	firstRowY   int
	visibleRows int
}

func NewMCPPanel(data MCPData, cb MCPCallbacks) *MCPPanel {
	p := &MCPPanel{
		data: data,
		cb:   cb,
	}
	p.clampSelection()
	return p
}

func (p *MCPPanel) Focused() bool     { return p.focused }
func (p *MCPPanel) SetFocused(f bool) { p.focused = f; p.Changed() }

// Reload replaces the server snapshot while preserving the selected server ID.
func (p *MCPPanel) Reload(data MCPData) {
	p.confirmDisconnectID = ""
	var prevID string
	if p.sel >= 0 && p.sel < len(p.data.Servers) {
		prevID = p.data.Servers[p.sel].ID
	}
	p.data = data
	if prevID != "" {
		for i, srv := range p.data.Servers {
			if srv.ID == prevID {
				p.sel = i
				break
			}
		}
	}
	p.clampSelection()
	p.Changed()
}

func (p *MCPPanel) SetStatus(text string, isErr bool) {
	p.statusGen++
	p.statusText = text
	p.statusErr = isErr
	p.Changed()
}

func (p *MCPPanel) StatusGen() uint64 { return p.statusGen }

func (p *MCPPanel) ClearStatus() {
	if p.statusText == "" && !p.statusErr {
		return
	}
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

func (p *MCPPanel) clearConfirmStatus() {
	if p.confirmDisconnectID != "" {
		p.confirmDisconnectID = ""
		p.clearStatusSilent()
	}
}

func (p *MCPPanel) clampSelection() {
	if len(p.data.Servers) == 0 {
		p.sel = 0
		p.scroll = 0
		return
	}
	p.sel = max(0, min(p.sel, len(p.data.Servers)-1))
}

func (p *MCPPanel) HandleKey(k term.KeyEvent) bool {
	if k.Code == term.KeyEscape {
		if p.confirmDisconnectID != "" {
			p.clearConfirmStatus()
			p.Changed()
			return true
		}
		if p.cb.OnCancel != nil {
			p.cb.OnCancel()
		}
		return true
	}

	total := len(p.data.Servers)
	if total == 0 {
		return true
	}

	switch k.Code {
	case term.KeyUp:
		p.clearConfirmStatus()
		p.clearStatusSilent()
		p.sel = (p.sel - 1 + total) % total
		p.Changed()
	case term.KeyDown:
		p.clearConfirmStatus()
		p.clearStatusSilent()
		p.sel = (p.sel + 1) % total
		p.Changed()
	case term.KeyEnter:
		p.clearConfirmStatus()
		if p.cb.OnConnect != nil {
			p.cb.OnConnect(p.data.Servers[p.sel])
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) {
			srv := p.data.Servers[p.sel]
			switch k.Rune {
			case 'r', 'R':
				p.clearConfirmStatus()
				if p.cb.OnConnect != nil {
					p.cb.OnConnect(srv)
				}
			case 'd', 'D':
				if !srv.Connected && !srv.Connecting {
					p.clearConfirmStatus()
					p.SetStatus(fmt.Sprintf("%s is not connected", srv.Name), false)
					return true
				}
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

func (p *MCPPanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	total := len(p.data.Servers)
	if e.Type == term.MouseWheel && total > 0 {
		p.clearConfirmStatus()
		p.clearStatusSilent()
		if e.WheelDelta < 0 {
			p.sel = max(0, p.sel-1)
		} else {
			p.sel = min(total-1, p.sel+1)
		}
		p.Changed()
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		rel := e.Y - p.firstRowY
		if rel >= 0 && rel < p.visibleRows {
			idx := p.scroll + rel
			if idx >= 0 && idx < total {
				if p.sel == idx {
					p.clearConfirmStatus()
					if p.cb.OnConnect != nil {
						p.cb.OnConnect(p.data.Servers[idx])
					}
				} else {
					p.sel = idx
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

func (p *MCPPanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(1, cols-cardFrameWidth)
		p.firstRowY = CardBodyStartY(false, false)

		desc := ""
		if p.sel >= 0 && p.sel < len(p.data.Servers) {
			desc = p.data.Servers[p.sel].Description
		}
		footer := buildPanelFooter(th, desc, innerW)

		budget := CardBodyHeight(ctx.Viewport.Height, false, false)
		footerNeed := len(footer)
		if footerNeed > 0 {
			footerNeed++
		}
		vis := max(1, budget-footerNeed)
		if len(p.data.Servers) > vis {
			if p.sel < p.scroll {
				p.scroll = p.sel
			}
			if p.sel >= p.scroll+vis {
				p.scroll = p.sel - vis + 1
			}
			maxScroll := max(0, len(p.data.Servers)-vis)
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
				emptyHint = "Add servers in .san/mcp.json or run: san mcp add …"
			}
			body = append(body,
				"  "+th.Fg(th.Dim, emptyTitle),
				"  "+th.Style().Fg(th.Dim).Italic().Render(ansi.Truncate(emptyHint, max(1, innerW-2), "…")),
			)
			p.visibleRows = 0
		} else {
			end := min(len(p.data.Servers), p.scroll+vis)
			p.visibleRows = end - p.scroll
			for i := p.scroll; i < end; i++ {
				srv := p.data.Servers[i]
				isSel := i == p.sel
				dotChar := "○"
				dotStyle := th.Style().Fg(th.Dim)
				if srv.Error {
					dotChar = "●"
					dotStyle = th.Style().Fg(th.Error)
				} else if srv.Connecting {
					dotChar = "●"
					dotStyle = th.Style().Fg(th.Warning)
				} else if srv.Connected {
					dotChar = "●"
					dotStyle = th.Style().Fg(th.Success)
				}
				metaText := ansi.Truncate(srv.Meta, max(12, innerW*2/3), "…")
				metaStyle := th.Style().Fg(th.Muted)
				if srv.Error {
					metaStyle = th.Style().Fg(th.Error)
				}
				metaW := ansi.Width(metaText)
				nameBudget := max(1, innerW-4-metaW-1-2)
				nameText := ansi.Truncate(srv.Name, nameBudget, "…")
				gap := max(2, innerW-4-ansi.Width(nameText)-metaW-1)
				if isSel {
					body = append(body, renderSurfaceRow(th, innerW,
						surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
						surfaceSpan{text: " ", style: th.Style()},
						surfaceSpan{text: dotChar, style: dotStyle},
						surfaceSpan{text: " ", style: th.Style()},
						surfaceSpan{text: nameText, style: th.Style().Fg(th.TextBright).Bold()},
						surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
						surfaceSpan{text: metaText, style: metaStyle},
						surfaceSpan{text: " ", style: th.Style()},
					))
					continue
				}
				prefix := "  " + dotStyle.Render(dotChar) + " "
				body = append(body, ansi.Truncate(prefix+th.Fg(th.Text, nameText)+strings.Repeat(" ", gap)+metaStyle.Render(metaText)+" ", innerW, "…"))
			}
		}

		hints := "Esc close"
		if len(p.data.Servers) > 0 {
			sel := p.data.Servers[p.sel]
			if sel.Connected {
				hints = "↑/↓ navigate · Enter/Ctrl+R reconnect · Ctrl+D disconnect · Esc close"
			} else if sel.Connecting {
				hints = "↑/↓ navigate · Ctrl+D disconnect · Esc close"
			} else {
				hints = "↑/↓ navigate · Enter/Ctrl+R connect · Esc close"
			}
		}

		return RenderCard(ctx, cols, CardFrame{
			Glyph:         "⬡",
			Title:         "MCP",
			Tagline:       p.data.Tagline,
			Focused:       p.focused,
			Body:          body,
			MinBodyHeight: 8,
			Footer:        footer,
			Toast:         p.statusText,
			ToastErr:      p.statusErr,
			ToastWarn:     p.confirmDisconnectID != "",
			Hints:         hints,
		})
	})
}
