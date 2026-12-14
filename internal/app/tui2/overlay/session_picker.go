package overlay

import (
	"fmt"
	"time"

	"github.com/genai-io/san/internal/session"
)

// NewSessionPicker builds San's bordered, searchable /resume overlay with
// Enter (resume), f (fork), and d (delete) actions.
func NewSessionPicker(sessions []session.Overview, onAction func(ov session.Overview, action string), onCancel func()) *ListPanel {
	byID := make(map[string]session.Overview, len(sessions))
	rows := make([]ListRow, len(sessions))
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
		meta := fmt.Sprintf("%s · %d msgs", when, s.Messages)
		if s.Model != "" {
			meta = s.Model + " · " + meta
		}
		rows[i] = ListRow{
			ID:          s.SessionID,
			Name:        title,
			Meta:        meta,
			Description: fmt.Sprintf("Session %s · %s", s.SessionID, s.InitialCWD),
		}
	}
	return NewListPanel(rows, ListPanelOptions{
		Glyph:          "↺",
		Title:          "Sessions",
		Tagline:        "resume or fork a conversation",
		Searchable:     true,
		SearchHint:     "Type to filter sessions...",
		EmptyMessage:   "No saved sessions match the filter",
		Hints:          "↑/↓ navigate · Enter resume · Ctrl+F fork · Ctrl+D delete · Esc close",
		Shortcuts:      map[rune]string{'f': "fork", 'd': "delete"},
		ConfirmActions: map[string]string{"delete": "delete"},
		OnAction: func(r ListRow, key string) {
			if ov, ok := byID[r.ID]; ok && onAction != nil {
				onAction(ov, key)
			}
		},
		OnCancel: onCancel,
	})
}
