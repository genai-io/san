package runtime

import (
	"context"
	"fmt"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// ToolOutputPolicy keeps oversized tool output out of the model's conversation.
// Its store and session identity are captured at construction, never read from
// a mutable current-session selector. A missing/failed store still produces a
// bounded preview, explicitly reporting that the full content was not persisted.
type ToolOutputPolicy struct {
	Store     *session.Store
	SessionID string
}

func (p ToolOutputPolicy) Filter(_ context.Context, c sdkagent.PostToolContext) (*sdkagent.Result, error) {
	const overflowThreshold = 100_000
	const previewSize = 10_000
	full := c.Result.Content.Text()
	if len(full) <= overflowThreshold {
		return nil, nil
	}
	var preview string
	if tool.IsShellTool(tool.ResolveCallToolName(c.Call.Name, c.Call.Input)) {
		tail := core.UTF8Suffix(full, previewSize)
		preview = fmt.Sprintf("[Showing last %d of %d bytes]\n\n%s", len(tail), len(full), tail)
	} else {
		preview = core.UTF8Prefix(full, previewSize)
	}
	out := c.Result
	if p.Store != nil && p.SessionID != "" {
		if err := p.Store.PersistToolResult(p.SessionID, c.Call.ID, full); err == nil {
			savedPath := p.Store.ToolResultPath(p.SessionID, c.Call.ID)
			out.Content = ai.TextContent(fmt.Sprintf("%s\n\n[Full output persisted to %s — use Read to inspect]", preview, savedPath))
			return &out, nil
		}
	}
	out.Content = ai.TextContent(fmt.Sprintf("%s\n\n[Output truncated from %d bytes — full content not persisted]", preview, len(full)))
	return &out, nil
}
