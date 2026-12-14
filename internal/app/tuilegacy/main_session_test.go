package tuilegacy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/mcp"
	agentruntime "github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
)

type mainSessionProvider struct {
	restartStubProvider
	client *ai.Client
}

func (p *mainSessionProvider) Client(string, map[string]string) (*ai.Client, error) {
	return p.client, nil
}

// Exercise the actual TUI composition, not a second params builder in a fixture.
func TestBuildAgentParamsNativeAuditsAndPaging(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(map[bool]string{true: "allow", false: "deny"}[allow], func(t *testing.T) {
			m, store := resumedModel(t, nil)
			const name = "mcp__fixture__output"
			data := setting.NewData()
			if allow {
				data.Permissions.Allow = []string{name}
			} else {
				data.Permissions.Deny = []string{name}
			}
			m.features.Setting = setting.New(data)
			m.features.MCP = mcp.NewServerSetForTest(nil)
			m.features.Hook = hook.NewEngine(data, "wrong-owner", m.env.CWD, "")
			m.features.Hook.AddSessionFunctionHook(hook.PreToolUse, name, hook.FunctionHook{
				Callback: func(_ context.Context, input hook.HookInput) (hook.HookOutput, error) {
					return hook.HookOutput{}, nil
				},
			})
			states, err := skill.NewStore(filepath.Join(t.TempDir(), "skills.json"))
			if err != nil {
				t.Fatal(err)
			}
			m.features.Skill = skill.NewRegistryForTest(map[string]*skill.Skill{"fixture": {Name: "fixture", State: skill.StateEnable}}, states, states)
			m.env.LLMProvider = &mainSessionProvider{client: aitest.New(
				aitest.Replies(ai.Response{Content: ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "native-call", Name: name, Input: `{}`})}, StopReason: ai.StopToolUse}),
				aitest.Says("finished"),
			).Client()}
			params, err := m.buildAgentParams()
			if err != nil {
				t.Fatal(err)
			}
			if params.SessionID != m.features.Session.ID() || params.HookEngine != m.features.Hook {
				t.Fatal("composition lost native owner or hook")
			}
			if err := m.features.Skill.SetState("fixture", skill.StateActive, setting.ScopeUser); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			full := strings.Repeat("界", 40000)
			params.MCPTools = []core.Tool{sdkagent.ToolFunc(name, "output", func(context.Context, struct{}) (sdkagent.Result, error) {
				calls.Add(1)
				return sdkagent.TextResult(full), nil
			})}
			if err := m.features.Agent.Start(params, nil); err != nil {
				t.Fatal(err)
			}
			if err := m.features.Agent.Send(core.UserMessage("run", nil)); err != nil {
				t.Fatal(err)
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			for {
				select {
				case ev := <-m.features.Agent.Outbox():
					if _, ok := ev.(core.TurnEnded); !ok {
						continue
					}
					rec := m.features.Session
					if err := rec.Err(); err != nil {
						t.Fatal(err)
					}
					bytes, err := os.ReadFile(rec.Path())
					if err != nil {
						t.Fatal(err)
					}
					snapshot := rec.Snapshot()
					types := map[session.EventType]bool{}
					for _, event := range snapshot.Events() {
						types[event.Type] = true
					}
					for _, kind := range []session.EventType{session.EventPermissionDecide, session.EventHookFinish, session.EventSkillsUpdate} {
						if !types[kind] {
							t.Fatalf("missing %s audit", kind)
						}
					}
					history, err := store.Read(t.Context(), rec.ID())
					if err != nil || len(history.Messages()) < 4 {
						t.Fatalf("native history: %v", err)
					}
					if allow {
						if calls.Load() != 1 || !strings.Contains(string(bytes), "Full output persisted") {
							t.Fatal("allowed output was not executed and paged")
						}
						blob, err := os.ReadFile(filepath.Join(filepath.Dir(rec.Path()), "blobs", "tool-result", "native-call"))
						if err != nil || string(blob) != full {
							t.Fatalf("full native output lost: %v", err)
						}
					} else if calls.Load() != 0 {
						t.Fatal("denied tool executed")
					}
					return
				case <-deadline.C:
					t.Fatal("runtime did not finish")
				}
			}
		})
	}
}

func TestBuildAgentParamsRequiresPermissionOwner(t *testing.T) {
	for _, m := range []*model{{}, {features: appFeatures{Setting: setting.New(setting.NewData())}}} {
		if _, err := m.buildAgentParams(); err == nil {
			t.Fatal("accepted unavailable policy")
		}
	}
}

// Data-owner validation cannot rebind extensions: they are not its inputs.
// Runtime construction must likewise preserve the hook audit chosen by the host.
func TestRuntimeConstructionPreservesHostHookAudit(t *testing.T) {
	m, store := resumedModel(t, nil)
	owner := agentruntime.MainSession{Session: m.features.Session, Store: store}
	var audits atomic.Int32
	hooks := hook.NewEngine(nil, owner.Session.ID(), m.env.CWD, owner.Session.Path())
	hooks.SetAuditCallback(func(hook.HookFiredAudit) { audits.Add(1) })
	hooks.AddSessionFunctionHook(hook.PreToolUse, "mcp__fixture__output", hook.FunctionHook{Callback: func(context.Context, hook.HookInput) (hook.HookOutput, error) { return hook.HookOutput{}, nil }})
	if err := owner.Validate(); err != nil {
		t.Fatal(err)
	}
	provider := &mainSessionProvider{client: aitest.New(aitest.Replies(ai.Response{Content: ai.Content{ai.ToolCallBlock(ai.ToolCall{ID: "audit-call", Name: "mcp__fixture__output", Input: `{}`})}, StopReason: ai.StopToolUse}), aitest.Says("done")).Client()}
	if err := m.features.Agent.Start(agentruntime.BuildParams{Provider: provider, ModelID: "fake", PermissionRules: (agentruntime.PermissionPolicy{}).Decide, HookEngine: hooks, MCPTools: []core.Tool{sdkagent.ToolFunc("mcp__fixture__output", "output", func(context.Context, struct{}) (sdkagent.Result, error) { return sdkagent.TextResult("unused"), nil })}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.features.Agent.Send(core.UserMessage("run", nil)); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case ev := <-m.features.Agent.Outbox():
			if _, ok := ev.(core.TurnEnded); ok {
				if audits.Load() != 1 {
					t.Fatalf("host audit count = %d", audits.Load())
				}
				return
			}
		case <-deadline.C:
			t.Fatal("runtime did not finish")
		}
	}
}
