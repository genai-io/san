// Package overlay provides floating modal and picker components mounted onto
// tui.Engine via ShowOverlay.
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

// ApprovalChoice is the user's decision in an Approval overlay.
type ApprovalChoice uint8

const (
	ApprovalAllowOnce ApprovalChoice = iota
	ApprovalAllowAlways
	ApprovalReject
)

type approvalOption struct {
	choice ApprovalChoice
	label  string
	hotkey rune
}

// Approval presents a tool permission request anchored above the bottom dock
// so the assistant's preceding rationale remains visible above the modal.
// Supports expanding & scrolling long commands/diffs (v/Tab, PgUp/PgDn) so the
// user never has to approve a truncated command blindly.
type Approval struct {
	tui.Cache
	req            *perm.PermissionRequest
	options        []approvalOption
	selected       int
	expanded       bool
	previewScroll  int
	totalPreview   int
	firstOptionRow int
	onDecide       func(ApprovalChoice)
	focused        bool
}

func NewApproval(req *perm.PermissionRequest, onDecide func(ApprovalChoice)) *Approval {
	opts := []approvalOption{
		{choice: ApprovalAllowOnce, label: "Allow once (y)", hotkey: 'y'},
	}
	if req != nil && !req.OnceOnly && len(req.AllowRules) > 0 {
		opts = append(opts, approvalOption{choice: ApprovalAllowAlways, label: "Always allow for session (a)", hotkey: 'a'})
	}
	opts = append(opts, approvalOption{choice: ApprovalReject, label: "Reject (n / Esc)", hotkey: 'n'})
	return &Approval{
		req:      req,
		options:  opts,
		onDecide: onDecide,
	}
}

func (a *Approval) Focused() bool     { return a.focused }
func (a *Approval) SetFocused(f bool) { a.focused = f; a.Invalidate() }

func (a *Approval) HandleKey(k term.KeyEvent) tui.KeyResult {
	switch k.Code {
	case term.KeyUp:
		a.selected = (a.selected - 1 + len(a.options)) % len(a.options)
		a.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyDown:
		a.selected = (a.selected + 1) % len(a.options)
		a.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyTab:
		a.expanded = !a.expanded
		a.previewScroll = 0
		a.Invalidate()
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyPgUp:
		if a.expanded && a.previewScroll > 0 {
			a.previewScroll = max(0, a.previewScroll-6)
			a.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyPgDown:
		if a.expanded && a.previewScroll+1 < a.totalPreview {
			a.previewScroll = min(max(0, a.totalPreview-1), a.previewScroll+6)
			a.Invalidate()
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEnter:
		if a.onDecide != nil {
			a.onDecide(a.options[a.selected].choice)
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyEscape:
		if a.onDecide != nil {
			a.onDecide(ApprovalReject)
		}
		return tui.KeyResult{Handled: true, Render: true}
	case term.KeyRune:
		if !k.Mod.Has(term.ModCtrl) && !k.Mod.Has(term.ModAlt) {
			if k.Rune == 'v' {
				a.expanded = !a.expanded
				a.previewScroll = 0
				a.Invalidate()
				return tui.KeyResult{Handled: true, Render: true}
			}
			for _, opt := range a.options {
				if opt.hotkey == k.Rune {
					if a.onDecide != nil {
						a.onDecide(opt.choice)
					}
					return tui.KeyResult{Handled: true, Render: true}
				}
			}
		}
	}
	return tui.KeyResult{Handled: true}
}

func (a *Approval) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type == term.MouseWheel && a.expanded && a.totalPreview > 0 {
		a.previewScroll = max(0, min(max(0, a.totalPreview-1), a.previewScroll+e.WheelDelta))
		a.Invalidate()
		return tui.MouseResult{Handled: true, Render: true}
	}
	if e.Type == term.MousePress && e.Button == term.MouseLeft {
		idx := e.Y - a.firstOptionRow
		if idx >= 0 && idx < len(a.options) {
			if a.selected == idx && a.onDecide != nil {
				a.onDecide(a.options[idx].choice)
			} else {
				a.selected = idx
				a.Invalidate()
			}
			return tui.MouseResult{Handled: true, Render: true}
		}
	}
	return tui.MouseResult{Handled: true}
}

func (a *Approval) Render(ctx tui.RenderContext, width int) tui.Lines {
	return a.Cache.Render(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		inner := max(1, cols-4)
		rule := th.Style().Fg(th.Border).Faint().Render(strings.Repeat("─", max(1, cols-1)))
		var out []string

		out = append(out, rule)
		toolName := "Tool"
		if a.req != nil && a.req.ToolName != "" {
			toolName = a.req.ToolName
		}
		header := th.Style().Fg(th.TextBright).Bold().Render("Allow " + toolName + "?")
		if a.req != nil && a.req.CallerAgent != "" {
			header += th.Fg(th.Muted, "  ("+a.req.CallerAgent+")")
		}
		out = append(out, "  "+ansi.Truncate(header, inner, "…"))

		// Preview the command / file / diff / args with safe expansion for long payloads.
		allPreview := previewPermissionRequest(a.req, inner, th)
		a.totalPreview = len(allPreview)
		truncated := false
		maxRows := 6
		if a.expanded {
			maxRows = max(6, min(18, ctx.Viewport.Height/2))
		}
		start := 0
		if a.expanded && len(allPreview) > maxRows {
			start = min(a.previewScroll, max(0, len(allPreview)-maxRows))
		}
		end := min(len(allPreview), start+maxRows)
		if end < len(allPreview) || start > 0 {
			truncated = true
		}
		for _, line := range allPreview[start:end] {
			out = append(out, "  "+line)
		}
		if truncated {
			hint := fmt.Sprintf("  … +%d more lines (press v to view full)", len(allPreview)-end)
			if a.expanded {
				hint = fmt.Sprintf("  showing lines %d–%d of %d (PgUp/PgDn scroll · v collapse)", start+1, end, len(allPreview))
			}
			out = append(out, "  "+th.Fg(th.Dim, hint))
		}

		out = append(out, "")
		a.firstOptionRow = len(out)
		for i, opt := range a.options {
			if i == a.selected {
				prefix := th.Style().Fg(th.Focus).Bold().Render("▸ ")
				out = append(out, "  "+prefix+th.Style().Fg(th.TextBright).Bold().Render(opt.label))
			} else {
				out = append(out, "    "+th.Fg(th.Text, opt.label))
			}
		}
		out = append(out, "")
		hints := "↑/↓ choose · Enter confirm · Esc reject"
		if len(allPreview) > 6 {
			hints = "↑/↓ choose · Enter confirm · v full command · Esc reject"
		}
		out = append(out, "  "+th.Fg(th.Muted, hints))
		out = append(out, rule)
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
	case req.FilePath != "":
		out = append(out, th.Fg(th.Muted, "File: ")+th.Fg(th.TextBright, ansi.Truncate(req.FilePath, max(1, width-6), "…")))
		if req.Description != "" {
			for _, l := range ansi.Wrap(th.Fg(th.Dim, req.Description), width) {
				out = append(out, l)
			}
		}
	case req.Description != "":
		for _, l := range ansi.Wrap(th.Fg(th.Text, req.Description), width) {
			out = append(out, l)
		}
	case len(req.Arguments) > 0:
		raw, _ := json.MarshalIndent(req.Arguments, "", "  ")
		for _, l := range strings.Split(string(raw), "\n") {
			out = append(out, th.Fg(th.Muted, ansi.Truncate(l, width, "…")))
		}
	}
	return out
}
