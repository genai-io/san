package system

import "github.com/genai-io/san/internal/core"

// ResolveCompactPrompt reads the live policy when a summary is requested.
func ResolveCompactPrompt(policy func() core.CompactionPolicy) string {
	if policy != nil {
		if text := policy().PromptText(); text != "" {
			return text
		}
	}
	return CompactPrompt()
}
