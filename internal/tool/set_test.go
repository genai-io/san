package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

func schemasContain(schemas []core.ToolSchema, name string) bool {
	for _, s := range schemas {
		if s.Name == name {
			return true
		}
	}
	return false
}

// Cron is parent-only: scheduling creates state that outlives the worker and
// belongs to the session owner. Even an explicit allow list cannot opt a
// subagent back in.
func TestSubagentsCannotUseCronTools(t *testing.T) {
	cronTools := []string{ToolCron}

	main := (&Set{}).Tools()
	for _, name := range cronTools {
		if !schemasContain(main, name) {
			t.Errorf("main conversation should keep %s", name)
		}
	}

	agentAll := (&Set{IsAgent: true}).Tools()
	for _, name := range cronTools {
		if schemasContain(agentAll, name) {
			t.Errorf("subagent (all tools) must not get %s", name)
		}
	}

	agentAllow := (&Set{IsAgent: true, Allow: cronTools}).Tools()
	for _, name := range cronTools {
		if schemasContain(agentAllow, name) {
			t.Errorf("subagent must not get %s even when it is allow-listed", name)
		}
	}

	tools := AdaptToolRegistry(agentAll, func() string { return "" })
	if tools.Get(ToolCron) != nil {
		t.Errorf("subagent must have no executor for %s", ToolCron)
	}
}

type imageCoreTool struct{}

func (imageCoreTool) Schema() core.ToolSchema {
	return core.ToolSchema{Name: "mcp__test__img"}
}

func (imageCoreTool) Run(context.Context, ai.ToolCall) (sdkagent.Result, error) {
	return sdkagent.Result{
		Content: ai.Content{
			ai.TextBlock("caption"),
			ai.ImageBlock(ai.Image{MediaType: "image/png", Data: "aW1n"}),
		},
	}, nil
}

func TestStripImages(t *testing.T) {
	wrapped := StripImages(imageCoreTool{}, "image input is disabled by policy")
	res, err := wrapped.Run(context.Background(), ai.ToolCall{ID: "c1", Name: "mcp__test__img"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Content.Has(ai.BlockImage) {
		t.Fatalf("expected image blocks to be stripped: %+v", res.Content)
	}
	text := res.Content.Text()
	if !strings.Contains(text, "caption") || !strings.Contains(text, "[image omitted: image input is disabled by policy]") {
		t.Fatalf("unexpected wrapped output: %q", text)
	}
}
