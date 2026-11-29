package chat

import (
	"strconv"
	"strings"

	"github.com/genai-io/san/internal/tool"
)

func isWebTool(name string) bool {
	return name == tool.ToolWebSearch || name == tool.ToolWebFetch
}

// The generated header precedes provider snippets and is kept on replay.
// Count matches from that header, not from the length of the snippets.
func webSearchSummary(content string) string {
	first, _, _ := strings.Cut(content, "\n")
	if strings.HasPrefix(first, "No results found for: ") {
		return "No results"
	}
	header, _, ok := strings.Cut(first, " for: ")
	if !ok {
		return ""
	}
	header, ok = strings.CutPrefix(header, "Found ")
	if !ok {
		return ""
	}
	count, unit, _ := strings.Cut(header, " ")
	if n, err := strconv.Atoi(count); err == nil && (n == 1 && unit == "result" || n > 1 && unit == "results") {
		return header
	}
	return ""
}
