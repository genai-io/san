package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

type recordingExecutor struct {
	resumeConfig      tool.AgentConfigInfo
	selectedAgentName string
	configOK          bool
	configModel       string
	resolvedConfig    any
	runReq            tool.AgentExecRequest
	runResult         *tool.AgentExecResult
	runErr            error
	emptyResult       bool
}

func (e *recordingExecutor) Run(_ context.Context, req tool.AgentExecRequest) (*tool.AgentExecResult, error) {
	e.runReq = req
	if e.runResult != nil || e.runErr != nil || e.emptyResult {
		return e.runResult, e.runErr
	}
	return &tool.AgentExecResult{Success: true, Content: "done"}, nil
}

func TestBackgroundLaunchUsesInheritedConfiguration(t *testing.T) {
	agentTool := NewAgentTool()
	executor := &recordingExecutor{configOK: true}
	agentTool.SetExecutor(executor)
	result := agentTool.Execute(context.Background(), map[string]any{"name": "validator", "prompt": "Validate", "run_in_background": true}, ".")
	if !result.Success || strings.Contains(result.Output, "General") || strings.Contains(result.Output, "Permissions:") {
		t.Fatalf("launch exposed worker variants: %#v", result)
	}
	if executor.runReq.Mode != "" || executor.runReq.Model != "" {
		t.Fatalf("launch supplied model or permission overrides: %+v", executor.runReq)
	}
}

func TestAgentUsesConfiguredModelWithoutToolArgument(t *testing.T) {
	for _, tc := range []struct{ configured, want string }{{"", "parent-model"}, {"inherit", "parent-model"}, {"worker-model", "worker-model"}} {
		executor := &recordingExecutor{configOK: true, configModel: tc.configured}
		agentTool := NewAgentTool()
		agentTool.SetExecutor(executor)
		params := map[string]any{"name": "review", "prompt": "Inspect"}
		permission, err := agentTool.PreparePermission(context.Background(), params, ".")
		if err != nil || permission.AgentMeta.Model != tc.want {
			t.Fatalf("permission model = %+v, %v", permission, err)
		}
		result := agentTool.ExecuteApproved(context.Background(), params, ".")
		if !result.Success || executor.runReq.Model != "" || executor.runReq.Mode != "" || executor.runReq.Agent != "review" {
			t.Fatalf("tool manufactured an override: result=%+v request=%+v", result, executor.runReq)
		}
	}
}

func TestAgentRejectsRemovedOverridesBeforeExecution(t *testing.T) {
	for _, field := range []string{"mode", "model"} {
		executor := &recordingExecutor{configOK: true}
		agentTool := NewAgentTool()
		agentTool.SetExecutor(executor)
		params := map[string]any{"name": "inspector", "prompt": "Inspect", field: "explore"}
		if _, err := agentTool.PreparePermission(context.Background(), params, "."); err == nil {
			t.Fatalf("approval accepted removed %s argument", field)
		}
		for _, run := range []func(context.Context, map[string]any, string) toolresult.ToolResult{agentTool.Execute, agentTool.ExecuteApproved} {
			result := run(context.Background(), params, ".")
			if result.Success || !strings.Contains(result.Error, field) || executor.runReq.Prompt != "" {
				t.Fatalf("removed %s argument reached executor: %+v", field, result)
			}
		}
	}
}

func TestAgentToolPreservesUnfinishedResult(t *testing.T) {
	for _, cause := range []error{context.Canceled, errors.New("provider unavailable")} {
		t.Run(cause.Error(), func(t *testing.T) {
			executor := &recordingExecutor{
				configOK: true, runErr: cause,
				runResult: &tool.AgentExecResult{
					Content: "partial findings", Error: "execution stopped",
					AgentID: "child-1", OutputFile: "/tmp/child-1.jsonl",
				},
			}
			agentTool := NewAgentTool()
			agentTool.SetExecutor(executor)
			result := agentTool.Execute(context.Background(), map[string]any{"name": "investigator", "prompt": "Investigate"}, ".")
			if result.Success || !strings.Contains(result.Output, "partial findings") || result.Error != "execution stopped" {
				t.Fatalf("unfinished result lost output or status: %#v", result)
			}
			if !strings.Contains(result.Output, "/tmp/child-1.jsonl") {
				t.Fatalf("model cannot inspect unfinished transcript: %q", result.Output)
			}
			hook, ok := result.HookResponse.(map[string]any)
			if !ok || hook["agentId"] != "child-1" || hook["outputFile"] != "/tmp/child-1.jsonl" || hook["status"] != "error" {
				t.Fatalf("unfinished result lost inspection metadata: %#v", result.HookResponse)
			}
		})
	}
}

func TestAgentToolExecutionErrorWithoutResult(t *testing.T) {
	agentTool := NewAgentTool()
	agentTool.SetExecutor(&recordingExecutor{configOK: true, runErr: errors.New("failed to initialize")})
	result := agentTool.Execute(context.Background(), map[string]any{"name": "investigator", "prompt": "Investigate"}, ".")
	if result.Success || !strings.Contains(result.Error, "failed to initialize") {
		t.Fatalf("startup failure = %#v", result)
	}
}

func TestAgentToolRejectsMissingResult(t *testing.T) {
	agentTool := NewAgentTool()
	agentTool.SetExecutor(&recordingExecutor{emptyResult: true})
	result := agentTool.Execute(context.Background(), map[string]any{"name": "investigator", "prompt": "Investigate"}, ".")
	if result.Success || result.Error == "" {
		t.Fatalf("missing executor result must be an error: %#v", result)
	}
}

func TestAgentToolExecutionErrorOverridesSuccess(t *testing.T) {
	agentTool := NewAgentTool()
	agentTool.SetExecutor(&recordingExecutor{
		configOK: true, runErr: errors.New("provider unavailable"),
		runResult: &tool.AgentExecResult{Success: true, Content: "partial findings"},
	})
	result := agentTool.Execute(context.Background(), map[string]any{"name": "investigator", "prompt": "Investigate"}, ".")
	if result.Success || !strings.Contains(result.Output, "partial findings") || result.Error != "provider unavailable" {
		t.Fatalf("execution error must win over the result's success flag: %#v", result)
	}
}

func TestAgentToolKeepsDisplayMetadataOutOfModelContext(t *testing.T) {
	agentTool := NewAgentTool()
	agentTool.SetExecutor(&recordingExecutor{runResult: &tool.AgentExecResult{
		Success: true, Content: "Verified finding", Model: "worker-model", ToolUses: 2,
		TotalInputTokens: 100, TotalOutputTokens: 25, Activity: []string{"Read(main.go)"},
		AgentID: "child-1", OutputFile: "/tmp/child-1.jsonl",
	}})
	result := agentTool.Execute(context.Background(), map[string]any{"name": "investigator", "prompt": "Investigate"}, ".")
	if !result.Success || result.Details == nil {
		t.Fatalf("agent display metadata is missing: %#v", result)
	}
	for _, noise := range []string{"Tokens:", "ToolUses:", "Read(main.go)"} {
		if strings.Contains(result.FormatForLLM(), noise) {
			t.Fatalf("display metadata leaked into model context: %q", result.FormatForLLM())
		}
	}
	for _, evidence := range []string{"Verified finding", "investigator", "/tmp/child-1.jsonl"} {
		if !strings.Contains(result.FormatForLLM(), evidence) {
			t.Fatalf("result lost evidence %q: %q", evidence, result.FormatForLLM())
		}
	}
}
func (e *recordingExecutor) RunBackground(req tool.AgentExecRequest) (tool.AgentTaskInfo, error) {
	e.runReq = req
	return tool.AgentTaskInfo{TaskID: "task-1", AgentName: req.Agent}, nil
}
func (e *recordingExecutor) AgentConfig(name string) (tool.AgentConfigInfo, bool) {
	e.selectedAgentName = name
	if !e.configOK {
		return tool.AgentConfigInfo{}, false
	}
	return tool.AgentConfigInfo{Name: name, Model: e.configModel, PermissionMode: "default"}, true
}
func (e *recordingExecutor) ResolveAgentSelection(name string) (tool.AgentConfigInfo, any, bool) {
	e.selectedAgentName = name
	if !e.configOK {
		return tool.AgentConfigInfo{}, nil, false
	}
	return tool.AgentConfigInfo{Name: name, Model: e.configModel, PermissionMode: "default"}, e.resolvedConfig, true
}
func (e *recordingExecutor) PrepareAgentTools(req tool.AgentExecRequest) ([]string, any, error) {
	return req.AllowTools, req.ResolvedAgentConfig, nil
}
func (e *recordingExecutor) ContinuationConfig(taskID string) (tool.AgentConfigInfo, error) {
	return e.resumeConfig, nil
}
func (e *recordingExecutor) ParentModelID() string { return "parent-model" }

func TestAgentToolUsesOptionalName(t *testing.T) {
	executor := &recordingExecutor{configOK: true}
	agentTool := NewAgentTool()
	agentTool.SetExecutor(executor)
	params := map[string]any{
		"name":        "project-reviewer",
		"description": "Review changes",
		"prompt":      "Inspect the diff",
	}

	if _, err := agentTool.PreparePermission(context.Background(), params, "."); err != nil {
		t.Fatalf("PreparePermission() error: %v", err)
	}
	if executor.selectedAgentName != "project-reviewer" {
		t.Fatalf("config lookup name = %q, want project-reviewer", executor.selectedAgentName)
	}

	result := agentTool.Execute(context.Background(), params, ".")
	if !result.Success {
		t.Fatalf("Execute() failed: %s", result.Error)
	}
	if executor.runReq.Agent != "project-reviewer" {
		t.Fatalf("execution agent name = %q, want project-reviewer", executor.runReq.Agent)
	}
}

func TestAgentToolApprovedParamsCarryResolvedConfiguration(t *testing.T) {
	config := &struct{ Name string }{Name: "project-reviewer"}
	executor := &recordingExecutor{configOK: true, resolvedConfig: config}
	agentTool := NewAgentTool()
	agentTool.SetExecutor(executor)
	params := map[string]any{
		"name":   "project-reviewer",
		"prompt": "Inspect the diff",
	}
	if _, err := agentTool.PreparePermission(context.Background(), params, "."); err != nil {
		t.Fatalf("PreparePermission() error: %v", err)
	}

	result := agentTool.ExecuteApproved(context.Background(), params, ".")
	if !result.Success {
		t.Fatalf("ExecuteApproved() failed: %s", result.Error)
	}
	if executor.runReq.ResolvedAgentConfig != config {
		t.Fatalf("execution config = %#v, want approved snapshot %#v", executor.runReq.ResolvedAgentConfig, config)
	}
}

func TestAgentToolRequiresNameOnRun(t *testing.T) {
	executor := &recordingExecutor{configOK: true}
	agentTool := NewAgentTool()
	agentTool.SetExecutor(executor)
	params := map[string]any{"description": "Inspect code", "prompt": "Find references"}

	if _, err := agentTool.PreparePermission(context.Background(), params, "."); err == nil {
		t.Fatal("PreparePermission() should require name")
	}
	if res := agentTool.Execute(context.Background(), params, "."); res.Success || !strings.Contains(res.Error, "name is required") {
		t.Fatalf("Execute() without name = %+v, want error", res)
	}
}

func TestAgentToolAcceptsUnknownNameAsDisplayLabel(t *testing.T) {
	fallbackConfig := &struct{ Template string }{Template: "default"}
	executor := &recordingExecutor{configOK: true, resolvedConfig: fallbackConfig}
	agentTool := NewAgentTool()
	agentTool.SetExecutor(executor)
	params := map[string]any{
		"name":              "autopilot-suggestion",
		"description":       "Trace autopilot suggestions",
		"prompt":            "Trace the suggestion flow",
		"run_in_background": true,
	}

	permission, err := agentTool.PreparePermission(context.Background(), params, ".")
	if err != nil {
		t.Fatalf("display-only name should be accepted: %v", err)
	}
	if permission.AgentMeta.AgentName != "autopilot-suggestion" {
		t.Fatalf("permission agent name = %q", permission.AgentMeta.AgentName)
	}

	result := agentTool.ExecuteApproved(context.Background(), params, ".")
	if !result.Success {
		t.Fatalf("background display-only agent failed: %s", result.Error)
	}
	if executor.runReq.Agent != "autopilot-suggestion" || executor.runReq.ResolvedAgentConfig != fallbackConfig {
		t.Fatalf("execution request = %#v", executor.runReq)
	}
}

type autoSelectingExecutor struct {
	*recordingExecutor
	allowed map[string][]string
}

func (e *autoSelectingExecutor) SupportsAutoModelSelection() bool { return len(e.allowed) > 0 }

func (e *autoSelectingExecutor) ValidateAutoModelSelection(model, effort string) (string, string, error) {
	if model == "" && effort == "" {
		return "", "", nil
	}
	efforts, ok := e.allowed[model]
	if !ok {
		return "", "", errors.New("not in auto pool")
	}
	if effort != "" && len(efforts) > 0 {
		found := false
		for _, ef := range efforts {
			if ef == effort {
				found = true
				break
			}
		}
		if !found {
			return "", "", errors.New("effort not allowed")
		}
	}
	return model, effort, nil
}

func TestAgentAutoPoolWhitelistSchemaAndSelection(t *testing.T) {
	base := &recordingExecutor{configOK: true}
	exec := &autoSelectingExecutor{
		recordingExecutor: base,
		allowed: map[string][]string{
			"google:vertex/gemini-4-neon": {"low", "high"},
		},
	}
	agentTool := NewAgentTool()
	agentTool.SetExecutor(exec)

	// Schema exposes optional model/effort when Auto pool selection is active.
	props := agentTool.Schema().Definition.(map[string]any)["properties"].(map[string]any)
	if _, ok := props["model"]; !ok {
		t.Fatal("expected model property in Agent schema when subagent Auto pool is active")
	}
	if _, ok := props["effort"]; !ok {
		t.Fatal("expected effort property in Agent schema when subagent Auto pool is active")
	}

	// Whitelisted model + effort succeeds and surfaces in approval metadata + request.
	params := map[string]any{
		"name":        "concurrency-reviewer",
		"description": "Review concurrency",
		"prompt":      "Review the diff",
		"model":       "google:vertex/gemini-4-neon",
		"effort":      "high",
	}
	permReq, err := agentTool.PreparePermission(context.Background(), params, ".")
	if err != nil {
		t.Fatalf("PreparePermission(valid) error = %v", err)
	}
	if permReq.AgentMeta.Model != "google:vertex/gemini-4-neon (high)" {
		t.Fatalf("AgentMeta.Model = %q", permReq.AgentMeta.Model)
	}
	res := agentTool.ExecuteApproved(context.Background(), params, ".")
	if !res.Success || base.runReq.Model != "google:vertex/gemini-4-neon" || base.runReq.Effort != "high" || !base.runReq.AutoSelected {
		t.Fatalf("ExecuteApproved(valid) = %+v req=%+v", res, base.runReq)
	}

	// Omitting model shows "auto" in approval metadata and leaves req.Model empty for ClassifyTask fallback.
	omitParams := map[string]any{"name": "quick-check", "description": "Quick check", "prompt": "Find references"}
	permReq, err = agentTool.PreparePermission(context.Background(), omitParams, ".")
	if err != nil || permReq.AgentMeta.Model != "auto" {
		t.Fatalf("PreparePermission(omit) = (%+v, %v), want Model=auto", permReq, err)
	}

	// Non-pool model, disallowed effort, and non-string types fail closed before execution.
	for _, bad := range []map[string]any{
		{"name": "w1", "description": "Bad model", "prompt": "Test", "model": "anthropic/claude-opus-4-7"},
		{"name": "w2", "description": "Bad effort", "prompt": "Test", "model": "google:vertex/gemini-4-neon", "effort": "medium"},
		{"name": "w3", "description": "Non-string model", "prompt": "Test", "model": 123},
		{"name": "w4", "description": "Non-string effort", "prompt": "Test", "model": "google:vertex/gemini-4-neon", "effort": true},
	} {
		if _, err := agentTool.PreparePermission(context.Background(), bad, "."); err == nil {
			t.Fatalf("PreparePermission(%v) unexpectedly succeeded", bad)
		}
		if res := agentTool.Execute(context.Background(), bad, "."); res.Success {
			t.Fatalf("Execute(%v) unexpectedly succeeded", bad)
		}
	}

	// Custom agent with model="inherit" displays parent model (not "auto") when model is omitted.
	base.configModel = "inherit"
	inheritReq, err := agentTool.PreparePermission(context.Background(), map[string]any{
		"name":        "reviewer",
		"description": "Review patch",
		"prompt":      "Check diff",
	}, ".")
	if err != nil || inheritReq.AgentMeta.Model != "parent-model" {
		t.Fatalf("PreparePermission(inherit custom) = (%+v, %v), want Model=parent-model", inheritReq, err)
	}

	// Predefined agent with a pinned model cannot be overridden by tool params in PreparePermission or Execute.
	base.configModel = "pinned-reviewer-model"
	pinnedParams := map[string]any{
		"name":        "reviewer",
		"description": "Review concurrency",
		"prompt":      "Review the diff",
		"model":       "google:vertex/gemini-4-neon",
		"effort":      "high",
	}
	if _, err := agentTool.PreparePermission(context.Background(), pinnedParams, "."); err == nil {
		t.Fatal("expected PreparePermission overriding pinned custom agent model to fail")
	}
	if res := agentTool.Execute(context.Background(), pinnedParams, "."); res.Success {
		t.Fatal("expected Execute overriding pinned custom agent model to fail")
	}
	// Explicit empty strings for model/effort on a pinned custom agent are treated as omitted.
	if _, err := agentTool.PreparePermission(context.Background(), map[string]any{
		"name":        "reviewer",
		"description": "Review concurrency",
		"prompt":      "Review the diff",
		"model":       "",
		"effort":      "",
	}, "."); err != nil {
		t.Fatalf("PreparePermission(pinned with empty model/effort) error = %v", err)
	}

	// When Auto pool selection is disabled, schema omits model/effort and rejects them.
	exec.allowed = nil
	propsDisabled := agentTool.Schema().Definition.(map[string]any)["properties"].(map[string]any)
	if _, ok := propsDisabled["model"]; ok {
		t.Fatal("expected model omitted from Agent schema when subagent Auto pool is disabled")
	}
	if _, ok := propsDisabled["effort"]; ok {
		t.Fatal("expected effort omitted from Agent schema when subagent Auto pool is disabled")
	}
	if _, err := agentTool.PreparePermission(context.Background(), params, "."); err == nil {
		t.Fatal("expected PreparePermission to reject model when subagent Auto pool is disabled")
	}
	if res := agentTool.Execute(context.Background(), params, "."); res.Success {
		t.Fatal("expected Execute to reject model when subagent Auto pool is disabled")
	}
}
