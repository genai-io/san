// Package recap generates a brief return-to-session summary or diagnostic.
package recap

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/genai-io/san/internal/llm"
)

type Diagnostic struct {
	Summary    string `json:"summary"`
	RootCause  string `json:"root_cause,omitempty"`
	NextAction string `json:"next_action,omitempty"`
	NextPrompt string `json:"next_prompt,omitempty"`
}

// Instructions builds the request using facts already visible to the user.
func Instructions(facts, goal string) string {
	const lead = `<system-reminder>The user stepped away and is coming back. Recap in under 40 words, 1-2 plain sentences, no markdown, in the conversation's language. Lead with the overall goal and current task and where it stands, then the one next action, noting when it's theirs. Skip root-cause narrative, fix internals, secondary to-dos, and em-dash tangents.`
	prompt := lead
	if facts != "" {
		prompt += "\nThe user already sees these facts; don't repeat them: " + facts + "."
	}
	if goal != "" {
		prompt += "\nThe overall goal is AutoPilot's mission: " + goal
	}
	return prompt + "\n</system-reminder>"
}

// DiagnosticInstructions asks the warm-cache aside for a compact JSON status or
// failure diagnosis for Desk's Board spotlight.
func DiagnosticInstructions(facts, goal, kind string) string {
	const lead = `<system-reminder>You are writing a compact status brief for the user's San Desk control room. Reply with a single JSON object only (no markdown fences, no extra text) in the conversation's language with keys:
- "summary": 1 short plain sentence (<=25 words) describing the current state or failure.
- "root_cause": if the last turn failed or hit a blocker, 1 short sentence explaining why; else "".
- "next_action": 1 short human-readable recommendation for what to do next; else "".
- "next_prompt": if an actionable follow-up instruction can be sent straight to this session, write that concise instruction; else "".`
	prompt := lead
	if kind == "error" {
		prompt += "\nFocus on why the last turn failed and the single best recovery step."
	}
	if facts != "" {
		prompt += "\nCurrent measured facts: " + facts + "."
	}
	if goal != "" {
		prompt += "\nActive mission goal: " + goal
	}
	return prompt + "\n</system-reminder>"
}

// ParseDiagnostic extracts a Diagnostic JSON object from raw model output.
func ParseDiagnostic(raw string) (Diagnostic, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Diagnostic{}, false
	}
	if strings.HasPrefix(s, "```") {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		}
		if idx := strings.LastIndex(s, "```"); idx >= 0 {
			s = s[:idx]
		}
		s = strings.TrimSpace(s)
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		s = s[start : end+1]
	}
	var d Diagnostic
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		return Diagnostic{}, false
	}
	d.Summary = strings.TrimSpace(d.Summary)
	d.RootCause = strings.TrimSpace(d.RootCause)
	d.NextAction = strings.TrimSpace(d.NextAction)
	d.NextPrompt = strings.TrimSpace(d.NextPrompt)
	if d.Summary == "" {
		return Diagnostic{}, false
	}
	return d, true
}

// Generate obtains the recap from a prepared completion request.
func Generate(ctx context.Context, complete func(context.Context) (llm.CompletionResponse, error)) (string, error) {
	resp, err := complete(ctx)
	return strings.TrimSpace(resp.Content.Text()), err
}
