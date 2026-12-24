package overlay

import (
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

type DeskMenuMode int

const (
	DeskMenuActions DeskMenuMode = iota
	DeskMenuRename
	DeskMenuReply
)

type DeskMenuAction struct {
	ID      string
	Label   string
	Key     rune
	KeyHint string
	Warning bool
}

type DeskSessionMenuOptions struct {
	Glyph       string
	Name        string
	Role        string
	Tagline     string
	Actions     []DeskMenuAction
	InitialMode DeskMenuMode
	OnAction    func(actionID string)
	OnRename    func(newName, newRole string) error
	OnReply     func(message string) error
	OnCancel    func()
}

type deskMenuHitRows struct {
	firstAction int
	nameInput   int
	roleInput   int
	replyInput  int
}

func (r *deskMenuHitRows) reset() {
	*r = deskMenuHitRows{firstAction: -1, nameInput: -1, roleInput: -1, replyInput: -1}
}

type DeskSessionMenu struct {
	tui.Node
	opts       DeskSessionMenuOptions
	mode       DeskMenuMode
	selected   int
	focused    bool
	renameStep int // 0 = name, 1 = role
	nameBuf    []rune
	roleBuf    []rune
	replyBuf   []rune
	errText    string
	hitRows    deskMenuHitRows
}

var (
	_ tui.Focusable    = (*DeskSessionMenu)(nil)
	_ tui.KeyHandler   = (*DeskSessionMenu)(nil)
	_ tui.PasteHandler = (*DeskSessionMenu)(nil)
	_ tui.MouseHandler = (*DeskSessionMenu)(nil)
)

func NewDeskSessionMenu(opts DeskSessionMenuOptions) *DeskSessionMenu {
	m := &DeskSessionMenu{
		opts:    opts,
		mode:    opts.InitialMode,
		nameBuf: []rune(opts.Name),
		roleBuf: []rune(opts.Role),
	}
	m.hitRows.reset()
	return m
}

func (m *DeskSessionMenu) Mode() DeskMenuMode { return m.mode }
func (m *DeskSessionMenu) Focused() bool      { return m.focused }
func (m *DeskSessionMenu) SetFocused(f bool) {
	m.focused = f
	m.Changed()
}

func (m *DeskSessionMenu) enterRename() {
	m.mode = DeskMenuRename
	m.renameStep = 0
	m.nameBuf = []rune(m.opts.Name)
	m.roleBuf = []rune(m.opts.Role)
	m.errText = ""
	m.Changed()
}

func (m *DeskSessionMenu) enterReply() {
	m.mode = DeskMenuReply
	m.replyBuf = nil
	m.errText = ""
	m.Changed()
}

func (m *DeskSessionMenu) HandlePaste(e term.PasteEvent) bool {
	if m.mode == DeskMenuActions {
		return false
	}
	clean := strings.ReplaceAll(strings.ReplaceAll(e.Text, "\r", ""), "\n", " ")
	if clean == "" {
		return true
	}
	buf := m.activeEditBuf()
	*buf = append(*buf, []rune(clean)...)
	m.errText = ""
	m.Changed()
	return true
}

func (m *DeskSessionMenu) activeEditBuf() *[]rune {
	if m.mode == DeskMenuReply {
		return &m.replyBuf
	}
	if m.renameStep == 1 {
		return &m.roleBuf
	}
	return &m.nameBuf
}

func (m *DeskSessionMenu) HandleKey(k term.KeyEvent) bool {
	if k.Code == term.KeyRune && k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) && k.Rune == 'c' {
		if m.opts.OnCancel != nil {
			m.opts.OnCancel()
		}
		return true
	}
	switch m.mode {
	case DeskMenuRename:
		return m.handleRenameKey(k)
	case DeskMenuReply:
		return m.handleReplyKey(k)
	default:
		return m.handleActionsKey(k)
	}
}

func (m *DeskSessionMenu) handleActionsKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if m.opts.OnCancel != nil {
			m.opts.OnCancel()
		}
		return true
	case term.KeyUp:
		if len(m.opts.Actions) > 0 {
			m.selected = (m.selected - 1 + len(m.opts.Actions)) % len(m.opts.Actions)
			m.Changed()
		}
		return true
	case term.KeyDown:
		if len(m.opts.Actions) > 0 {
			m.selected = (m.selected + 1) % len(m.opts.Actions)
			m.Changed()
		}
		return true
	case term.KeyEnter:
		if m.selected >= 0 && m.selected < len(m.opts.Actions) {
			m.triggerAction(m.opts.Actions[m.selected].ID)
		}
		return true
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if k.Rune == 'k' {
				if len(m.opts.Actions) > 0 {
					m.selected = (m.selected - 1 + len(m.opts.Actions)) % len(m.opts.Actions)
					m.Changed()
				}
				return true
			}
			if k.Rune == 'j' {
				if len(m.opts.Actions) > 0 {
					m.selected = (m.selected + 1) % len(m.opts.Actions)
					m.Changed()
				}
				return true
			}
			for _, a := range m.opts.Actions {
				if a.Key != 0 && a.Key == k.Rune {
					m.triggerAction(a.ID)
					return true
				}
			}
		}
	}
	return true
}

func (m *DeskSessionMenu) triggerAction(id string) {
	switch id {
	case "rename":
		m.enterRename()
	case "reply":
		m.enterReply()
	default:
		if m.opts.OnAction != nil {
			m.opts.OnAction(id)
		}
	}
}

func (m *DeskSessionMenu) handleRenameKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if m.opts.InitialMode == DeskMenuRename {
			if m.opts.OnCancel != nil {
				m.opts.OnCancel()
			}
			return true
		}
		m.mode = DeskMenuActions
		m.errText = ""
		m.Changed()
		return true
	case term.KeyTab, term.KeyDown, term.KeyUp:
		m.renameStep = (m.renameStep + 1) % 2
		m.Changed()
		return true
	case term.KeyEnter:
		newName := strings.TrimPrefix(strings.TrimSpace(string(m.nameBuf)), "@")
		newRole := strings.TrimSpace(string(m.roleBuf))
		if newName == "" {
			m.errText = "Name cannot be empty"
			m.renameStep = 0
			m.Changed()
			return true
		}
		if m.opts.OnRename != nil {
			if err := m.opts.OnRename(newName, newRole); err != nil {
				m.errText = err.Error()
				m.Changed()
				return true
			}
		}
		return true
	default:
		return m.editActiveBuf(k)
	}
}

func (m *DeskSessionMenu) handleReplyKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyEscape:
		if m.opts.InitialMode == DeskMenuReply {
			if m.opts.OnCancel != nil {
				m.opts.OnCancel()
			}
			return true
		}
		m.mode = DeskMenuActions
		m.errText = ""
		m.Changed()
		return true
	case term.KeyEnter:
		msg := strings.TrimSpace(string(m.replyBuf))
		if msg == "" {
			m.errText = "Message cannot be empty"
			m.Changed()
			return true
		}
		if m.opts.OnReply != nil {
			if err := m.opts.OnReply(msg); err != nil {
				m.errText = err.Error()
				m.Changed()
				return true
			}
		}
		return true
	default:
		return m.editActiveBuf(k)
	}
}

func (m *DeskSessionMenu) editActiveBuf(k term.KeyEvent) bool {
	buf := m.activeEditBuf()
	switch k.Code {
	case term.KeyBackspace:
		if len(*buf) > 0 {
			*buf = (*buf)[:len(*buf)-1]
			m.errText = ""
			m.Changed()
		}
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			switch k.Rune {
			case 'u':
				*buf = nil
				m.errText = ""
				m.Changed()
			case 'w':
				*buf = trimLastWordRunes(*buf)
				m.errText = ""
				m.Changed()
			}
			return true
		}
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			*buf = append(*buf, k.Rune)
			m.errText = ""
			m.Changed()
		}
	}
	return true
}

func trimLastWordRunes(r []rune) []rune {
	i := len(r)
	for i > 0 && r[i-1] == ' ' {
		i--
	}
	for i > 0 && r[i-1] != ' ' {
		i--
	}
	return r[:i]
}

func (m *DeskSessionMenu) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type != term.MousePress || e.Button != term.MouseLeft {
		return tui.MouseResult{Handled: true}
	}
	switch m.mode {
	case DeskMenuActions:
		if m.hitRows.firstAction >= 0 {
			idx := e.Y - m.hitRows.firstAction
			if idx >= 0 && idx < len(m.opts.Actions) {
				m.selected = idx
				m.triggerAction(m.opts.Actions[idx].ID)
				return tui.MouseResult{Handled: true, Focus: true}
			}
		}
	case DeskMenuRename:
		if e.Y == m.hitRows.nameInput {
			m.renameStep = 0
			m.Changed()
			return tui.MouseResult{Handled: true, Focus: true}
		}
		if e.Y == m.hitRows.roleInput {
			m.renameStep = 1
			m.Changed()
			return tui.MouseResult{Handled: true, Focus: true}
		}
	}
	return tui.MouseResult{Handled: true, Focus: true}
}

func (m *DeskSessionMenu) Render(ctx tui.RenderContext, width int) []string {
	if width <= 0 {
		return nil
	}
	return m.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		innerW := max(16, cols-cardFrameWidth)
		bodyStartY := CardBodyStartY(false, false) - 1
		m.hitRows.reset()

		glyph := m.opts.Glyph
		if glyph == "" {
			glyph = "●"
		}
		frame := CardFrame{
			Glyph:     glyph,
			Title:     m.opts.Name,
			Tagline:   m.opts.Tagline,
			Focused:   m.focused,
			Status:    m.errText,
			StatusErr: m.errText != "",
			Compact:   true,
		}

		switch m.mode {
		case DeskMenuRename:
			frame.Breadcrumb = "Rename"
			frame.Hints = "Tab next · Enter save · Esc back"
			m.hitRows.nameInput = bodyStartY + 1
			m.hitRows.roleInput = bodyStartY + 4
			frame.Body = []string{
				th.Fg(th.Muted, "Name"),
				renderDeskMenuInput(th, innerW, string(m.nameBuf), "session name", m.focused && m.renameStep == 0),
				"",
				th.Fg(th.Muted, "Role (optional)"),
				renderDeskMenuInput(th, innerW, string(m.roleBuf), "what this session owns", m.focused && m.renameStep == 1),
			}
		case DeskMenuReply:
			frame.Breadcrumb = "Reply"
			frame.Hints = "Enter send · Esc back"
			m.hitRows.replyInput = bodyStartY + 1
			frame.Body = []string{
				th.Fg(th.Muted, "Message to "+m.opts.Name),
				renderDeskMenuInput(th, innerW, string(m.replyBuf), "type message…", m.focused),
			}
		default:
			frame.Hints = "↑/↓ select · Enter run · Esc close"
			m.hitRows.firstAction = bodyStartY
			body := make([]string, 0, len(m.opts.Actions))
			for i, a := range m.opts.Actions {
				sel := i == m.selected
				body = append(body, renderDeskMenuActionRow(th, innerW, a, sel))
			}
			frame.Body = body
		}

		return RenderCard(ctx, cols, frame)
	})
}

func renderDeskMenuActionRow(th *theme.Theme, innerW int, a DeskMenuAction, selected bool) string {
	labelStyle := th.Style().Fg(th.Text)
	if a.Warning {
		labelStyle = th.Style().Fg(th.Warning)
	}
	if selected {
		if a.Warning {
			labelStyle = th.Style().Fg(th.Warning).Bold()
		} else {
			labelStyle = th.Style().Fg(th.TextBright).Bold()
		}
		spans := []surfaceSpan{
			{text: "▎", style: th.Style().Fg(th.Focus).Bold()},
			{text: " ", style: th.Style()},
			{text: a.Label, style: labelStyle},
		}
		if a.KeyHint != "" {
			lw := 2 + ansi.Width(a.Label)
			rw := ansi.Width(a.KeyHint)
			if lw+rw+3 <= innerW {
				gap := innerW - 1 - lw - rw
				spans = append(spans,
					surfaceSpan{text: strings.Repeat(" ", gap), style: th.Style()},
					surfaceSpan{text: a.KeyHint, style: th.Style().Fg(th.Dim)},
				)
			}
		}
		return renderSurfaceRow(th, innerW, spans...)
	}
	left := "  " + labelStyle.Render(a.Label)
	right := ""
	if a.KeyHint != "" {
		right = th.Fg(th.Dim, a.KeyHint)
	}
	lw := ansi.Width(left)
	rw := ansi.Width(right)
	if rw == 0 || lw+rw+3 > innerW {
		return ansi.Truncate(left, innerW, "…")
	}
	return left + strings.Repeat(" ", innerW-1-lw-rw) + right
}

func renderDeskMenuInput(th *theme.Theme, innerW int, value, placeholder string, active bool) string {
	var spans []surfaceSpan
	if active {
		spans = append(spans, surfaceSpan{text: "▎", style: th.Style().Fg(th.Focus)})
		spans = append(spans, surfaceSpan{text: " ", style: th.Style()})
	} else {
		spans = append(spans, surfaceSpan{text: "  ", style: th.Style()})
	}
	budget := max(4, innerW-4)
	if value == "" {
		if active {
			spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
		}
		spans = append(spans, surfaceSpan{text: ansi.Truncate(placeholder, budget, "…"), style: th.Style().Fg(th.Dim)})
	} else {
		clipped := clipInputTail(value, budget)
		st := th.Style().Fg(th.Text)
		if active {
			st = th.Style().Fg(th.TextBright)
		}
		spans = append(spans, surfaceSpan{text: clipped, style: st})
		if active {
			spans = append(spans, surfaceSpan{rawSeq: ansi.CursorMarker + ansi.SoftCursor(" ")})
		}
	}
	return renderSurfaceRow(th, innerW, spans...)
}
