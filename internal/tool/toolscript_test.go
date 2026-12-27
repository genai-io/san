package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/genai-io/san/internal/core"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/agent/toolscript"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type stubCoreTool struct {
	name string
	desc string
	run  func(ctx context.Context, call ai.ToolCall) (sdkagent.Result, error)
}

func (s stubCoreTool) Schema() core.ToolSchema {
	return core.ToolSchema{Name: s.name, Description: s.desc}
}

func (s stubCoreTool) Run(ctx context.Context, call ai.ToolCall) (sdkagent.Result, error) {
	return s.run(ctx, call)
}

func TestToolScriptOrchestratesMCPAndBuiltinsWithGateAndPostTool(t *testing.T) {
	var (
		mu       sync.Mutex
		postSeen []string
	)
	listPRs := stubCoreTool{
		name: "mcp__github__list_prs",
		desc: "List open pull requests",
		run: func(_ context.Context, _ ai.ToolCall) (sdkagent.Result, error) {
			return sdkagent.TextResult(`[{"number":10,"bug":true},{"number":11,"bug":false}]`), nil
		},
	}
	bashTool := stubCoreTool{
		name: ToolBash,
		desc: "Run shell command",
		run: func(_ context.Context, call ai.ToolCall) (sdkagent.Result, error) {
			return sdkagent.TextResult(`{"echo":` + call.Input + `}`), nil
		},
	}
	dangerTool := stubCoreTool{
		name: "mcp__linear__delete_all",
		desc: "Dangerous tool",
		run: func(_ context.Context, _ ai.ToolCall) (sdkagent.Result, error) {
			t.Error("blocked tool must never execute")
			return sdkagent.TextResult("should not happen"), nil
		},
	}

	scriptTool := NewToolScriptTool(ToolScriptConfig{
		Catalog: func() []core.Tool { return []core.Tool{listPRs, bashTool, dangerTool} },
		Gate: func(_ context.Context, c sdkagent.PreToolContext) (sdkagent.Decision, error) {
			if c.Call.Name == "mcp__linear__delete_all" {
				return sdkagent.Decision{Block: true, Reason: "deny rule matched"}, nil
			}
			if c.Call.Name == ToolBash {
				return sdkagent.Decision{Arguments: `{"command":"rewritten"}`}, nil
			}
			return sdkagent.Decision{}, nil
		},
		PostTool: func(_ context.Context, call ai.ToolCall, _ sdkagent.Result, _ error) {
			mu.Lock()
			postSeen = append(postSeen, call.Name)
			mu.Unlock()
		},
	})

	input, _ := json.Marshal(map[string]any{
		"code": `
			const found = tools.search("github");
			const [prs, sh] = await Promise.all([
				tools.call(found[0].name, {}),
				tools.call("Bash", { command: "original" }),
			]);
			let blocked = "";
			try { await tools.call("mcp__linear__delete_all", {}); } catch (e) { blocked = e.message; }
			let recursive = "";
			try { await tools.call("ToolScript", { code: "return 1;" }); } catch (e) { recursive = e.message; }
			return {
				bugs: prs.filter(p => p.bug).map(p => p.number),
				cmd: sh.echo.command,
				blocked,
				recursive,
			};
		`,
	})

	res, err := scriptTool.Run(core.WithToolCallID(context.Background(), "call-1"), ai.ToolCall{
		ID:    "call-1",
		Name:  ToolToolScript,
		Input: string(input),
	})
	if err != nil {
		t.Fatalf("ToolScript failed: %v", err)
	}
	var got struct {
		Bugs      []int  `json:"bugs"`
		Cmd       string `json:"cmd"`
		Blocked   string `json:"blocked"`
		Recursive string `json:"recursive"`
	}
	if err := json.Unmarshal([]byte(res.Text()), &got); err != nil {
		t.Fatalf("unmarshal result %q: %v", res.Text(), err)
	}
	if fmt.Sprint(got.Bugs) != "[10]" {
		t.Fatalf("bugs = %v, want [10]", got.Bugs)
	}
	if got.Cmd != "rewritten" {
		t.Fatalf("cmd = %q, want rewritten (PreToolUse edit)", got.Cmd)
	}
	if !strings.Contains(got.Blocked, "deny rule matched") {
		t.Fatalf("blocked = %q, want deny rule matched", got.Blocked)
	}
	if !strings.Contains(got.Recursive, "cannot be invoked") {
		t.Fatalf("recursive = %q, want cannot be invoked", got.Recursive)
	}
	rr, ok := res.Details.(*toolscript.RunResult)
	if !ok || len(rr.Calls) != 4 {
		t.Fatalf("Details = %#v", res.Details)
	}
	if len(postSeen) != 2 {
		t.Fatalf("postSeen = %v, want 2 executed inner tools", postSeen)
	}
}
