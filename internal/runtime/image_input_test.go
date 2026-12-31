package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/tool"
	_ "github.com/genai-io/san/internal/tool/register"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type textOnlyProvider struct{}

func (textOnlyProvider) Name() string { return "text-only" }
func (textOnlyProvider) Client(string, map[string]string) (*ai.Client, error) {
	return nil, nil
}
func (textOnlyProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (textOnlyProvider) SupportsImages(string) bool                          { return false }

type imageMCPTool struct {
	name string
}

func (s imageMCPTool) Schema() core.ToolSchema {
	return core.ToolSchema{Name: s.name, Description: "returns an image"}
}

func (s imageMCPTool) Run(context.Context, ai.ToolCall) (sdkagent.Result, error) {
	return sdkagent.Result{
		Content: ai.Content{
			ai.TextBlock("rendered"),
			ai.ImageBlock(ai.Image{MediaType: "image/png", Data: "aW1n"}),
		},
	}, nil
}

func readSchemaDesc(schemas []core.ToolSchema) string {
	for _, s := range schemas {
		if s.Name == tool.ToolRead {
			return s.Description
		}
	}
	return ""
}

func TestBuildParamsImageGating(t *testing.T) {
	defaultDesc := readSchemaDesc((BuildParams{}).Schemas())
	if !strings.Contains(defaultDesc, "Supports image files") {
		t.Fatalf("default Read schema should advertise image files, got:\n%s", defaultDesc)
	}

	policyParams := BuildParams{
		DisableImages: true,
		MCPTools:      []core.Tool{imageMCPTool{name: "mcp__img__shot"}},
	}
	if strings.Contains(readSchemaDesc(policyParams.Schemas()), "Supports image files") {
		t.Fatal("Read schema must omit image support when DisableImages is true")
	}

	tools := core.NewTools()
	policyParams.applyTools(tools, nil, nil)
	mcpTool := tools.Get("mcp__img__shot")
	if mcpTool == nil {
		t.Fatal("expected wrapped MCP tool")
	}
	res, err := mcpTool.Run(context.Background(), ai.ToolCall{ID: "c1", Name: "mcp__img__shot", Input: "{}"})
	if err != nil {
		t.Fatalf("wrapped MCP tool error: %v", err)
	}
	if res.Content.Has(ai.BlockImage) {
		t.Fatalf("expected MCP image block to be stripped, got %+v", res.Content)
	}
	if !strings.Contains(res.Content.Text(), "image input is disabled by policy") {
		t.Fatalf("expected policy omission notice, got %q", res.Content.Text())
	}

	wrappedDirect := StripToolImages([]core.Tool{imageMCPTool{name: "mcp__img__shot"}}, true, nil, "")
	resDirect, err := wrappedDirect[0].Run(context.Background(), ai.ToolCall{ID: "c1b", Name: "mcp__img__shot", Input: "{}"})
	if err != nil || resDirect.Content.Has(ai.BlockImage) {
		t.Fatalf("StripToolImages failed to strip image: res=%+v err=%v", resDirect, err)
	}

	textOnlyParams := BuildParams{
		Provider: textOnlyProvider{},
		ModelID:  "deepseek-reasoner",
		MCPTools: []core.Tool{imageMCPTool{name: "mcp__img__shot"}},
	}
	if strings.Contains(readSchemaDesc(textOnlyParams.Schemas()), "Supports image files") {
		t.Fatal("Read schema must omit image support for text-only models")
	}
	textTools := core.NewTools()
	textOnlyParams.applyTools(textTools, nil, nil)
	res2, err := textTools.Get("mcp__img__shot").Run(context.Background(), ai.ToolCall{ID: "c2", Name: "mcp__img__shot", Input: "{}"})
	if err != nil {
		t.Fatalf("wrapped text-only MCP tool error: %v", err)
	}
	if res2.Content.Has(ai.BlockImage) || !strings.Contains(res2.Content.Text(), "current model does not support image input") {
		t.Fatalf("expected unsupported-model omission notice without image, got %+v", res2.Content)
	}
}
