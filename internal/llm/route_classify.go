package llm

import "strings"

// FormatRouteReason maps internal router reason codes into concise,
// human-friendly status labels shared across the TUI status bar, transcript
// notices, and subagent activity rows.
func FormatRouteReason(raw string) (label string, escalated bool, isFallback bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "sticky "); ok {
		return "cached " + strings.TrimSpace(rest), false, false
	}
	if rest, ok := strings.CutPrefix(trimmed, "escalate:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "standard" {
			return "↑ standard", true, false
		}
		if rest == "default" {
			return "↑ upgraded", true, false
		}
		sub, _, _ := FormatRouteReason(rest)
		if sub == "" {
			sub = "upgraded"
		}
		return "↑ " + sub, true, false
	}
	switch trimmed {
	case "standard", "default":
		return "", false, false
	case "simple-task":
		return "fast", false, false
	case "complex-task":
		return "complex", false, false
	case "router":
		return "routed", false, false
	case "fallback", "fallback-main":
		return "fallback", false, true
	default:
		return trimmed, false, false
	}
}
