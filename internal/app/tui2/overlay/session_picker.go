package overlay

import (
	"fmt"
	"time"

	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// SessionPicker is a searchable Overlay for resuming a previous session.
type SessionPicker struct {
	box *widget.Box
}

func NewSessionPicker(sessions []session.Overview, onPick func(session.Overview), onCancel func()) *SessionPicker {
	items := make([]widget.SelectItem, len(sessions))
	byID := make(map[string]session.Overview, len(sessions))
	for i, s := range sessions {
		byID[s.SessionID] = s
		title := s.Title
		if title == "" {
			title = s.LastPrompt
		}
		if title == "" {
			title = s.SessionID
		}
		when := time.UnixMilli(s.LastActive).Format("01-02 15:04")
		desc := fmt.Sprintf("%s · %d msgs", when, s.Messages)
		if s.Model != "" {
			desc = s.Model + " · " + desc
		}
		items[i] = widget.SelectItem{
			Label:       title,
			Value:       s.SessionID,
			Description: desc,
		}
	}
	list := widget.NewSelectList(widget.SelectListOptions{
		Items:      items,
		Searchable: true,
		MaxVisible: 12,
		OnSelect: func(it widget.SelectItem) {
			if ov, ok := byID[it.Value]; ok && onPick != nil {
				onPick(ov)
			}
		},
		OnCancel: onCancel,
	})
	return &SessionPicker{
		box: widget.NewBox(list, widget.BoxOptions{
			Title:  "Resume Session",
			Border: widget.BorderRounded,
			PadX:   1,
		}),
	}
}

func (s *SessionPicker) Focused() bool                           { return s.box.Focused() }
func (s *SessionPicker) SetFocused(f bool)                       { s.box.SetFocused(f) }
func (s *SessionPicker) HandleKey(k term.KeyEvent) tui.KeyResult { return s.box.HandleKey(k) }
func (s *SessionPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	return s.box.HandleMouse(e)
}
func (s *SessionPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.box.Render(ctx, width)
}
