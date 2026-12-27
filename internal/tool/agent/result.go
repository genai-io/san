package agent

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/tool"
)

func formatForegroundAgentResult(requestedName string, result *tool.AgentExecResult) string {
	output := result.Content
	name := strings.TrimSpace(result.AgentName)
	if name == "" {
		name = strings.TrimSpace(result.Identity.Name)
	}
	if name == "" {
		name = strings.TrimSpace(requestedName)
	}
	if name != "" {
		output += fmt.Sprintf("\n\nAgent: %s", name)
	}
	if result.OutputFile != "" {
		output += "\n\nTranscript: " + result.OutputFile
	}
	return output
}
