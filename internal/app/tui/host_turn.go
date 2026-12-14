package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	oldchat "github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// Submit handles user prompt submission or slash command execution on the UI goroutine.
func (h *Host) Submit(raw string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return
	}
	h.lastCtrlC = h.lastCtrlC.Truncate(0)
	h.layout.Suggestions.Clear()
	h.layout.Composer.AddHistory(text)
	h.layout.Composer.SetText("")

	if isExitRequest(text) {
		h.engine.Stop()
		return
	}

	if strings.HasPrefix(text, "/") {
		if h.handleSlashCommand(text) {
			return
		}
	}

	if h.provider == nil || h.currentModel == nil {
		h.addNotice(chat.NoticeWarning, "No model configured. Run /model to select a provider and model.")
		h.openModelPicker()
		return
	}

	// Queue follow-up prompts submitted while a turn is already streaming.
	if h.streaming {
		h.pendingQueue = append(h.pendingQueue, text)
		h.layout.Queue.SetItems(h.pendingQueue)
		h.engine.RequestRender()
		return
	}

	h.dispatchTurn(text)
}

func (h *Host) dispatchTurn(text string) {
	// Render the user turn immediately.
	h.layout.Document.Add(chat.NewUserMessage(text))
	h.layout.Transcript.ScrollToEnd()
	h.streaming = true
	h.layout.Wait.Start("")
	h.engine.RequestRender()

	if err := h.ensureRuntime(); err != nil {
		h.streaming = false
		h.layout.Wait.Stop()
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to start agent: %v", err))
		return
	}

	msg := h.reminders.PrepareInput(core.UserMessage(text, nil))
	if err := h.runtime.SendInput(runtime.PendingInput{
		Message:     msg,
		FromUser:    true,
		RecallQuery: text,
	}); err != nil {
		h.streaming = false
		h.layout.Wait.Stop()
		h.addNotice(chat.NoticeError, fmt.Sprintf("Failed to send message: %v", err))
	}
}

// Interrupt cancels the active turn if streaming.
func (h *Host) Interrupt() {
	if !h.streaming || h.runtime == nil {
		return
	}
	h.runtime.Cancel()
	if h.activeAssistant != nil {
		h.activeAssistant.Finish(true)
	}
	h.streaming = false
	h.layout.Wait.Stop()
	h.engine.RequestRender()
}

func (h *Host) ensureRuntime() error {
	if h.runtime.Active() {
		return nil
	}
	params := h.buildRuntimeParams()
	if h.session != nil {
		proj := h.session.Snapshot()
		if proj.HasMessages() {
			if _, err := h.runtime.Resume(params); err != nil {
				return err
			}
			goto startPumps
		}
	}
	if err := h.runtime.Start(params, nil); err != nil {
		return err
	}
startPumps:
	h.startOutboxPump(h.runtime.Outbox())
	h.startPermissionPump(h.runtime.PermissionGate())
	return nil
}

func (h *Host) buildRuntimeParams() runtime.BuildParams {
	var maxTokens int
	if h.store != nil && h.currentModel != nil {
		_, maxOut := h.store.CachedModelLimitsForProvider(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID)
		maxTokens = llm.OutputCap(maxOut)
	}
	sessionID := ""
	if h.session != nil {
		sessionID = h.session.ID()
	}
	var policyData *setting.Data
	if h.settings != nil {
		policyData = h.settings.Snapshot()
	}
	policy := runtime.PermissionPolicy{
		Settings: setting.ScopedPermissions{Data: policyData, CWD: h.cwd},
		Session:  h.sessionPerms,
	}
	return runtime.BuildParams{
		SessionID:      sessionID,
		Provider:       h.provider,
		ModelID:        h.currentModel.ModelID,
		MaxTokens:      maxTokens,
		ThinkingEffort: h.thinkingEffort,
		CWD:            h.cwd,
		CWDFunc:        func() string { return h.cwd },
		AgentCatalog: func() string {
			if h.subagents == nil {
				return ""
			}
			return h.subagents.AgentCatalog()
		},
		DisabledTools:    h.disabledTools,
		MCPTools:         mcp.AsCoreTools(h.mcp.ToolSchemas(), h.mcp),
		Tasks:            h.tasks,
		Skills:           h.skills,
		Plugins:          h.plugins,
		HookEngine:       h.hooks,
		Recording:        h.session,
		FileCache:        h.fileCache,
		FileViews:        h.fileViews,
		PermissionRules:  policy.Decide,
		CanApproveByHook: policy.CanApproveByHook,
		AskUser:          h.askUserQuestion,
	}
}

func (h *Host) startOutboxPump(outbox <-chan core.Event) {
	if h.outboxCancel != nil {
		h.outboxCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.outboxCancel = cancel

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-outbox:
				if !ok {
					h.engine.Update(func() {
						h.finishStreaming(nil)
					})
					return
				}
				// Greedily coalesce buffered non-terminal events into a single UI update.
				batch := []core.Event{ev}
				if !isTerminalOutboxEvent(ev) {
					for len(batch) < 64 {
						select {
						case next, ok := <-outbox:
							if !ok {
								h.engine.Update(func() {
									for _, item := range batch {
										h.applyOutboxEvent(item)
									}
									h.finishStreaming(nil)
								})
								return
							}
							batch = append(batch, next)
							if isTerminalOutboxEvent(next) {
								goto flush
							}
						default:
							goto flush
						}
					}
				}
			flush:
				events := batch
				h.engine.Update(func() {
					for _, item := range events {
						h.applyOutboxEvent(item)
					}
					h.engine.RequestRender()
				})
			}
		}
	}()
}

func isTerminalOutboxEvent(ev core.Event) bool {
	switch ev.(type) {
	case core.TurnEnded, core.AgentStopped, core.Compacted:
		return true
	}
	return false
}

func (h *Host) applyOutboxEvent(ev core.Event) {
	switch e := ev.(type) {
	case sdkagent.InferenceStart:
		h.streaming = true
		label := ""
		if e.Attempt > 1 {
			label = fmt.Sprintf("Retrying · attempt %d", e.Attempt)
		}
		h.layout.Wait.Start(label)
		am := chat.NewAssistantMessage(h.thinking)
		h.activeAssistant = am
		h.allAssistants = append(h.allAssistants, am)
		h.layout.Document.Add(am)

	case sdkagent.InferenceUpdate:
		h.applyStreamChunk(e.Delta)

	case sdkagent.InferenceEnd:
		if h.activeAssistant != nil {
			h.activeAssistant.Finish(false)
			if h.activeAssistant.Empty() {
				h.layout.Document.Remove(h.activeAssistant)
			}
			h.activeAssistant = nil
		}
		if e.Response != nil {
			h.recordInferenceUsage(e.Response)
			for _, tc := range e.Response.ToolCalls() {
				node := chat.NewToolCall(tc.ID, tc.Name, string(tc.Input), h.bashPreviewLines, h.agentPreviewLines)
				node.SetExpanded(h.expanded)
				h.activeTools[tc.ID] = node
				h.allTools = append(h.allTools, node)
				h.layout.Document.Add(node)
			}
		}
		if e.Err != nil && !errors.Is(e.Err, context.Canceled) {
			h.addNotice(chat.NoticeWarning, fmt.Sprintf("Inference attempt %d failed: %v", e.Attempt, e.Err))
		}
		h.refreshStatus()

	case sdkagent.ToolUpdate:
		if tc, ok := h.activeTools[e.ID]; ok {
			if details, ok := e.Partial.Details.(toolresult.BashDetails); ok {
				tc.SetProgress(oldchat.ToolProgress{
					ShellLabel:    details.ShellLabel,
					Counter:       e.Partial.Content.Text(),
					Tail:          details.Tail,
					LineCount:     details.LineCount,
					TailTruncated: details.TailTruncated,
				})
			}
		}

	case sdkagent.ToolEnd:
		resContent := sdkagent.ResultContent(e.Result, e.Err)
		content := resContent.Text()
		if tc, ok := h.activeTools[e.ID]; ok {
			tc.SetResult(content, e.Err != nil, e.Result.Details)
			if imgs := chat.ExtractContentImages(resContent); len(imgs) > 0 {
				tc.SetImages(imgs)
			}
			delete(h.activeTools, e.ID)
		}
		tr := core.ToolResult{
			ToolCallID: e.ID,
			ToolName:   e.Name,
			Content:    resContent,
			IsError:    e.Err != nil,
		}
		sideEffect := tool.PopSideEffect(e.ID)
		runtime.PostTool(tr, sideEffect, h.hooks, runtime.WorkspaceCallbacks{
			ChangeCwd: func(newCWD string) {
				h.cwd = newCWD
				if h.layout.Welcome != nil {
					h.layout.Welcome.SetCWD(newCWD)
				}
			},
			TouchFile: func(path string) {
				if h.fileCache != nil {
					h.fileCache.Touch(path)
				}
			},
		})

	case sdkagent.CompactionStart:
		h.layout.Wait.Start("Compacting context…")

	case sdkagent.CompactionEnd:
		h.layout.Wait.Stop()
		h.addNotice(chat.NoticeInfo, "Context compacted.")

	case core.Compacted:
		runtime.PostCompact(e, h.hooks, h.reminders, h.fileCache, nil)
		h.addNotice(chat.NoticeInfo, "Conversation compacted.")

	case runtime.MemoryRecalled:
		if len(e.NoteIDs) > 0 {
			h.addNotice(chat.NoticeInfo, fmt.Sprintf("Recalled %d memory note(s).", len(e.NoteIDs)))
		}

	case core.TurnEnded:
		if e.Result.Finalization != nil {
			e.Result.Finalization.Acknowledge(core.ErrTurnCompleted)
		}
		if e.Result.StopReason == core.StopError && e.Result.StopDetail != "" {
			h.addNotice(chat.NoticeError, e.Result.StopDetail)
		}
		h.finishStreaming(nil)

	case core.AgentStopped:
		h.finishStreaming(e.Err)
	}
}

func (h *Host) applyStreamChunk(ev ai.Event) {
	if h.activeAssistant == nil {
		return
	}
	switch ev.Type {
	case ai.EventProgress:
		if ev.Progress != nil && ev.Progress.ToolName != "" {
			h.layout.Wait.SetLabel(fmt.Sprintf("Preparing %s…", ev.Progress.ToolName))
		}
	case ai.EventBlockDelta:
		if ev.Block.Text == "" {
			return
		}
		switch ev.Block.Type {
		case ai.BlockThinking:
			h.activeAssistant.AppendThinking(ev.Block.Text)
		default:
			h.layout.Wait.Stop()
			h.activeAssistant.AppendText(ev.Block.Text)
		}
	}
}

func (h *Host) recordInferenceUsage(resp *ai.Response) {
	if resp == nil {
		return
	}
	h.contextTokens = resp.Usage.Total()
	if h.currentModel != nil {
		if c, ok := llm.EstimateCost(h.currentModel.Provider, h.currentModel.AuthMethod, h.currentModel.ModelID, resp.Usage); ok {
			h.cost = h.cost.Add(c)
		}
	}
}

func (h *Host) finishStreaming(stopErr error) {
	if h.activeAssistant != nil {
		h.activeAssistant.Finish(false)
		h.activeAssistant = nil
	}
	h.streaming = false
	h.layout.Wait.Stop()
	if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
		h.addNotice(chat.NoticeError, stopErr.Error())
	}
	h.refreshStatus()
	h.refreshSubscriptionUsageAfterTurn()
	if h.showGitBar {
		h.pollGitBarAsync()
	}
	// Drain next queued follow-up prompt when turn completed cleanly.
	if stopErr == nil && len(h.pendingQueue) > 0 {
		next := h.pendingQueue[0]
		h.pendingQueue = h.pendingQueue[1:]
		h.layout.Queue.SetItems(h.pendingQueue)
		h.dispatchTurn(next)
	}
}
