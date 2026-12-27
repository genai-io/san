package tool

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/tool/perm"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type spyHookHandler struct {
	seenName  string
	seenInput map[string]any
	updated   map[string]any
	block     bool
}

func (s *spyHookHandler) HasHooks(event hook.EventType) bool { return event == hook.PreToolUse }
func (s *spyHookHandler) Execute(_ context.Context, _ hook.EventType, in hook.HookInput) hook.HookOutcome {
	s.seenName = in.ToolName
	s.seenInput = in.ToolInput
	if s.block {
		return hook.HookOutcome{ShouldContinue: false, ShouldBlock: true, BlockReason: "hook denied"}
	}
	return hook.HookOutcome{ShouldContinue: true, UpdatedInput: s.updated}
}
func (s *spyHookHandler) ExecuteAsync(hook.EventType, hook.HookInput) {}
func (s *spyHookHandler) StopHookActive() *bool                       { return nil }

type spyResolver struct {
	seenName  string
	seenInput map[string]any
	allow     bool
}

func (s *spyResolver) Check(_ context.Context, name string, input map[string]any, _ bool, _ string) (bool, string) {
	s.seenName = name
	s.seenInput = input
	if s.allow {
		return true, ""
	}
	return false, "denied"
}
func (s *spyResolver) CanApproveByHook(string, map[string]any) bool { return false }
func (s *spyResolver) Resolve(_ context.Context, name string, input map[string]any, _ bool, _ string) perm.Resolution {
	s.seenName = name
	s.seenInput = input
	if s.allow {
		return perm.Resolution{Decision: "allow", By: perm.ByPolicy}
	}
	return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "policy denied"}
}

func TestHookedPermissionUnwrapsCallToolForMCPAndBuiltin(t *testing.T) {
	hooks := &spyHookHandler{updated: map[string]any{"owner": "genai-io", "repo": "san", "draft": true}}
	resolver := &spyResolver{allow: true}
	gate := HookedPermission(hooks, resolver)

	// MCP tool unwrap + hook UpdatedInput re-wrap.
	dec, err := gate(context.Background(), sdkagent.PreToolContext{
		Call: ai.ToolCall{
			ID:    "c1",
			Name:  ToolCallTool,
			Input: `{"tool":"mcp__github__create_pr","arguments":{"owner":"genai-io","repo":"san"}}`,
		},
	})
	if err != nil || dec.Block {
		t.Fatalf("MCP CallTool gate failed: dec=%+v err=%v", dec, err)
	}
	if hooks.seenName != "mcp__github__create_pr" || resolver.seenName != "mcp__github__create_pr" {
		t.Fatalf("seen names = hook:%q resolver:%q", hooks.seenName, resolver.seenName)
	}
	var rewritten map[string]any
	if err := json.Unmarshal([]byte(dec.Arguments), &rewritten); err != nil {
		t.Fatalf("rewritten arguments invalid JSON: %v", err)
	}
	if rewritten["tool"] != "mcp__github__create_pr" {
		t.Fatalf("rewritten tool = %v", rewritten["tool"])
	}
	if rewrittenArgs, _ := rewritten["arguments"].(map[string]any); rewrittenArgs["draft"] != true {
		t.Fatalf("rewritten arguments missing hook edit: %v", rewritten)
	}

	// Built-in deferred tool unwrap.
	hooks2 := &spyHookHandler{}
	resolver2 := &spyResolver{allow: true}
	gate2 := HookedPermission(hooks2, resolver2)
	dec2, err := gate2(context.Background(), sdkagent.PreToolContext{
		Call: ai.ToolCall{
			ID:    "c2",
			Name:  ToolCallTool,
			Input: `{"tool":"Cron","arguments":{"schedule":"0 * * * *"}}`,
		},
	})
	if err != nil || dec2.Block {
		t.Fatalf("built-in CallTool gate failed: dec=%+v err=%v", dec2, err)
	}
	if hooks2.seenName != "Cron" || resolver2.seenName != "Cron" || resolver2.seenInput["schedule"] != "0 * * * *" {
		t.Fatalf("built-in unwrap mismatch: hook=%q resolver=%q input=%v", hooks2.seenName, resolver2.seenName, resolver2.seenInput)
	}
}

func TestHookedPermissionRejectsInvalidCallTool(t *testing.T) {
	resolver := &spyResolver{allow: true}
	gate := HookedPermission(nil, resolver)

	for _, input := range []string{
		`{}`,
		`{"tool":"CallTool","arguments":{}}`,
		`{"tool":"ToolSearch","arguments":{}}`,
		`{"tool":"bad name!","arguments":{}}`,
		`{"tool":"Cron","arguments":"not-an-object"}`,
	} {
		dec, err := gate(context.Background(), sdkagent.PreToolContext{
			Call: ai.ToolCall{ID: "c1", Name: ToolCallTool, Input: input},
		})
		if err != nil {
			t.Fatalf("gate error for %s: %v", input, err)
		}
		if !dec.Block {
			t.Fatalf("expected invalid CallTool %s to be blocked", input)
		}
	}
	if resolver.seenName != "" {
		t.Fatalf("resolver should not have been called for invalid CallTool, got %q", resolver.seenName)
	}
}

func TestGateDeferredTargetBlocksUnavailableBeforeHooksAndPrompts(t *testing.T) {
	hooks := &spyHookHandler{}
	resolver := &spyResolver{allow: true}
	inner := HookedPermission(hooks, resolver)
	gate := GateDeferredTarget(inner, func(name string) bool { return name == "Cron" })

	dec, err := gate(context.Background(), sdkagent.PreToolContext{
		Call: ai.ToolCall{ID: "c1", Name: ToolCallTool, Input: `{"tool":"Bash","arguments":{"command":"ls"}}`},
	})
	if err != nil {
		t.Fatalf("gate error: %v", err)
	}
	if !dec.Block {
		t.Fatal("expected unavailable deferred target to be blocked")
	}
	if hooks.seenName != "" || resolver.seenName != "" {
		t.Fatalf("hooks/resolver should not run for unavailable target: hook=%q resolver=%q", hooks.seenName, resolver.seenName)
	}
}
