package llm

import (
	"slices"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// SetDisableImages forces RequestMessages to strip image blocks even when the
// model accepts images.
func (l *Client) SetDisableImages(disabled bool) {
	l.mu.Lock()
	l.imagesDisabled = disabled
	l.mu.Unlock()
}

// SupportsImages reports whether this client may send image blocks to the model.
func (l *Client) SupportsImages() bool {
	l.mu.RLock()
	disabled := l.imagesDisabled
	l.mu.RUnlock()
	return !disabled && SupportsImages(l.provider, l.model)
}

// TODO(sdk-go): dropping images a model cannot read belongs in ai.Repair's strip.
// RequestMessages adapts input to the model's capabilities. The native
// conversation, including images inside tool results, remains unchanged.
func (l *Client) RequestMessages(messages []core.Message) []core.Message {
	if l.SupportsImages() {
		return messages
	}
	filtered := slices.Clone(messages)
	for i := range filtered {
		filtered[i].Content = textOnlyContent(filtered[i].Content)
	}
	return filtered
}

func textOnlyContent(content ai.Content) ai.Content {
	filtered := make(ai.Content, 0, len(content))
	for _, block := range content {
		if block.Type == ai.BlockImage {
			continue
		}
		if block.ToolResult != nil {
			result := *block.ToolResult
			result.Content = textOnlyContent(result.Content)
			block.ToolResult = &result
		}
		filtered = append(filtered, block)
	}
	return filtered
}
