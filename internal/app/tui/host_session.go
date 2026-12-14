package tui

import (
	"context"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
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
		page, err := h.sessions.List(ctx, session.ListQuery{Limit: 1, WithMessages: true})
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
	h.cancelAutopilot()
	h.cancelMemoryUpdate()
	h.teardownAutoSkill()
	h.retireFlowMain()
	h.clearPromptSuggestion()
	h.compressions = 0
	h.session = sess
	if h.reminders != nil {
		h.reminders.ResetConversation()
	}
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	h.rebuildTranscriptFromSession()
	h.restoreSessionMetadata()
	h.bindSessionLifecycle()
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
	h.cancelAutopilot()
	h.cancelMemoryUpdate()
	h.teardownAutoSkill()
	h.retireFlowMain()
	h.clearPromptSuggestion()
	h.compressions = 0
	h.releaseGroupOnSwitch()
	h.clearPendingImages()
	h.beforeGoal = nil
	h.autopilotContinuations = 0
	h.autopilotRecoveries = 0
	h.autopilotOfferDismissed = false
	h.autoPilot.Mission = ""
	h.autoPilot.MissionState = ""
	h.rebuildAutopilotJudge()
	h.refreshMissionOffer()
	if h.reminders != nil {
		h.reminders.ResetConversation()
	}
	if h.fileCache != nil {
		h.fileCache.Clear()
	}
	h.contextTokens = 0
	h.compressions = 0
	h.activeAssistant = nil
	h.lastFailedAssistant = nil
	clear(h.activeTools)
	h.activeSideNotes = nil
	h.allTools = nil
	h.allEnvelopes = nil
	h.allAssistants = nil
	clear(h.agentIdentities)
	h.nextAgentColor = 0
	clear(h.taskCompletionsShown)
	clear(h.awaitingTaskApprovals)
	if h.tracker != nil {
		h.tracker.Reset()
	}
	h.refreshTracker()
	h.layout.Document.Clear()
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	if h.layout.Welcome != nil {
		h.layout.Document.Add(h.layout.Welcome)
	}
	h.bindSessionLifecycle()
	h.layout.Transcript.ScrollToEnd()
	h.refreshStatus()
	h.engine.RequestRender()
}

func (h *Host) rebuildTranscriptFromSession() {
	h.layout.Document.Clear()
	h.allTools = nil
	h.allEnvelopes = nil
	h.allAssistants = nil
	h.activeSideNotes = nil
	clear(h.activeTools)
	clear(h.agentIdentities)
	h.nextAgentColor = 0
	clear(h.taskCompletionsShown)
	if h.session == nil || h.sessions == nil {
		return
	}
	snap := h.session.Snapshot()
	rows := h.sessions.ChatRows(snap)
	h.contextTokens = lastBranchContextTokens(&snap)

	// Index tool results and typed ToolDetails by ToolCallID so settled ToolCalls
	// replay with the exact same shell/agent layout as live turns.
	results := make(map[string]core.ToolResult)
	toolDetails := make(map[string]any)
	for _, msg := range rows {
		if msg.ToolResult != nil {
			results[msg.ToolResult.ToolCallID] = *msg.ToolResult
			if msg.ToolDetails != nil {
				toolDetails[msg.ToolResult.ToolCallID] = msg.ToolDetails
			}
		}
	}

	colors := h.agentColors()
	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil {
				continue
			}
			if oldchat.IsAgentEnvelope(msg.Content) {
				env := chat.NewAgentEnvelope(msg.Content, h.agentIdentities, colors)
				env.SetExpanded(h.expanded)
				h.allEnvelopes = append(h.allEnvelopes, env)
				h.layout.Document.Add(env)
				continue
			}
			if core.IsCompactSummary(msg.Content) {
				h.layout.Document.Add(chat.NewNotice(chat.NoticeInfo, "Conversation compacted."))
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
				h.reserveAgentCallIdentity(call.ID, call.Name, call.Input)
				if det, ok := toolDetails[call.ID]; ok {
					h.bindAgentResultIdentity(call.ID, det)
				}
				tc := chat.NewToolCall(call.ID, call.Name, call.Input, h.bashPreviewLines, h.agentPreviewLines)
				tc.SetExpanded(h.expanded)
				if tool.IsAgentToolName(call.Name) {
					tc.SetAgentContext(h.agentIdentities, colors)
				}
				if res, ok := results[call.ID]; ok {
					tc.SetResult(res.Content.Text(), res.IsError, toolDetails[call.ID])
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
	h.refreshStatus()
	h.engine.RequestRender()
}

func lastBranchContextTokens(proj *session.Projection) int {
	if proj == nil {
		return 0
	}
	events := proj.BranchEvents()
	turnStarts := make(map[uint64]bool)
	for _, ev := range events {
		if st, ok := ev.Payload.(*session.InferenceStartPayload); ok && st != nil && st.Purpose == session.PurposeTurn {
			turnStarts[ev.Seq] = true
		}
	}
	for i := len(events) - 1; i >= 0; i-- {
		fin, ok := events[i].Payload.(*session.InferenceFinishPayload)
		if !ok || fin == nil || fin.Usage == nil {
			continue
		}
		if events[i].Source != nil && len(turnStarts) > 0 && !turnStarts[events[i].Source.Seq] {
			continue
		}
		if total := fin.Usage.Total(); total > 0 {
			return total
		}
	}
	return 0
}
