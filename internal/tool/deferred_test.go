package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type stubDeferredTool struct {
	schema core.ToolSchema
	run    func(context.Context, ai.ToolCall) (agent.Result, error)
}

func (s *stubDeferredTool) Schema() core.ToolSchema { return s.schema }
func (s *stubDeferredTool) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	return s.run(ctx, call)
}

func TestDeferredToolsUnifiedBuiltinAndMCP(t *testing.T) {
	var ranName, ranInput string
	catalog := []core.Tool{
		&stubDeferredTool{
			schema: core.ToolSchema{
				Name:        "Cron",
				Description: "Schedule a recurring background job.",
				Definition: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"schedule": map[string]any{"type": "string"},
					},
					"required": []string{"schedule"},
				},
			},
			run: func(_ context.Context, call ai.ToolCall) (agent.Result, error) {
				ranName, ranInput = call.Name, call.Input
				return agent.Result{Content: ai.TextContent("scheduled")}, nil
			},
		},
		&stubDeferredTool{
			schema: core.ToolSchema{
				Name:        "mcp__github__get_pr",
				Description: "Fetch a GitHub pull request by number.",
				Definition: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"number": map[string]any{"type": "integer"},
					},
					"required": []string{"number"},
				},
			},
			run: func(_ context.Context, call ai.ToolCall) (agent.Result, error) {
				ranName, ranInput = call.Name, call.Input
				return agent.Result{Content: ai.TextContent("PR #42")}, nil
			},
		},
	}

	search, caller := NewDeferredTools(func() []core.Tool { return catalog })
	toolSet := core.NewTools(search, caller)
	before := toolSet.Schemas()

	// Search by server="built-in" returns Cron only.
	res, err := search.Run(context.Background(), ai.ToolCall{Name: ToolToolSearch, Input: `{"server":"built-in"}`})
	if err != nil {
		t.Fatalf("ToolSearch built-in error: %v", err)
	}
	if !strings.Contains(res.Content.Text(), `"Cron"`) || strings.Contains(res.Content.Text(), `"mcp__github__get_pr"`) {
		t.Fatalf("unexpected built-in filter result: %s", res.Content.Text())
	}

	// Select both built-in and MCP in one call.
	res, err = search.Run(context.Background(), ai.ToolCall{Name: ToolToolSearch, Input: `{"select":["Cron","mcp__github__get_pr"]}`})
	if err != nil {
		t.Fatalf("ToolSearch select error: %v", err)
	}
	if !strings.Contains(res.Content.Text(), `"schedule"`) || !strings.Contains(res.Content.Text(), `"number"`) {
		t.Fatalf("missing schemas in select result: %s", res.Content.Text())
	}

	// Call deferred built-in tool.
	callRes, err := caller.Run(context.Background(), ai.ToolCall{
		ID:    "c1",
		Name:  ToolToolCall,
		Input: `{"tool":"Cron","arguments":{"schedule":"0 * * * *"}}`,
	})
	if err != nil {
		t.Fatalf("ToolCall Cron error: %v", err)
	}
	if callRes.Content.Text() != "scheduled" || ranName != "Cron" || !strings.Contains(ranInput, "0 * * * *") {
		t.Fatalf("unexpected Cron execution: res=%q name=%q input=%q", callRes.Content.Text(), ranName, ranInput)
	}

	// Invalid MCP call fails fast with expected schema hint.
	if _, err := caller.Run(context.Background(), ai.ToolCall{
		ID:    "c2",
		Name:  ToolToolCall,
		Input: `{"tool":"mcp__github__get_pr","arguments":{}}`,
	}); err == nil || !strings.Contains(err.Error(), "missing required argument") {
		t.Fatalf("expected missing required error, got %v", err)
	}

	// Call deferred MCP tool.
	callRes, err = caller.Run(context.Background(), ai.ToolCall{
		ID:    "c3",
		Name:  ToolToolCall,
		Input: `{"tool":"mcp__github__get_pr","arguments":{"number":42}}`,
	})
	if err != nil {
		t.Fatalf("ToolCall MCP error: %v", err)
	}
	if callRes.Content.Text() != "PR #42" || ranName != "mcp__github__get_pr" {
		t.Fatalf("unexpected MCP execution: res=%q name=%q", callRes.Content.Text(), ranName)
	}

	// req.Tools stayed 100% immutable.
	after := toolSet.Schemas()
	if len(after) != len(before) || after[0].Name != ToolToolCall || after[1].Name != ToolToolSearch {
		t.Fatalf("req.Tools mutated: before=%+v after=%+v", before, after)
	}

	// Reminder formats both built-in and MCP groups.
	rem := FormatDeferredReminder([]core.ToolSchema{catalog[0].Schema(), catalog[1].Schema()})
	for _, want := range []string{"ToolSearch", "ToolCall", "- built-in: Cron", "- github: get_pr"} {
		if !strings.Contains(rem, want) {
			t.Fatalf("reminder missing %q:\n%s", want, rem)
		}
	}
}

func TestDeferredEdgeCasesDotsNullAndAmbiguousSelect(t *testing.T) {
	dotted := &stubDeferredTool{
		schema: core.ToolSchema{
			Name:        "mcp__io.github__repos.search",
			Description: "Search GitHub repos.",
			Definition: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q":        map[string]any{"type": "string"},
					"nullable": map[string]any{"type": []string{"string", "null"}},
				},
				"required": []string{"q"},
			},
		},
		run: func(_ context.Context, _ ai.ToolCall) (agent.Result, error) {
			return agent.Result{Content: ai.TextContent("ok")}, nil
		},
	}
	linear := &stubDeferredTool{
		schema: core.ToolSchema{
			Name:        "mcp__linear__repos.search",
			Description: "Search Linear issues.",
			Definition:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
		run: func(_ context.Context, _ ai.ToolCall) (agent.Result, error) {
			return agent.Result{Content: ai.TextContent("linear")}, nil
		},
	}

	search, caller := NewDeferredTools(func() []core.Tool { return []core.Tool{dotted, linear} })

	// Null rejected for non-nullable string property.
	if _, err := caller.Run(context.Background(), ai.ToolCall{
		ID:    "n1",
		Name:  ToolToolCall,
		Input: `{"tool":"mcp__io.github__repos.search","arguments":{"q":null}}`,
	}); err == nil {
		t.Fatal("expected null for string field to fail validation")
	}

	// Dotted tool name + nullable null passes.
	res, err := caller.Run(context.Background(), ai.ToolCall{
		ID:    "n2",
		Name:  ToolToolCall,
		Input: `{"tool":"mcp__io.github__repos.search","arguments":{"q":"san","nullable":null}}`,
	})
	if err != nil || res.Content.Text() != "ok" {
		t.Fatalf("dotted ToolCall failed: res=%q err=%v", res.Content.Text(), err)
	}

	// Ambiguous bare name returns both canonical matches; server filter narrows to one.
	allRes, err := search.Run(context.Background(), ai.ToolCall{
		Name:  ToolToolSearch,
		Input: `{"select":["repos.search"]}`,
	})
	if err != nil || !strings.Contains(allRes.Content.Text(), "mcp__io.github__repos.search") || !strings.Contains(allRes.Content.Text(), "mcp__linear__repos.search") {
		t.Fatalf("ambiguous select should return both matches: %s (err=%v)", allRes.Content.Text(), err)
	}
	narrowRes, err := search.Run(context.Background(), ai.ToolCall{
		Name:  ToolToolSearch,
		Input: `{"select":["repos.search"],"server":"linear"}`,
	})
	if err != nil || strings.Contains(narrowRes.Content.Text(), "io.github") || !strings.Contains(narrowRes.Content.Text(), "mcp__linear__repos.search") {
		t.Fatalf("server-filtered select failed: %s (err=%v)", narrowRes.Content.Text(), err)
	}
}

func TestDeferredPromoteModeWhenToolCallDisabled(t *testing.T) {
	webSearch := &stubDeferredTool{
		schema: core.ToolSchema{
			Name:        "WebSearch",
			Description: "Search the web.",
			Definition:  map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
		},
		run: func(_ context.Context, _ ai.ToolCall) (agent.Result, error) {
			return agent.Result{Content: ai.TextContent("results")}, nil
		},
	}

	toolSet := core.NewTools()
	search := NewDeferredSearchTool(
		func() []core.Tool { return []core.Tool{webSearch} },
		func(item core.Tool) { toolSet.Add(item, "promoted:"+item.Schema().Name) },
	)
	toolSet.Add(search, "deferred:ToolSearch")

	if toolSet.Get("WebSearch") != nil {
		t.Fatal("WebSearch should not be in req.Tools before ToolSearch")
	}
	if !strings.Contains(search.Schema().Description, "load them directly") {
		t.Fatalf("promote mode schema description missing promote wording: %s", search.Schema().Description)
	}

	res, err := search.Run(context.Background(), ai.ToolCall{
		Name:  ToolToolSearch,
		Input: `{"select":["WebSearch"]}`,
	})
	if err != nil {
		t.Fatalf("promote ToolSearch error: %v", err)
	}
	if !strings.Contains(res.Content.Text(), `"mode": "promote"`) {
		t.Fatalf("expected promote mode metadata in result: %s", res.Content.Text())
	}
	if toolSet.Get("WebSearch") == nil {
		t.Fatal("WebSearch was not promoted into req.Tools after ToolSearch")
	}

	rem := FormatDeferredReminder([]core.ToolSchema{webSearch.Schema()}, true)
	if strings.Contains(rem, "ToolCall") || !strings.Contains(rem, "load matching tools directly") {
		t.Fatalf("promote reminder wording wrong:\n%s", rem)
	}
}
