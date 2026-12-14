package tui

import (
	"context"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func (h *Host) openOrResumeSession(ctx context.Context) error {
	if h.sessions == nil {
		return nil
	}
	if h.runOpts.ResumeID != "" {
		return h.resumeSessionByID(ctx, h.runOpts.ResumeID)
	}
	if h.runOpts.Continue {
		page, err := h.sessions.List(ctx, session.ListQuery{Limit: 1})
		if err == nil && len(page.Items) > 0 {
			return h.resumeSessionByID(ctx, page.Items[0].SessionID)
		}
	}
	sess, err := h.sessions.NewDraft(ctx, session.CreateOptions{
		ID:         session.NewSessionID(),
		InitialCWD: h.cwd,
	})
	if err != nil {
		return err
	}
	h.session = sess
	return nil
}

func (h *Host) resumeSessionByID(ctx context.Context, id string) error {
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(ctx)
	}
	if h.session != nil {
		_ = h.session.Close()
		h.session = nil
	}
	sess, err := h.sessions.Open(ctx, id)
	if err != nil {
		return err
	}
	h.session = sess
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	h.rebuildTranscriptFromSession()
	return nil
}

func (h *Host) resetConversation() {
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(context.Background())
	}
	if h.session != nil {
		_ = h.session.Close()
		h.session = nil
	}
	if h.sessions != nil {
		if sess, err := h.sessions.NewDraft(context.Background(), session.CreateOptions{
			ID:         session.NewSessionID(),
			InitialCWD: h.cwd,
		}); err == nil {
			h.session = sess
		}
	}
	h.contextTokens = 0
	h.activeAssistant = nil
	clear(h.activeTools)
	h.activeSideNotes = nil
	h.allTools = nil
	h.allAssistants = nil
	h.layout.Document.Clear()
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	if h.layout.Welcome != nil {
		h.layout.Document.Add(h.layout.Welcome)
	}
	h.layout.Transcript.ScrollToEnd()
	h.refreshStatus()
	h.engine.RequestRender()
}

func (h *Host) rebuildTranscriptFromSession() {
	h.layout.Document.Clear()
	h.allTools = nil
	h.allAssistants = nil
	h.activeSideNotes = nil
	clear(h.activeTools)
	if h.session == nil || h.sessions == nil {
		return
	}
	rows := h.sessions.ChatRows(h.session.Snapshot())

	// Index tool results by ToolCallID so settled ToolCalls display their output inline.
	results := make(map[string]core.ToolResult)
	for _, msg := range rows {
		if msg.ToolResult != nil {
			results[msg.ToolResult.ToolCallID] = *msg.ToolResult
		}
	}

	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil {
				continue
			}
			display := msg.DisplayContent
			if display == "" {
				display = msg.Content
			}
			um := chat.NewUserMessage(display)
			if len(msg.Images) > 0 {
				imgs := make([]ai.Image, 0, len(msg.Images))
				for _, att := range msg.Images {
					im := att.Image
					if im.FileName == "" {
						im.FileName = att.Path
					}
					imgs = append(imgs, im)
				}
				um.SetImages(imgs)
			}
			h.layout.Document.Add(um)

		case core.ChatAssistant:
			am := chat.NewAssistantMessage(h.thinking)
			if msg.Thinking != "" {
				am.SetThinking(msg.Thinking, msg.ThinkingDuration)
			}
			if msg.Content != "" {
				am.SetText(msg.Content)
			}
			am.Finish(false)
			if !am.Empty() {
				h.allAssistants = append(h.allAssistants, am)
				h.layout.Document.Add(am)
			}
			for _, call := range msg.ToolCalls {
				tc := chat.NewToolCall(call.ID, call.Name, call.Input, h.bashPreviewLines, h.agentPreviewLines)
				tc.SetExpanded(h.expanded)
				if res, ok := results[call.ID]; ok {
					tc.SetResult(res.Content.Text(), res.IsError, msg.ToolDetails)
					if imgs := chat.ExtractContentImages(res.Content); len(imgs) > 0 {
						tc.SetImages(imgs)
					}
				}
				h.allTools = append(h.allTools, tc)
				h.layout.Document.Add(tc)
			}

		case core.ChatNotice:
			if rest, ok := strings.CutPrefix(msg.Content, "/btw "); ok {
				q, a, _ := strings.Cut(rest, "\n\n")
				h.layout.Document.Add(chat.NewSideNoteSettled(q, a))
			} else {
				h.layout.Document.Add(chat.NewNotice(chat.NoticeInfo, msg.Content))
			}
		}
	}
	h.layout.Transcript.ScrollToEnd()
	h.engine.RequestRender()
}
