// Package overlay provides floating modal and docked turn-prompt components
// rendered by tui.
package overlay

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// ApprovalChoice is the user's decision in an Approval prompt.
type ApprovalChoice uint8

const (
	ApprovalAllowOnce ApprovalChoice = iota
	ApprovalAllowAlways
	ApprovalAllowProject
	ApprovalReject
)

type approvalOption struct {
	choice ApprovalChoice
	label  string
	hotkey rune
}

// Approval presents a tool permission request docked cleanly in place of the
// composer (between the dock's single top and bottom separators) so the
// assistant's rationale above stays fully visible and scrollable. Supports
// expanding & scrolling long commands/diffs (v/Tab, PgUp/PgDn, mouse wheel).
type Approval struct {
	tui.Node
	req            *perm.PermissionRequest
	options        []approvalOption
	selected       int
	expanded       bool
	previewScroll  int
	totalPreview   int
	firstOptionRow int
	pendingCount   int
	confirmChoice  *ApprovalChoice // armed 2-step confirmation for broad persistent grants
	onDecide       func(ApprovalChoice)
	focused        bool
}

func NewApproval(req *perm.PermissionRequest, onDecide func(ApprovalChoice)) *Approval {
	opts := []approvalOption{
		{choice: ApprovalAllowOnce, label: "Allow once (y)", hotkey: 'y'},
	}
	if req != nil && !req.OnceOnly {
		opts = append(opts, approvalOption{choice: ApprovalAllowAlways, label: "Allow for session (a)", hotkey: 'a'})
		if len(req.AllowRules) > 0 {
			opts = append(opts, approvalOption{
				choice: ApprovalAllowProject,
				label:  fmt.Sprintf("Always allow in project (%s) (p)", strings.Join(req.AllowRules, ", ")),
				hotkey: 'p',
			})
		}
	}
	opts = append(opts, approvalOption{choice: ApprovalReject, label: "Reject (n / Esc)", hotkey: 'n'})
	return &Approval{
		req:      req,
		options:  opts,
		onDecide: onDecide,
	}
}

// SetPendingCount sets the total queued prompt count for the "1 of N pending" header badge.
func (a *Approval) SetPendingCount(n int) {
	if a.pendingCount == n {
		return
	}
	a.pendingCount = n
	a.Changed()
}

func (a *Approval) needsBroadConfirm(choice ApprovalChoice) bool {
	if choice != ApprovalAllowProject || a.req == nil {
		return false
	}
	for _, rule := range a.req.AllowRules {
		if strings.Contains(rule, "*") || !strings.Contains(rule, "(") {
			return true
		}
	}
	return false
}

func (a *Approval) commitChoice(choice ApprovalChoice) bool {
	if a.needsBroadConfirm(choice) {
		if a.confirmChoice == nil || *a.confirmChoice != choice {
			c := choice
			a.confirmChoice = &c
			a.Changed()
			return true
		}
	}
	a.confirmChoice = nil
	if a.onDecide != nil {
		a.onDecide(choice)
	}
	return true
}

func (a *Approval) Focused() bool     { return a.focused }
func (a *Approval) SetFocused(f bool) { a.focused = f; a.Changed() }

// PromptSummary returns a compact, single-line description of what this
// approval prompt is waiting on (safe for System 1 live context).
func (a *Approval) PromptSummary() string {
	if a == nil || a.req == nil {
		return "awaiting tool approval"
	}
	name := strings.TrimSpace(a.req.ToolName)
	if name == "" {
		name = "tool"
	}
	detail := ""
	switch {
	case a.req.BashMeta != nil && strings.TrimSpace(a.req.BashMeta.Command) != "":
		detail = strings.TrimSpace(a.req.BashMeta.Command)
	case strings.TrimSpace(a.req.FilePath) != "":
		detail = strings.TrimSpace(a.req.FilePath)
	case strings.TrimSpace(a.req.Description) != "":
		detail = strings.TrimSpace(a.req.Description)
	}
	prefix := "awaiting approval for " + name
	if caller := strings.TrimSpace(a.req.CallerAgent); caller != "" {
		prefix += " (" + caller + ")"
	}
	if detail != "" {
		return prefix + ": " + detail
	}
	return prefix
}

func (a *Approval) HandleKey(k term.KeyEvent) bool {
	switch k.Code {
	case term.KeyUp:
		a.selected = (a.selected - 1 + len(a.options)) % len(a.options)
		a.confirmChoice = nil
		a.Changed()
		return true
	case term.KeyDown:
		a.selected = (a.selected + 1) % len(a.options)
		a.confirmChoice = nil
		a.Changed()
		return true
	case term.KeyTab:
		a.expanded = !a.expanded
		a.previewScroll = 0
		a.Changed()
		return true
	case term.KeyPgUp:
		if a.expanded && a.previewScroll > 0 {
			a.previewScroll = max(0, a.previewScroll-6)
			a.Changed()
		}
		return true
	case term.KeyPgDown:
		if a.expanded && a.previewScroll+1 < a.totalPreview {
			a.previewScroll = min(max(0, a.totalPreview-1), a.previewScroll+6)
			a.Changed()
		}
		return true
	case term.KeyEnter:
		return a.commitChoice(a.options[a.selected].choice)
	case term.KeyEscape:
		if a.confirmChoice != nil {
			a.confirmChoice = nil
			a.Changed()
			return true
		}
		if a.onDecide != nil {
			a.onDecide(ApprovalReject)
		}
		return true
	case term.KeyRune:
		if k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			switch k.Rune {
			case 'c':
				if a.onDecide != nil {
					a.onDecide(ApprovalReject)
				}
				return true
			case 'o':
				a.expanded = !a.expanded
				a.previewScroll = 0
				a.Changed()
				return true
			}
		}
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if k.Rune == 'v' {
				a.expanded = !a.expanded
				a.previewScroll = 0
				a.Changed()
				return true
			}
			if k.Rune >= '1' && k.Rune <= '9' {
				idx := int(k.Rune - '1')
				if idx < len(a.options) {
					a.selected = idx
					return a.commitChoice(a.options[idx].choice)
				}
			}
			for i, opt := range a.options {
				if opt.hotkey == k.Rune {
					a.selected = i
					return a.commitChoice(opt.choice)
				}
			}
		}
	}
	return true
}

func (a *Approval) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel && a.expanded && a.totalPreview > 0 {
		a.previewScroll = max(0, min(max(0, a.totalPreview-1), a.previewScroll+e.WheelDelta))
		a.Changed()
		return tui.MouseResult{Handled: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		idx := e.Y - a.firstOptionRow
		if idx >= 0 && idx < len(a.options) {
			if a.selected == idx && a.onDecide != nil {
				a.onDecide(a.options[idx].choice)
			} else {
				a.selected = idx
				a.Changed()
			}
			return tui.MouseResult{Handled: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (a *Approval) Render(ctx tui.RenderContext, width int) []string {
	return a.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		const gutterX = 2
		contentW := max(1, cols-gutterX*2)

		toolName := "Tool"
		if a.req != nil && a.req.ToolName != "" {
			toolName = a.req.ToolName
		}

		var out []string
		out = append(out, "") // clean top breathing row below the dock's top separator

		header := th.Fg(th.Warning, "⚠ ") + th.Style().Fg(th.TextBright).Bold().Render("Allow "+toolName+"?")
		if a.req != nil && a.req.CallerAgent != "" {
			header += th.Style().Fg(th.Muted).Italic().Render("   " + a.req.CallerAgent)
		}
		if a.pendingCount > 1 {
			header += th.Fg(th.Accent, fmt.Sprintf("   1 of %d pending", a.pendingCount))
		}
		out = append(out, "  "+ansi.Truncate(header, contentW, "…"))

		// Preview the command / file / diff / args with safe expansion for long payloads.
		allPreview := previewPermissionRequest(a.req, max(1, contentW-2), th)
		a.totalPreview = len(allPreview)
		truncated := false
		maxRows := 6
		if a.expanded {
			maxRows = max(6, min(14, ctx.Viewport.Height/2))
		}
		start := 0
		if a.expanded && len(allPreview) > maxRows {
			start = min(a.previewScroll, max(0, len(allPreview)-maxRows))
		}
		end := min(len(allPreview), start+maxRows)
		if end < len(allPreview) || start > 0 {
			truncated = true
		}
		if len(allPreview) > 0 {
			out = append(out, "")
			for _, line := range allPreview[start:end] {
				out = append(out, "    "+line)
			}
			if truncated {
				hint := fmt.Sprintf("… +%d more lines (press v to view full)", len(allPreview)-end)
				if a.expanded {
					hint = fmt.Sprintf("showing lines %d–%d of %d (PgUp/PgDn scroll · v collapse)", start+1, end, len(allPreview))
				}
				out = append(out, "    "+th.Fg(th.Dim, hint))
			}
		}

		out = append(out, "")
		a.firstOptionRow = len(out)
		for i, opt := range a.options {
			label := fmt.Sprintf("%d. %s", i+1, opt.label)
			if i == a.selected {
				out = append(out, "  "+th.Fg(th.Focus, "▎ ")+th.Style().Fg(th.TextBright).Bold().Render(label))
			} else {
				out = append(out, "    "+th.Fg(th.Text, label))
			}
		}

		out = append(out, "")
		hints := "↑/↓ choose · 1-4 quick pick · Enter confirm · Esc reject"
		if a.confirmChoice != nil {
			out = append(out, "  "+th.Fg(th.Warning, "Confirm broad project-wide allow rule? Press Enter again to persist, or Esc to cancel."))
		} else if len(allPreview) > 6 {
			hints = "↑/↓ choose · Enter confirm · v full preview · Esc reject"
		}
		out = append(out, "  "+th.Fg(th.Muted, ansi.Truncate(hints, contentW, "…")))
		out = append(out, "")
		return out
	})
}

func previewPermissionRequest(req *perm.PermissionRequest, width int, th *theme.Theme) []string {
	if req == nil {
		return nil
	}
	var out []string
	switch {
	case req.BashMeta != nil && req.BashMeta.Command != "":
		for _, l := range strings.Split(strings.TrimSpace(req.BashMeta.Command), "\n") {
			for i, wl := range ansi.Wrap(l, max(1, width-2)) {
				if i == 0 {
					out = append(out, th.Fg(th.Accent, "$ ")+th.Fg(th.TextBright, wl))
				} else {
					out = append(out, "  "+th.Fg(th.TextBright, wl))
				}
			}
		}
	case req.DiffMeta != nil:
		if req.FilePath != "" {
			header := th.Fg(th.Muted, "File: ") + th.Fg(th.TextBright, ansi.Truncate(req.FilePath, max(1, width-20), "…"))
			if req.DiffMeta.AddedCount > 0 || req.DiffMeta.RemovedCount > 0 {
				header += " " + th.Fg(th.Success, fmt.Sprintf("+%d", req.DiffMeta.AddedCount)) + " " + th.Fg(th.Error, fmt.Sprintf("-%d", req.DiffMeta.RemovedCount))
			}
			out = append(out, header)
		}
		if len(req.DiffMeta.Lines) > 0 {
			for _, dl := range req.DiffMeta.Lines {
				switch dl.Type {
				case perm.DiffLineAdded:
					out = append(out, th.Fg(th.Success, ansi.Truncate("+ "+dl.Content, width, "…")))
				case perm.DiffLineRemoved:
					out = append(out, th.Fg(th.Error, ansi.Truncate("- "+dl.Content, width, "…")))
				case perm.DiffLineHunk:
					out = append(out, th.Fg(th.Accent, ansi.Truncate(dl.Content, width, "…")))
				case perm.DiffLineNoNewline:
					continue
				default:
					out = append(out, th.Fg(th.Dim, ansi.Truncate("  "+dl.Content, width, "…")))
				}
			}
		} else if req.DiffMeta.UnifiedDiff != "" {
			for _, l := range strings.Split(strings.TrimRight(req.DiffMeta.UnifiedDiff, "\n"), "\n") {
				switch {
				case strings.HasPrefix(l, "+"):
					out = append(out, th.Fg(th.Success, ansi.Truncate(l, width, "…")))
				case strings.HasPrefix(l, "-"):
					out = append(out, th.Fg(th.Error, ansi.Truncate(l, width, "…")))
				case strings.HasPrefix(l, "@@"):
					out = append(out, th.Fg(th.Accent, ansi.Truncate(l, width, "…")))
				default:
					out = append(out, th.Fg(th.Dim, ansi.Truncate(l, width, "…")))
				}
			}
		} else if req.Description != "" {
			out = append(out, wrapStyled(req.Description, width, func(s string) string { return th.Fg(th.Dim, s) })...)
		}
	case req.SkillMeta != nil:
		label := "/" + req.SkillMeta.SkillName
		if req.SkillMeta.Args != "" {
			label += " " + req.SkillMeta.Args
		}
		out = append(out, th.Fg(th.Accent, "Skill: ")+th.Fg(th.TextBright, ansi.Truncate(label, max(1, width-7), "…")))
		if req.SkillMeta.Description != "" {
			out = append(out, wrapStyled(req.SkillMeta.Description, width, func(s string) string { return th.Fg(th.Dim, s) })...)
		}
	case req.AgentMeta != nil:
		label := req.AgentMeta.AgentName
		if req.AgentMeta.Background {
			label += " · background"
		}
		if req.AgentMeta.Model != "" {
			label += " · " + req.AgentMeta.Model
		}
		out = append(out, th.Fg(th.Accent, "Agent: ")+th.Fg(th.TextBright, ansi.Truncate(label, max(1, width-7), "…")))
		if req.AgentMeta.Description != "" {
			out = append(out, wrapStyled(req.AgentMeta.Description, width, func(s string) string { return th.Fg(th.Dim, s) })...)
		}
	case req.FilePath != "":
		out = append(out, th.Fg(th.Muted, "File: ")+th.Fg(th.TextBright, ansi.Truncate(req.FilePath, max(1, width-6), "…")))
		if req.Description != "" {
			out = append(out, wrapStyled(req.Description, width, func(s string) string { return th.Fg(th.Dim, s) })...)
		}
	case req.Description != "":
		out = append(out, wrapStyled(req.Description, width, func(s string) string { return th.Fg(th.Text, s) })...)
	case len(req.Arguments) > 0:
		raw, _ := json.MarshalIndent(req.Arguments, "", "  ")
		for _, l := range strings.Split(string(raw), "\n") {
			out = append(out, th.Fg(th.Muted, ansi.Truncate(l, width, "…")))
		}
	}
	return out
}
