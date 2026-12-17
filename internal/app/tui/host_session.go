package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func parseResumeTarget(raw string) (string, uint64, error) {
	id, seqText, hasAt := strings.Cut(strings.TrimSpace(raw), "@")
	if !hasAt {
		return id, 0, nil
	}
	seq, err := strconv.ParseUint(seqText, 10, 64)
	if err != nil || seq == 0 {
		return "", 0, fmt.Errorf("invalid branch seq %q in %q", seqText, raw)
	}
	return id, seq, nil
}

func validateResumeDirectory(history session.Projection, requested string) (bool, error) {
	initial := history.Identity().InitialCWD
	if saved := history.State().ExecutionCWD; saved != nil {
		err := session.ValidateResumeDirectory(*saved, requested)
		if err != nil && initial != "" && session.ValidateResumeDirectory(initial, requested) == nil {
			return true, nil
		}
		return false, err
	}
	return false, session.ValidateResumeDirectory(initial, requested)
}

func (h *Host) openOrResumeSession(ctx context.Context) error {
	if h.sessions == nil {
		return nil
	}
	if h.runOpts.ResumeID != "" {
		return h.resumeSessionByID(ctx, h.runOpts.ResumeID)
	}
	if h.runOpts.Continue {
		page, err := h.sessions.List(ctx, session.ListQuery{Limit: 20, WithMessages: true})
		if err == nil {
			for _, item := range page.Items {
				if item.Overview.Parent == "" {
					return h.resumeSessionByID(ctx, item.SessionID)
				}
			}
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

func (h *Host) resumeSessionByID(ctx context.Context, rawID string) error {
	id, targetHead, err := parseResumeTarget(rawID)
	if err != nil {
		return err
	}
	if h.sessions == nil {
		return fmt.Errorf("session store unavailable")
	}
	history, err := h.sessions.Read(ctx, id)
	if err != nil {
		return err
	}
	if targetHead != 0 {
		history, err = history.SnapshotAt(targetHead)
		if err != nil {
			return err
		}
	}
	resetCWD, err := validateResumeDirectory(history, h.cwd)
	if err != nil {
		return err
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(ctx)
	}
	h.resetRecap()
	h.shutdownSessionHooks()
	if h.session != nil {
		_ = h.session.Close()
		h.session = nil
	}
	sess, err := h.sessions.Open(ctx, id)
	if err != nil {
		return err
	}
	if targetHead != 0 {
		if err := sess.SwitchBranch(ctx, targetHead); err != nil {
			_ = sess.Close()
			return err
		}
	}
	if resetCWD {
		_ = sess.Append(ctx, session.Event{
			Payload: session.SessionUpdatePayload{
				State: &session.StatePatch{ExecutionCWD: session.SetField(h.cwd)},
			},
		})
	}
	h.cancelAutopilot()
	h.cancelMemoryUpdate()
	h.teardownAutoSkill()
	h.retireFlowMain()
	h.clearPromptSuggestion()
	h.resetSessionScopedState()
	h.contextTokens = 0
	h.cost = llm.CostTotal{}
	h.compressions = 0
	h.session = sess
	if h.tracker != nil {
		_ = h.tracker.SetStorageDir("")
	}
	h.initTaskStorage(sess.ID())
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
	h.resetRecap()
	h.shutdownSessionHooks()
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
	h.releaseGroupOnSwitch()
	h.resetSessionScopedState()
	h.pendingQueue = nil
	h.queuedImages = nil
	if h.layout != nil && h.layout.Queue != nil {
		h.layout.Queue.SetItems(nil)
	}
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
	h.cost = llm.CostTotal{}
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
		_ = h.tracker.SetStorageDir("")
		h.tracker.Reset()
	}
	h.refreshTracker()
	h.layout.Document.Clear()
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	if h.layout.Welcome != nil {
		h.layout.Document.Append(h.layout.Welcome)
	}
	h.bindSessionLifecycle()
	h.layout.Transcript.ScrollToBottom()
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
		h.contextTokens = 0
		h.cost = llm.CostTotal{}
		h.compressions = 0
		return
	}
	snap := h.session.Snapshot()
	rows := h.sessions.ChatRows(snap)
	h.contextTokens, h.cost, h.compressions = branchUsageStats(&snap, h.store)
	if len(rows) == 0 && h.layout.Welcome != nil {
		h.layout.Document.Append(h.layout.Welcome)
	}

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
	memStore := h.autoMemoryStore()
	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil {
				continue
			}
			if chat.IsAgentEnvelope(msg.Content) {
				env := chat.NewAgentEnvelope(msg.Content, h.agentIdentities, colors)
				env.SetMemberColors(h.grp.colors)
				env.SetExpanded(h.expanded)
				h.allEnvelopes = append(h.allEnvelopes, env)
				h.layout.Document.Append(env)
				continue
			}
			if core.IsCompactSummary(msg.Content) {
				summaryLabel := strings.TrimSpace(msg.DisplayContent)
				if summaryLabel == "" {
					summaryLabel = "≡ Conversation compacted."
				}
				h.layout.Document.Append(chat.NewNotice(chat.NoticeInfo, summaryLabel))
				continue
			}
			if core.IsOutputLimitResumePrompt(msg.Content) {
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
			if msg.AutopilotNote != "" {
				um.SetAutopilotNote(msg.AutopilotNote)
			}
			h.layout.Document.Append(um)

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
				h.layout.Document.Append(am)
			}
			for _, call := range msg.ToolCalls {
				h.reserveAgentCallIdentity(call.ID, call.Name, call.Input)
				if det, ok := toolDetails[call.ID]; ok {
					h.bindAgentResultIdentity(call.ID, det)
				}
				tc := chat.NewToolCall(call.ID, call.Name, call.Input, h.bashPreviewLines, h.agentPreviewLines)
				tc.SetExpanded(h.expanded)
				tc.SetAutoMemoryStore(memStore)
				tc.SetMemberColors(h.grp.colors)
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
				h.layout.Document.Append(tc)
			}

		case core.ChatNotice:
			switch {
			case msg.AgentNotice:
				if chat.IsAgentEnvelope(msg.Content) {
					env := chat.NewAgentEnvelope(msg.Content, h.agentIdentities, colors)
					env.SetMemberColors(h.grp.colors)
					env.SetExpanded(h.expanded)
					h.allEnvelopes = append(h.allEnvelopes, env)
					h.layout.Document.Append(env)
				} else {
					h.layout.Document.Append(chat.NewAgentNotice(msg.Content, h.grp.colors))
				}
			case msg.AutoMemoryRecallNotice != nil:
				h.layout.Document.Append(chat.NewMemoryRecallNotice(msg.AutoMemoryRecallNotice.Titles, msg.AutoMemoryRecallNotice.Compact))
			case strings.HasPrefix(msg.Content, "/memory-recalled "):
				raw := strings.TrimPrefix(msg.Content, "/memory-recalled ")
				if data, ok := chat.ParseMemoryRecallNotice(raw); ok {
					h.layout.Document.Append(chat.NewMemoryRecallNotice(data.Titles, data.Compact))
				}
			case msg.AutoMemoryUpdated:
				h.layout.Document.Append(chat.NewMemoryUpdateNotice(msg.Content))
			case strings.HasPrefix(msg.Content, recapNoticePrefix):
				rest := strings.TrimPrefix(msg.Content, recapNoticePrefix)
				facts, body, _ := strings.Cut(rest, "\n\n")
				h.layout.Document.Append(chat.NewRecapSettled(facts, body))
			case strings.HasPrefix(msg.Content, "/btw "):
				rest := strings.TrimPrefix(msg.Content, "/btw ")
				q, a, _ := strings.Cut(rest, "\n\n")
				h.layout.Document.Append(chat.NewSideNoteSettled(q, a))
			default:
				h.layout.Document.Append(chat.NewNotice(chat.NoticeInfo, msg.Content))
			}
		}
	}
	h.layout.Transcript.ScrollToBottom()
	h.refreshStatus()
	h.engine.RequestRender()
}

func lastBranchContextTokens(proj *session.Projection) int {
	tokens, _, _ := branchUsageStats(proj, nil)
	return tokens
}

// branchUsageStats derives the active branch's latest turn context occupancy,
// cumulative estimated turn cost, and compaction count from persisted events.
func branchUsageStats(proj *session.Projection, store *llm.Store) (contextTokens int, cost llm.CostTotal, compressions int) {
	if proj == nil {
		return 0, llm.CostTotal{}, 0
	}
	events := proj.BranchEvents()
	starts := make(map[uint64]*session.InferenceStartPayload)
	cfg := proj.Config()
	lastCompactionIdx := -1

	for i, ev := range events {
		switch p := ev.Payload.(type) {
		case *session.InferenceStartPayload:
			if p != nil {
				starts[ev.Seq] = p
			}
		case *session.ContextCompactPayload:
			compressions++
			lastCompactionIdx = i
		case *session.InferenceFinishPayload:
			if p == nil || p.Usage == nil || p.Outcome != session.OutcomeSuccess || ev.Source == nil {
				continue
			}
			st := starts[ev.Source.Seq]
			if st == nil || st.Purpose != session.PurposeTurn {
				continue
			}
			providerName := ""
			if st.Request.Provider != nil && *st.Request.Provider != "" {
				providerName = *st.Request.Provider
			} else if cfg.Provider != nil {
				providerName = *cfg.Provider
			}
			modelID := ""
			if st.Request.Model != nil && *st.Request.Model != "" {
				modelID = *st.Request.Model
			} else if cfg.Model != nil {
				modelID = *cfg.Model
			}
			if providerName == "" || modelID == "" {
				continue
			}
			pid, auth := parseModelCacheKey(store, providerName)
			if c, ok := llm.EstimateCost(pid, auth, modelID, *p.Usage); ok {
				cost = cost.Add(c)
			}
		}
	}

	for i := len(events) - 1; i > lastCompactionIdx; i-- {
		fin, ok := events[i].Payload.(*session.InferenceFinishPayload)
		if !ok || fin == nil || fin.Usage == nil || fin.Outcome != session.OutcomeSuccess {
			continue
		}
		if events[i].Source != nil {
			st := starts[events[i].Source.Seq]
			if st == nil || st.Purpose != session.PurposeTurn {
				continue
			}
		} else if len(starts) > 0 {
			continue
		}
		if total := fin.Usage.Total(); total > 0 {
			contextTokens = total
			break
		}
	}
	return contextTokens, cost, compressions
}
