package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

var toolSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// ToolStatus represents the lifecycle state of a ToolCall component.
type ToolStatus uint8

const (
	ToolRunning ToolStatus = iota
	ToolAwaitingApproval
	ToolDone
	ToolError
)

// ToolCall renders a single tool execution row with live spinner/elapsed time,
// streaming shell tail preview, settled receipt, and collapsible full body.
// Toggling expanded re-renders in place — including for historical turns.
type ToolCall struct {
	tui.Cache
	id        string
	name      string
	summary   string
	status    ToolStatus
	startedAt time.Time
	duration  time.Duration
	frame     int

	progressTail string
	resultText   string
	expanded     bool
}

func NewToolCall(id, name, rawInput string) *ToolCall {
	return &ToolCall{
		id:        id,
		name:      name,
		summary:   summarizeToolInput(name, rawInput),
		status:    ToolRunning,
		startedAt: time.Now(),
	}
}

func (t *ToolCall) ID() string { return t.id }

func (t *ToolCall) SetAwaitingApproval(waiting bool) {
	if t.status == ToolDone || t.status == ToolError {
		return
	}
	next := ToolRunning
	if waiting {
		next = ToolAwaitingApproval
	}
	if t.status == next {
		return
	}
	t.status = next
	t.Invalidate()
}

func (t *ToolCall) SetProgress(tail string) {
	if t.progressTail == tail {
		return
	}
	t.progressTail = tail
	t.Invalidate()
}

func (t *ToolCall) Tick() {
	if t.status != ToolRunning {
		return
	}
	t.frame = (t.frame + 1) % len(toolSpinnerFrames)
	t.Invalidate()
}

func (t *ToolCall) SetResult(content string, isError bool) {
	t.resultText = content
	t.progressTail = ""
	if isError {
		t.status = ToolError
	} else {
		t.status = ToolDone
	}
	if !t.startedAt.IsZero() && t.duration == 0 {
		t.duration = time.Since(t.startedAt)
	}
	t.Invalidate()
}

func (t *ToolCall) SetExpanded(expanded bool) {
	if t.expanded == expanded {
		return
	}
	t.expanded = expanded
	t.Invalidate()
}

func (t *ToolCall) ToggleExpanded() {
	t.expanded = !t.expanded
	t.Invalidate()
}

func (t *ToolCall) Render(ctx tui.RenderContext, width int) tui.Lines {
	return t.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		var out []string

		// Header line matches San's monochrome hierarchy: Focus spinner while
		// running, dimmed ● once settled (so assistant's own ● stands out),
		// Warning ◆ when waiting on approval, and Error ✗ on failure.
		var icon string
		switch t.status {
		case ToolRunning:
			icon = th.Fg(th.Focus, toolSpinnerFrames[t.frame])
		case ToolAwaitingApproval:
			icon = th.Fg(th.Warning, "◆")
		case ToolDone:
			icon = th.Fg(th.Muted, "●")
		case ToolError:
			icon = th.Fg(th.Error, "✗")
		}

		heading := th.Fg(th.Text, t.name)
		if t.summary != "" {
			heading += " " + th.Fg(th.Muted, t.summary)
		}
		if t.status == ToolRunning && !t.startedAt.IsZero() {
			elapsed := time.Since(t.startedAt)
			if elapsed >= time.Second {
				heading += " " + th.Fg(th.Dim, fmt.Sprintf("(%.1fs)", elapsed.Seconds()))
			}
		} else if t.status == ToolAwaitingApproval {
			heading += " " + th.Fg(th.Warning, "(awaiting approval)")
		} else if t.duration >= 500*time.Millisecond {
			heading += " " + th.Fg(th.Dim, fmt.Sprintf("(%.1fs)", t.duration.Seconds()))
		}
		out = append(out, ansi.Truncate(icon+" "+heading, cols, "…"))

		// Live bash tail while running.
		if t.status == ToolRunning && strings.TrimSpace(t.progressTail) != "" {
			tailLines := strings.Split(strings.TrimRight(t.progressTail, "\n"), "\n")
			if len(tailLines) > 4 {
				tailLines = tailLines[len(tailLines)-4:]
			}
			innerW := max(1, cols-4)
			for _, l := range tailLines {
				out = append(out, "  "+th.Fg(th.Border, "│ ")+th.Fg(th.Dim, ansi.Truncate(l, innerW, "…")))
			}
		}

		// Settled result summary or expanded full body.
		if t.status == ToolDone || t.status == ToolError {
			trimmed := strings.TrimSpace(t.resultText)
			if trimmed == "" {
				return out
			}
			rawLines := strings.Split(trimmed, "\n")
			if !t.expanded {
				preview := firstNonEmptyLine(rawLines)
				if len(rawLines) > 1 {
					preview = fmt.Sprintf("%s  (+%d lines · Ctrl+O to expand)", ansi.Truncate(preview, max(1, cols-36), "…"), len(rawLines)-1)
				}
				mark := th.Fg(th.Muted, "⎿ ")
				color := th.Muted
				if t.status == ToolError {
					mark = th.Fg(th.Error, "✗ ")
					color = th.Error
				}
				out = append(out, "  "+mark+th.Fg(color, ansi.Truncate(preview, max(1, cols-4), "…")))
			} else {
				innerW := max(1, cols-4)
				limit := min(len(rawLines), 60)
				for _, l := range rawLines[:limit] {
					styled := styleResultLine(l, th, t.status == ToolError)
					out = append(out, "  "+th.Fg(th.Border, "│ ")+ansi.Truncate(styled, innerW, "…"))
				}
				if len(rawLines) > limit {
					out = append(out, "  "+th.Fg(th.Dim, fmt.Sprintf("  … %d more lines", len(rawLines)-limit)))
				}
			}
		}
		return out
	})
}

func styleResultLine(line string, th *theme.Theme, isErr bool) string {
	if isErr {
		return th.Fg(th.Error, line)
	}
	if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
		return th.Fg(th.Success, line)
	}
	if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
		return th.Fg(th.Error, line)
	}
	if strings.HasPrefix(line, "@@") {
		return th.Fg(th.Accent, line)
	}
	return th.Fg(th.Muted, line)
}

func firstNonEmptyLine(lines []string) string {
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}

func summarizeToolInput(name, rawJSON string) string {
	if strings.TrimSpace(rawJSON) == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &m); err != nil {
		return ansi.Truncate(strings.TrimSpace(rawJSON), 60, "…")
	}
	for _, key := range []string{"command", "file_path", "path", "pattern", "url", "query", "description", "skill"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			oneLine := strings.Join(strings.Fields(v), " ")
			return ansi.Truncate(oneLine, 72, "…")
		}
	}
	return ""
}
