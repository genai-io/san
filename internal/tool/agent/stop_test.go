package agent

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func TestAgentKillCancelsRunningAgent(t *testing.T) {
	task.Initialize(task.Options{})
	t.Cleanup(task.ResetDefault)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	agentTask := task.Default().CreateAgentTask("agent-stop-1", "Explore Worker", "Long task", ctx, cancel)
	defer task.Default().Remove("agent-stop-1")
	go func() {
		<-ctx.Done()
		agentTask.Complete(ctx.Err())
	}()

	toolInst := NewAgentTool()

	result := toolInst.Execute(context.Background(), map[string]any{
		"action": "kill",
		"name":   "Explore Worker",
	}, ".")

	if !result.Success {
		t.Fatalf("expected success, got error: %s", result.Error)
	}
	if !strings.Contains(result.Output, "Agent killed.") {
		t.Fatalf("unexpected output: %s", result.Output)
	}
	if !strings.Contains(result.Output, "Agent: Explore Worker") {
		t.Fatalf("agent name missing: %s", result.Output)
	}
	if agentTask.IsRunning() {
		t.Fatal("task still running after kill signal")
	}
	if bad := toolInst.Execute(context.Background(), map[string]any{
		"action": "kill",
		"name":   "Explore Worker",
		"prompt": "No longer needed",
	}, "."); bad.Success {
		t.Fatal("kill should reject prompt")
	}
}

func TestAgentKillClosesCompletedAgent(t *testing.T) {
	task.Initialize(task.Options{})
	t.Cleanup(task.ResetDefault)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	agentTask := task.Default().CreateAgentTask("agent-stop-2", "Explore Worker", "Done task", ctx, cancel)
	agentTask.Complete(nil)
	defer task.Default().Remove("agent-stop-2")

	result := NewAgentTool().Execute(context.Background(), map[string]any{
		"action": "kill",
		"name":   "Explore Worker",
	}, ".")

	if !result.Success || agentTask.GetStatus().Status != task.StatusStopped {
		t.Fatalf("completed session was not stopped: %+v", result)
	}
	if _, err := agentTask.BeginAttempt("", context.Background(), func() {}); err == nil {
		t.Fatal("explicitly stopped session restarted")
	}
}

func TestAgentKillRequiresName(t *testing.T) {
	result := NewAgentTool().Execute(context.Background(), map[string]any{
		"action": "kill",
	}, ".")

	if result.Success {
		t.Fatal("expected failure without name")
	}
	if !strings.Contains(result.Error, "name is required") {
		t.Fatalf("unexpected error: %s", result.Error)
	}
}

func TestAgentKillRejectsBashTask(t *testing.T) {
	task.Initialize(task.Options{})
	t.Cleanup(task.ResetDefault)

	cmd := exec.Command("bash", "-c", "sleep 60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start bash task: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	bashTask := task.Default().CreateBashTask(context.Background(), cmd, "sleep 60", "Long command", func() {})
	defer task.Default().Remove(bashTask.GetID())

	result := NewAgentTool().Execute(context.Background(), map[string]any{
		"action": "kill",
		"name":   bashTask.GetID(),
	}, ".")

	if result.Success {
		t.Fatal("expected bash task rejection")
	}
	if !strings.Contains(result.Error, "manage its process group with Bash") {
		t.Fatalf("unexpected error: %s", result.Error)
	}
}

// A host-owned pool (ACP, headless) must be the one Agent(action="kill") acts on.
func TestAgentKillUsesSessionTaskPool(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := task.NewRunSet()
	worker := pool.CreateAgentTask("agent-stop-pool", "Explore Worker", "Long task", ctx, cancel)
	go func() {
		<-ctx.Done()
		worker.Complete(ctx.Err())
	}()
	if _, found := task.Default().Get("agent-stop-pool"); found {
		t.Fatal("session task leaked into the default pool")
	}
	result := NewAgentTool().Execute(task.WithRunSet(context.Background(), pool), map[string]any{"action": "kill", "name": "Explore Worker"}, ".")
	if !result.Success || worker.IsRunning() {
		t.Fatalf("kill ignored the session pool: %+v", result)
	}
}

func TestAgentSendResumesIdleWorkerByName(t *testing.T) {
	worker := endedContinuationTask(t, task.StatusCompleted)
	exec := &continuationExecutor{recordingExecutor{resumeConfig: tool.AgentConfigInfo{Name: "reviewer", Model: "test-model", Tools: []string{"Read"}}}}
	a := NewAgentTool()
	a.SetExecutor(exec)
	ctx := core.WithToolCallID(task.WithSessionID(context.Background(), "parent"), "call-resume-1")

	// Reject spawn-only fields, legacy fields, and invalid types.
	if res := a.Execute(ctx, map[string]any{"action": "continue", "name": "reviewer", "prompt": "continue", "allow_tools": []string{"Read"}}, "."); res.Success {
		t.Fatal("expected start-only allow_tools to be rejected with action=continue")
	}
	if res := a.Execute(ctx, map[string]any{"action": "continue", "name": "reviewer", "prompt": "continue", "tools": []string{"Read"}}, "."); res.Success {
		t.Fatal("expected legacy tools to be rejected with action=continue")
	}
	if res := a.Execute(ctx, map[string]any{"action": "invalid", "name": "reviewer"}, "."); res.Success {
		t.Fatal("expected unknown action to fail validation")
	}
	if res := a.Execute(ctx, map[string]any{"agent_id": worker.GetID(), "prompt": "hi"}, "."); res.Success {
		t.Fatal("expected removed agent_id to fail validation")
	}
	if res := a.Execute(ctx, map[string]any{"name": 123, "prompt": "hi"}, "."); res.Success {
		t.Fatal("expected non-string name to fail validation")
	}
	if res := a.Execute(ctx, map[string]any{"action": "continue", "name": "reviewer", "prompt": "   "}, "."); res.Success {
		t.Fatal("expected whitespace-only prompt to fail validation")
	}

	// PreparePermission pins continuation by ToolCallID; ExecuteApproved receives a fresh map.
	req, err := a.PreparePermission(ctx, map[string]any{
		"action":      "continue",
		"name":        "reviewer",
		"description": "Follow up",
		"prompt":      "Please check edge cases",
	}, ".")
	if err != nil || req.AgentMeta == nil {
		t.Fatalf("expected continuation approval with AgentMeta, got req=%+v err=%v", req, err)
	}
	res := a.ExecuteApproved(ctx, map[string]any{
		"action":      "continue",
		"name":        "reviewer",
		"description": "Follow up",
		"prompt":      "Please check edge cases",
	}, ".")
	if !res.Success {
		t.Fatalf("Agent resume failed: %s", res.Error)
	}
	if exec.runReq.ResumeTaskID != worker.GetID() || !strings.Contains(exec.runReq.Prompt, "Please check edge cases") {
		t.Fatalf("unexpected resume request: %+v", exec.runReq)
	}
}

func TestAgentInspectAndListScopedToSession(t *testing.T) {
	pool := task.NewRunSet()
	ctx1, cancel1 := context.WithCancel(task.WithSessionID(context.Background(), "session-a"))
	defer cancel1()
	own := pool.CreateAgentTask("ag-own", "代码审查员", "Review PR", ctx1, cancel1)
	own.AppendOutput([]byte("All checks look good."))
	own.Complete(nil)

	ctx2, cancel2 := context.WithCancel(task.WithSessionID(context.Background(), "session-b"))
	defer cancel2()
	foreign := pool.CreateAgentTask("ag-foreign", "other-agent", "Other task", ctx2, cancel2)
	foreign.Complete(nil)

	a := NewAgentTool()
	ctxA := task.WithSessionID(task.WithRunSet(context.Background(), pool), "session-a")

	// List returns only session-a's agent.
	listRes := a.Execute(ctxA, map[string]any{"action": "list"}, ".")
	if !listRes.Success || !strings.Contains(listRes.Output, "代码审查员") || strings.Contains(listRes.Output, "other-agent") {
		t.Fatalf("unexpected list output: %+v", listRes)
	}

	// Inspect returns details and output for own agent (including Unicode names).
	oneRes := a.Execute(ctxA, map[string]any{"action": "inspect", "name": "代码审查员"}, ".")
	if !oneRes.Success || !strings.Contains(oneRes.Output, "Agent: 代码审查员") || !strings.Contains(oneRes.Output, "All checks look good.") {
		t.Fatalf("unexpected inspect output: %+v", oneRes)
	}

	// Inspect requires name; list rejects extraneous name.
	if missing := a.Execute(ctxA, map[string]any{"action": "inspect"}, "."); missing.Success {
		t.Fatalf("expected inspect without name to fail: %+v", missing)
	}

	// Inspecting foreign session's agent is denied.
	if foreignRes := a.Execute(ctxA, map[string]any{"action": "inspect", "name": "other-agent"}, "."); foreignRes.Success {
		t.Fatalf("expected foreign agent inspect to be rejected: %+v", foreignRes)
	}
}

func TestAgentRunRejectsDuplicateNameAndValidatesRelaxedNames(t *testing.T) {
	pool := task.NewRunSet()
	ctxA := task.WithSessionID(task.WithRunSet(context.Background(), pool), "session-a")
	existingCtx, cancel := context.WithCancel(ctxA)
	defer cancel()
	pool.CreateAgentTask("ag-1", "API Reviewer", "Check API", existingCtx, cancel)

	a := NewAgentTool()
	a.SetExecutor(&recordingExecutor{configOK: true})

	// Case-insensitive duplicate while running in same session is rejected.
	if res := a.Execute(ctxA, map[string]any{"name": "api reviewer", "prompt": "check again"}, "."); res.Success || !strings.Contains(res.Error, "already running") {
		t.Fatalf("expected running duplicate rejection, got %+v", res)
	}
	// Once the running agent finishes (or is killed), reusing its name starts a fresh
	// isolated instance and subsequent inspect/list target the latest one cleanly.
	firstTask, _ := pool.Get("ag-1")
	firstTask.(*task.AgentTask).AppendOutput([]byte("old stale output"))
	firstTask.(*task.AgentTask).Complete(nil)
	if res := a.Execute(ctxA, map[string]any{"name": "API Reviewer", "prompt": "fresh check"}, "."); !res.Success {
		t.Fatalf("expected fresh start after completion to succeed, got %+v", res)
	}
	freshCtx, freshCancel := context.WithCancel(ctxA)
	defer freshCancel()
	freshTask, err := pool.TryCreateAgentTask("ag-2", "API Reviewer", "Fresh check", freshCtx, freshCancel)
	if err != nil {
		t.Fatalf("TryCreateAgentTask after completion: %v", err)
	}
	freshTask.AppendOutput([]byte("brand new findings"))
	freshTask.Complete(nil)
	inspectRes := a.Execute(ctxA, map[string]any{"action": "inspect", "name": "API Reviewer"}, ".")
	if !inspectRes.Success || !strings.Contains(inspectRes.Output, "brand new findings") || strings.Contains(inspectRes.Output, "old stale output") {
		t.Fatalf("inspect targeted stale instance instead of latest: %+v", inspectRes)
	}
	listRes := a.Execute(ctxA, map[string]any{"action": "list"}, ".")
	if !listRes.Success || strings.Count(listRes.Output, "API Reviewer") != 1 || !strings.Contains(listRes.Output, "Fresh check") {
		t.Fatalf("list did not deduplicate to latest instance: %+v", listRes)
	}
	// Control characters and overly long names are rejected.
	if res := a.Execute(ctxA, map[string]any{"name": "bad\nname", "prompt": "check"}, "."); res.Success {
		t.Fatalf("expected control char rejection, got %+v", res)
	}
	if res := a.Execute(ctxA, map[string]any{"name": strings.Repeat("a", maxAgentNameRunes+1), "prompt": "check"}, "."); res.Success {
		t.Fatalf("expected long name rejection, got %+v", res)
	}
	// Natural Chinese + spaces + punctuation works cleanly.
	if res := a.Execute(ctxA, map[string]any{"name": "后端 API 审查员 #2", "prompt": "check"}, "."); !res.Success {
		t.Fatalf("expected natural Unicode name to succeed, got %+v", res)
	}
	// Same name in a different session is allowed (session-scoped).
	ctxB := task.WithSessionID(task.WithRunSet(context.Background(), pool), "session-b")
	if res := a.Execute(ctxB, map[string]any{"name": "API Reviewer", "prompt": "check in session B"}, "."); !res.Success {
		t.Fatalf("expected same name in another session to succeed, got %+v", res)
	}
}

func TestAgentKillPinSurvivesFreshMapViaToolCallID(t *testing.T) {
	worker := endedContinuationTask(t, task.StatusRunning)
	a := NewAgentTool()
	ctx := core.WithToolCallID(task.WithSessionID(context.Background(), "parent"), "call-stop-live")

	prepParams := map[string]any{"action": "kill", "name": "reviewer"}
	if _, err := a.PreparePermission(ctx, prepParams, "."); err != nil {
		t.Fatal(err)
	}
	if _, leaked := prepParams["_killAttempt"]; leaked {
		t.Fatal("PreparePermission leaked _killAttempt into request input map")
	}

	// Transition worker to a newer attempt before ExecuteApproved runs with a fresh map.
	worker.Complete(errors.New("old execution failed"))
	nextCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := worker.BeginAttempt("parent", nextCtx, cancel); err != nil {
		t.Fatal(err)
	}

	res := a.ExecuteApproved(ctx, map[string]any{"action": "kill", "name": "reviewer"}, ".")
	if res.Success || !worker.IsRunning() {
		t.Fatalf("stale ToolCallID kill approval canceled successor attempt: %+v", res)
	}
	worker.CompleteAttempt(2, nil)
}

func TestAgentRunningToCompletedTOCTOUStillChecksContinuationPermission(t *testing.T) {
	worker := endedContinuationTask(t, task.StatusRunning)
	exec := &continuationExecutor{recordingExecutor{resumeConfig: tool.AgentConfigInfo{Name: "reviewer"}}}
	a := NewAgentTool()
	a.SetExecutor(exec)

	permChecked := false
	adapted := tool.AdaptTool(a, a.Schema(), func() string { return "." }, tool.WithPermissionCheck(perm.PermissionFunc(func(_ context.Context, toolName string, _ map[string]any) (bool, string) {
		if toolName == tool.ToolSubagent {
			permChecked = true
		}
		return false, "continuation denied"
	})))

	ctx := core.WithToolCallID(task.WithSessionID(context.Background(), "parent"), "call-toctou")
	// PreparePermission sees Running -> plain steering approval (no continuation pin).
	req, err := a.PreparePermission(ctx, map[string]any{"action": "continue", "name": "reviewer", "prompt": "check"}, ".")
	if err != nil || req.AgentMeta != nil {
		t.Fatalf("expected plain steering approval for running worker, got req=%+v err=%v", req, err)
	}
	// Worker finishes before adapted Run executes with fresh parsed JSON.
	worker.Complete(nil)
	res, err := adapted.Run(ctx, ai.ToolCall{
		ID:    "call-toctou",
		Name:  tool.ToolSubagent,
		Input: `{"action":"continue","name":"reviewer","prompt":"check"}`,
	})
	if err == nil || !permChecked || !strings.Contains(err.Error(), "continuation denied") {
		t.Fatalf("TOCTOU transition bypassed continuation permission check: res=%+v err=%v permChecked=%v", res, err, permChecked)
	}
}

func TestAgentKillFailsClosedOnTargetMismatch(t *testing.T) {
	pool := task.NewRunSet()
	ctx := core.WithToolCallID(task.WithSessionID(task.WithRunSet(context.Background(), pool), "parent"), "call-kill-mismatch")
	ctxA, cancelA := context.WithCancel(ctx)
	defer cancelA()
	workerA := pool.CreateAgentTask("id-A", "reviewer", "first", ctxA, cancelA)
	a := NewAgentTool()

	if _, err := a.PreparePermission(ctx, map[string]any{"action": "kill", "name": "reviewer"}, "."); err != nil {
		t.Fatal(err)
	}
	// Replace workerA with a different task reusing the same name.
	pool.Remove(workerA.GetID())
	ctxB, cancelB := context.WithCancel(ctx)
	defer cancelB()
	workerB := pool.CreateAgentTask("id-B", "reviewer", "replacement", ctxB, cancelB)

	res := a.ExecuteApproved(ctx, map[string]any{"action": "kill", "name": "reviewer"}, ".")
	if res.Success || !workerB.IsRunning() {
		t.Fatalf("kill failed open on mismatched task: res=%+v running=%v", res, workerB.IsRunning())
	}
	workerB.Complete(nil)
}

func TestAgentStartPinnedConfigSurvivesFreshMapViaToolCallID(t *testing.T) {
	pinned := &struct{ Name string }{Name: "pinned-snapshot"}
	exec := &recordingExecutor{configOK: true, resolvedConfig: pinned}
	a := NewAgentTool()
	a.SetExecutor(exec)
	ctx := core.WithToolCallID(context.Background(), "call-start-pin")

	prepParams := map[string]any{"name": "reviewer", "prompt": "Inspect"}
	if _, err := a.PreparePermission(ctx, prepParams, "."); err != nil {
		t.Fatal(err)
	}
	if _, leaked := prepParams["_resolvedAgentConfig"]; leaked {
		t.Fatal("PreparePermission leaked _resolvedAgentConfig into params map")
	}
	res := a.ExecuteApproved(ctx, map[string]any{"name": "reviewer", "prompt": "Inspect"}, ".")
	if !res.Success || exec.runReq.ResolvedAgentConfig != pinned {
		t.Fatalf("pinned start config lost across fresh map: res=%+v got=%#v", res, exec.runReq.ResolvedAgentConfig)
	}
}
