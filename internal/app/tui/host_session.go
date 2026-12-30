package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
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
				if item.Err != nil || item.Trashed != nil {
					continue
				}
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
	resetCWD := false
	if h.activeProfile().ValidateResumeCWD {
		resetCWD, err = validateResumeDirectory(history, h.cwd)
		if err != nil {
			return err
		}
	}
	if h.runtime != nil && h.runtime.Active() {
		h.stopPumps()
		_ = h.runtime.Stop(ctx)
	}
	h.cancelSessionBackground()
	h.shutdownSessionHooks()
	_ = h.closeActiveSession()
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
	if h.view != nil && h.view.Welcome != nil {
		h.view.Welcome.Invalidate()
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
	h.cancelSessionBackground()
	h.shutdownSessionHooks()
	_ = h.closeActiveSession()
	if h.sessions != nil {
		if sess, err := h.sessions.NewDraft(context.Background(), session.CreateOptions{
			ID:         session.NewSessionID(),
			InitialCWD: h.cwd,
		}); err == nil {
			h.session = sess
		}
	}
	h.releaseDeskOnSwitch()
	h.autoJoinDeskIfConfigured()
	h.resetSessionScopedState()
	h.pendingQueue.clear()
	h.refreshQueuePreview()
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
	h.allDeskToolGroups = nil
	h.allEnvelopes = nil
	h.allDeskInbounds = nil
	h.allAssistants = nil
	h.allCompacts = nil
	h.resetTranscriptTrimState()
	clear(h.agentIdentities)
	h.nextAgentColor = 0
	clear(h.taskCompletionsShown)
	clear(h.awaitingTaskApprovals)
	if h.tracker != nil {
		_ = h.tracker.SetStorageDir("")
		h.tracker.Reset()
	}
	h.refreshTracker()
	if h.deskViewingMemberPage() {
		h.selectDeskPage(chat.DeskTargetDesk)
	}
	h.view.Document.Clear()
	h.clearDockedPrompt()
	if h.engine != nil {
		h.engine.ClearImages()
	}
	if h.view.Welcome != nil {
		h.view.Welcome.Invalidate()
		h.view.Document.Append(h.view.Welcome)
	} else if h.isDeskHost() && h.deskMode != nil {
		h.deskMode.savedDeskNodes = nil
		delete(h.deskMode.unread, chat.DeskTargetDesk)
		h.resetDeskAutoTurnOnHumanInput()
		h.syncDeskLanding()
		h.rebuildDeskHomeDocument(false)
	}
	h.bindSessionLifecycle()
	if !h.isDeskHost() {
		h.view.Transcript.ScrollToBottom()
	}
	h.refreshStatus()
	h.engine.RequestRender()
}

func (h *Host) rebuildTranscriptFromSession() {
	if h.deskViewingMemberPage() {
		h.selectDeskPage(chat.DeskTargetDesk)
	}
	h.view.Document.Clear()
	h.allTools = nil
	h.allDeskToolGroups = nil
	h.allEnvelopes = nil
	h.allDeskInbounds = nil
	h.allAssistants = nil
	h.allCompacts = nil
	h.resetTranscriptTrimState()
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
	rows := h.sessions.ChatRowsPreview(snap)
	compactTokens := compactionTokensBySummaryID(&snap)
	h.contextTokens, h.cost, h.compressions = branchUsageStats(&snap, h.store)
	if len(rows) == 0 && h.view.Welcome != nil {
		h.view.Document.Append(h.view.Welcome)
	}

	h.appendReplayedChatRowsWithMeta(rows, true, compactTokens)
	if h.isDeskHost() && h.deskMode != nil {
		h.deskMode.savedDeskNodes = slices.Clone(h.view.Document.Children())
		h.syncDeskLanding()
		h.rebuildDeskHomeDocument(len(h.deskMode.savedDeskNodes) > 0)
	} else {
		h.view.Transcript.ScrollToBottom()
	}
	h.refreshStatus()
	h.engine.RequestRender()
}

func compactionTokensBySummaryID(proj *session.Projection) map[string]int {
	if proj == nil {
		return nil
	}
	var out map[string]int
	for _, ev := range proj.BranchEvents() {
		p, ok := ev.Payload.(*session.ContextCompactPayload)
		if !ok || p == nil || p.Summary.ID == "" || p.TokensBefore <= 0 {
			continue
		}
		if out == nil {
			out = make(map[string]int)
		}
		out[p.Summary.ID] = p.TokensBefore
	}
	return out
}

func (h *Host) appendReplayedChatRowsWithMeta(rows []core.ChatMessage, trackLive bool, compactTokens map[string]int) {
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

	if trackLive {
		maxKeep, _, _ := h.transcriptLimits()
		if prefix, tail, omitted := sliceReplayedChatRows(rows, maxKeep, h.isDeskHost()); omitted > 0 {
			for _, msg := range prefix {
				if msg.Role != core.ChatAssistant {
					continue
				}
				for _, call := range msg.ToolCalls {
					effName, effInput := tool.ResolveToolCall(call.Name, call.Input)
					h.reserveAgentCallIdentity(call.ID, effName, effInput)
					if det, ok := toolDetails[call.ID]; ok {
						h.bindAgentResultIdentity(call.ID, det)
					}
				}
			}
			h.trimmedNodes = omitted
			h.trimNotice = chat.NewAnnotation(chat.AnnotationInfo, formatTrimmedNotice(omitted))
			h.view.Document.Append(h.trimNotice)
			rows = tail
		}
	}

	colors := h.agentColors()
	var memStore system.MemoryStore
	var identities map[string]chat.AgentDisplay
	var memberColors map[string]int
	if trackLive {
		memStore = h.autoMemoryStore()
		identities = h.agentIdentities
		memberColors = h.dsk.peerColors
	}
	lastReplayedModel := ""
	fallbackFastResolved := false
	fallbackFastModel := "Fast model"
	fallbackFastEffort := ""
	resolveFallbackFast := func() (string, string) {
		if !fallbackFastResolved {
			fallbackFastResolved = true
			if target, ok := h.resolveFastTarget(); ok {
				fallbackFastModel = h.fastModelDisplayName(target)
				fallbackFastEffort = target.ThinkingEffort
			}
		}
		return fallbackFastModel, fallbackFastEffort
	}
	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil {
				continue
			}
			if chat.IsEnvelope(msg.Content) {
				env := chat.NewEnvelope(msg.Content, identities, colors)
				if memberColors != nil {
					env.SetMemberColors(memberColors)
				}
				env.SetExpanded(h.expanded)
				if trackLive {
					h.allEnvelopes = append(h.allEnvelopes, env)
				}
				h.view.Document.Append(env)
				continue
			}
			if core.IsCompactSummary(msg.Content) {
				cb := chat.NewCompactBoundary(chat.CompactBoundaryInfo{
					TokensBefore: compactTokens[msg.ID],
					Summary:      msg.Content,
				})
				cb.SetExpanded(h.expanded)
				if trackLive {
					h.allCompacts = append(h.allCompacts, cb)
				}
				h.view.Document.Append(cb)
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
			h.view.Document.Append(um)
			lastReplayedModel = "main"

		case core.ChatAssistant:
			am := chat.NewAssistantMessage(h.thinking)
			if msg.Thinking != "" {
				am.SetThinking(msg.Thinking, 0)
			}
			if msg.Content != "" {
				am.SetText(msg.Content)
			}
			am.Finish(false)
			if !am.Empty() {
				if trackLive {
					h.allAssistants = append(h.allAssistants, am)
				}
				h.view.Document.Append(am)
			}
			for _, call := range msg.ToolCalls {
				effName, effInput := tool.ResolveToolCall(call.Name, call.Input)
				if trackLive {
					h.reserveAgentCallIdentity(call.ID, effName, effInput)
					if det, ok := toolDetails[call.ID]; ok {
						h.bindAgentResultIdentity(call.ID, det)
					}
				}
				bashPreview, agentPreview := h.bashPreviewLines, h.agentPreviewLines
				if trackLive && h.isDeskHost() {
					bashPreview, agentPreview = 0, 0
				}
				tc := chat.NewToolCall(call.ID, effName, effInput, bashPreview, agentPreview)
				h.bindImageCardActions(tc)
				if h.isDeskHost() {
					tc.SetOnDeskOpen(h.selectDeskPage)
				}
				tc.SetReplayed()
				tc.SetExpanded(h.expanded)
				if memStore != "" {
					tc.SetAutoMemoryStore(memStore)
				}
				if memberColors != nil {
					tc.SetMemberColors(memberColors)
				}
				if trackLive && tool.IsAgentToolName(effName) {
					tc.SetAgentContext(identities, colors)
				}
				if res, ok := results[call.ID]; ok {
					tc.SetResult(res.Content.Text(), res.IsError, toolDetails[call.ID])
					if imgs := chat.ExtractContentImages(res.Content); len(imgs) > 0 {
						tc.SetImages(imgs)
					}
				}
				if trackLive {
					h.allTools = append(h.allTools, tc)
				}
				if trackLive && h.isDeskHost() && chat.IsDeskToolName(tc.Name()) {
					children := h.view.Document.Children()
					if n := len(children); n > 0 {
						if grp, ok := children[n-1].(*chat.DeskToolGroup); ok {
							grp.Add(tc)
							continue
						}
					}
					grp := chat.NewDeskToolGroup(tc)
					grp.SetExpanded(h.expanded)
					h.allDeskToolGroups = append(h.allDeskToolGroups, grp)
					h.view.Document.Append(grp)
					continue
				}
				h.view.Document.Append(tc)
			}

		case core.ChatAnnotation:
			switch {
			case msg.AgentAnnotation:
				if chat.IsEnvelope(msg.Content) {
					env := chat.NewEnvelope(msg.Content, identities, colors)
					if memberColors != nil {
						env.SetMemberColors(memberColors)
					}
					env.SetExpanded(h.expanded)
					if trackLive {
						h.allEnvelopes = append(h.allEnvelopes, env)
					}
					h.view.Document.Append(env)
				} else {
					h.view.Document.Append(chat.NewAgentAnnotation(msg.Content, memberColors))
				}
			case strings.HasPrefix(msg.Content, "/memory-recalled "):
				raw := strings.TrimPrefix(msg.Content, "/memory-recalled ")
				if titles, compact, ok := chat.ParseMemoryRecallAnnotation(raw); ok {
					h.view.Document.Append(chat.NewMemoryRecallAnnotation(titles, compact))
				}
			case msg.AutoMemoryUpdated:
				h.view.Document.Append(chat.NewMemoryUpdateAnnotation(msg.Content))
			case strings.HasPrefix(msg.Content, recapAnnotationPrefix):
				rest := strings.TrimPrefix(msg.Content, recapAnnotationPrefix)
				facts, body, _ := strings.Cut(rest, "\n\n")
				h.view.Document.Append(chat.NewRecapSettled(facts, body))
			case strings.HasPrefix(msg.Content, "/btw "):
				rest := strings.TrimPrefix(msg.Content, "/btw ")
				q, a, _ := strings.Cut(rest, "\n\n")
				h.view.Document.Append(chat.NewSideNoteSettled(q, a))
			case strings.HasPrefix(msg.Content, "/fast"):
				if q, a, badge, modelName, effort, ok := chat.ParseFastAnnotationWithModel(msg.Content); ok {
					if modelName == "" {
						modelName, effort = resolveFallbackFast()
					}
					fastKey := "fast:" + modelName + "\x00" + effort
					um := chat.NewUserMessage(q)
					if lastReplayedModel != fastKey {
						reason := "fast"
						if badge != "" {
							reason = badge
						}
						um.SetAutoRoute(chat.AutoRouteTransition{Show: true, Model: modelName, Effort: effort, Reason: reason})
					}
					lastReplayedModel = fastKey
					am := chat.NewAssistantMessage(chat.ThinkingHidden)
					am.AppendText(a)
					am.Finish(false)
					h.view.Document.Append(um)
					h.view.Document.Append(am)
					if trackLive {
						h.allAssistants = append(h.allAssistants, am)
					}
				} else {
					h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, msg.Content))
				}
			case strings.HasPrefix(msg.Content, chat.DeskInboundAnnotationPrefix):
				raw := strings.TrimPrefix(msg.Content, chat.DeskInboundAnnotationPrefix)
				if in, ok := chat.ParseDeskInboundAnnotation(raw); ok {
					in.SetExpanded(h.expanded)
					if trackLive {
						h.allDeskInbounds = append(h.allDeskInbounds, in)
					}
					h.view.Document.Append(in)
				}
			case strings.HasPrefix(msg.Content, chat.DeskOutboundAnnotationPrefix):
				raw := strings.TrimPrefix(msg.Content, chat.DeskOutboundAnnotationPrefix)
				if out, ok := chat.ParseDeskOutboundAnnotation(raw); ok {
					h.view.Document.Append(out)
				}
			default:
				h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, msg.Content))
			}
		}
	}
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
