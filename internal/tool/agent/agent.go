package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

const (
	agentActionStart    = "start"
	agentActionContinue = "continue"
	agentActionInspect  = "inspect"
	agentActionList     = "list"
	agentActionKill     = "kill"
)

type killApproval struct {
	taskID  string
	attempt int
}

// AgentTool manages the subagent lifecycle: start, continue (steer/resume),
// inspect, list, and kill. Each subagent in a session is uniquely addressed by
// its human-readable name.
type AgentTool struct {
	executor         tool.AgentExecutor
	messagingEnabled bool
	pendingKills     sync.Map // callID -> killApproval
	pendingConts     sync.Map // callID -> continuationApproval
	pendingStarts    sync.Map // callID -> any (*subagent.toolSelection)
}

// NewAgentTool creates a new AgentTool.
func NewAgentTool() *AgentTool {
	return &AgentTool{messagingEnabled: true}
}

// SetMessagingEnabled controls whether Agent(action="continue") can steer or
// resume an existing agent. Hosts without subagent messaging (such as ACP) set
// this false while still allowing action="inspect", action="list", and
// action="kill".
func (t *AgentTool) SetMessagingEnabled(enabled bool) {
	t.messagingEnabled = enabled
}

func (t *AgentTool) Name() string { return tool.ToolSubagent }
func (t *AgentTool) Description() string {
	return "Manage isolated subagents (start, continue, inspect, list, kill) by unique name"
}

func (t *AgentTool) RequiresPermission() bool { return true }

type autoModelSelector interface {
	SupportsAutoModelSelection() bool
	ValidateAutoModelSelection(model, effort string) (canonicalModel, canonicalEffort string, err error)
}

func (t *AgentTool) supportsAutoModelSelection() bool {
	if t == nil || t.executor == nil {
		return false
	}
	sel, ok := t.executor.(autoModelSelector)
	return ok && sel.SupportsAutoModelSelection()
}

func (t *AgentTool) pinnedAgentModel(agentName, fallbackConfigModel string, resolvedConfig any) string {
	if pinner, ok := t.executor.(interface {
		PinnedAgentModel(name string, resolvedConfig any) string
	}); ok {
		return pinner.PinnedAgentModel(agentName, resolvedConfig)
	}
	if strings.TrimSpace(agentName) == "" {
		return ""
	}
	pinned := strings.TrimSpace(fallbackConfigModel)
	if pinned == "" || strings.EqualFold(pinned, "inherit") || strings.EqualFold(pinned, "auto") {
		return ""
	}
	return pinned
}

func (t *AgentTool) resolveAutoModelParams(params map[string]any, pinnedAgentModel string) (string, string, error) {
	_, hasModel := params["model"]
	_, hasEffort := params["effort"]
	if !hasModel && !hasEffort {
		return "", "", nil
	}
	var rawModel, rawEffort string
	if hasModel {
		s, ok := params["model"].(string)
		if !ok {
			return "", "", fmt.Errorf("Subagent model must be a string")
		}
		rawModel = strings.TrimSpace(s)
	}
	if hasEffort {
		s, ok := params["effort"].(string)
		if !ok {
			return "", "", fmt.Errorf("Subagent effort must be a string")
		}
		rawEffort = strings.TrimSpace(s)
	}
	if rawModel == "" && rawEffort == "" {
		return "", "", nil
	}
	sel, ok := t.executor.(autoModelSelector)
	if !ok || !sel.SupportsAutoModelSelection() {
		field := "model"
		if rawModel == "" {
			field = "effort"
		}
		return "", "", fmt.Errorf("Agent does not accept %q; worker configuration comes from session settings or its definition", field)
	}
	if pinned := strings.TrimSpace(pinnedAgentModel); pinned != "" {
		return "", "", fmt.Errorf("agent pins its own model (%s); omit model and effort to use it", pinned)
	}
	return sel.ValidateAutoModelSelection(rawModel, rawEffort)
}

func (t *AgentTool) SetExecutor(executor tool.AgentExecutor) {
	t.executor = executor
}

func (t *AgentTool) pinKillAttempt(ctx context.Context, params map[string]any, taskID string, attempt int) {
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		t.pendingKills.Store(callID, killApproval{taskID: taskID, attempt: attempt})
		if ctx != nil {
			context.AfterFunc(ctx, func() { t.pendingKills.Delete(callID) })
		}
		return
	}
	params["_killAttempt"] = attempt
}

func (t *AgentTool) takeKillAttempt(ctx context.Context, params map[string]any, taskID string) (int, bool, error) {
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		if raw, ok := t.pendingKills.LoadAndDelete(callID); ok {
			pin, ok := raw.(killApproval)
			if !ok || pin.taskID != taskID {
				return 0, false, fmt.Errorf("agent target changed after kill approval; inspect its latest state before retrying")
			}
			return pin.attempt, true, nil
		}
	}
	attempt, ok := params["_killAttempt"].(int)
	return attempt, ok, nil
}

func (t *AgentTool) pinContinuation(ctx context.Context, params map[string]any, pin continuationApproval) {
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		t.pendingConts.Store(callID, pin)
		if ctx != nil {
			context.AfterFunc(ctx, func() { t.pendingConts.Delete(callID) })
		}
		return
	}
	params["_continuation"] = pin
}

func (t *AgentTool) takeContinuation(ctx context.Context, params map[string]any) *continuationApproval {
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		if raw, ok := t.pendingConts.LoadAndDelete(callID); ok {
			if pin, ok := raw.(continuationApproval); ok && pin.TaskID != "" {
				return &pin
			}
		}
	}
	if pin, ok := params["_continuation"].(continuationApproval); ok && pin.TaskID != "" {
		return &pin
	}
	return nil
}

func (t *AgentTool) pinStartConfig(ctx context.Context, params map[string]any, pinned any) {
	if pinned == nil {
		return
	}
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		t.pendingStarts.Store(callID, pinned)
		if ctx != nil {
			context.AfterFunc(ctx, func() { t.pendingStarts.Delete(callID) })
		}
		return
	}
	params["_resolvedAgentConfig"] = pinned
}

func (t *AgentTool) takeStartConfig(ctx context.Context, params map[string]any) any {
	if callID := core.ToolCallIDFromContext(ctx); callID != "" {
		if raw, ok := t.pendingStarts.LoadAndDelete(callID); ok {
			return raw
		}
	}
	return params["_resolvedAgentConfig"]
}

func parseOptionalString(params map[string]any, key string) (string, error) {
	raw, exists := params[key]
	if !exists || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("Agent %s must be a string", key)
	}
	return strings.TrimSpace(s), nil
}

func resolveAgentAction(params map[string]any) (action, name string, err error) {
	for _, legacy := range []string{"agent_id", "task_id", "kill", "stop", "resume_task_id"} {
		if _, exists := params[legacy]; exists {
			return "", "", fmt.Errorf("Agent does not accept %q; use action (start/continue/inspect/list/kill) and name", legacy)
		}
	}
	rawAction, err := parseOptionalString(params, "action")
	if err != nil {
		return "", "", err
	}
	action = strings.ToLower(rawAction)
	if action == "" {
		action = agentActionStart
	}
	switch action {
	case agentActionStart, agentActionContinue, agentActionInspect, agentActionKill:
		rawName, err := parseOptionalString(params, "name")
		if err != nil {
			return "", "", err
		}
		name, err = validateAgentName(rawName)
		if err != nil {
			return "", "", err
		}
	case agentActionList:
		if _, exists := params["name"]; exists {
			return "", "", fmt.Errorf("Agent action %q does not accept %q", agentActionList, "name")
		}
	default:
		return "", "", fmt.Errorf("Agent action must be start, continue, inspect, list, or kill; got %q", rawAction)
	}
	return action, name, nil
}

func (t *AgentTool) PreparePermission(ctx context.Context, params map[string]any, cwd string) (*perm.PermissionRequest, error) {
	action, name, err := resolveAgentAction(params)
	if err != nil {
		return nil, err
	}

	switch action {
	case agentActionList:
		if err := validateNameOnlyAgentParams(params, agentActionList); err != nil {
			return nil, err
		}
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: "List agents in this session",
		}, nil

	case agentActionInspect:
		if err := validateNameOnlyAgentParams(params, agentActionInspect); err != nil {
			return nil, err
		}
		if _, err := lookupOwnedAgentByName(ctx, name); err != nil {
			return nil, err
		}
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: fmt.Sprintf("Inspect agent %s", name),
		}, nil

	case agentActionKill:
		if err := validateNameOnlyAgentParams(params, agentActionKill); err != nil {
			return nil, err
		}
		worker, err := lookupOwnedAgentByName(ctx, name)
		if err != nil {
			return nil, err
		}
		t.pinKillAttempt(ctx, params, worker.GetID(), worker.GetStatus().Attempt)
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: fmt.Sprintf("Kill agent %s", name),
		}, nil

	case agentActionContinue:
		if err := validateExistingAgentParams(params); err != nil {
			return nil, err
		}
		if !t.messagingEnabled {
			return nil, fmt.Errorf("steering and resuming existing agents is disabled in this host")
		}
		worker, err := lookupOwnedAgentByName(ctx, name)
		if err != nil {
			return nil, err
		}
		info := worker.GetStatus()
		prompt, err := tool.RequireString(params, "prompt")
		if err != nil || strings.TrimSpace(prompt) == "" {
			return nil, fmt.Errorf("prompt is required")
		}
		subject := strings.TrimSpace(tool.GetString(params, "description"))
		summary := strings.TrimSpace(subject + "\n\n" + prompt)
		if info.Status != task.StatusRunning {
			if info.Status == task.StatusStopped || info.Status == task.StatusKilled {
				return nil, fmt.Errorf("%s", terminalMessageReason(name, info.Status))
			}
			if !task.RecoveryBudgetAvailable(info.Attempts) {
				return nil, fmt.Errorf("agent exhausted its corrective recovery budget; inspect existing results and report the blocker")
			}
			if t.executor == nil {
				return nil, fmt.Errorf("agent executor not configured")
			}
			policy, ok := t.executor.(interface {
				ContinuationConfig(string) (tool.AgentConfigInfo, error)
			})
			if !ok {
				return nil, fmt.Errorf("executor cannot bind continuation policy for approval")
			}
			cfg, err := policy.ContinuationConfig(info.ID)
			if err != nil {
				return nil, err
			}
			displayName := displayAgentLabel(cfg.Name)
			model := strings.TrimSpace(cfg.Model)
			if model == "" || model == "inherit" {
				model = t.executor.ParentModelID()
			}
			if model == "" {
				model = "inherit"
			}
			t.pinContinuation(ctx, params, continuationApproval{TaskID: info.ID, Name: name, Attempt: info.Attempt})
			desc := fmt.Sprintf("Resume %s: %s", displayName, summary)
			return &perm.PermissionRequest{
				ID:          tool.GenerateRequestID(),
				ToolName:    t.Name(),
				Description: desc,
				AgentMeta: &perm.AgentMetadata{
					AgentName:      displayName,
					Description:    cfg.Description,
					Model:          model,
					PermissionMode: cfg.PermissionMode,
					Tools:          cfg.Tools,
					Prompt:         prompt,
					Background:     true,
				},
			}, nil
		}
		t.pinContinuation(ctx, params, continuationApproval{TaskID: info.ID, Name: name, Attempt: info.Attempt, WasRunning: true})
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: fmt.Sprintf("Message %s: %s", displayAgentLabel(info.AgentName), summary),
		}, nil
	}

	// action == "start"
	if existing, found := findOwnedAgentByName(ctx, name); found && existing.GetStatus().Status == task.StatusRunning {
		return nil, fmt.Errorf("agent %q is already running; use action=\"continue\" to steer it, or pick a different name", name)
	}
	prompt, err := tool.RequireString(params, "prompt")
	if err != nil || strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	description := tool.GetString(params, "description")
	if description == "" {
		description = "Run agent task"
	}
	runBackground := tool.GetBool(params, "run_in_background")
	if err := validateRunAgentParams(params, t.executor); err != nil {
		return nil, err
	}
	allowTools, denyTools, err := parseAgentTools(params)
	if err != nil {
		return nil, err
	}
	if t.executor == nil {
		return nil, fmt.Errorf("agent executor not configured")
	}
	config, pinnedConfig, err := t.approvalConfig(ctx, name, allowTools, denyTools, params)
	if err != nil {
		return nil, err
	}
	pinned := t.pinnedAgentModel(name, config.Model, pinnedConfig)
	selectedModel, selectedEffort, err := t.resolveAutoModelParams(params, pinned)
	if err != nil {
		return nil, err
	}
	effectiveModel := selectedModel
	if effectiveModel != "" && selectedEffort != "" {
		effectiveModel += " (" + selectedEffort + ")"
	}
	if effectiveModel == "" {
		switch strings.TrimSpace(config.Model) {
		case "":
			if t.supportsAutoModelSelection() {
				effectiveModel = "auto"
			} else {
				effectiveModel = t.executor.ParentModelID()
			}
		case "inherit":
			effectiveModel = t.executor.ParentModelID()
		default:
			effectiveModel = config.Model
		}
	}
	if effectiveModel == "" {
		effectiveModel = "inherit"
	}

	displayName := displayAgentLabel(config.Name)
	desc := fmt.Sprintf("Run %s: %s", displayName, description)
	if runBackground {
		desc += " (background)"
	}

	return &perm.PermissionRequest{
		ID:          tool.GenerateRequestID(),
		ToolName:    t.Name(),
		Description: desc,
		AgentMeta: &perm.AgentMetadata{
			AgentName:      displayName,
			Description:    config.Description,
			Model:          effectiveModel,
			PermissionMode: config.PermissionMode,
			Tools:          config.Tools,
			Prompt:         prompt,
			Background:     runBackground,
		},
	}, nil
}

func (t *AgentTool) approvalConfig(ctx context.Context, name string, allowTools, denyTools []string, params map[string]any) (tool.AgentConfigInfo, any, error) {
	policy, ok := t.executor.(interface {
		PrepareAgentTools(tool.AgentExecRequest) ([]string, any, error)
	})
	if !ok {
		return tool.AgentConfigInfo{}, nil, fmt.Errorf("executor cannot bind worker policy for approval")
	}
	info, definition, ok := t.executor.ResolveAgentSelection(name)
	if !ok {
		return info, nil, fmt.Errorf("unknown or disabled agent: %s", name)
	}
	names, pinned, err := policy.PrepareAgentTools(tool.AgentExecRequest{Agent: name, AllowTools: allowTools, DenyTools: denyTools, ResolvedAgentConfig: definition})
	if err == nil {
		info.Tools = names
		t.pinStartConfig(ctx, params, pinned)
	}
	return info, pinned, err
}

func validateRunAgentParams(params map[string]any, executor tool.AgentExecutor) error {
	if _, exists := params["mode"]; exists {
		return fmt.Errorf("Agent does not accept %q; worker configuration comes from session settings or its definition", "mode")
	}
	_, hasModel := params["model"]
	_, hasEffort := params["effort"]
	if hasModel || hasEffort {
		sel, ok := executor.(autoModelSelector)
		if !ok || !sel.SupportsAutoModelSelection() {
			field := "model"
			if !hasModel {
				field = "effort"
			}
			return fmt.Errorf("Agent does not accept %q; worker configuration comes from session settings or its definition", field)
		}
	}
	return nil
}

func validateExistingAgentParams(params map[string]any) error {
	for _, field := range []string{"tools", "allow_tools", "deny_tools", "run_in_background", "max_steps", "model", "effort", "mode"} {
		if _, exists := params[field]; exists {
			return fmt.Errorf("Agent action targeting an existing agent does not accept %q", field)
		}
	}
	return nil
}

func validateNameOnlyAgentParams(params map[string]any, action string) error {
	if err := validateExistingAgentParams(params); err != nil {
		return err
	}
	for _, field := range []string{"prompt", "description"} {
		if _, exists := params[field]; exists {
			return fmt.Errorf("Agent action %q does not accept %q", action, field)
		}
	}
	return nil
}

func (t *AgentTool) ExecuteApproved(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

func (t *AgentTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

func (t *AgentTool) execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	start := time.Now()

	action, name, err := resolveAgentAction(params)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	switch action {
	case agentActionList:
		if err := validateNameOnlyAgentParams(params, agentActionList); err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return listAgents(ctx)

	case agentActionInspect:
		if err := validateNameOnlyAgentParams(params, agentActionInspect); err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return inspectAgent(ctx, name)

	case agentActionKill:
		if err := validateNameOnlyAgentParams(params, agentActionKill); err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		worker, err := lookupOwnedAgentByName(ctx, name)
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		pinnedAttempt, pinned, err := t.takeKillAttempt(ctx, params, worker.GetID())
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return killAgent(ctx, worker, name, pinnedAttempt, pinned)

	case agentActionContinue:
		if err := validateExistingAgentParams(params); err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		if !t.messagingEnabled {
			return toolresult.NewErrorResult("steering and resuming existing agents is disabled in this host")
		}
		prompt := tool.GetString(params, "prompt")
		if strings.TrimSpace(prompt) == "" {
			return toolresult.NewErrorResult("prompt is required")
		}
		subject := strings.TrimSpace(tool.GetString(params, "description"))
		pin := t.takeContinuation(ctx, params)
		return deliverOrResumeAgent(ctx, t.executor, t.Name(), name, subject, prompt, pin)
	}

	// action == "start"
	if existing, found := findOwnedAgentByName(ctx, name); found && existing.GetStatus().Status == task.StatusRunning {
		return toolresult.NewErrorResult(fmt.Sprintf("agent %q is already running; use action=\"continue\" to steer it, or pick a different name", name))
	}
	prompt := tool.GetString(params, "prompt")
	if strings.TrimSpace(prompt) == "" {
		return toolresult.NewErrorResult("prompt is required")
	}
	description := tool.GetString(params, "description")
	runBackground := tool.GetBool(params, "run_in_background")
	if err := validateRunAgentParams(params, t.executor); err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	allowTools, denyTools, err := parseAgentTools(params)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}

	var onActivity tool.ActivityFunc
	if cb, ok := params["_onActivity"].(tool.ActivityFunc); ok {
		onActivity = cb
	}
	var onQuestion tool.AskQuestionFunc
	if cb, ok := params["_onQuestion"].(tool.AskQuestionFunc); ok {
		onQuestion = cb
	}
	maxSteps := tool.GetInt(params, "max_steps", 0)
	if t.executor == nil {
		return toolresult.NewErrorResult("agent executor not configured")
	}

	resolvedAgentConfig := t.takeStartConfig(ctx, params)
	fallbackConfigModel := ""
	if cfg, ok := t.executor.AgentConfig(name); ok {
		fallbackConfigModel = cfg.Model
	}
	pinnedModel := t.pinnedAgentModel(name, fallbackConfigModel, resolvedAgentConfig)
	selectedModel, selectedEffort, err := t.resolveAutoModelParams(params, pinnedModel)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}

	req := tool.AgentExecRequest{
		AllowTools:          allowTools,
		DenyTools:           denyTools,
		ParentToolCallID:    core.ToolCallIDFromContext(ctx),
		Agent:               name,
		ResolvedAgentConfig: resolvedAgentConfig,
		Prompt:              prompt,
		Description:         description,
		Background:          runBackground,
		Model:               selectedModel,
		Effort:              selectedEffort,
		AutoSelected:        selectedModel != "",
		MaxSteps:            maxSteps,
		OnIdentity: func(identity toolresult.AgentIdentity) {
			sdkagent.Report(ctx, sdkagent.Result{Details: toolresult.AgentDetails{Identity: identity}})
		},
		OnActivity: onActivity,
		OnQuestion: onQuestion,
	}

	if runBackground {
		taskInfo, err := t.executor.RunBackground(req)
		if err != nil {
			return toolresult.NewErrorResult(fmt.Sprintf("failed to start background agent: %v", err))
		}
		agentLabel := displayAgentLabel(taskInfo.AgentName)
		if agentLabel == "Agent" && name != "" {
			agentLabel = name
		}
		output := fmt.Sprintf("Agent started in background.\nAgent: %s\nDescription: %s", agentLabel, description)
		return toolresult.ToolResult{
			Success: true,
			Details: toolresult.AgentDetails{TaskID: taskInfo.TaskID, Identity: taskInfo.Identity},
			Output:  output + tool.BackgroundLaunchSuffix,
			HookResponse: map[string]any{
				"backgroundTask": map[string]any{
					"taskId":      taskInfo.TaskID,
					"agentName":   agentLabel,
					"description": description,
					"outputFile":  taskInfo.OutputFile,
					"toolName":    t.Name(),
				},
			},
		}
	}

	result, err := t.executor.Run(ctx, req)
	if err != nil && result == nil {
		return toolresult.NewErrorResult(fmt.Sprintf("agent execution failed: %v", err))
	}
	if result == nil {
		return toolresult.NewErrorResult("agent returned no result")
	}
	if err != nil {
		result.Success = false
		if result.Error == "" {
			result.Error = err.Error()
		}
	}

	agentDuration := result.Duration
	if agentDuration == 0 {
		agentDuration = time.Since(start)
	}
	return toolresult.ToolResult{
		Success:      result.Success,
		Output:       formatForegroundAgentResult(name, result),
		Error:        result.Error,
		HookResponse: buildAgentHookResponse(result, name, prompt),
		Details: toolresult.AgentDetails{
			Response: &result.Content,
			Identity: result.Identity,
			Model:    result.Model, ToolUses: result.ToolUses,
			InputTokens: result.TotalInputTokens, OutputTokens: result.TotalOutputTokens,
			Duration: agentDuration, Activity: result.Activity, Error: result.Error,
			Stopped: errors.Is(err, context.Canceled),
		},
	}
}

func displayAgentLabel(name string) string {
	if strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	return "Agent"
}

func buildAgentHookResponse(result *tool.AgentExecResult, agentName, prompt string) map[string]any {
	status := "completed"
	if !result.Success {
		status = "error"
	}
	return map[string]any{
		"agentId":           result.AgentID,
		"agentName":         agentName,
		"outputFile":        result.OutputFile,
		"content":           result.Content,
		"status":            status,
		"prompt":            prompt,
		"totalDurationMs":   result.Duration.Milliseconds(),
		"totalToolUseCount": result.ToolUses,
		"usage": map[string]any{
			"total_input_tokens":  result.TotalInputTokens,
			"total_output_tokens": result.TotalOutputTokens,
		},
	}
}

func init() {
	tool.Register(NewAgentTool())
}
