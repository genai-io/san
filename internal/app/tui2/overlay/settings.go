package overlay

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// SettingAction is one interactive toggle/action inside the Settings overlay.
type SettingAction struct {
	ID          string
	Label       string
	Description string
}

// Settings presents a quick interactive settings/command menu overlay.
type Settings struct {
	box *widget.Box
}

func NewSettings(title string, actions []SettingAction, onPick func(id string), onCancel func()) *Settings {
	items := make([]widget.SelectItem, len(actions))
	for i, act := range actions {
		items[i] = widget.SelectItem{
			Label:       act.Label,
			Value:       act.ID,
			Description: act.Description,
		}
	}
	list := widget.NewSelectList(widget.SelectListOptions{
		Items:      items,
		Searchable: true,
		MaxVisible: 10,
		OnSelect: func(it widget.SelectItem) {
			if onPick != nil {
				onPick(it.Value)
			}
		},
		OnCancel: onCancel,
	})
	return &Settings{
		box: widget.NewBox(list, widget.BoxOptions{
			Title:  title,
			Border: widget.BorderRounded,
			PadX:   1,
		}),
	}
}

func (s *Settings) Focused() bool                           { return s.box.Focused() }
func (s *Settings) SetFocused(f bool)                       { s.box.SetFocused(f) }
func (s *Settings) HandleKey(k term.KeyEvent) tui.KeyResult { return s.box.HandleKey(k) }
func (s *Settings) HandleMouse(e term.MouseEvent) tui.MouseResult {
	return s.box.HandleMouse(e)
}
func (s *Settings) Render(ctx tui.RenderContext, width int) tui.Lines {
	return s.box.Render(ctx, width)
}
