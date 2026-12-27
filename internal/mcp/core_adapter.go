package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/image"
	"github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// mcpCoreTool wraps an MCP tool as a core.Tool for use with core.Agent.
type mcpCoreTool struct {
	schema  core.ToolSchema
	servers *ServerSet
}

func (t *mcpCoreTool) Schema() core.ToolSchema { return t.schema }

func (t *mcpCoreTool) Run(ctx context.Context, call ai.ToolCall) (agent.Result, error) {
	input, _ := core.ParseToolInput(call.Input)
	result, err := t.servers.CallTool(ctx, t.schema.Name, input)
	if err != nil {
		return agent.Result{}, err
	}
	content := buildAgentContent(result.Content)
	if result.IsError {
		errText := strings.TrimSpace(ExtractContent(result.Content))
		if errText == "" {
			errText = "MCP tool returned an error"
		}
		return agent.Result{Content: content}, fmt.Errorf("%s", errText)
	}
	return agent.Result{Content: content}, nil
}

// buildAgentContent preserves text and normalized image blocks from an MCP tool
// result so downstream models, session storage, TUI inline previews, and the
// browser inspector receive images intact.
func buildAgentContent(contents []ToolResultContent) ai.Content {
	var blocks ai.Content
	var textParts []string
	flushText := func() {
		if len(textParts) == 0 {
			return
		}
		blocks = append(blocks, ai.TextBlock(strings.Join(textParts, "\n")))
		textParts = textParts[:0]
	}

	for _, c := range contents {
		switch c.Type {
		case "image":
			if strings.TrimSpace(c.Data) == "" {
				continue
			}
			img, err := image.NormalizeBase64(c.Data, "")
			if err != nil {
				textParts = append(textParts, fmt.Sprintf("[image omitted: %v]", err))
				continue
			}
			flushText()
			blocks = append(blocks, ai.ImageBlock(img))
		default:
			if c.Text != "" {
				textParts = append(textParts, c.Text)
			}
		}
	}
	flushText()
	if len(blocks) == 0 {
		return ai.Content{ai.TextBlock("")}
	}
	return blocks
}

// AsCoreTools converts MCP tool schemas into core.Tool implementations
// that route execution through servers, and appends host-level MCP resource
// tools (ListMcpResources, ReadMcpResource) whenever any connected server
// advertises resources or resource templates.
func AsCoreTools(schemas []core.ToolSchema, servers *ServerSet) []core.Tool {
	if servers == nil {
		return nil
	}
	out := asServerTools(schemas, servers)
	out = append(out, ResourceTools(servers)...)
	return out
}

func asServerTools(schemas []core.ToolSchema, servers *ServerSet) []core.Tool {
	if servers == nil || len(schemas) == 0 {
		return nil
	}
	out := make([]core.Tool, 0, len(schemas))
	for _, schema := range schemas {
		if !IsMCPTool(schema.Name) {
			continue
		}
		out = append(out, &mcpCoreTool{schema: schema, servers: servers})
	}
	return out
}
