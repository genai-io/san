package overlay

import (
	"fmt"

	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/widget"
)

// TaskViewer lets the user browse running and recent background tasks.
type TaskViewer struct {
	box *widget.Box
}

func NewTaskViewer(tasks []task.TaskInfo, onSelect func(task.TaskInfo), onCancel func()) *TaskViewer {
	items := make([]widget.SelectItem, len(tasks))
	byID := make(map[string]task.TaskInfo, len(tasks))
	for i, info := range tasks {
		byID[info.ID] = info
		label := info.Description
		if label == "" {
			label = info.Command
		}
		if label == "" {
			label = info.ID
		}
		items[i] = widget.SelectItem{
			Label:       fmt.Sprintf("[%s] %s", info.Status, label),
			Value:       info.ID,
			Description: string(info.Type),
		}
	}
	list := widget.NewSelectList(widget.SelectListOptions{
		Items:      items,
		Searchable: true,
		MaxVisible: 10,
		OnSelect: func(it widget.SelectItem) {
			if info, ok := byID[it.Value]; ok && onSelect != nil {
				onSelect(info)
			}
		},
		OnCancel: onCancel,
	})
	return &TaskViewer{
		box: widget.NewBox(list, widget.BoxOptions{
			Title:  "Background Tasks",
			Border: widget.BorderRounded,
			PadX:   1,
		}),
	}
}

func (t *TaskViewer) Focused() bool                           { return t.box.Focused() }
func (t *TaskViewer) SetFocused(f bool)                       { t.box.SetFocused(f) }
func (t *TaskViewer) HandleKey(k term.KeyEvent) tui.KeyResult { return t.box.HandleKey(k) }
func (t *TaskViewer) HandleMouse(e term.MouseEvent) tui.MouseResult {
	return t.box.HandleMouse(e)
}
func (t *TaskViewer) Render(ctx tui.RenderContext, width int) tui.Lines {
	return t.box.Render(ctx, width)
}
