package chat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/tui-go/ansi"
)

// FormatTokenCount formats a token count for compact display.
func FormatTokenCount(count int) string {
	switch {
	case count >= 1000000:
		return fmt.Sprintf("%.1fM", float64(count)/1000000)
	case count >= 1000:
		return fmt.Sprintf("%.1fk", float64(count)/1000)
	default:
		return fmt.Sprintf("%d", count)
	}
}

// GetModelLimits resolves the cached context window and max output for the
// active model deterministically: current provider+auth cache first, then the
// largest window cached under any provider for that model ID.
func GetModelLimits(store *llm.Store, currentModel *llm.CurrentModelInfo) (contextWindow, maxOutput int) {
	if store == nil || currentModel == nil {
		return 0, 0
	}
	authMethod := store.ResolveAuthMethod(currentModel)
	if input, output := store.CachedModelLimitsForProvider(currentModel.Provider, authMethod, currentModel.ModelID); input > 0 {
		return input, output
	}
	return store.CachedModelLimits(currentModel.ModelID)
}

func getMaxOutput(store *llm.Store, currentModel *llm.CurrentModelInfo) int {
	if currentModel == nil {
		return 0
	}
	if store != nil {
		if _, output, ok := store.ContextLimit(currentModel.ModelID); ok {
			return output
		}
	}
	_, output := GetModelLimits(store, currentModel)
	return output
}

// GetContextWindow returns the model's effective context window, or 0 when
// unknown, matching llm.Client.ContextWindow.
func GetContextWindow(store *llm.Store, currentModel *llm.CurrentModelInfo) int {
	if store == nil || currentModel == nil {
		return 0
	}
	auth := store.ResolveAuthMethod(currentModel)
	return store.EffectiveContextWindow(currentModel.Provider, auth, currentModel.ModelID)
}

// GetMaxPromptTokens returns the provider's cached prompt token ceiling when
// present and not overridden by a manual /context limit.
func GetMaxPromptTokens(store *llm.Store, currentModel *llm.CurrentModelInfo) int {
	if store == nil || currentModel == nil {
		return 0
	}
	auth := store.ResolveAuthMethod(currentModel)
	return store.EffectiveMaxPromptTokens(currentModel.Provider, auth, currentModel.ModelID)
}

// GetContextLimits returns the model context window and the maximum prompt
// budget after reserving room for reply output tokens (and clamping to any
// endpoint prompt token ceiling).
func GetContextLimits(store *llm.Store, currentModel *llm.CurrentModelInfo, maxOutput int) (window, budget int) {
	window = GetContextWindow(store, currentModel)
	if maxOutput <= 0 {
		maxOutput = getMaxOutput(store, currentModel)
	}
	return window, llm.ContextBudgetWithPromptCap(window, maxOutput, GetMaxPromptTokens(store, currentModel))
}

// GetCompactionThreshold mirrors llm.Client.CompactionThresholdFunc so the
// status bar and /context panel match runtime compaction triggers.
func GetCompactionThreshold(policy core.CompactionPolicy, store *llm.Store, currentModel *llm.CurrentModelInfo, maxOutput int) int {
	window := GetContextWindow(store, currentModel)
	if window <= 0 {
		return 0
	}
	if maxOutput <= 0 {
		maxOutput = getMaxOutput(store, currentModel)
	}
	return llm.CompactionThreshold(policy, window, maxOutput, GetMaxPromptTokens(store, currentModel))
}

// TruncateText shortens text to at most maxLen display columns, ending in "…"
// when truncated. maxLen <= 0 returns text unchanged.
func TruncateText(text string, maxLen int) string {
	if maxLen <= 0 {
		return text
	}
	return ansi.Truncate(text, maxLen, "…")
}

func activityRowBudget(width int) int {
	if width <= 0 {
		return 80
	}
	return min(width, max(width*85/100, 60))
}

func truncateActivityText(text string, maxLen int) string {
	if maxLen <= 0 || ansi.Width(text) <= maxLen {
		return text
	}
	if strings.HasSuffix(text, ")") && strings.Contains(text, "(") && maxLen >= 3 {
		inner := ansi.Truncate(text[:len(text)-1], maxLen-1, "…")
		if hasUnclosedParen(inner) {
			return inner + ")"
		}
	}
	return TruncateText(text, maxLen)
}

func hasUnclosedParen(s string) bool {
	depth := 0
	for _, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth > 0
}

// TruncateKeepEnd trims text to maxLen display columns keeping its tail with a
// leading ellipsis, measured on display columns and cut on rune boundaries.
func TruncateKeepEnd(text string, maxLen int) string {
	if maxLen <= 0 || ansi.Width(text) <= maxLen {
		return text
	}
	if maxLen == 1 {
		return "…"
	}
	budget := maxLen - 1
	runes := []rune(text)
	width := 0
	i := len(runes)
	for i > 0 {
		rw := ansi.Width(string(runes[i-1]))
		if width+rw > budget {
			break
		}
		width += rw
		i--
	}
	return "…" + string(runes[i:])
}

// ShortenPath replaces the user's home directory prefix with "~".
func ShortenPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	home = filepath.Clean(home)
	clean := filepath.Clean(path)
	if clean == home {
		return "~"
	}
	prefix := home + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return "~" + string(filepath.Separator) + strings.TrimPrefix(clean, prefix)
	}
	return path
}

// ShortenPathForProject strips cwd from path when inside the project, falling
// back to ShortenPath.
func ShortenPathForProject(path, cwd string) string {
	if cwd != "" {
		cleanCwd := filepath.Clean(cwd)
		cleanPath := filepath.Clean(path)
		prefix := cleanCwd
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if rel, ok := strings.CutPrefix(cleanPath, prefix); ok && rel != "" {
			return rel
		}
	}
	return ShortenPath(path)
}
