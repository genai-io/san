package session

import (
	"regexp"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/sdk-go/pkg/ai"
)

const commandEnvelopePattern = `<command-name>.*?</command-name>\s*(?:<skill-invocation\b.*?</skill-invocation>|<custom-command\b.*?</custom-command>)\n*`

// harnessInjectedRe matches any harness-injected span. The command envelope only
// ever leads the message, so it's anchored; reminders can appear anywhere.
var harnessInjectedRe = regexp.MustCompile(`(?s)` + reminder.Pattern + `|<peer-message\b[^>]*>.*?</peer-message>|<desk-message\b[^>]*>.*?</desk-message>|^` + commandEnvelopePattern)

func extractUserText(msg core.Message) (string, bool) {
	if msg.Role != ai.RoleUser || len(msg.ToolResults()) > 0 {
		return "", false
	}
	text := harnessInjectedRe.ReplaceAllString(msg.Text(), "")
	if core.IsOutputLimitResumePrompt(text) {
		return "", false
	}
	return text, text != ""
}
