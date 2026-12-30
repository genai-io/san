package tui

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/task"
)

// ── /resume & /tasks ────────────────────────────────────────────────────────

var sessionPickerImageRefRe = regexp.MustCompile(`\[Image #(\d+): (?:[^\]]*\]|[^\]]*$)`)

func cleanSessionSnippet(raw string) string {
	s := sessionPickerImageRefRe.ReplaceAllString(raw, "[Image #$1]")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if first, _, ok := strings.Cut(strings.TrimSpace(s), "\n"); ok {
		s = first
	}
	return strings.Join(strings.Fields(s), " ")
}

// cleanTurnPreview condenses a multi-line message into a clean single-paragraph
// excerpt suitable for wrapped display in /resume's right-hand preview pane.
func cleanTurnPreview(raw string) string {
	s := sessionPickerImageRefRe.ReplaceAllString(raw, "[Image #$1]")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if len(runes) > 320 {
		return string(runes[:320]) + "…"
	}
	return s
}

func shortenHomePath(p string) string {
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(os.PathSeparator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func (h *Host) openSessionPicker() {
	h.openSessionPickerFiltered(false)
}

func (h *Host) openSessionPickerFiltered(namedOnly bool) {
	if h.sessions == nil {
		h.addAnnotation(chat.AnnotationWarning, "Session store unavailable.")
		return
	}
	loadItems := func() ([]overlay.SessionItem, error) {
		currentID := ""
		if h.session != nil {
			currentID = h.session.ID()
		}
		page, err := h.sessions.List(context.Background(), session.ListQuery{Limit: 200, WithMessages: true})
		if err != nil {
			return nil, err
		}
		items := make([]overlay.SessionItem, 0, len(page.Items))
		for _, it := range page.Items {
			if it.Err != nil || it.Trashed != nil {
				continue
			}
			s := it.Overview
			// Hide internal subagent child sessions from the top-level /resume list.
			if s.Parent != "" {
				continue
			}
			named := strings.TrimSpace(it.Attrs.Title) != ""
			title := cleanSessionSnippet(it.DisplayTitle())
			preview := cleanSessionSnippet(s.LastPrompt)
			if (title == "" || title == session.UntitledTitle) && preview != "" {
				title = preview
				preview = ""
			}
			if title == "" {
				title = session.UntitledTitle
			}
			if preview == title {
				preview = ""
			}
			workspace := shortenHomePath(s.InitialCWD)
			if h.isDeskHost() {
				workspace = ""
			}
			items = append(items, overlay.SessionItem{
				ID:         s.SessionID,
				Title:      title,
				Named:      named,
				Preview:    preview,
				Model:      s.Model,
				Messages:   s.Messages,
				Branches:   s.Branches,
				CreatedAt:  time.UnixMilli(s.CreatedAt),
				LastActive: time.UnixMilli(s.LastActive),
				Current:    currentID != "" && s.SessionID == currentID,
				Forked:     s.ForkedFrom != "",
				Workspace:  workspace,
			})
		}
		return items, nil
	}
	items, err := loadItems()
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to list sessions: %v", err))
		return
	}
	if len(items) == 0 {
		msg := "No saved sessions in this workspace."
		if h.isDeskHost() {
			msg = "No saved Desk sessions."
		}
		h.addAnnotation(chat.AnnotationInfo, msg)
		return
	}
	store := h.sessions
	workspaceLabel := shortenHomePath(h.cwd)
	if h.isDeskHost() {
		workspaceLabel = "San Desk (global)"
	}
	var picker *overlay.SessionPicker
	picker = overlay.NewSessionPicker(items, overlay.SessionPickerOptions{
		Workspace: workspaceLabel,
		NamedOnly: namedOnly,
		OnResume: func(item overlay.SessionItem) {
			h.dismissOverlay()
			if err := h.resumeSessionByID(context.Background(), item.ID); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to resume session: %v", err))
			}
		},
		OnRename: func(item overlay.SessionItem, newName string) error {
			patch := session.AttrsPatch{Title: session.ClearField[string]()}
			if newName != "" {
				patch.Title = session.SetField(newName)
			}
			var rerr error
			if h.session != nil && h.session.ID() == item.ID {
				rerr = h.session.SetAttrs(context.Background(), patch)
			} else {
				rerr = store.SetAttrs(context.Background(), item.ID, patch)
			}
			if rerr != nil {
				return rerr
			}
			if nextItems, lerr := loadItems(); lerr == nil {
				picker.Reload(nextItems)
			}
			return nil
		},
		OnFork: func(item overlay.SessionItem) {
			forked, err := h.sessions.Fork(context.Background(), item.ID, session.ForkOptions{})
			if err != nil {
				picker.SetStatus(fmt.Sprintf("Fork failed: %v", err), true)
				return
			}
			h.dismissOverlay()
			_ = h.resumeSessionByID(context.Background(), forked.ID())
		},
		OnDelete: func(item overlay.SessionItem) {
			ctx := context.Background()
			resetCurrent := false
			if h.session != nil && h.session.ID() == item.ID {
				if h.streaming || h.compacting || h.branchSummarizing || h.autopilotDeciding {
					picker.SetStatus("Cannot delete the active session while busy", true)
					return
				}
				attrs, aerr := h.sessions.Attrs(ctx, item.ID)
				if aerr != nil {
					picker.SetStatus(fmt.Sprintf("Delete failed: %v", aerr), true)
					return
				}
				if attrs.Pinned {
					picker.SetStatus(fmt.Sprintf("Delete failed: %v", session.ErrPinned), true)
					return
				}
				h.resetConversation()
				resetCurrent = true
			}
			if err := h.sessions.Delete(ctx, item.ID, session.DeleteOptions{Permanent: true}); err != nil {
				if resetCurrent {
					if nextItems, lerr := loadItems(); lerr == nil {
						picker.Reload(nextItems)
					}
				}
				picker.SetStatus(fmt.Sprintf("Delete failed: %v", err), true)
				return
			}
			nextItems, err := loadItems()
			if err != nil || len(nextItems) == 0 {
				h.dismissOverlay()
				return
			}
			picker.Reload(nextItems)
			picker.SetStatus(fmt.Sprintf("Deleted %q", item.Title), false)
		},
		LoadPreview: func(id string, onReady func(overlay.SessionPreview)) {
			go func() {
				prev := loadSessionPreview(store, id)
				if h.engine != nil {
					h.engine.Update(func() {
						onReady(prev)
						h.engine.RequestRender()
					})
				}
			}()
		},
		OnCancel: h.dismissOverlay,
	})
	h.showLargeCard(picker)
}

func loadSessionPreview(store *session.Store, id string) overlay.SessionPreview {
	if store == nil || id == "" {
		return overlay.SessionPreview{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proj, err := store.Read(ctx, id)
	if err != nil {
		return overlay.SessionPreview{Err: "Preview unavailable: " + err.Error()}
	}
	rows := store.ChatRowsPreview(proj)
	turns := make([]overlay.SessionTurnPreview, 0, len(rows))
	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil || core.IsCompactSummary(msg.Content) || core.IsOutputLimitResumePrompt(msg.Content) || chat.IsEnvelope(msg.Content) {
				continue
			}
			raw := msg.DisplayContent
			if raw == "" {
				raw = msg.Content
			}
			txt := cleanTurnPreview(raw)
			if txt == "" && len(msg.Images) > 0 {
				txt = fmt.Sprintf("[%d image(s)]", len(msg.Images))
			}
			if txt != "" {
				turns = append(turns, overlay.SessionTurnPreview{Role: "user", Text: txt})
			}
		case core.ChatAssistant:
			txt := cleanTurnPreview(msg.Content)
			toolCount := len(msg.ToolCalls)
			if txt == "" && toolCount == 0 {
				continue
			}
			// Fold tool-call-only assistant stubs into the adjacent assistant reply
			// so previews show meaningful conversation instead of "[1 tool call]" noise.
			if n := len(turns); n > 0 && turns[n-1].Role == "assistant" {
				if turns[n-1].Text == "" {
					turns[n-1].Text = txt
					turns[n-1].ToolCount += toolCount
					continue
				}
				if txt == "" {
					turns[n-1].ToolCount += toolCount
					continue
				}
			}
			turns = append(turns, overlay.SessionTurnPreview{
				Role:      "assistant",
				Text:      txt,
				ToolCount: toolCount,
			})
		}
	}
	// Keep the opening turn + the most recent turns so users immediately recognize
	// both how the conversation started and where it left off.
	const maxTurns = 12
	if len(turns) <= maxTurns {
		return overlay.SessionPreview{Turns: turns}
	}
	omitted := len(turns) - maxTurns
	kept := make([]overlay.SessionTurnPreview, 0, maxTurns)
	kept = append(kept, turns[0])
	kept = append(kept, turns[len(turns)-(maxTurns-1):]...)
	return overlay.SessionPreview{Turns: kept, Omitted: omitted}
}

func (h *Host) openTaskViewer() {
	if h.tasks == nil {
		h.addAnnotation(chat.AnnotationInfo, "No background tasks.")
		return
	}
	build := func() []overlay.ListRow {
		raw := h.tasks.List()
		sessionID := ""
		if h.session != nil {
			sessionID = h.session.ID()
		}
		rows := make([]overlay.ListRow, 0, len(raw))
		for _, bg := range raw {
			info := bg.GetStatus()
			if sessionID != "" && info.ParentSessionID != "" && info.ParentSessionID != sessionID {
				continue
			}
			name := info.Description
			if name == "" {
				name = info.Command
			}
			if name == "" {
				name = info.ID
			}
			meta := string(info.Type) + " · " + string(info.Status)
			if !info.StartTime.IsZero() {
				d := time.Since(info.StartTime)
				if !info.EndTime.IsZero() {
					d = info.EndTime.Sub(info.StartTime)
				}
				meta += fmt.Sprintf(" · %.1fs", d.Seconds())
			}
			body := strings.TrimSpace(info.Output)
			if body == "" {
				body = strings.TrimSpace(bg.GetOutput())
			}
			if info.Progress != "" && info.Status == task.StatusRunning {
				if body != "" {
					body = "Progress: " + info.Progress + "\n\n" + body
				} else {
					body = "Progress: " + info.Progress
				}
			}
			if info.OutputFile != "" {
				if body != "" {
					body += "\n\nLog: " + info.OutputFile
				} else {
					body = "Log: " + info.OutputFile
				}
			}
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
			rows = append(rows, overlay.ListRow{
				ID:          info.ID,
				Name:        name,
				Meta:        meta,
				Description: info.Command,
				DetailBody:  body,
				Enabled:     info.Status == task.StatusCompleted,
				Warning:     info.Status == task.StatusRunning,
				Error:       info.Status == task.StatusFailed,
			})
		}
		return rows
	}
	rows := build()
	if len(rows) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "No background tasks.")
		return
	}
	var viewer *overlay.ListPanel
	viewer = overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:             "⚙",
		Title:             "Tasks",
		Tagline:           "background shells and agents (live refresh)",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Type to filter tasks...",
		EmptyMessage:      "No background tasks",
		Hints:             "↑/↓ navigate · Enter inspect · Ctrl+X stop · Ctrl+R continue · Ctrl+A review approval · Esc close",
		Shortcuts:         map[rune]string{'x': "stop", 'r': "continue", 'a': "approve"},
		ConfirmActions:    map[string]string{"stop": "stop"},
		OnAction: func(row overlay.ListRow, key string) {
			switch key {
			case "stop":
				if bg, ok := h.tasks.Get(row.ID); ok {
					viewer.SetStatus("Stopping task "+row.ID+"…", false)
					go func() {
						err := bg.Stop()
						h.engine.Update(func() {
							if err != nil {
								viewer.SetStatus(fmt.Sprintf("Stop failed: %v", err), true)
								return
							}
							viewer.Reload(build())
							viewer.SetStatus("Stopped task "+row.ID, false)
							h.refreshTracker()
							h.engine.RequestRender()
						})
					}()
				}
			case "continue":
				if bg, ok := h.tasks.Get(row.ID); ok {
					info := bg.GetStatus()
					h.dismissOverlay()
					prompt := fmt.Sprintf("Continue from background task %s (%s). Inspect its output and complete any remaining work.", info.ID, row.Name)
					h.submitOrQueue(prompt)
				}
			case "approve":
				if h.promptActive() {
					h.dismissOverlay()
					h.engine.SetFocus(h.view.Prompt)
					h.engine.RequestRender()
				} else {
					viewer.SetStatus("No pending approval for "+row.ID, false)
				}
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(viewer)
	h.activeTaskViewer = viewer
	h.activeTaskViewerBuild = build
}
