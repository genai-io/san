package overlay

import (
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// ModelChoice describes one selectable provider/model pair.
type ModelChoice struct {
	ProviderID string
	AuthMethod string
	ModelID    string
	Display    string
	Current    bool
}

// ModelPicker is a searchable Overlay for switching the active model.
type ModelPicker struct {
	box *widget.Box
}

func NewModelPicker(choices []ModelChoice, onPick func(ModelChoice), onCancel func()) *ModelPicker {
	items := make([]widget.SelectItem, len(choices))
	byKey := make(map[string]ModelChoice, len(choices))
	for i, c := range choices {
		key := c.ProviderID + "::" + c.ModelID
		byKey[key] = c
		label := c.Display
		if label == "" {
			label = c.ModelID
		}
		if c.Current {
			label = "● " + label
		}
		items[i] = widget.SelectItem{
			Label:       label,
			Value:       key,
			Description: c.ProviderID,
		}
	}
	list := widget.NewSelectList(widget.SelectListOptions{
		Items:      items,
		Searchable: true,
		MaxVisible: 12,
		OnSelect: func(it widget.SelectItem) {
			if choice, ok := byKey[it.Value]; ok && onPick != nil {
				onPick(choice)
			}
		},
		OnCancel: onCancel,
	})
	return &ModelPicker{
		box: widget.NewBox(list, widget.BoxOptions{
			Title:  "Select Model",
			Border: widget.BorderRounded,
			PadX:   1,
		}),
	}
}

func (m *ModelPicker) Focused() bool                           { return m.box.Focused() }
func (m *ModelPicker) SetFocused(f bool)                       { m.box.SetFocused(f) }
func (m *ModelPicker) HandleKey(k term.KeyEvent) tui.KeyResult { return m.box.HandleKey(k) }
func (m *ModelPicker) HandleMouse(e term.MouseEvent) tui.MouseResult {
	return m.box.HandleMouse(e)
}
func (m *ModelPicker) Render(ctx tui.RenderContext, width int) tui.Lines {
	return m.box.Render(ctx, width)
}
