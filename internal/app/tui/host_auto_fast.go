package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/aside"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/ansi"
)

const (
	maxFastExchanges     = 2
	maxToolTailScanBytes = 4096
	fastInspectTimeout   = 45 * time.Second
	fastInspectMaxSteps  = 6
)

type autoRoutingStats struct {
	fastReplies  int
	sideInspects int
	delegates    int
	stickyHits   int
	escalations  int
}

func (st autoRoutingStats) summary() string {
	var parts []string
	if st.fastReplies > 0 {
		parts = append(parts, fmt.Sprintf("%d fast", st.fastReplies))
	}
	if st.sideInspects > 0 {
		parts = append(parts, fmt.Sprintf("%d inspect", st.sideInspects))
	}
	if st.stickyHits > 0 {
		parts = append(parts, fmt.Sprintf("%d sticky", st.stickyHits))
	}
	if st.escalations > 0 {
		parts = append(parts, fmt.Sprintf("%d escalated", st.escalations))
	}
	if len(parts) == 0 && st.delegates > 0 {
		parts = append(parts, fmt.Sprintf("%d routed", st.delegates))
	}
	return strings.Join(parts, " · ")
}

type liveToolEntry struct {
	id     string
	name   string
	detail string
	tail   string
}

type autoFastState struct {
	busySeq              uint64
	busyActive           bool
	exchanges            []auto.Exchange
	liveTools            []liveToolEntry
	lastToolError        string
	hadToolErrorThisTurn bool
	steeredThisTurn      bool
	stats                autoRoutingStats
	backendFactory       func(llm.ResolvedModel) auto.Backend
	inspectFn            func(question string, speakReply bool) bool
}

func (s *autoFastState) reset() {
	s.exchanges = nil
	s.liveTools = nil
	s.lastToolError = ""
	s.hadToolErrorThisTurn = false
	s.steeredThisTurn = false
	s.stats = autoRoutingStats{}
	s.busySeq++
	s.busyActive = false
}

func (s *autoFastState) startMainTurn() {
	s.hadToolErrorThisTurn = false
	s.steeredThisTurn = false
}

func (s *autoFastState) markSteered() {
	s.steeredThisTurn = true
}

func (s *autoFastState) setLiveTool(id, name, detail string) {
	entry := liveToolEntry{
		id:     id,
		name:   strings.TrimSpace(name),
		detail: compactSingleLine(detail),
	}
	for i := range s.liveTools {
		if id != "" && s.liveTools[i].id == id {
			entry.tail = s.liveTools[i].tail
			s.liveTools = append(append(s.liveTools[:i], s.liveTools[i+1:]...), entry)
			return
		}
	}
	s.liveTools = append(s.liveTools, entry)
}

func (s *autoFastState) updateLiveToolOutput(id, tail string) {
	summary := compactToolTail(tail)
	if summary == "" || len(s.liveTools) == 0 {
		return
	}
	for i := range s.liveTools {
		if id != "" && s.liveTools[i].id == id {
			entry := s.liveTools[i]
			entry.tail = summary
			s.liveTools = append(append(s.liveTools[:i], s.liveTools[i+1:]...), entry)
			return
		}
	}
	if id == "" {
		s.liveTools[len(s.liveTools)-1].tail = summary
	}
}

func (s *autoFastState) clearLiveTool(id string) {
	if id == "" {
		s.liveTools = nil
		return
	}
	for i := range s.liveTools {
		if s.liveTools[i].id == id {
			s.liveTools = append(s.liveTools[:i], s.liveTools[i+1:]...)
			return
		}
	}
}

func (s *autoFastState) latestLiveTool() (liveToolEntry, bool) {
	if len(s.liveTools) == 0 {
		return liveToolEntry{}, false
	}
	return s.liveTools[len(s.liveTools)-1], true
}

func (s *autoFastState) recordToolError(name, content string, err error) {
	s.hadToolErrorThisTurn = true
	s.setLastError(name, content, err)
}

func (s *autoFastState) recordTurnError(content string, err error) {
	s.setLastError("", content, err)
}

func (s *autoFastState) setLastError(name, content string, err error) {
	summary := compactToolTail(content)
	if summary == "" && err != nil {
		summary = compactSingleLine(err.Error())
	}
	if summary == "" {
		return
	}
	name = strings.TrimSpace(name)
	if name != "" {
		s.lastToolError = name + ": " + summary
	} else {
		s.lastToolError = summary
	}
}

func (s *autoFastState) clearLastToolError() {
	s.lastToolError = ""
}

func compactSingleLine(s string) string {
	return strings.Join(strings.Fields(ansi.Strip(s)), " ")
}

func compactToolTail(raw string) string {
	if len(raw) > maxToolTailScanBytes {
		start := len(raw) - maxToolTailScanBytes
		for start < len(raw) && !utf8.RuneStart(raw[start]) {
			start++
		}
		raw = raw[start:]
	}
	clean := ansi.Strip(strings.ReplaceAll(raw, "\r\n", "\n"))
	var lines []string
	for _, line := range strings.Split(clean, "\n") {
		if trimmed := strings.Join(strings.Fields(line), " "); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.Join(lines, " · ")
}

func (s *autoFastState) cancelBusy() {
	s.busySeq++
	s.busyActive = false
}

func (h *Host) autoFastEnabled() bool {
	return setting.IsAutoModel(h.activeRoute)
}

func (h *Host) resolveFastTarget() (llm.ResolvedModel, bool) {
	if h.settings == nil {
		return llm.ResolvedModel{}, false
	}
	var cfg setting.ModelConfig
	if h.isDeskHost() {
		cfg = setting.UserModelSlot(setting.SlotFast)
	} else {
		cfg = h.settings.Snapshot().ResolveModelConfig(setting.SlotFast)
	}
	if cfg.IsZero() || cfg.IsInherit() || setting.IsAutoModel(cfg.Model) {
		return llm.ResolvedModel{}, false
	}
	cfg.Strict = true
	resolved, err := h.modelRouter().Route(context.Background(), llm.RouteRequest{
		Slot:                setting.SlotFast,
		Override:            cfg,
		Fallback:            h.mainTarget(),
		DefaultLowestEffort: true,
	})
	if err != nil || resolved.FellBack || resolved.Provider == nil || resolved.ModelID == "" {
		return llm.ResolvedModel{}, false
	}
	return resolved, true
}

func (h *Host) fastBackend(target llm.ResolvedModel) auto.Backend {
	if h.autoFast.backendFactory != nil {
		return h.autoFast.backendFactory(target)
	}
	return &auto.TextBackend{
		Client:  target.Client(h.store, 512),
		Session: h.session,
	}
}

func (h *Host) fastModelDisplayName(target llm.ResolvedModel) string {
	if target.ModelID == "" {
		return "Fast model"
	}
	if h.store != nil {
		if disp := h.store.CachedModelDisplayName(target.ModelID); disp != "" {
			return disp
		}
	}
	return target.ModelID
}

func displayModelKey(modelID, effort string) string {
	return modelID + "\x00" + effort
}

func (h *Host) hasPendingImages(text string) bool {
	if len(h.pendingImages) == 0 {
		return false
	}
	for _, m := range core.InlineImageTokenRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		if id, err := strconv.Atoi(m[1]); err == nil {
			if _, ok := h.pendingImages[id]; ok {
				return true
			}
		}
	}
	return false
}

func (h *Host) finishFastRecording(rec *session.Completion, annotationText string) {
	if rec != nil {
		_ = aside.FinishChange(context.Background(), rec, annotationText, nil)
		return
	}
	h.persistAnnotation(annotationText)
}

func (h *Host) buildFastSnapshot(busy bool) auto.Snapshot {
	snap := auto.Snapshot{
		Busy:              busy,
		WarmCache:         h.isMainCacheWarm(),
		WarmPrefixTokens:  h.contextTokens,
		ContextTokens:     h.contextTokens,
		ContextWindow:     chat.GetContextWindow(h.store, h.currentModel),
		SessionCost:       formatFastCost(h.cost),
		LastToolError:     h.autoFast.lastToolError,
		RecentError:       h.routeState.RecentError,
		ConsecutiveErrors: h.routeState.ConsecutiveErrors,
		RecentSteered:     h.routeState.RecentSteered,
		Peers:             slices.Clone(h.dsk.cachedPeers),
	}
	if fastTarget, ok := h.resolveFastTarget(); ok {
		snap.FastModel = fastTarget.ModelID
	}
	if h.currentModel != nil {
		snap.ActiveModel = h.currentModel.ModelID
	}
	if h.gitStatus.Branch != "" || h.gitStatus.Staged > 0 || h.gitStatus.Modified > 0 || h.gitStatus.Untracked > 0 || h.gitStatus.Conflicts > 0 {
		snap.GitBranch = h.gitStatus.Branch
		snap.GitSummary = formatFastGitSummary(h.gitStatus)
	}
	if h.view != nil && h.view.Prompt != nil && h.view.Prompt.Active() {
		if sp, ok := h.view.Prompt.Current().(interface{ PromptSummary() string }); ok {
			snap.BlockedPrompt = sp.PromptSummary()
		} else {
			snap.BlockedPrompt = "awaiting user prompt response"
		}
	}
	if busy {
		if len(h.activeTools) > 0 {
			snap.ActivePhase = "tool"
			if cur, ok := h.autoFast.latestLiveTool(); ok && cur.name != "" {
				snap.ActiveTool = cur.name
				snap.ActiveToolDetail = cur.detail
				snap.ActiveToolOutput = cur.tail
			} else {
				for _, tc := range h.activeTools {
					snap.ActiveTool = tc.Name()
					break
				}
			}
		} else if h.streaming {
			snap.ActivePhase = "streaming"
		} else if h.compacting {
			snap.ActivePhase = "compacting"
		}
	}
	if h.tasks != nil {
		for _, t := range h.tasks.ListRunning() {
			info := t.GetStatus()
			progress := strings.TrimSpace(info.Progress)
			if progress == "" && len(info.Activity) > 0 {
				progress = strings.TrimSpace(info.Activity[len(info.Activity)-1])
			}
			if progress == "" && info.Output != "" {
				progress = compactToolTail(info.Output)
			}
			if h.awaitingTaskApprovals[info.ID] {
				if progress != "" {
					progress = "awaiting approval · " + progress
				} else {
					progress = "awaiting approval"
				}
			}
			snap.ActiveTasks = append(snap.ActiveTasks, auto.TaskSummary{
				ID:          info.ID,
				Kind:        string(info.Type),
				Description: info.Description,
				Status:      string(info.Status),
				Progress:    progress,
			})
		}
	}
	if h.fileCache != nil {
		for _, p := range h.fileCache.RecentPaths(6) {
			display := p
			if h.cwd != "" {
				if rel, err := filepath.Rel(h.cwd, p); err == nil && rel != "" && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					display = rel
				}
			}
			snap.RecentFiles = append(snap.RecentFiles, display)
		}
	}
	if h.tracker != nil {
		var inProg, pending, completed []auto.TodoSummary
		for _, item := range h.tracker.List() {
			if strings.TrimSpace(item.Subject) == "" || todo.BackgroundTaskID(item) != "" {
				continue
			}
			ts := auto.TodoSummary{Subject: item.Subject, Status: item.Status}
			switch item.Status {
			case todo.StatusInProgress:
				inProg = append(inProg, ts)
			case todo.StatusCompleted:
				completed = append(completed, ts)
			default:
				pending = append(pending, ts)
			}
		}
		for _, group := range [][]auto.TodoSummary{inProg, pending, completed} {
			for _, ts := range group {
				if len(snap.Todos) >= 6 {
					break
				}
				snap.Todos = append(snap.Todos, ts)
			}
			if len(snap.Todos) >= 6 {
				break
			}
		}
	}
	snap.RecentTurns = extractRecentTurnDigests(h.activeMessages(), 3)
	return snap
}

func formatFastCost(cost llm.CostTotal) string {
	if cost.IsZero() {
		return ""
	}
	var parts []string
	for _, m := range cost.Amounts() {
		sym := "$"
		if m.Currency == llm.CurrencyCNY {
			sym = "¥"
		}
		if m.Amount >= 0.01 {
			parts = append(parts, fmt.Sprintf("%s%.2f", sym, m.Amount))
		} else {
			parts = append(parts, fmt.Sprintf("%s%.4f", sym, m.Amount))
		}
	}
	return strings.Join(parts, " + ")
}

func formatFastGitSummary(st git.GitStatus) string {
	var counts []string
	if st.Conflicts > 0 {
		counts = append(counts, fmt.Sprintf("%d conflicted", st.Conflicts))
	}
	if st.Staged > 0 {
		counts = append(counts, fmt.Sprintf("%d staged", st.Staged))
	}
	if st.Modified > 0 {
		counts = append(counts, fmt.Sprintf("%d modified", st.Modified))
	}
	if st.Untracked > 0 {
		counts = append(counts, fmt.Sprintf("%d untracked", st.Untracked))
	}
	if st.Ahead > 0 {
		counts = append(counts, fmt.Sprintf("ahead %d", st.Ahead))
	}
	if st.Behind > 0 {
		counts = append(counts, fmt.Sprintf("behind %d", st.Behind))
	}
	summary := "clean"
	if len(counts) > 0 {
		summary = strings.Join(counts, ", ")
	}
	if len(st.ChangedFiles) > 0 {
		summary += " (" + strings.Join(st.ChangedFiles, ", ") + ")"
	}
	return summary
}

func (h *Host) customSwitchInstruction() string {
	if h.settings == nil {
		return ""
	}
	inst, _ := setting.ResolveAutoInstruction(h.cwd, h.settings.Snapshot().AutoInstruction)
	return inst
}

func (h *Host) prepareAutoPoolForFast(content string, hasImages bool) (*llm.AutoPoolPlan, setting.ModelConfig, llm.RouteRequest, llm.ResolvedModel) {
	if h.activeRoute == "" {
		return nil, setting.ModelConfig{}, llm.RouteRequest{}, llm.ResolvedModel{}
	}
	prevMain := h.mainTarget()
	autoOuterCfg := setting.ModelConfig{Model: h.activeRoute, Strict: true}
	if h.isDeskHost() {
		if deskCfg := setting.UserModelSlot(setting.SlotDesk); setting.IsAutoModel(deskCfg.Model) {
			autoOuterCfg = deskCfg
		}
	} else if h.settings != nil {
		if mainCfg := h.settings.Snapshot().ResolveModelConfig(setting.SlotMain); setting.IsAutoModel(mainCfg.Model) {
			autoOuterCfg = mainCfg
		}
	}
	stateCopy := h.routeState
	autoReq := llm.RouteRequest{
		Slot:     h.activeMainSlot(),
		Override: autoOuterCfg,
		Fallback: prevMain,
		Hints: llm.RouteHints{
			Prompt:       content,
			HasImages:    hasImages,
			PrefixTokens: h.contextTokens,
			Session:      &stateCopy,
		},
	}
	if plan, hasPlan := h.modelRouter().PrepareAutoPool(h.activeRoute, autoReq); hasPlan {
		return &plan, autoOuterCfg, autoReq, prevMain
	}
	return nil, autoOuterCfg, autoReq, prevMain
}

func resolveFastDelegateChoice(ctx context.Context, router *llm.Router, autoPlan *llm.AutoPoolPlan, autoOuterCfg setting.ModelConfig, autoReq llm.RouteRequest, prevMain llm.ResolvedModel, dec auto.Decision, err error) *llm.ResolvedModel {
	if autoPlan == nil || router == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return nil
	}
	desiredIdx := 0
	classified := false
	reason := "fallback"
	if err == nil && !dec.Fallback && dec.Action == auto.ActionDelegate {
		reason = dec.Reason
		if dec.Choice >= 1 && dec.Choice <= len(autoPlan.Candidates) {
			desiredIdx = dec.Choice - 1
			classified = true
			if reason == "" {
				reason = "router"
			}
		} else if len(autoPlan.Candidates) == 1 {
			classified = true
			if reason == "" {
				reason = "default"
			}
		} else {
			reason = "fallback"
		}
	}
	if resolved, rerr := router.ResolveAutoPoolChoice(ctx, *autoPlan, autoOuterCfg, autoReq, prevMain, desiredIdx, reason, classified); rerr == nil {
		return &resolved
	}
	return nil
}

func (h *Host) applyFastIdleReply(display string, target llm.ResolvedModel, dec auto.Decision, voiceOrigin bool) {
	badge := ""
	reason := "fast"
	if dec.Action == auto.ActionClarify {
		badge = "clarify"
		reason = "clarify"
	}
	fastModelName := h.fastModelDisplayName(target)
	fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
	um := chat.NewUserMessage(display)
	if h.lastDisplayedModel != fastKey {
		um.SetAutoRoute(chat.AutoRouteTransition{
			Show:   true,
			Model:  fastModelName,
			Effort: target.ThinkingEffort,
			Reason: reason,
		})
	}
	h.lastDisplayedModel = fastKey
	am := chat.NewAssistantMessage(chat.ThinkingHidden)
	if dec.Text != "" {
		am.SetText(dec.Text)
	}
	am.Finish(false)
	h.appendDocumentNode(um)
	h.appendDocumentNode(am)
	h.allAssistants = append(h.allAssistants, am)
	h.finishFastRecording(dec.Recording, chat.FastAnnotationWithModel(display, dec.Text, badge, fastModelName, target.ThinkingEffort))
	h.autoFast.stats.fastReplies++
	h.recordFastExchange(auto.Exchange{Question: display, Answer: dec.Text, Action: dec.Action})
	if voiceOrigin {
		h.speakVoiceReply(dec.Text)
	}
	h.syncDeskState()
	h.refreshStatus()
	h.drainIdleQueues()
	h.redraw()
}

func (h *Host) applyFastBusyDecision(text string, target llm.ResolvedModel, startTurnCount int, dec auto.Decision, voiceOrigin bool) {
	h.recordInputHistory(text, voiceOrigin)
	switch dec.Action {
	case auto.ActionReply:
		fastModelName := h.fastModelDisplayName(target)
		fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
		um := chat.NewUserMessage(text)
		if h.lastDisplayedModel != fastKey {
			um.SetAutoRoute(chat.AutoRouteTransition{
				Show:   true,
				Model:  fastModelName,
				Effort: target.ThinkingEffort,
				Reason: "fast",
			})
		}
		h.lastDisplayedModel = fastKey
		am := chat.NewAssistantMessage(chat.ThinkingHidden)
		if dec.Text != "" {
			am.SetText(dec.Text)
		}
		am.Finish(false)
		h.appendDocumentNode(um)
		h.appendDocumentNode(am)
		h.allAssistants = append(h.allAssistants, am)
		h.finishFastRecording(dec.Recording, chat.FastAnnotationWithModel(text, dec.Text, "", fastModelName, target.ThinkingEffort))
		h.autoFast.stats.fastReplies++
		h.recordFastExchange(auto.Exchange{Question: text, Answer: dec.Text, Action: auto.ActionReply})
		if voiceOrigin {
			h.speakVoiceReply(dec.Text)
		}
		h.redraw()
	case auto.ActionInspect:
		if dec.Recording != nil {
			_ = dec.Recording.Close()
		}
		if h.runFastSideInspect(text, voiceOrigin) {
			return
		}
		h.autoFast.markSteered()
		h.routeState.RecentSteered = true
		h.pendingQueue.push(text, nil)
		h.refreshQueuePreview()
		h.appendDocumentNode(chat.NewFastActionAnnotation("queued for next step"))
		h.redraw()
	case auto.ActionInterrupt:
		if dec.Recording != nil {
			_ = dec.Recording.Close()
		}
		h.autoFast.markSteered()
		h.routeState.RecentSteered = true
		h.appendDocumentNode(chat.NewFastActionAnnotation("interrupted current turn"))
		if h.foregroundBusy() && h.routeState.TurnCount == startTurnCount {
			h.pendingQueue.pushFront(text, nil, true)
			h.refreshQueuePreview()
			h.Interrupt()
		} else if h.foregroundBusy() {
			h.pendingQueue.push(text, nil)
			h.refreshQueuePreview()
		} else {
			h.executeSubmission(text, true, true)
		}
		h.redraw()
	default: // ActionSteer
		if dec.Recording != nil {
			_ = dec.Recording.Close()
		}
		h.autoFast.markSteered()
		h.routeState.RecentSteered = true
		h.pendingQueue.push(text, nil)
		h.refreshQueuePreview()
		h.appendDocumentNode(chat.NewFastActionAnnotation("queued for next step"))
		h.redraw()
	}
}

func (h *Host) runFastSideInspect(question string, speakReply bool) bool {
	if h.autoFast.inspectFn != nil {
		if h.autoFast.inspectFn(question, speakReply) {
			h.autoFast.stats.sideInspects++
			return true
		}
		return false
	}
	executor := h.newSubagentExecutor(false)
	if executor == nil {
		return false
	}
	h.autoFast.stats.sideInspects++

	note := chat.NewSideNote(question)
	h.activeSideNotes = append(h.activeSideNotes, note)
	h.appendDocumentNode(note)
	if h.view != nil && h.view.Transcript != nil {
		h.view.Transcript.ScrollToBottom()
	}
	h.redraw()

	owner := h.session
	parentCtx := h.sessionBackgroundContext()
	prompt := "Answer this read-only side question concisely (2-5 sentences, same language as the user) using read-only inspection tools only. Do not propose or perform edits.\n\nQuestion:\n" + strings.TrimSpace(question)
	req := tool.AgentExecRequest{
		Description: "Side inspect: " + compactSingleLine(question),
		Prompt:      prompt,
		Mode:        string(subagent.PermissionExplore),
		DenyTools:   []string{tool.ToolAskUserQuestion},
		MaxSteps:    fastInspectMaxSteps,
	}
	if target, ok := h.resolveFastTarget(); ok && target.ModelID != "" {
		req.Model = llm.FormatModelRef(target.ProviderID, target.AuthMethod, target.ModelID)
		req.Effort = target.ThinkingEffort
	}

	run := func() {
		ctx, cancel := context.WithTimeout(parentCtx, fastInspectTimeout)
		defer cancel()
		res, err := executor.Run(ctx, req)
		answer := ""
		isErr := false
		if err != nil {
			answer = "Error: " + err.Error()
			isErr = true
		} else if res != nil && !res.Success && res.Error != "" {
			answer = "Error: " + res.Error
			isErr = true
		} else if res != nil && strings.TrimSpace(res.Content) != "" {
			answer = strings.TrimSpace(res.Content)
		} else {
			answer = "(No answer.)"
		}
		finish := func() {
			if idx := slices.Index(h.activeSideNotes, note); idx >= 0 {
				h.activeSideNotes = slices.Delete(h.activeSideNotes, idx, idx+1)
			}
			if owner != h.session {
				return
			}
			note.SetAnswer(answer, isErr)
			h.persistAnnotation(chat.SideAnnotation(question, answer))
			if !isErr {
				h.recordFastExchange(auto.Exchange{Question: question, Answer: answer, Action: auto.ActionInspect})
				if speakReply {
					h.speakVoiceReply(answer)
				}
			}
			h.redraw()
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return true
	}
	go run()
	return true
}

func (h *Host) isMainCacheWarm() bool {
	if h.contextTokens < setting.DefaultAutoCacheMinTokens {
		return false
	}
	if !h.routeState.LastInferenceAt.IsZero() && !h.routeState.Compacted {
		elapsed := time.Since(h.routeState.LastInferenceAt)
		return elapsed >= 0 && elapsed < setting.DefaultAutoCacheTTL
	}
	return false
}

func extractRecentTurnDigests(msgs []core.Message, limit int) []auto.TurnDigest {
	if len(msgs) == 0 || limit <= 0 {
		return nil
	}
	var turns []auto.TurnDigest
	for _, m := range msgs {
		txt := strings.TrimSpace(m.Content.Text())
		if txt == "" {
			continue
		}
		switch m.Role {
		case ai.RoleUser:
			turns = append(turns, auto.TurnDigest{User: txt})
		case ai.RoleAssistant:
			if len(turns) == 0 {
				turns = append(turns, auto.TurnDigest{Assistant: txt})
			} else if turns[len(turns)-1].Assistant == "" {
				turns[len(turns)-1].Assistant = txt
			} else {
				turns[len(turns)-1].Assistant += " " + txt
			}
		}
	}
	if len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	return turns
}

func (h *Host) recordFastExchange(ex auto.Exchange) {
	if strings.TrimSpace(ex.Question) == "" || strings.TrimSpace(ex.Answer) == "" {
		return
	}
	h.autoFast.exchanges = append(h.autoFast.exchanges, ex)
	if len(h.autoFast.exchanges) > maxFastExchanges {
		h.autoFast.exchanges = h.autoFast.exchanges[len(h.autoFast.exchanges)-maxFastExchanges:]
	}
}

func (h *Host) attachFastReminder() {
	if len(h.autoFast.exchanges) == 0 || h.reminders == nil {
		return
	}
	body := auto.FormatReminder(h.autoFast.exchanges)
	h.autoFast.exchanges = nil
	if body != "" {
		h.reminders.Enqueue(reminder.Wrap(body))
	}
}

func (h *Host) handleBusyFast(text string, voiceOrigin ...bool) bool {
	if !h.autoFastEnabled() || h.routing || h.autoFast.busyActive || h.hasPendingImages(text) {
		return false
	}
	target, ok := h.resolveFastTarget()
	if !ok {
		return false
	}
	backend := h.fastBackend(target)
	req := auto.BusyRequest{
		Input:    text,
		Snapshot: h.buildFastSnapshot(true),
	}
	owner := h.session
	startTurnCount := h.routeState.TurnCount
	speakReply := len(voiceOrigin) > 0 && voiceOrigin[0]
	h.autoFast.busySeq++
	seq := h.autoFast.busySeq
	h.autoFast.busyActive = true
	h.recordInputHistory(text, speakReply)

	var (
		um                 *chat.UserMessage
		am                 *chat.AssistantMessage
		prevDisplayedModel string
		updatedDisplay     bool
	)
	fastModelName := h.fastModelDisplayName(target)
	fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
	ensureTurn := func() *chat.AssistantMessage {
		if um == nil {
			prevDisplayedModel = h.lastDisplayedModel
			updatedDisplay = true
			um = chat.NewUserMessage(text)
			if h.lastDisplayedModel != fastKey {
				um.SetAutoRoute(chat.AutoRouteTransition{
					Show:   true,
					Model:  fastModelName,
					Effort: target.ThinkingEffort,
					Reason: "fast",
				})
			}
			h.lastDisplayedModel = fastKey
			am = chat.NewAssistantMessage(chat.ThinkingHidden)
			h.appendDocumentNode(um)
			h.appendDocumentNode(am)
			h.redraw()
		}
		return am
	}
	discardTurn := func() {
		if updatedDisplay {
			if h.lastDisplayedModel == fastKey {
				h.lastDisplayedModel = prevDisplayedModel
			}
			updatedDisplay = false
		}
		if am != nil {
			h.removeDocumentNode(am)
			am = nil
		}
		if um != nil {
			h.removeDocumentNode(um)
			um = nil
		}
	}

	parentCtx := h.sessionBackgroundContext()
	run := func() {
		dec, err := backend.DecideBusy(parentCtx, req, auto.StreamCallbacks{
			OnDirective: func(action auto.Action, _ int, _ string) {
				if action != auto.ActionReply {
					return
				}
				apply := func() {
					if h.session != owner || h.autoFast.busySeq != seq {
						return
					}
					ensureTurn()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
			OnDelta: func(delta string) {
				apply := func() {
					if h.session != owner || h.autoFast.busySeq != seq {
						return
					}
					msg := ensureTurn()
					msg.AppendText(delta)
					if h.view != nil && h.view.Transcript != nil && h.view.Transcript.PinnedBottom() {
						h.view.Transcript.ScrollToBottom()
					}
					h.redraw()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
		})
		finish := func() {
			if h.session != owner || h.autoFast.busySeq != seq {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				return
			}
			h.autoFast.busyActive = false
			if err != nil || dec.Fallback {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.redraw()
				return
			}
			switch dec.Action {
			case auto.ActionReply:
				msg := ensureTurn()
				if dec.Text != "" {
					msg.SetText(dec.Text)
				}
				msg.Finish(false)
				h.allAssistants = append(h.allAssistants, msg)
				h.finishFastRecording(dec.Recording, chat.FastAnnotationWithModel(text, dec.Text, "", fastModelName, target.ThinkingEffort))
				h.autoFast.stats.fastReplies++
				h.recordFastExchange(auto.Exchange{Question: text, Answer: dec.Text, Action: auto.ActionReply})
				if speakReply {
					h.speakVoiceReply(dec.Text)
				}
				h.redraw()
			case auto.ActionInspect:
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				if h.runFastSideInspect(text, speakReply) {
					return
				}
				h.autoFast.markSteered()
				h.routeState.RecentSteered = true
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.appendDocumentNode(chat.NewFastActionAnnotation("queued for next step"))
				h.redraw()
			case auto.ActionInterrupt:
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				h.autoFast.markSteered()
				h.routeState.RecentSteered = true
				h.appendDocumentNode(chat.NewFastActionAnnotation("interrupted current turn"))
				if h.foregroundBusy() && h.routeState.TurnCount == startTurnCount {
					h.pendingQueue.pushFront(text, nil, true)
					h.refreshQueuePreview()
					h.Interrupt()
				} else if h.foregroundBusy() {
					h.pendingQueue.push(text, nil)
					h.refreshQueuePreview()
				} else {
					h.executeSubmission(text, true, true)
				}
				h.redraw()
			default: // ActionSteer
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				h.autoFast.markSteered()
				h.routeState.RecentSteered = true
				h.pendingQueue.push(text, nil)
				h.refreshQueuePreview()
				h.appendDocumentNode(chat.NewFastActionAnnotation("queued for next step"))
				h.redraw()
			}
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return true
	}
	go run()
	return true
}

func (h *Host) tryIdleFast(content, display string, attachments []core.Attachment, onDelegate func(preRouted *llm.ResolvedModel), voiceOrigin ...bool) bool {
	if !h.autoFastEnabled() {
		return false
	}
	if bypass, _ := auto.ShouldBypassIdle(content, len(attachments) > 0, h.isMainCacheWarm()); bypass {
		return false
	}
	target, ok := h.resolveFastTarget()
	if !ok {
		return false
	}

	autoPlan, autoOuterCfg, autoReq, prevMain := h.prepareAutoPoolForFast(content, len(attachments) > 0)
	backend := h.fastBackend(target)
	req := auto.IdleRequest{
		Input:             content,
		HasImages:         len(attachments) > 0,
		Snapshot:          h.buildFastSnapshot(false),
		AutoPlan:          autoPlan,
		SwitchInstruction: h.customSwitchInstruction(),
	}

	router := h.modelRouter()
	var (
		um                 *chat.UserMessage
		am                 *chat.AssistantMessage
		showRoute          bool
		prevDisplayedModel string
		updatedDisplay     bool
	)
	fastModelName := h.fastModelDisplayName(target)
	fastKey := displayModelKey(target.ModelID, target.ThinkingEffort)
	discardTurn := func() {
		if updatedDisplay {
			if h.lastDisplayedModel == fastKey {
				h.lastDisplayedModel = prevDisplayedModel
			}
			updatedDisplay = false
		}
		if am != nil {
			h.removeDocumentNode(am)
			am = nil
		}
		if um != nil {
			h.removeDocumentNode(um)
			um = nil
		}
	}

	fastCtx, fastCancel := context.WithCancel(h.sessionBackgroundContext())
	h.routeSeq++
	seq := h.routeSeq
	speakReply := len(voiceOrigin) > 0 && voiceOrigin[0]
	h.routing = true
	h.routeCancel = fastCancel
	h.routeCleanup = discardTurn
	owner := h.session
	h.streaming = true
	if !h.voiceWaitActive() {
		h.view.Wait.SetModel(fastModelName)
		h.view.Wait.Start("")
	}
	h.redraw()

	ensureTurn := func(action auto.Action) *chat.AssistantMessage {
		reason := "fast"
		if action == auto.ActionClarify {
			reason = "clarify"
		}
		if um == nil {
			prevDisplayedModel = h.lastDisplayedModel
			updatedDisplay = true
			showRoute = h.lastDisplayedModel != fastKey
			um = chat.NewUserMessage(display)
			if showRoute {
				um.SetAutoRoute(chat.AutoRouteTransition{
					Show:   true,
					Model:  fastModelName,
					Effort: target.ThinkingEffort,
					Reason: reason,
				})
			}
			h.lastDisplayedModel = fastKey
			am = chat.NewAssistantMessage(chat.ThinkingHidden)
			h.appendDocumentNode(um)
			h.appendDocumentNode(am)
			h.redraw()
		} else if action == auto.ActionClarify && showRoute {
			um.SetAutoRoute(chat.AutoRouteTransition{
				Show:   true,
				Model:  fastModelName,
				Effort: target.ThinkingEffort,
				Reason: "clarify",
			})
		}
		return am
	}

	run := func() {
		defer fastCancel()
		dec, err := backend.DecideIdle(fastCtx, req, auto.StreamCallbacks{
			OnDirective: func(action auto.Action, _ int, _ string) {
				if action != auto.ActionReply && action != auto.ActionClarify {
					return
				}
				apply := func() {
					if h.session != owner || h.routeSeq != seq || !h.streaming {
						return
					}
					ensureTurn(action)
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
			OnDelta: func(delta string) {
				apply := func() {
					if h.session != owner || h.routeSeq != seq || !h.streaming {
						return
					}
					if !h.voiceWaitActive() {
						h.view.Wait.Stop()
					}
					msg := ensureTurn(auto.ActionReply)
					msg.AppendText(delta)
					if h.view != nil && h.view.Transcript != nil && h.view.Transcript.PinnedBottom() {
						h.view.Transcript.ScrollToBottom()
					}
					h.redraw()
				}
				if h.engine != nil {
					h.engine.Update(apply)
				} else {
					apply()
				}
			},
		})

		var preRouted *llm.ResolvedModel
		willDelegate := err != nil || dec.Fallback || dec.Action == auto.ActionDelegate
		if willDelegate {
			preRouted = resolveFastDelegateChoice(fastCtx, router, autoPlan, autoOuterCfg, autoReq, prevMain, dec, err)
		}

		finish := func() {
			if h.routeSeq != seq {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				return
			}
			h.routeCancel = nil
			h.routeCleanup = nil
			h.routing = false
			if h.session != owner || !h.streaming {
				if dec.Recording != nil {
					_ = dec.Recording.Close()
				}
				discardTurn()
				return
			}
			if err == nil && !dec.Fallback && (dec.Action == auto.ActionReply || dec.Action == auto.ActionClarify) {
				badge := ""
				if dec.Action == auto.ActionClarify {
					badge = "clarify"
				}
				msg := ensureTurn(dec.Action)
				if dec.Text != "" {
					msg.SetText(dec.Text)
				}
				msg.Finish(false)
				h.allAssistants = append(h.allAssistants, msg)
				h.streaming = false
				if !h.voiceWaitActive() {
					h.view.Wait.Stop()
				}
				h.finishFastRecording(dec.Recording, chat.FastAnnotationWithModel(display, dec.Text, badge, fastModelName, target.ThinkingEffort))
				h.autoFast.stats.fastReplies++
				h.recordFastExchange(auto.Exchange{Question: display, Answer: dec.Text, Action: dec.Action})
				if speakReply {
					h.speakVoiceReply(dec.Text)
				}
				h.syncDeskState()
				h.refreshStatus()
				h.drainIdleQueues()
				h.redraw()
				return
			}
			if dec.Recording != nil {
				_ = dec.Recording.Close()
			}
			discardTurn()
			h.streaming = false
			if !h.voiceWaitActive() {
				h.view.Wait.Stop()
			}
			h.refreshStatus()
			onDelegate(preRouted)
		}
		if h.engine != nil {
			h.engine.Update(finish)
		} else {
			finish()
		}
	}

	if h.engine == nil {
		run()
		return true
	}
	go run()
	return true
}
