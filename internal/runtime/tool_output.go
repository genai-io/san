package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/tool"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const (
	defaultOverflowThreshold = 100_000
	defaultPreviewSize       = 10_000
	mcpOverflowThreshold     = 24_000
	mcpPreviewSize           = 4_096
	maxJSONPreviewParseBytes = 2 << 20 // 2 MiB cap avoids multi-hundred-MB heap spikes on huge JSON blobs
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
	full := c.Result.Content.Text()
	effName := tool.ResolveToolCallName(c.Call.Name, c.Call.Input)
	isMCP := strings.HasPrefix(effName, "mcp__")
	isScript := effName == tool.ToolToolScript

	threshold := defaultOverflowThreshold
	previewSize := defaultPreviewSize
	if isMCP || isScript {
		threshold = mcpOverflowThreshold
		previewSize = mcpPreviewSize
	}
	if len(full) <= threshold {
		return nil, nil
	}

	var preview string
	switch {
	case tool.IsShellTool(effName):
		tail := core.UTF8Suffix(full, previewSize)
		preview = fmt.Sprintf("[Showing last %d of %d bytes]\n\n%s", len(tail), len(full), tail)
	case isMCP || isScript:
		if structured, ok := formatJSONOutputPreview(full, previewSize); ok {
			preview = structured
		} else {
			preview = core.UTF8Prefix(full, previewSize)
		}
	default:
		preview = core.UTF8Prefix(full, previewSize)
	}

	out := c.Result
	var summaryText string
	if p.Store != nil && p.SessionID != "" {
		if err := p.Store.PersistToolResult(p.SessionID, c.Call.ID, full); err == nil {
			savedPath := p.Store.ToolResultPath(p.SessionID, c.Call.ID)
			summaryText = fmt.Sprintf("%s\n\n[Full output persisted to %s — use Read to inspect]", preview, savedPath)
		}
	}
	if summaryText == "" {
		summaryText = fmt.Sprintf("%s\n\n[Output truncated from %d bytes — full content not persisted]", preview, len(full))
	}
	out.Content = replaceTextPreservingNonText(c.Result.Content, summaryText)
	return &out, nil
}

func replaceTextPreservingNonText(orig ai.Content, replacement string) ai.Content {
	var nonText ai.Content
	for _, b := range orig {
		if b.Type != ai.BlockText {
			nonText = append(nonText, b)
		}
	}
	if len(nonText) == 0 {
		return ai.TextContent(replacement)
	}
	blocks := make(ai.Content, 0, 1+len(nonText))
	blocks = append(blocks, ai.Block{Type: ai.BlockText, Text: replacement})
	blocks = append(blocks, nonText...)
	return blocks
}

// formatJSONOutputPreview summarizes an oversized JSON object or array into a
// bounded structural preview (top-level keys / array length / compact sample)
// so the model understands the payload shape without loading the whole blob.
func formatJSONOutputPreview(raw string, maxBytes int) (string, bool) {
	if len(raw) > maxJSONPreviewParseBytes {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return "", false
	}

	var b strings.Builder
	switch v := parsed.(type) {
	case []any:
		fmt.Fprintf(&b, "[JSON array: %d items, %d bytes]", len(v), len(raw))
		if len(v) > 0 {
			if firstObj, ok := v[0].(map[string]any); ok {
				keys := sortedMapKeys(firstObj, 12)
				fmt.Fprintf(&b, "\nItem keys: %s", strings.Join(keys, ", "))
			}
			sampleN := min(len(v), 2)
			sample := make([]any, sampleN)
			for i := 0; i < sampleN; i++ {
				sample[i] = summarizeJSONValue(v[i], 0)
			}
			if enc, err := json.MarshalIndent(sample, "", "  "); err == nil {
				b.WriteString("\nSample:\n")
				b.WriteString(string(enc))
			}
		}
	case map[string]any:
		keys := sortedMapKeys(v, 16)
		summaryParts := make([]string, 0, len(keys))
		for _, k := range keys {
			switch child := v[k].(type) {
			case []any:
				summaryParts = append(summaryParts, fmt.Sprintf("%s[%d]", k, len(child)))
			case map[string]any:
				summaryParts = append(summaryParts, fmt.Sprintf("%s{%d}", k, len(child)))
			default:
				summaryParts = append(summaryParts, k)
			}
		}
		if len(v) > len(keys) {
			summaryParts = append(summaryParts, fmt.Sprintf("+%d more", len(v)-len(keys)))
		}
		fmt.Fprintf(&b, "[JSON object: %d keys (%s), %d bytes]", len(v), strings.Join(summaryParts, ", "), len(raw))
		if enc, err := json.MarshalIndent(summarizeJSONValue(v, 0), "", "  "); err == nil {
			b.WriteString("\nPreview:\n")
			b.WriteString(string(enc))
		}
	default:
		return "", false
	}

	out := b.String()
	if len(out) > maxBytes {
		out = core.UTF8Prefix(out, maxBytes) + "\n…"
	}
	return out, true
}

func sortedMapKeys(m map[string]any, limit int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if limit > 0 && len(keys) > limit {
		return keys[:limit]
	}
	return keys
}

func summarizeJSONValue(v any, depth int) any {
	const (
		maxDepth      = 3
		maxStringLen  = 160
		maxArrayItems = 3
		maxObjKeys    = 12
	)
	switch val := v.(type) {
	case string:
		if len(val) > maxStringLen {
			return core.UTF8Prefix(val, maxStringLen) + fmt.Sprintf("… (%d bytes)", len(val))
		}
		return val
	case []any:
		if depth >= maxDepth {
			return fmt.Sprintf("[%d items]", len(val))
		}
		n := min(len(val), maxArrayItems)
		out := make([]any, 0, n+1)
		for i := 0; i < n; i++ {
			out = append(out, summarizeJSONValue(val[i], depth+1))
		}
		if len(val) > n {
			out = append(out, fmt.Sprintf("… +%d more items", len(val)-n))
		}
		return out
	case map[string]any:
		if depth >= maxDepth {
			return fmt.Sprintf("{%d keys}", len(val))
		}
		keys := sortedMapKeys(val, maxObjKeys)
		out := make(map[string]any, len(keys)+1)
		for _, k := range keys {
			out[k] = summarizeJSONValue(val[k], depth+1)
		}
		if len(val) > len(keys) {
			out["…"] = fmt.Sprintf("+%d more keys", len(val)-len(keys))
		}
		return out
	default:
		return v
	}
}
