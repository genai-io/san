package auto

import (
	"fmt"
	"strings"
)

const (
	maxTurnUserRunes      = 240
	maxTurnAssistantRunes = 320
	maxSnapshotTurns      = 3
	maxReminderExchanges  = 2
	maxToolDetailRunes    = 120
	maxToolOutputRunes    = 220
	maxToolErrorRunes     = 220
	maxBlockedPromptRunes = 140
	maxGitSummaryRunes    = 180
)

func appendIdlePoolSection(sb *strings.Builder, req IdleRequest) {
	switchInst := strings.TrimSpace(req.SwitchInstruction)
	if switchInst == "" && req.AutoPlan != nil {
		switchInst = strings.TrimSpace(req.AutoPlan.RoutingInstruction)
	}
	if req.AutoPlan != nil && len(req.AutoPlan.Candidates) > 1 {
		sb.WriteString("- DELEGATE <choice> <1-3 word reason>\n  Use for ANY coding, repo inspection, file edit, shell/test execution, debugging, or multi-step reasoning. Pick the best 1-based candidate from the Reasoning models (System 2) pool below.\n")
		if switchInst != "" {
			sb.WriteString("\nSystem 1 → System 2 switching instruction:\n")
			sb.WriteString(switchInst)
			sb.WriteByte('\n')
		}
		if req.AutoPlan.PoolOrdered {
			sb.WriteString("\nCandidates (lightest to strongest):\n")
		} else {
			sb.WriteString("\nCandidates:\n")
		}
		for _, c := range req.AutoPlan.Candidates {
			fmt.Fprintf(sb, "%d: %s", c.Index, c.Model)
			if c.DisplayName != "" && !strings.EqualFold(c.DisplayName, c.Model) {
				fmt.Fprintf(sb, " [%s]", c.DisplayName)
			}
			if c.Effort != "" {
				fmt.Fprintf(sb, " (effort: %s)", c.Effort)
			}
			if c.Price != "" {
				fmt.Fprintf(sb, " (%s per 1M in/out)", c.Price)
			}
			if c.Note != "" {
				fmt.Fprintf(sb, " — %s", c.Note)
			}
			sb.WriteByte('\n')
		}
		if req.AutoPlan.Warm && req.AutoPlan.WarmActiveIdx >= 0 && req.AutoPlan.WarmActiveIdx < len(req.AutoPlan.Candidates) {
			active := req.AutoPlan.Candidates[req.AutoPlan.WarmActiveIdx]
			fmt.Fprintf(sb, "\nWarm session context: currently using #%d with a warm prompt cache (~%dk tokens). Keep #%d unless stronger capability is clearly needed.",
				active.Index, max(1, req.AutoPlan.WarmPrefixTokens/1000), active.Index)
			if len(active.SameModelHigher) > 0 {
				var nums []string
				for _, n := range active.SameModelHigher {
					nums = append(nums, fmt.Sprintf("#%d", n))
				}
				fmt.Fprintf(sb, " Prefer raising effort on the same model (%s) before switching models.", strings.Join(nums, ", "))
			}
			sb.WriteByte('\n')
		}
		if req.Snapshot.ConsecutiveErrors >= 2 || req.Snapshot.RecentSteered {
			sb.WriteString("Adaptive escalation signal: ")
			if req.Snapshot.ConsecutiveErrors >= 2 {
				fmt.Fprintf(sb, "%d consecutive turns had errors; ", req.Snapshot.ConsecutiveErrors)
			}
			if req.Snapshot.RecentSteered {
				sb.WriteString("user recently steered/interrupted the previous turn; ")
			}
			sb.WriteString("prefer raising effort on the same model (if listed) or escalating to a stronger candidate.\n")
		}
		return
	}
	sb.WriteString("- DELEGATE <1-3 word reason>\n  Use for ANY coding, repo inspection, file edit, shell/test execution, debugging, or multi-step reasoning.\n")
	if switchInst != "" {
		sb.WriteString("\nSystem 1 → System 2 switching instruction:\n")
		sb.WriteString(switchInst)
		sb.WriteByte('\n')
	}
}

func BuildIdlePrompts(req IdleRequest) (sysPrompt, userPrompt string) {
	var sb strings.Builder
	sb.WriteString("You are San's fast System 1 triage and quick-response front-end.\n")
	sb.WriteString("You have NO tools and NO direct repository access. Never fabricate file contents, line numbers, or command outputs.\n\n")
	sb.WriteString("Choose exactly ONE action on line 1:\n")
	sb.WriteString("- REPLY\n  Follow on line 2+ with a concise direct answer (1-4 sentences, same language as the user). Use ONLY for general knowledge, quick concepts, or status questions answerable purely from the session snapshot.\n")
	sb.WriteString("- CLARIFY\n  Follow on line 2+ with one crisp clarifying question ONLY when the request is genuinely ambiguous and acting without clarification would waste significant work.\n")
	appendIdlePoolSection(&sb, req)
	sb.WriteString("\nWhen in doubt, ALWAYS choose DELEGATE. Output line 1 directive first with no markdown fences.")

	var ub strings.Builder
	if snap := FormatSnapshot(req.Snapshot); snap != "" {
		ub.WriteString(snap)
		ub.WriteString("\n\n")
	}
	ub.WriteString("User message:\n")
	ub.WriteString(strings.TrimSpace(req.Input))
	return sb.String(), ub.String()
}

func BuildBusyPrompts(req BusyRequest) (sysPrompt, userPrompt string) {
	var sb strings.Builder
	sb.WriteString("You are San's fast System 1 front-end while the main coding agent (System 2) is currently busy.\n")
	sb.WriteString("You have NO tools. Only state facts present in the live snapshot below.\n\n")
	sb.WriteString("Choose exactly ONE action on line 1:\n")
	sb.WriteString("- REPLY\n  Follow on line 2+ with a concise answer (1-3 sentences, same language as the user) WITHOUT interrupting the running agent. Use when the answer is already in the live snapshot below or is general knowledge.\n")
	sb.WriteString("- INSPECT\n  Launch a read-only side lookup (no edits, no interruption to the running agent). Use ONLY when the user asks a pure read-only question about files, code, or symbols that is NOT in the snapshot. NEVER use for edits, running tests/commands, or course changes.\n")
	sb.WriteString("- STEER\n  Queue the user's message to inject at the agent's next step. Use when the user adds a constraint, edit request, follow-up requirement, or course adjustment that builds on the current work.\n")
	sb.WriteString("- INTERRUPT\n  Immediately cancel the current turn and restart with the user's message. Use ONLY when the user explicitly tells the agent to stop, abort, undo direction, or switch to a conflicting task.\n")
	sb.WriteString("\nWhen unsure between INSPECT, STEER, and INTERRUPT, choose STEER. Output line 1 directive first with no markdown fences.")

	var ub strings.Builder
	if snap := FormatSnapshot(req.Snapshot); snap != "" {
		ub.WriteString(snap)
		ub.WriteString("\n\n")
	}
	ub.WriteString("User message (sent while main agent is busy):\n")
	ub.WriteString(strings.TrimSpace(req.Input))
	return sb.String(), ub.String()
}

func FormatSnapshot(snap Snapshot) string {
	var sb strings.Builder
	sb.WriteString("Session snapshot:\n")
	if snap.Busy {
		sb.WriteString("- Main agent: BUSY")
		if snap.ActivePhase != "" {
			sb.WriteString(" (" + snap.ActivePhase + ")")
		}
		if snap.ActiveTool != "" {
			sb.WriteString(" · running tool: " + snap.ActiveTool)
			if detail := truncateRunes(compactWhitespace(snap.ActiveToolDetail), maxToolDetailRunes); detail != "" {
				sb.WriteString(" (" + detail + ")")
			}
		}
		sb.WriteByte('\n')
		if out := truncateTailRunes(compactWhitespace(snap.ActiveToolOutput), maxToolOutputRunes); out != "" {
			fmt.Fprintf(&sb, "  Live tool output: %s\n", out)
		}
	} else {
		sb.WriteString("- Main agent: IDLE\n")
	}
	if blocked := truncateRunes(compactWhitespace(snap.BlockedPrompt), maxBlockedPromptRunes); blocked != "" {
		fmt.Fprintf(&sb, "- Blocked on: %s\n", blocked)
	}
	if snap.FastModel != "" {
		fmt.Fprintf(&sb, "- Your model (Fast / System 1): %s\n", snap.FastModel)
	}
	if snap.ActiveModel != "" {
		fmt.Fprintf(&sb, "- Active main model (System 2): %s", snap.ActiveModel)
		if snap.WarmCache {
			fmt.Fprintf(&sb, " (warm cache ~%dk tokens)", max(1, snap.WarmPrefixTokens/1000))
		}
		sb.WriteByte('\n')
	}
	if usageLine := formatSnapshotUsage(snap.ContextTokens, snap.ContextWindow, snap.SessionCost); usageLine != "" {
		fmt.Fprintf(&sb, "- Session usage: %s\n", usageLine)
	}
	if gitLine := formatSnapshotGit(snap.GitBranch, snap.GitSummary); gitLine != "" {
		fmt.Fprintf(&sb, "- Workspace git: %s\n", gitLine)
	}
	if toolErr := formatSnapshotToolError(snap.LastToolError, maxToolErrorRunes); toolErr != "" {
		fmt.Fprintf(&sb, "- Last tool error: %s\n", toolErr)
	} else if snap.RecentError {
		sb.WriteString("- Note: previous turn had errors or tool failures.\n")
	}
	if snap.ConsecutiveErrors >= 2 {
		fmt.Fprintf(&sb, "- Consecutive failing turns: %d\n", snap.ConsecutiveErrors)
	}
	if snap.RecentSteered {
		sb.WriteString("- Note: user recently steered or interrupted the active work.\n")
	}
	if len(snap.ActiveTasks) > 0 {
		sb.WriteString("- Active background tasks:\n")
		for i, t := range snap.ActiveTasks {
			if i >= 5 {
				break
			}
			line := fmt.Sprintf("  - [%s] %s (%s", t.Kind, truncateRunes(t.Description, 80), t.Status)
			if prog := truncateRunes(compactWhitespace(t.Progress), 100); prog != "" {
				line += " · " + prog
			}
			sb.WriteString(line + ")\n")
		}
	}
	if len(snap.Peers) > 0 {
		sb.WriteString("- Online peer sessions:\n")
		for i, p := range snap.Peers {
			if i >= 5 {
				break
			}
			var parts []string
			if st := strings.TrimSpace(p.Status); st != "" {
				parts = append(parts, st)
			}
			if br := strings.TrimSpace(p.Branch); br != "" {
				parts = append(parts, "branch "+br)
			}
			if dt := truncateRunes(compactWhitespace(p.Detail), 80); dt != "" {
				parts = append(parts, dt)
			}
			if len(parts) > 0 {
				fmt.Fprintf(&sb, "  - @%s (%s)\n", strings.TrimPrefix(strings.TrimSpace(p.Name), "@"), strings.Join(parts, " · "))
			} else {
				fmt.Fprintf(&sb, "  - @%s\n", strings.TrimPrefix(strings.TrimSpace(p.Name), "@"))
			}
		}
	}
	if len(snap.RecentFiles) > 0 {
		files := snap.RecentFiles
		if len(files) > 6 {
			files = files[:6]
		}
		fmt.Fprintf(&sb, "- Recent files in session: %s\n", strings.Join(files, ", "))
	}
	if len(snap.Todos) > 0 {
		sb.WriteString("- Session todos:\n")
		for i, td := range snap.Todos {
			if i >= 6 {
				break
			}
			fmt.Fprintf(&sb, "  - [%s] %s\n", td.Status, truncateRunes(td.Subject, 80))
		}
	}
	if len(snap.RecentTurns) > 0 {
		turns := snap.RecentTurns
		if len(turns) > maxSnapshotTurns {
			turns = turns[len(turns)-maxSnapshotTurns:]
		}
		sb.WriteString("- Recent conversation:\n")
		for _, turn := range turns {
			if u := strings.TrimSpace(turn.User); u != "" {
				fmt.Fprintf(&sb, "  User: %s\n", truncateRunes(compactWhitespace(u), maxTurnUserRunes))
			}
			if a := strings.TrimSpace(turn.Assistant); a != "" {
				fmt.Fprintf(&sb, "  Assistant: %s\n", truncateRunes(compactWhitespace(a), maxTurnAssistantRunes))
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// FormatReminder renders up to two recent unconsumed fast-model exchanges into a
// compact reminder block attached to the tail of the next System 2 turn.
func FormatReminder(exchanges []Exchange) string {
	if len(exchanges) == 0 {
		return ""
	}
	if len(exchanges) > maxReminderExchanges {
		exchanges = exchanges[len(exchanges)-maxReminderExchanges:]
	}
	var sb strings.Builder
	sb.WriteString("Recent quick exchanges handled by Fast model (System 1) before this turn:\n")
	for _, ex := range exchanges {
		q := truncateRunes(compactWhitespace(ex.Question), 200)
		a := truncateRunes(compactWhitespace(ex.Answer), 300)
		if q == "" && a == "" {
			continue
		}
		fmt.Fprintf(&sb, "- User: %s\n  Fast (%s): %s\n", q, ex.Action, a)
	}
	return strings.TrimSpace(sb.String())
}

func compactWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func formatSnapshotToolError(raw string, maxRunes int) string {
	clean := compactWhitespace(raw)
	if clean == "" {
		return ""
	}
	if prefix, rest, ok := strings.Cut(clean, ": "); ok && len([]rune(prefix)) <= 32 {
		budget := maxRunes - len([]rune(prefix)) - 2
		if budget >= 20 {
			return prefix + ": " + truncateTailRunes(rest, budget)
		}
	}
	return truncateTailRunes(clean, maxRunes)
}

func truncateTailRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return "…" + strings.TrimSpace(string(runes[len(runes)-(maxRunes-1):]))
}

func formatSnapshotUsage(tokens, window int, cost string) string {
	var parts []string
	if tokens > 0 {
		if window > 0 {
			pct := int(float64(tokens)*100/float64(window) + 0.5)
			parts = append(parts, fmt.Sprintf("context %s / %s (%d%%)", formatCompactTokens(tokens), formatCompactTokens(window), pct))
		} else {
			parts = append(parts, fmt.Sprintf("context %s tokens", formatCompactTokens(tokens)))
		}
	}
	if c := strings.TrimSpace(cost); c != "" {
		parts = append(parts, "cost "+c)
	}
	return strings.Join(parts, " · ")
}

func formatCompactTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%dk", max(1, (n+500)/1_000))
	}
	return fmt.Sprintf("%d", n)
}

func formatSnapshotGit(branch, summary string) string {
	branch = strings.TrimSpace(branch)
	summary = truncateRunes(compactWhitespace(summary), maxGitSummaryRunes)
	if branch == "" && summary == "" {
		return ""
	}
	if branch != "" && summary != "" {
		return fmt.Sprintf("branch %s · %s", branch, summary)
	}
	if branch != "" {
		return "branch " + branch
	}
	return summary
}
