package overlay

import (
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/task"
)

// NewTaskViewer builds San's bordered /tasks overlay with live status dots,
// Enter (scrollable detail output sub-view), and x (stop running task).
func NewTaskViewer(tasks []task.TaskInfo, onStop func(task.TaskInfo), onCancel func()) *ListPanel {
	byID := make(map[string]task.TaskInfo, len(tasks))
	rows := make([]ListRow, len(tasks))
	for i, info := range tasks {
		byID[info.ID] = info
		name := info.Description
		if name == "" {
			name = info.Command
		}
		if name == "" {
			name = info.ID
		}
		dur := ""
		if !info.StartTime.IsZero() {
			if !info.EndTime.IsZero() {
				dur = fmt.Sprintf("%.1fs", info.EndTime.Sub(info.StartTime).Seconds())
			} else {
				dur = fmt.Sprintf("%.1fs", time.Since(info.StartTime).Seconds())
			}
		}
		meta := string(info.Type) + " · " + string(info.Status)
		if dur != "" {
			meta += " · " + dur
		}
		body := strings.TrimSpace(info.Output)
		if info.Error != "" {
			if body != "" {
				body += "\n\nError: " + info.Error
			} else {
				body = "Error: " + info.Error
			}
		}
		if body == "" {
			body = fmt.Sprintf("Task %s (%s)\nCommand: %s", info.ID, info.Status, info.Command)
		}
		rows[i] = ListRow{
			ID:          info.ID,
			Name:        name,
			Meta:        meta,
			Description: info.Command,
			DetailBody:  body,
			Enabled:     info.Status == task.StatusCompleted,
			Warning:     info.Status == task.StatusRunning,
			Error:       info.Status == task.StatusFailed,
		}
	}
	return NewListPanel(rows, ListPanelOptions{
		Glyph:             "⚙",
		Title:             "Tasks",
		Tagline:           "background shells and agents",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Type to filter tasks...",
		EmptyMessage:      "No background tasks",
		Hints:             "↑/↓ navigate · Enter inspect output · Ctrl+X stop running · Esc close",
		Shortcuts:         map[rune]string{'x': "stop"},
		ConfirmActions:    map[string]string{"stop": "stop"},
		OnAction: func(r ListRow, key string) {
			if key == "stop" && onStop != nil {
				if info, ok := byID[r.ID]; ok {
					onStop(info)
				}
			}
		},
		OnCancel: onCancel,
	})
}
