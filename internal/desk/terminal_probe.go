package desk

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultEventPollInterval   = 5 * time.Second
	defaultScreenProbeInterval = 2 * time.Second
	screenProbeTimeout         = 1500 * time.Millisecond
	screenProbeMaxLines        = 14
	screenProbeMaxBytes        = 1600
	screenProbeMaxWorkers      = 4
)

type probedPaneState struct {
	state  State
	status string
}

// EventStreamingBackend is optionally implemented by TerminalBackend drivers
// whose WatchEvents delivers real-time lifecycle and status events. When a
// streaming backend's watcher is active, TerminalCoordinator throttles fallback
// ListPanes polls and skips screen-tail heuristic probes for its panes.
type EventStreamingBackend interface {
	StreamsEvents() bool
}

func isEventStreaming(b TerminalBackend) bool {
	es, ok := b.(EventStreamingBackend)
	return ok && es.StreamsEvents()
}

func (c *TerminalCoordinator) probeNonStreamingPanes(ctx context.Context, native []Member, panes []TerminalPane) {
	if c == nil || len(panes) == 0 {
		return
	}
	nativeByPID := make(map[int]int, len(native))
	for i := range native {
		if native[i].Online() && native[i].PID > 0 {
			nativeByPID[native[i].PID] = i
		}
	}

	type probeJob struct {
		idx     int
		key     string
		paneID  string
		agent   string
		backend TerminalBackend
	}

	now := c.nowFn()
	var jobs []probeJob

	c.mu.Lock()
	for i := range panes {
		p := panes[i]
		if p.PaneID == "" || p.StatusText != "" || p.Outcome != "" {
			continue
		}
		if p.Backend == "" {
			p.Backend = c.defaultBackendName()
			panes[i].Backend = p.Backend
		}
		b := c.byBackend[p.Backend]
		if b == nil || isEventStreaming(b) {
			continue
		}
		if _, matched := matchNativeByPID(p, nativeByPID); matched {
			continue
		}
		key := p.Key()
		if c.hidden[key] && !c.attached[key] {
			continue
		}
		agent, isAgent := c.MatchAgent(p)
		if !isAgent {
			continue
		}
		if last := c.lastProbeAt[key]; !last.IsZero() && now.Sub(last) < c.screenProbeInterval {
			if cached, ok := c.probedState[key]; ok {
				applyProbedState(&panes[i], cached)
			}
			continue
		}
		jobs = append(jobs, probeJob{
			idx:     i,
			key:     key,
			paneID:  p.PaneID,
			agent:   agent,
			backend: b,
		})
	}
	c.mu.Unlock()

	if len(jobs) == 0 {
		return
	}

	type probeRes struct {
		probed probedPaneState
		ok     bool
	}
	results := make([]probeRes, len(jobs))
	sem := make(chan struct{}, screenProbeMaxWorkers)
	var wg sync.WaitGroup
loop:
	for i, job := range jobs {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(slot int, j probeJob) {
			defer wg.Done()
			defer func() { <-sem }()
			probeCtx, cancel := context.WithTimeout(ctx, screenProbeTimeout)
			tail, err := j.backend.Capture(probeCtx, j.paneID, screenProbeMaxLines, screenProbeMaxBytes)
			cancel()
			if err != nil {
				return
			}
			state, status := classifyTerminalTail(j.agent, tail)
			results[slot] = probeRes{
				probed: probedPaneState{state: state, status: status},
				ok:     true,
			}
		}(i, job)
	}
	wg.Wait()

	doneAt := c.nowFn()
	c.mu.Lock()
	for i, job := range jobs {
		r := results[i]
		if r.ok {
			c.probedState[job.key] = r.probed
			c.lastProbeAt[job.key] = doneAt
			applyProbedState(&panes[job.idx], r.probed)
		} else if cached, ok := c.probedState[job.key]; ok {
			applyProbedState(&panes[job.idx], cached)
		}
	}
	c.mu.Unlock()
}

func applyProbedState(p *TerminalPane, probed probedPaneState) {
	switch probed.state {
	case Approval:
		p.State = Approval
		p.StatusText = probed.status
	case Working:
		p.State = Working
		if probed.status != "" && p.StatusText == "" {
			p.StatusText = probed.status
		}
	}
}

// classifyTerminalTail inspects the bottom lines of a visible terminal pane
// for high-confidence approval prompts or active progress indicators.
func classifyTerminalTail(_ string, tail string) (State, string) {
	var lines []string
	for _, raw := range strings.Split(strings.ReplaceAll(tail, "\r\n", "\n"), "\n") {
		s := strings.TrimSpace(raw)
		if s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return Idle, ""
	}
	bottom := lines
	if len(bottom) > 8 {
		bottom = bottom[len(bottom)-8:]
	}
	lowerLines := make([]string, len(bottom))
	for i, l := range bottom {
		lowerLines[i] = strings.ToLower(l)
	}
	joined := strings.Join(lowerLines, "\n")

	// Short-circuit to Working when the bottom 2 lines show an active turn
	// interrupt hint, so scrolled-up approval lines from an already-approved
	// prompt cannot linger as false Approval.
	tail2 := bottom
	tail2Lower := lowerLines
	if len(tail2) > 2 {
		tail2 = tail2[len(tail2)-2:]
		tail2Lower = tail2Lower[len(tail2Lower)-2:]
	}
	if hasActiveInterruptHint(tail2Lower) {
		return Working, extractWorkingStatus(tail2)
	}

	if isApprovalScreenTail(lowerLines, joined) {
		return Approval, extractApprovalStatus(bottom, lowerLines)
	}

	if status, working := detectWorkingScreenTail(tail2, tail2Lower); working {
		return Working, status
	}
	return Idle, ""
}

func hasActiveInterruptHint(lowerLines []string) bool {
	for _, ll := range lowerLines {
		if strings.Contains(ll, "esc to interrupt") ||
			strings.Contains(ll, "ctrl+c to interrupt") ||
			strings.Contains(ll, "ctrl+c to cancel") {
			return true
		}
	}
	return false
}

func isApprovalScreenTail(lowerLines []string, joined string) bool {
	// Require interactive dialog chrome so normal LLM prose or log lines
	// mentioning "proceed" / "approval" never false-trigger Approval.
	if strings.Contains(joined, "press enter to confirm or esc to cancel") {
		return true
	}
	if strings.Contains(joined, "allow once") &&
		(strings.Contains(joined, "allow always") || strings.Contains(joined, "deny") || strings.Contains(joined, "reject")) {
		return true
	}
	if strings.Contains(joined, "yes, proceed") &&
		(strings.Contains(joined, "no, and tell") || strings.Contains(joined, "esc to cancel")) {
		return true
	}
	if strings.Contains(joined, "1. yes") &&
		(strings.Contains(joined, "2. no") || strings.Contains(joined, "2. yes,") ||
			strings.Contains(joined, "don't ask again") || strings.Contains(joined, "esc to cancel")) {
		return true
	}
	hasPromptQuestion := strings.Contains(joined, "do you want to proceed?") ||
		strings.Contains(joined, "do you want to make this edit") ||
		strings.Contains(joined, "do you want to run this") ||
		strings.Contains(joined, "do you want to execute") ||
		strings.Contains(joined, "would you like to run the following command") ||
		strings.Contains(joined, "allow this tool") ||
		strings.Contains(joined, "approve this action")
	hasDialogChoice := strings.Contains(joined, "esc to cancel") ||
		strings.Contains(joined, "enter to confirm") ||
		strings.Contains(joined, "approve and run") ||
		strings.Contains(joined, "don't ask again") ||
		(strings.Contains(joined, "allow") && (strings.Contains(joined, "deny") || strings.Contains(joined, "reject")))
	if hasPromptQuestion && hasDialogChoice {
		return true
	}

	// Interactive confirmation prompt at the very bottom (last 2 lines).
	start := len(lowerLines) - 2
	if start < 0 {
		start = 0
	}
	for _, l := range lowerLines[start:] {
		if !strings.HasSuffix(l, "?") && !strings.HasSuffix(l, ":") && !strings.HasSuffix(l, "]") && !strings.HasSuffix(l, ")") {
			continue
		}
		for _, tok := range []string{"[y/n]", "(y/n)", "[y/n/a]", "[y/n/d]", "(yes/no)"} {
			if strings.Contains(l, tok) {
				return true
			}
		}
	}
	return false
}

func extractApprovalStatus(lines, lowerLines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		ll := lowerLines[i]
		if strings.Contains(ll, "do you want") || strings.Contains(ll, "would you like") ||
			strings.Contains(ll, "allow this tool") || strings.Contains(ll, "approve") ||
			strings.HasSuffix(ll, "?") {
			summary := clipProbeText(lines[i], 56)
			if strings.HasPrefix(strings.ToLower(summary), "waiting:") {
				return summary
			}
			return "waiting: " + summary
		}
	}
	return "waiting: approval"
}

func extractWorkingStatus(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if hasSpinnerRune(lines[i]) || startsWithActivityGlyph(lines[i]) {
			if cleaned := stripInterruptHint(lines[i]); cleaned != "" {
				return clipProbeText(cleaned, 56)
			}
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if cleaned := stripInterruptHint(lines[i]); cleaned != "" {
			return clipProbeText(cleaned, 56)
		}
	}
	return "working"
}

func detectWorkingScreenTail(lines, lowerLines []string) (string, bool) {
	if hasActiveInterruptHint(lowerLines) {
		return extractWorkingStatus(lines), true
	}
	// Without an active interrupt hint, only treat a live Braille spinner on the
	// bottom lines as Working (Claude Code completion summaries like
	// "✻ Brewed for 42s" reuse static glyphs above the idle prompt).
	for i := len(lines) - 1; i >= 0; i-- {
		if hasSpinnerRune(lines[i]) {
			return clipProbeText(stripInterruptHint(lines[i]), 56), true
		}
	}
	return "", false
}

func startsWithActivityGlyph(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	switch r {
	case '✶', '✻', '✽', '✢', '◐', '◓', '◑', '◒', '⏳':
		return true
	default:
		return false
	}
}

func stripInterruptHint(line string) string {
	lower := strings.ToLower(line)
	for _, marker := range []string{"(esc to interrupt", "esc to interrupt", "(ctrl+c to interrupt", "ctrl+c to interrupt", "(ctrl+c to cancel", "ctrl+c to cancel"} {
		if idx := strings.Index(lower, marker); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
			lower = strings.ToLower(line)
		}
	}
	return strings.TrimRight(strings.TrimSpace(line), "·-–—(")
}

func clipProbeText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}
