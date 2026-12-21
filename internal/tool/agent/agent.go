package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

// AgentTool spawns subagents to handle complex tasks.
// It implements PermissionAwareTool to require user confirmation.
type AgentTool struct {
	executor tool.AgentExecutor
}

// NewAgentTool creates a new AgentTool
func NewAgentTool() *AgentTool {
	return &AgentTool{}
}

func (t *AgentTool) Name() string { return "Agent" }
func (t *AgentTool) Description() string {
	return "Delegate an independently scoped task to a separate conversation"
}
func (t *AgentTool) Icon() string { return tool.IconAgent }

// RequiresPermission returns true - Agent always requires permission
func (t *AgentTool) RequiresPermission() bool {
	return true
}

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
			return "", "", fmt.Errorf("Agent model must be a string")
		}
		rawModel = strings.TrimSpace(s)
	}
	if hasEffort {
		s, ok := params["effort"].(string)
		if !ok {
			return "", "", fmt.Errorf("Agent effort must be a string")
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

// SetExecutor sets the agent executor
func (t *AgentTool) SetExecutor(executor tool.AgentExecutor) {
	t.executor = executor
}

// PreparePermission prepares a permission request with agent metadata
func (t *AgentTool) PreparePermission(ctx context.Context, params map[string]any, cwd string) (*perm.PermissionRequest, error) {
	agentName := tool.GetString(params, "name")

	prompt, err := tool.RequireString(params, "prompt")
	if err != nil {
		return nil, err
	}

	description := tool.GetString(params, "description")
	if description == "" {
		description = "Run agent task"
	}

	runBackground := tool.GetBool(params, "run_in_background")
	if err := validateAgentParams(params, t.executor); err != nil {
		return nil, err
	}

	allowTools, denyTools, err := parseAgentTools(params)
	if err != nil {
		return nil, err
	}

	// Check if executor is configured
	if t.executor == nil {
		return nil, fmt.Errorf("agent executor not configured")
	}

	resume, _ := params["_continuation"].(continuationApproval)
	if resume.TaskID != "" {
		runBackground = true
	}

	config, err := t.approvalConfig(agentName, allowTools, denyTools, resume, params)
	if err != nil {
		return nil, err
	}
	pinned := t.pinnedAgentModel(agentName, config.Model, params["_resolvedAgentConfig"])
	selectedModel, selectedEffort, err := t.resolveAutoModelParams(params, pinned)
	if err != nil {
		return nil, err
	}
	// Determine effective model for permission display.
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

	// Build description
	displayName := displayAgentLabel(config.Name)
	desc := fmt.Sprintf("Spawn %s agent: %s", displayName, description)
	if resume.TaskID != "" {
		desc = fmt.Sprintf("Continue %s agent task %s in its original session: %s", displayName, resume.TaskID, description)
	}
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

// approvalConfig shows the original policy on continuation. For a new worker,
// execution must receive the same policy the user was asked to approve.
func (t *AgentTool) approvalConfig(name string, allowTools, denyTools []string, resume continuationApproval, params map[string]any) (tool.AgentConfigInfo, error) {
	policy, ok := t.executor.(interface {
		ContinuationConfig(string) (tool.AgentConfigInfo, error)
		PrepareAgentTools(tool.AgentExecRequest) ([]string, any, error)
	})
	if !ok {
		return tool.AgentConfigInfo{}, fmt.Errorf("executor cannot bind worker policy for approval")
	}
	if resume.TaskID != "" {
		return policy.ContinuationConfig(resume.TaskID)
	}
	info, definition, ok := t.executor.ResolveAgentSelection(name)
	if !ok {
		return info, fmt.Errorf("unknown or disabled agent: %s", name)
	}
	names, pinned, err := policy.PrepareAgentTools(tool.AgentExecRequest{Agent: name, AllowTools: allowTools, DenyTools: denyTools, ResolvedAgentConfig: definition})
	if err == nil {
		info.Tools = names
		params["_resolvedAgentConfig"] = pinned
	}
	return info, err
}

// Reject removed selectors rather than silently widening an old read-only request.
func validateAgentParams(params map[string]any, executor tool.AgentExecutor) error {
	if _, exists := params["resume_task_id"]; exists {
		return fmt.Errorf("Agent creates new sessions; use SendMessage with the existing task ID for follow-up work")
	}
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

// ExecuteApproved executes the agent after user approval
func (t *AgentTool) ExecuteApproved(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

// Execute implements the Tool interface
func (t *AgentTool) Execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	return t.execute(ctx, params, cwd)
}

// execute is the internal implementation. Subagents cannot reach this: the
// Agent tool is parent-only (excluded from every subagent's tool set), which
// is what keeps the model flat — main spawns workers, workers do not.
func (t *AgentTool) execute(ctx context.Context, params map[string]any, cwd string) toolresult.ToolResult {
	start := time.Now()

	agentName := tool.GetString(params, "name")

	prompt := tool.GetString(params, "prompt")
	if prompt == "" {
		return toolresult.NewErrorResult(t.Name(), "prompt is required")
	}

	description := tool.GetString(params, "description")
	runBackground := tool.GetBool(params, "run_in_background")
	if err := validateAgentParams(params, t.executor); err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}

	allowTools, denyTools, err := parseAgentTools(params)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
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

	// Check executor
	if t.executor == nil {
		return toolresult.NewErrorResult(t.Name(), "agent executor not configured")
	}

	resolvedAgentConfig, _ := params["_resolvedAgentConfig"]
	fallbackConfigModel := ""
	if cfg, ok := t.executor.AgentConfig(agentName); ok {
		fallbackConfigModel = cfg.Model
	}
	pinnedModel := t.pinnedAgentModel(agentName, fallbackConfigModel, resolvedAgentConfig)
	selectedModel, selectedEffort, err := t.resolveAutoModelParams(params, pinnedModel)
	if err != nil {
		return toolresult.NewErrorResult(t.Name(), err.Error())
	}
	// New work receives a self-contained brief.
	req := tool.AgentExecRequest{
		AllowTools:          allowTools,
		DenyTools:           denyTools,
		ParentToolCallID:    core.ToolCallIDFromContext(ctx),
		Agent:               agentName,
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

	// Handle background execution
	if runBackground {
		taskInfo, err := t.executor.RunBackground(req)
		if err != nil {
			return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("failed to start background agent: %v", err))
		}

		output := fmt.Sprintf("Agent started in background.\nTask ID: %s\nDescription: %s", taskInfo.TaskID, description)
		duration := time.Since(start)
		return toolresult.ToolResult{
			Success: true,
			Details: toolresult.AgentDetails{TaskID: taskInfo.TaskID, Identity: taskInfo.Identity},
			Output:  output + tool.BackgroundLaunchSuffix,
			HookResponse: map[string]any{
				"backgroundTask": map[string]any{
					"taskId":      taskInfo.TaskID,
					"agentName":   agentName,
					"description": description,
					"outputFile":  taskInfo.OutputFile,
					"toolName":    t.Name(),
				},
			},
			Metadata: toolresult.ResultMetadata{
				Title:    t.Name(),
				Icon:     t.Icon(),
				Subtitle: fmt.Sprintf("[background] %s: %s", displayAgentLabel(agentName), taskInfo.TaskID),
				Duration: duration,
			},
		}
	}

	// Foreground execution
	result, err := t.executor.Run(ctx, req)
	if err != nil && result == nil {
		return toolresult.NewErrorResult(t.Name(), fmt.Sprintf("agent execution failed: %v", err))
	}
	if result == nil {
		return toolresult.NewErrorResult(t.Name(), "agent returned no result")
	}
	if err != nil {
		result.Success = false
		if result.Error == "" {
			result.Error = err.Error()
		}
	}

	duration := time.Since(start)

	displayName := displayAgentLabel(agentName)
	agentDuration := result.Duration
	if agentDuration == 0 {
		agentDuration = duration
	}
	status := "finished"
	if !result.Success {
		status = "failed"
	}
	return toolresult.ToolResult{
		Success:      result.Success,
		Output:       formatForegroundAgentResult(result),
		Error:        result.Error,
		HookResponse: buildAgentHookResponse(result, agentName, prompt),
		Details: toolresult.AgentDetails{
			Response: &result.Content,
			Identity: result.Identity,
			Model:    result.Model, ToolUses: result.ToolUses,
			InputTokens: result.TotalInputTokens, OutputTokens: result.TotalOutputTokens,
			Duration: agentDuration, Activity: result.Activity, Error: result.Error,
			Stopped: errors.Is(err, context.Canceled),
		},
		Metadata: toolresult.ResultMetadata{
			Title:    t.Name(),
			Icon:     t.Icon(),
			Subtitle: fmt.Sprintf("%s: %s (%d steps)", displayName, status, result.StepCount),
			Duration: duration,
		},
	}
}

func displayAgentLabel(name string) string {
	if name != "" {
		return name
	}
	return "Agent"
}

// buildAgentHookResponse creates a structured response for PostToolUse hooks.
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
