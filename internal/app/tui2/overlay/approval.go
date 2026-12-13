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
	"github.com/genai-io/tui-go/widget"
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
type Approval struct {
	tui.RenderCache
	req      *perm.PermissionRequest
	options  []approvalOption
	selected int
	onDecide func(ApprovalChoice)
	focused  bool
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

func (a *Approval) Render(ctx tui.RenderContext, width int) tui.Lines {
	inner := a.Cached(ctx, max(1, width-4), func(w int) []string {
		th := ctx.ThemeOrDefault()
		var out []string

		toolName := "Tool"
		if a.req != nil && a.req.ToolName != "" {
			toolName = a.req.ToolName
		}
		header := th.Style().Fg(th.Warning).Bold().Render("Permission Required") +
			th.Fg(th.Dim, "  ·  ") + th.Style().Fg(th.TextBright).Bold().Render(toolName)
		if a.req != nil && a.req.CallerAgent != "" {
			header += th.Fg(th.Dim, " ("+a.req.CallerAgent+")")
		}
		out = append(out, ansi.Truncate(header, w, "…"))

		// Preview the command / file / diff / args cleanly.
		for _, line := range previewPermissionRequest(a.req, w, th) {
			out = append(out, line)
		}

		out = append(out, th.Fg(th.Border, strings.Repeat("─", max(1, w))))
		for i, opt := range a.options {
			prefix := "  "
			if i == a.selected {
				prefix = "▸ "
			}
			line := prefix + opt.label
			if i == a.selected {
				line = th.Style().Fg(th.SelectionFg).Bg(th.SelectionBg).Bold().Render(ansi.PadRight(line, w))
			} else {
				line = th.Fg(th.Text, ansi.Truncate(line, w, "…"))
			}
			out = append(out, line)
		}
		out = append(out, th.Fg(th.Dim, "↑/↓ choose · Enter confirm · Esc reject"))
		return out
	})

	box := widget.NewBox(staticLines(inner.Items), widget.BoxOptions{
		Border: widget.BorderRounded,
		PadX:   1,
	})
	box.SetFocused(a.focused)
	return box.Render(ctx, width)
}

func previewPermissionRequest(req *perm.PermissionRequest, width int, th *theme.Theme) []string {
	if req == nil {
		return nil
	}
	var out []string
	switch {
	case req.BashMeta != nil && req.BashMeta.Command != "":
		cmdLines := strings.Split(strings.TrimSpace(req.BashMeta.Command), "\n")
		limit := min(len(cmdLines), 6)
		for _, l := range cmdLines[:limit] {
			out = append(out, th.Fg(th.Accent, "$ ")+th.Fg(th.TextBright, ansi.Truncate(l, max(1, width-2), "…")))
		}
		if len(cmdLines) > limit {
			out = append(out, th.Fg(th.Dim, fmt.Sprintf("  … +%d more lines", len(cmdLines)-limit)))
		}
	case req.FilePath != "":
		out = append(out, th.Fg(th.Muted, "File: ")+th.Fg(th.TextBright, ansi.Truncate(req.FilePath, max(1, width-6), "…")))
		if req.Description != "" {
			out = append(out, th.Fg(th.Dim, ansi.Truncate(req.Description, width, "…")))
		}
	case req.Description != "":
		for _, l := range ansi.Wrap(th.Fg(th.Text, req.Description), width) {
			out = append(out, l)
		}
	case len(req.Arguments) > 0:
		raw, _ := json.Marshal(req.Arguments)
		out = append(out, th.Fg(th.Muted, ansi.Truncate(string(raw), width, "…")))
	}
	return out
}

type staticLines []string

func (s staticLines) Render(_ tui.RenderContext, width int) tui.Lines {
	return tui.Lines{Items: s, Width: width}
}
