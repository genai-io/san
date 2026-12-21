package overlay

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// TreeFilterMode controls which session tree nodes are visible in TreePanel.
type TreeFilterMode int

const (
	TreeFilterDefault TreeFilterMode = iota
	TreeFilterUser
	TreeFilterAll
)

// TreeNodeItem represents a single compacted row in the /tree overlay.
type TreeNodeItem struct {
	Seq            uint64
	Prefix         string // tree connector prefix (e.g. "├─ ", "└─ ", "│  ")
	Kind           string // "root", "you", "ai", "compact", "branch"
	Label          string // optional bookmark label
	Preview        string // single-line summary
	FullText       string // full content for the bottom preview pane
	OnActiveBranch bool   // true on the path from root to HEAD
	IsHead         bool   // true for the current HEAD node
}

// TreePanelOptions configures the dedicated /tree session branch overlay.
type TreePanelOptions struct {
	BranchCount int
	BuildRows   func(mode TreeFilterMode) []TreeNodeItem
	OnSwitch    func(seq uint64, summarize bool)
	OnCancel    func()
}

// TreePanel renders a compact single-line tree view of the current session's
// branches with clear active-path vs inactive-branch styling, live bottom
// preview, Tab filter switching (Default / User / All), and Enter / Ctrl+S
// branch switching.
type TreePanel struct {
	tui.Node
	opts      TreePanelOptions
	mode      TreeFilterMode
	allRows   []TreeNodeItem
	filtered  []TreeNodeItem
	query     []rune
	selected  int
	scrollTop int
	focused   bool

	tabSpans   []tabSpan
	tabRowY    int
	firstListY int
	visibleEnd int
}

var treeFilterTabs = []string{"Default", "User", "All"}

func NewTreePanel(opts TreePanelOptions) *TreePanel {
	p := &TreePanel{
		opts: opts,
		mode: TreeFilterDefault,
	}
	p.rebuildRows(true)
	return p
}

func (p *TreePanel) rebuildRows(selectHead bool) {
	var prevSeq uint64
	if !selectHead && p.selected >= 0 && p.selected < len(p.filtered) {
		prevSeq = p.filtered[p.selected].Seq
	}
	if p.opts.BuildRows != nil {
		p.allRows = p.opts.BuildRows(p.mode)
	} else {
		p.allRows = nil
	}
	p.applyFilter(selectHead, prevSeq)
}

func (p *TreePanel) applyFilter(selectHead bool, preferSeq uint64) {
	q := strings.ToLower(strings.TrimSpace(string(p.query)))
	p.filtered = p.filtered[:0]
	for _, item := range p.allRows {
		if q != "" {
			hay := strings.ToLower(fmt.Sprintf("#%d %s %s %s", item.Seq, item.Kind, item.Label, item.Preview))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		p.filtered = append(p.filtered, item)
	}

	p.selected = 0
	if preferSeq != 0 {
		for i, item := range p.filtered {
			if item.Seq == preferSeq {
				p.selected = i
				break
			}
		}
	} else if selectHead {
		for i, item := range p.filtered {
			if item.IsHead {
				p.selected = i
				break
			}
		}
	}
	p.scrollTop = 0
	p.ensureVisible(12)
	p.Changed()
}

func (p *TreePanel) ensureVisible(maxRows int) {
	if maxRows < 1 {
		maxRows = 1
	}
	if p.selected < p.scrollTop {
		p.scrollTop = p.selected
	}
	if p.selected >= p.scrollTop+maxRows {
		p.scrollTop = p.selected - maxRows + 1
	}
	if p.scrollTop < 0 {
		p.scrollTop = 0
	}
}

func (p *TreePanel) SetFocused(focused bool) {
	p.focused = focused
	p.Changed()
}

func (p *TreePanel) HandleKey(ev term.KeyEvent) bool {
	switch ev.Code {
	case term.KeyEscape:
		if len(p.query) > 0 {
			p.query = nil
			p.applyFilter(true, 0)
			return true
		}
		if p.opts.OnCancel != nil {
			p.opts.OnCancel()
		}
		return true

	case term.KeyUp:
		if p.selected > 0 {
			p.selected--
			p.Changed()
		}
		return true

	case term.KeyDown:
		if p.selected < len(p.filtered)-1 {
			p.selected++
			p.Changed()
		}
		return true

	case term.KeyPgUp:
		p.selected = max(0, p.selected-8)
		p.Changed()
		return true

	case term.KeyPgDown:
		if len(p.filtered) > 0 {
			p.selected = min(len(p.filtered)-1, p.selected+8)
			p.Changed()
		}
		return true

	case term.KeyTab:
		if ev.Mod.Has(term.ModShift) {
			p.mode = (p.mode + TreeFilterMode(len(treeFilterTabs)) - 1) % TreeFilterMode(len(treeFilterTabs))
		} else {
			p.mode = (p.mode + 1) % TreeFilterMode(len(treeFilterTabs))
		}
		p.rebuildRows(false)
		return true

	case term.KeyEnter:
		if len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
			if p.opts.OnSwitch != nil {
				p.opts.OnSwitch(p.filtered[p.selected].Seq, false)
			}
		}
		return true

	case term.KeyBackspace:
		if len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
			p.applyFilter(true, 0)
		}
		return true

	case term.KeyRune:
		if ev.Mod.Has(term.ModCtrl) {
			switch ev.Rune {
			case 's', 'S':
				if len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
					if p.opts.OnSwitch != nil {
						p.opts.OnSwitch(p.filtered[p.selected].Seq, true)
					}
				}
				return true
			case 'u', 'U':
				p.query = nil
				p.applyFilter(true, 0)
				return true
			}
			return true
		}
		if !ev.Mod.Has(term.ModAlt) && ev.Rune >= 32 {
			p.query = append(p.query, ev.Rune)
			p.applyFilter(false, 0)
			return true
		}
	}
	return false
}

func (p *TreePanel) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel {
		if len(p.filtered) > 0 {
			if e.WheelDelta < 0 {
				p.selected = max(0, p.selected-1)
			} else {
				p.selected = min(len(p.filtered)-1, p.selected+1)
			}
			p.Changed()
		}
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		if e.Y == p.tabRowY {
			for i, sp := range p.tabSpans {
				if e.X >= sp.StartX && e.X < sp.EndX {
					p.mode = TreeFilterMode(i)
					p.rebuildRows(false)
					return tui.MouseResult{Handled: true}
				}
			}
		}
		if e.Y >= p.firstListY && p.visibleEnd > p.scrollTop {
			idx := p.scrollTop + (e.Y - p.firstListY)
			if idx >= p.scrollTop && idx < p.visibleEnd && idx < len(p.filtered) {
				if idx == p.selected && p.opts.OnSwitch != nil {
					p.opts.OnSwitch(p.filtered[idx].Seq, false)
				} else {
					p.selected = idx
					p.Changed()
				}
				return tui.MouseResult{Handled: true}
			}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (p *TreePanel) Render(ctx tui.RenderContext, width int) []string {
	return p.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inner := max(24, cols-cardFrameWidth)

		_, p.tabSpans = layoutTabStrip(th, treeFilterTabs, int(p.mode), inner)
		p.tabRowY = cardTabRowY

		budget := CardBodyHeight(ctx.Viewport.Height, true, true)
		footerSlots := 2
		maxVisible := max(1, budget-footerSlots-1)
		p.ensureVisible(maxVisible)

		body := make([]string, 0, maxVisible)
		if len(p.filtered) == 0 {
			body = append(body, th.Fg(th.Muted, "  No matching tree nodes"))
			p.visibleEnd = 0
		} else {
			end := min(len(p.filtered), p.scrollTop+maxVisible)
			p.visibleEnd = end
			for i := p.scrollTop; i < end; i++ {
				body = append(body, p.renderRow(p.filtered[i], i == p.selected, inner, th))
			}
		}
		p.firstListY = CardBodyStartY(true, true)

		var footer []string
		if len(p.filtered) > 0 && p.selected >= 0 && p.selected < len(p.filtered) {
			sel := p.filtered[p.selected]
			header := fmt.Sprintf("Preview (#%d · %s)", sel.Seq, sel.Kind)
			if sel.Label != "" {
				header += " [" + sel.Label + "]"
			}
			footer = append(footer, th.Style().Fg(th.Muted).Bold().Render(header))
			previewText := strings.Join(strings.Fields(strings.TrimSpace(sel.FullText)), " ")
			if previewText == "" {
				previewText = sel.Preview
			}
			if previewText != "" {
				footer = append(footer, th.Fg(th.Text, ansi.Truncate(previewText, inner, "…")))
			}
		}

		count := ""
		if len(p.query) > 0 {
			count = fmt.Sprintf("(%d/%d)", len(p.filtered), len(p.allRows))
		}
		tagline := fmt.Sprintf("%d branch(es) · ● active · ○ other", max(1, p.opts.BranchCount))

		return RenderCard(ctx, cols, CardFrame{
			Glyph:       "⎇",
			Title:       "Session Tree",
			Tagline:     tagline,
			Tabs:        treeFilterTabs,
			ActiveTab:   int(p.mode),
			Searchable:  true,
			SearchQuery: string(p.query),
			SearchHint:  "Filter nodes by text, #seq, or label...",
			SearchCount: count,
			Focused:     p.focused,
			ShowCursor:  p.focused,
			Body:        body,
			Footer:      footer,
			Hints:       "↑/↓ move · Enter switch · Ctrl+S switch+summary · Tab filter · Esc close",
		})
	})
}

func (p *TreePanel) renderRow(item TreeNodeItem, selected bool, width int, th *theme.Theme) string {
	var marker, treeStr, seqStr string
	var textColor theme.Color
	switch {
	case item.IsHead:
		marker = th.Style().Fg(th.Focus).Bold().Render("◆")
		treeStr = th.Fg(th.Muted, item.Prefix)
		seqStr = th.Style().Fg(th.Focus).Bold().Render(fmt.Sprintf("#%d %-7s", item.Seq, item.Kind))
		textColor = th.TextBright
	case item.OnActiveBranch:
		marker = th.Fg(th.Success, "●")
		treeStr = th.Fg(th.Muted, item.Prefix)
		seqStr = th.Fg(th.Muted, fmt.Sprintf("#%d %-7s", item.Seq, item.Kind))
		textColor = th.Text
	default:
		marker = th.Fg(th.Dim, "○")
		treeStr = th.Fg(th.Dim, item.Prefix)
		seqStr = th.Fg(th.Dim, fmt.Sprintf("#%d %-7s", item.Seq, item.Kind))
		textColor = th.Dim
	}

	var badge string
	badgeWidth := 0
	if item.IsHead {
		badge = " " + th.Style().Fg(th.Focus).Bold().Render("HEAD")
		badgeWidth = 5
	}

	prefix := " " + treeStr + marker + " " + seqStr
	if item.Label != "" {
		prefix += " " + th.Fg(th.Focus, "["+item.Label+"]")
	}
	prefix += " "

	prefixWidth := ansi.Width(prefix)
	avail := width - prefixWidth - badgeWidth
	preview := ""
	if avail > 2 && item.Preview != "" {
		txt := ansi.Truncate(item.Preview, avail, "…")
		if item.IsHead {
			preview = th.Style().Fg(textColor).Bold().Render(txt)
		} else {
			preview = th.Fg(textColor, txt)
		}
	}

	line := prefix + preview
	if badge != "" {
		pad := width - ansi.Width(line) - badgeWidth
		if pad > 0 {
			line += strings.Repeat(" ", pad)
		}
		line += badge
	}
	if pad := width - ansi.Width(line); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	if selected {
		return th.Style().Bg(th.SurfaceBg).Render(line)
	}
	return line
}
