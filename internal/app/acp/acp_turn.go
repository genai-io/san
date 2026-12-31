package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genai-io/san/internal/runtime"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/sdk-go/pkg/acp"
	"github.com/genai-io/sdk-go/pkg/acp/protocol"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

func (s *acpSession) prompt(ctx context.Context, turn *acp.Turn, req protocol.PromptRequest) (response protocol.PromptResponse, err error) {
	s.input.set(turn)
	defer s.input.set(nil)
	s.input.bindCancellation(ctx, func() { s.runtime.Cancel() })
	defer s.input.bindCancellation(nil, nil)
	if s.runtimeBuildParams.Plugins != nil {
		ctx = plugin.WithRegistry(ctx, s.runtimeBuildParams.Plugins)
	}
	if err := s.nativeSession.Validate(); err != nil {
		return response, err
	}
	var text strings.Builder
	for _, block := range req.Prompt {
		value, ok := block.Value.(protocol.ContentBlockTextVariant)
		if !ok {
			return response, fmt.Errorf("only text prompts are supported")
		}
		text.WriteString(value.Text)
	}
	if strings.TrimSpace(text.String()) == "" {
		return response, fmt.Errorf("empty prompt")
	}
	prompt, pluginRoot, err := s.commandPrompt(text.String())
	if err != nil {
		return response, err
	}
	ctx = plugin.WithRoot(ctx, pluginRoot)
	hookCtx, cancelHook := context.WithTimeout(ctx, 5*time.Second)
	blocked, reason := runtime.RunPromptSubmitHook(hookCtx, text.String(), s.hooks, s.reminders)
	cancelHook()
	if blocked {
		return response, fmt.Errorf("prompt blocked: %s", reason)
	}
	if err := ctx.Err(); err != nil {
		return response, err
	}
	params := s.runtimeBuildParams
	history := s.runtime.Messages()
	if !s.runtime.Active() {
		projection := s.nativeSession.Session.Snapshot()
		history = projection.Messages()
	}
	// Select against what the user typed, but attach to the expanded command.
	userInput := core.UserMessage(text.String(), nil)
	submission := userInput
	if prompt != text.String() {
		submission = core.UserMessage(prompt, nil)
	}
	prepared := runtime.PreparedMemory{Message: submission}
	if params.AutoMemory.Recall.Mode == setting.MemoryRecallWait && params.AutoMemory.Store.HasNotes() {
		prepared, err = params.MemoryRecaller().PrepareWithSubmission(ctx, params.AutoMemory.Store, userInput, submission, history)
	}
	defer func() { err = errors.Join(err, prepared.Completion.Close()) }()
	if ctx.Err() != nil && (err == nil || err == ctx.Err()) {
		return protocol.PromptResponse{StopReason: protocol.StopReasonCancelled}, nil
	}
	if err != nil {
		return response, err
	}

	s.runtime.SetPluginRoot(pluginRoot)
	if ext.SyncMCPSkills(s.mcp, s.runtimeBuildParams.Skills) {
		s.reminders.RequeueProvider(reminder.ProviderSkillsDirectory)
		if s.skillAutoDisabled && s.runtimeBuildParams.Skills != nil && s.runtimeBuildParams.Skills.HasModelInvocable() {
			delete(s.runtimeBuildParams.DisabledTools, tool.ToolSkill)
			s.skillAutoDisabled = false
		}
	}
	s.lockMCPExposure()
	s.runtimeBuildParams.DeferredActive = s.mcpDeferredActive()
	s.runtimeBuildParams.MCPTools = s.mcpDirectTools()
	if tools := s.runtime.Tools(); tools != nil {
		if s.runtimeBuildParams.DisabledTools[tool.ToolToolCall] && s.mcp != nil {
			liveMCP := make(map[string]bool)
			for _, sc := range s.mcp.ToolSchemas() {
				liveMCP[sc.Name] = true
			}
			mcp.ReconcileTools(tools, s.runtimeBuildParams.MCPTools, s.runtimeBuildParams.DisabledTools, func(name string) bool {
				return liveMCP[name]
			})
		} else {
			mcp.ReconcileTools(tools, s.runtimeBuildParams.MCPTools, s.runtimeBuildParams.DisabledTools)
		}
	}
	if !s.runtime.Active() {
		if err := s.configureAgents(); err != nil {
			return response, err
		}
		projection := s.nativeSession.Session.Snapshot()
		if len(projection.Messages()) > 0 {
			if _, err := s.runtime.Resume(s.runtimeBuildParams); err != nil {
				return response, err
			}
		} else if err := s.runtime.Start(s.runtimeBuildParams, nil); err != nil {
			return response, err
		}
	}
	cancellationDone := make(chan struct{})
	stopCancellation := context.AfterFunc(ctx, func() {
		defer close(cancellationDone)
		s.runtime.Cancel()
	})
	defer func() {
		if !stopCancellation() {
			<-cancellationDone
		}
	}()
	gate := s.runtime.PermissionGate()
	permissionsCtx, cancelPermissions := context.WithCancel(ctx)
	permissionsDone := make(chan struct{})
	go s.handlePermissionRequests(permissionsCtx, turn, gate, permissionsDone)
	finished := false
	var stopping chan struct{}
	defer func() {
		if stopping != nil {
			<-stopping
		}
		if !finished || err != nil {
			gate.Close()
			err = errors.Join(err, s.runtime.Stop(context.Background()))
		}
		cancelPermissions()
		<-permissionsDone
		s.toolResponses.Clear() // finalization has joined tool callbacks
		err = errors.Join(err, s.recordState())
	}()
	if ctx.Err() != nil {
		return protocol.PromptResponse{StopReason: protocol.StopReasonCancelled}, nil
	}
	s.reminders.RequeueProvider(reminder.ProviderEnvironment)
	s.reminders.RequeueProvider(reminder.ProviderSubagentModels)
	s.reminders.RequeueProvider(reminder.ProviderDeferredTools)
	msg := s.reminders.PrepareInput(prepared.Message)
	if err := s.runtime.SendInput(runtime.PendingInput{Message: msg, Completion: prepared.Completion, FromUser: true, RecallQuery: userInput.Text()}); err != nil {
		return response, err
	}
	cancelled := ctx.Done()
	var receipt *core.TurnFinalization
	var receiptDone <-chan error
	var transportErr error
	for {
		select {
		case finalizedErr := <-receiptDone:
			// A native cancelled admission can have no terminal event. The
			// producer settles that exact receipt after unwinding; do not wait
			// forever for an event it deliberately did not emit.
			finished = true
			if finalizedErr == context.Canceled {
				finalizedErr = nil
			}
			return protocol.PromptResponse{StopReason: protocol.StopReasonCancelled}, errors.Join(finalizedErr, transportErr, s.nativeSession.Session.Err())
		case <-cancelled:
			cancelled = nil
			receipt = s.runtime.Cancel()
			if receipt != nil {
				done := make(chan error, 1)
				receiptDone = done
				go func(captured *core.TurnFinalization) { done <- captured.Wait(context.Background()) }(receipt)
			} else if stopping == nil {
				stopping = make(chan struct{})
				go func(done chan struct{}) {
					_ = s.runtime.Stop(context.Background())
					close(done)
				}(stopping)
			}
		case event, ok := <-s.runtime.Outbox():
			if !ok {
				return protocol.PromptResponse{StopReason: protocol.StopReasonCancelled}, errors.Join(transportErr, s.nativeSession.Session.Err())
			}
			switch e := event.(type) {
			case core.TurnEnded:
				recordErr := s.recordState()
				if e.Result.StopReason != core.StopCanceled && e.Result.StopReason != core.StopError && ctx.Err() == nil && transportErr == nil {
					recordErr = runtime.EndTurn(runtime.TurnCallbacks{RecordState: s.recordState,
						NextInput: func() bool { return false }, AutoPilot: func() bool { return false }, Idle: func() {}})
					decision := runtime.NewStopCheck(s.hooks, e.Result.Content).Run(ctx)
					continuation, finishErr := decision.Finish(s.recordState)
					recordErr = errors.Join(recordErr, finishErr)
					e.Result.Finalization.Acknowledge(recordErr)
					if e.Result.Finalization != nil {
						recordErr = errors.Join(recordErr, e.Result.Finalization.Wait(context.Background()))
					}
					if continuation != "" && recordErr == nil && ctx.Err() == nil {
						s.reminders.RequeueProvider(reminder.ProviderEnvironment)
						s.reminders.RequeueProvider(reminder.ProviderSubagentModels)
						if err := s.runtime.Send(s.reminders.PrepareInput(core.UserMessage(continuation, nil))); err != nil {
							return response, err
						}
						continue
					}
				} else {
					e.Result.Finalization.Acknowledge(recordErr)
				}
				if e.Result.Finalization != nil {
					recordErr = errors.Join(recordErr, e.Result.Finalization.Wait(context.Background()))
				}
				finished = true
				if receipt != nil {
					recordErr = errors.Join(recordErr, receipt.Wait(context.Background()))
				}
				if e.Result.StopReason == core.StopError {
					return response, errors.Join(recordErr, fmt.Errorf("agent failed: %s", e.Result.StopDetail))
				}
				stop := protocol.StopReasonEndTurn
				if ctx.Err() != nil || e.Result.StopReason == core.StopCanceled {
					stop = protocol.StopReasonCancelled
				}
				if e.Result.StopReason == core.StopMaxSteps {
					stop = protocol.StopReasonMaxTurnRequests
				}
				if e.Result.StopReason == core.StopTruncated {
					stop = protocol.StopReasonMaxTokens
				}
				if e.Result.StopReason == core.StopRefused {
					stop = protocol.StopReasonRefusal
				}
				if ctx.Err() == nil && transportErr == nil {
					transportErr = s.sendCommands(turn)
				}
				return protocol.PromptResponse{StopReason: stop}, errors.Join(recordErr, transportErr)
			case core.AgentStopped:
				if ctx.Err() != nil || transportErr != nil {
					return protocol.PromptResponse{StopReason: protocol.StopReasonCancelled}, errors.Join(acpStopFailure(e.Err), transportErr, s.nativeSession.Session.Err())
				}
				if e.Err != nil && ctx.Err() == nil {
					s.hooks.ExecuteAsync(hook.StopFailure, hook.HookInput{Error: e.Err.Error()})
				}
				return response, errors.Join(e.Err, transportErr, s.nativeSession.Session.Err())
			case core.Compacted:
				s.mcpPolicyMu.Lock()
				s.mcpExposureLocked = ""
				s.mcpPolicyMu.Unlock()
				runtime.PostCompact(e, s.hooks, s.reminders, s.runtimeBuildParams.FileCache, s.refreshMemory)
			case sdkagent.ToolEnd:
				s.postTool(e)
			}
			if ctx.Err() == nil && transportErr == nil {
				if update, ok := acpEvent(event); ok {
					transportErr = turn.SendUpdate(protocol.SessionNotification{Update: update})
					if transportErr != nil {
						receipt = s.runtime.Cancel()
						if receipt != nil {
							done := make(chan error, 1)
							receiptDone = done
							go func(captured *core.TurnFinalization) { done <- captured.Wait(context.Background()) }(receipt)
						} else if stopping == nil {
							stopping = make(chan struct{})
							go func(done chan struct{}) { _ = s.runtime.Stop(context.Background()); close(done) }(stopping)
						}
					}
				}
			}
		}
	}
}

// acpStopFailure suppresses only a direct, pure cancellation. Joined or
// wrapped failures retain their full evidence even when cancellation also won.
func acpStopFailure(err error) error {
	if err == context.Canceled {
		return nil
	}
	if admission, ok := err.(*sdkagent.AdmissionError); ok && admission.Boundary == "output" && admission.Err == context.Canceled {
		return nil
	}
	return err
}

func (s *acpSession) mcpContextWindowLocked() int {
	for _, m := range s.models {
		if m.ID == s.runtimeBuildParams.ModelID && m.ContextWindow > 0 {
			return m.ContextWindow
		}
	}
	return 0
}

func (s *acpSession) lockMCPExposure() mcp.ExposureMode {
	s.mcpPolicyMu.Lock()
	defer s.mcpPolicyMu.Unlock()
	if s.mcpExposureLocked == "" {
		s.mcpExposureLocked = s.mcpExposureModeLocked()
	}
	return s.mcpExposureLocked
}

func (s *acpSession) mcpExposureModeLocked() mcp.ExposureMode {
	if s.mcpExposureLocked != "" {
		return s.mcpExposureLocked
	}
	if s.mcp == nil {
		return mcp.ExposureDirect
	}
	return mcp.ResolveExposure(s.mcp.ToolSchemas(), s.mcpPolicy, s.deferredOverrides, s.runtimeBuildParams.DisabledTools, s.mcpContextWindowLocked()).Mode
}

func (s *acpSession) mcpExposureMode() mcp.ExposureMode {
	s.mcpPolicyMu.RLock()
	defer s.mcpPolicyMu.RUnlock()
	return s.mcpExposureModeLocked()
}

func (s *acpSession) mcpDeferredActive() bool {
	s.mcpPolicyMu.RLock()
	defer s.mcpPolicyMu.RUnlock()
	if s.mcp == nil || !s.mcp.HasConfiguredServers() {
		return false
	}
	if s.mcpExposureModeLocked() == mcp.ExposureDeferred {
		return true
	}
	for name, deferred := range s.deferredOverrides {
		if deferred && mcp.IsMCPTool(name) && !s.runtimeBuildParams.DisabledTools[name] {
			return true
		}
	}
	return false
}

func (s *acpSession) mcpDirectTools() []core.Tool {
	s.mcpPolicyMu.RLock()
	mode := s.mcpExposureModeLocked()
	overrides := s.deferredOverrides
	disabled := s.runtimeBuildParams.DisabledTools
	servers := s.mcp
	s.mcpPolicyMu.RUnlock()
	if servers == nil {
		return nil
	}
	direct := mcp.DirectTools(servers, mode, overrides, disabled)
	return runtime.StripToolImages(direct, s.runtimeBuildParams.DisableImages, s.runtimeBuildParams.Provider, s.runtimeBuildParams.ModelID)
}

func (s *acpSession) mcpDeferredTools() []core.Tool {
	s.mcpPolicyMu.RLock()
	mode := s.mcpExposureModeLocked()
	overrides := s.deferredOverrides
	disabled := s.runtimeBuildParams.DisabledTools
	servers := s.mcp
	s.mcpPolicyMu.RUnlock()
	if servers == nil {
		return nil
	}
	return mcp.DeferredTools(servers, mode, overrides, disabled)
}

func (s *acpSession) deferredDirectoryReminder() string {
	var all []core.ToolSchema
	if len(s.deferredOverrides) > 0 {
		for _, sc := range s.runtimeBuildParams.Schemas() {
			if s.deferredOverrides[sc.Name] {
				all = append(all, sc)
			}
		}
		for _, t := range s.runtimeBuildParams.NativeTools {
			sc := t.Schema()
			if !s.runtimeBuildParams.DisabledTools[sc.Name] && s.deferredOverrides[sc.Name] {
				all = append(all, sc)
			}
		}
	}
	if s.mcp != nil {
		_, deferredMCP := mcp.PartitionTools(s.mcp.ToolSchemas(), s.mcpExposureMode(), s.deferredOverrides, s.runtimeBuildParams.DisabledTools)
		all = append(all, deferredMCP...)
	}
	return tool.FormatDeferredReminder(all, s.runtimeBuildParams.DisabledTools[tool.ToolToolCall])
}

func (s *acpSession) postTool(e sdkagent.ToolEnd) {
	handoff, _ := s.toolResponses.LoadAndDelete(e.ID)
	runtime.PostTool(core.ToolResult{ToolCallID: e.ID, ToolName: tool.ResolveToolCallName(e.Name, e.Args), Content: e.Result.Content, IsError: e.Err != nil}, handoff, s.hooks, runtime.WorkspaceCallbacks{TouchFile: s.runtimeBuildParams.FileCache.Touch})
}

func acpMessageChunk(text string) protocol.SessionUpdate {
	return protocol.SessionUpdate{Value: protocol.SessionUpdateAgentMessageChunkVariant{SessionUpdate: "agent_message_chunk", Content: acpText(text)}}
}

func acpEvent(event core.Event) (protocol.SessionUpdate, bool) {
	switch e := event.(type) {
	case sdkagent.InferenceUpdate:
		if text := e.Text(); text != "" {
			return acpMessageChunk(text), true
		}
	case sdkagent.ToolStart:
		input := json.RawMessage(e.Args)
		if !json.Valid(input) {
			input, _ = json.Marshal(e.Args)
		}
		return protocol.SessionUpdate{Value: protocol.SessionUpdateToolCallVariant{SessionUpdate: "tool_call", ToolCallID: protocol.ToolCallID(e.ID), Title: e.Name,
			Status: protocol.Some(protocol.ToolCallStatusInProgress), RawInput: protocol.Some(input)}}, true
	case sdkagent.ToolUpdate:
		return acpToolUpdate(e.ID, e.Name, e.Partial.Content.Text(), protocol.ToolCallStatusInProgress, e.Partial.Details), true
	case sdkagent.ToolEnd:
		status := protocol.ToolCallStatusCompleted
		if e.Err != nil {
			status = protocol.ToolCallStatusFailed
		}
		return acpToolUpdate(e.ID, e.Name, e.Result.Content.Text(), status, e.Result.Details), true
	}
	return protocol.SessionUpdate{}, false
}

func acpToolUpdate(id, name, text string, status protocol.ToolCallStatus, details any) protocol.SessionUpdate {
	// ToolEnd contains the original result, before the runtime shortens it for the model.
	// Bound its display separately so a large result cannot close the transport.
	const preview = 64 << 10
	if len(text) > preview {
		end := preview
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end] + "\n[ACP display truncated; full result is in the native transcript]"
	}
	update := protocol.SessionUpdateToolCallUpdateVariant{SessionUpdate: "tool_call_update", ToolCallID: protocol.ToolCallID(id), Status: protocol.Some(status),
		Content: protocol.Some([]protocol.ToolCallContent{{Value: protocol.ToolCallContentContentVariant{Type: "content", Content: acpText(text)}}})}
	if tool.IsShellTool(name) {
		title := name
		if shell, ok := details.(toolresult.BashDetails); ok && shell.ShellLabel != "" {
			title = shell.ShellLabel
		}
		update.Title = protocol.Some(title)
	}
	return protocol.SessionUpdate{Value: update}
}
