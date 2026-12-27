package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/genai-io/san/internal/core"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/agent/toolscript"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ToolScriptConfig wires San's live tool catalog, permission/hook gate, and
// post-tool hook notifications into sdk-go's sandboxed ToolScript runner.
type ToolScriptConfig struct {
	Catalog  func() []core.Tool
	Gate     core.Gate
	PostTool func(ctx context.Context, call ai.ToolCall, res sdkagent.Result, err error)
	Options  toolscript.Options
}

type sanToolScriptHandler struct {
	cfg ToolScriptConfig
	seq atomic.Int64
}

// NewToolScriptTool builds the ToolScript tool (San's Code Mode) backed by
// sdk-go's wazero/QuickJS sandbox. Every tools.call invocation runs through
// cfg.Gate so permissions, hooks, and tool visibility remain enforced.
func NewToolScriptTool(cfg ToolScriptConfig) core.Tool {
	return toolscript.NewTool(&sanToolScriptHandler{cfg: cfg}, cfg.Options)
}

func isToolScriptMetaTool(name string) bool {
	return name == ToolToolScript || name == ToolToolSearch || name == ToolToolCall
}

func (h *sanToolScriptHandler) callableTools() []core.Tool {
	if h.cfg.Catalog == nil {
		return nil
	}
	raw := h.cfg.Catalog()
	seen := make(map[string]bool, len(raw))
	out := make([]core.Tool, 0, len(raw))
	for _, t := range raw {
		if t == nil {
			continue
		}
		name := t.Schema().Name
		if name == "" || isToolScriptMetaTool(name) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, t)
	}
	return out
}

func (h *sanToolScriptHandler) Search(_ context.Context, query string) (any, error) {
	live := h.callableTools()
	schemas := make([]core.ToolSchema, 0, len(live))
	for _, t := range live {
		schemas = append(schemas, t.Schema())
	}
	matched := SearchDeferredSchemas(schemas, query, "", 12)
	type toolDoc struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		InputSchema any    `json:"inputSchema"`
	}
	docs := make([]toolDoc, len(matched))
	for i, s := range matched {
		docs[i] = toolDoc{
			Name:        s.Name,
			Description: s.Description,
			InputSchema: schemaOrEmpty(s.Definition),
		}
	}
	return docs, nil
}

func (h *sanToolScriptHandler) Call(ctx context.Context, name string, rawArgs json.RawMessage) (string, error) {
	name = strings.TrimSpace(name)
	if !validDeferredToolName.MatchString(name) || isToolScriptMetaTool(name) {
		return "", fmt.Errorf("tool %q cannot be invoked from %s", name, ToolToolScript)
	}

	var target core.Tool
	for _, t := range h.callableTools() {
		if t.Schema().Name == name {
			target = t
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("tool %q is not available in this session; call tools.search() to inspect available tools", name)
	}

	input := strings.TrimSpace(string(rawArgs))
	if input == "" || input == "null" {
		input = "{}"
	}
	parentID := core.ToolCallIDFromContext(ctx)
	callID := fmt.Sprintf("%s:ts:%d", parentID, h.seq.Add(1))
	if parentID == "" {
		callID = fmt.Sprintf("ts:%d", h.seq.Load())
	}
	innerCall := ai.ToolCall{
		ID:    callID,
		Name:  name,
		Input: input,
	}

	if h.cfg.Gate != nil {
		dec, err := h.cfg.Gate(ctx, sdkagent.PreToolContext{Call: innerCall})
		if err != nil {
			return "", err
		}
		if dec.Block {
			reason := strings.TrimSpace(dec.Reason)
			if reason == "" {
				reason = "denied"
			}
			return "", fmt.Errorf("blocked: %s", reason)
		}
		if dec.Arguments != "" {
			innerCall.Input = dec.Arguments
		}
	}

	callCtx := core.WithToolCallID(ctx, innerCall.ID)
	res, err := target.Run(callCtx, innerCall)
	if h.cfg.PostTool != nil {
		h.cfg.PostTool(callCtx, innerCall, res, err)
	}
	if err != nil {
		return "", err
	}
	return sdkagent.ResultText(res, nil), nil
}
