package chat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

// Status holds the metrics rendered on San's bottom status row.
type Status struct {
	OperationMode     setting.OperationMode
	ModeHint          bool // true briefly after startup
	AutoActive        bool
	AutoPending       bool
	ModelName         string
	RouteReason       string
	Thinking          string
	Message           string // transient feedback shown briefly in the status bar (e.g. "Copied 42 chars")
	HasUnreadOutput   bool   // true when streaming while scrolled away from bottom
	ContextTokens     int
	ContextWindow     int
	Cost              llm.CostTotal
	ShowBar           bool
	SubscriptionUsage string // account limits (Copilot / ChatGPT); drops first on narrow screens

	// Autopilot live telemetry rendered alongside the mode badge.
	AutopilotThinking bool
	JudgeApprovals    int64
	JudgeEscalations  int64

	// Compaction & hook telemetry.
	CompactionThreshold int
	Compressions        int
	HookStatusMessage   string

	// Desk worker / host telemetry rendered subtly on the left after the mode badge.
	DeskSelf     string
	DeskOnline   bool
	DeskHold     bool
	DeskWaiting  int
	DeskAutonomy string
	DeskAutoWake bool

	// Voice mode state rendered persistently on the left when enabled.
	VoiceEnabled     bool
	VoiceAvailable   bool
	VoiceSpeak       bool
	VoiceUnavailable string
	VoiceLive        bool
	VoiceLiveOpening bool
	VoiceLiveMode    string
}

type colSpan struct {
	start int
	end   int
}

func (r colSpan) contains(x int) bool {
	return r.end > r.start && x >= r.start && x < r.end
}

// StatusBar renders San's exact bottom status row: left-aligned operation mode
// (empty in default mode once ModeHint expires) and right-aligned priority-
// dropping cluster flush with the cols-1 composer separator above it.
type StatusBar struct {
	tui.Node
	snap                Status
	frame               int
	onDeskAutonomyClick func()
	autonomyBadge       colSpan
}

func NewStatusBar() *StatusBar { return &StatusBar{} }

func (s *StatusBar) AdvanceFrame() {
	s.frame++
	s.Changed()
}

func (s *StatusBar) SetDeskAutonomyClick(fn func()) {
	s.onDeskAutonomyClick = fn
}

func (s *StatusBar) HandleMouse(e term.MouseEvent) tui.MouseResult {
	if e.Type != term.MousePress || e.Button != term.MouseLeft || e.Y != 0 {
		return tui.MouseResult{}
	}
	if s.onDeskAutonomyClick != nil && s.autonomyBadge.contains(e.X) {
		s.onDeskAutonomyClick()
		return tui.MouseResult{Handled: true}
	}
	return tui.MouseResult{}
}

func (s *StatusBar) Update(snap Status) {
	s.snap = snap
	s.Changed()
}

type statusSegment struct {
	text     string
	priority int
}

func (s *StatusBar) Render(ctx tui.RenderContext, width int) []string {
	return s.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		snap := s.snap

		// Use a symmetric 1-col horizontal inset inside the cols-1 composer rules
		// on normal terminals so high-mass footer badges breathe off the left/right
		// bezels (dropping to 0 inset on ultra-narrow terminals < 32 cols).
		inset := 0
		if cols >= 32 {
			inset = 1
		}
		margin := strings.Repeat(" ", inset)
		effectiveW := max(1, cols-1-inset)

		// Left side: operation mode indicator + Desk telemetry.
		// (HookStatusMessage replaces the right-side model segment so the
		// active operation mode on the left is never hidden.)
		deskAuto := sanitizeSingleLine(snap.DeskAutonomy)
		isDeskHost := deskAuto == "manual" || deskAuto == "assist" || deskAuto == "auto"

		var left string
		s.autonomyBadge = colSpan{}
		if isDeskHost {
			switch deskAuto {
			case "auto":
				badge := th.Fg(th.Warning, "⏵⏵ autonomous")
				if snap.DeskAutoWake {
					amberSeq := [6]theme.Color{
						adaptiveHex(th, "#B45309", "#D97706"),
						adaptiveHex(th, "#B45309", "#D97706"),
						adaptiveHex(th, "#F59E0B", "#B45309"),
						adaptiveHex(th, "#FDE68A", "#92400E"),
						adaptiveHex(th, "#FDE68A", "#92400E"),
						adaptiveHex(th, "#F59E0B", "#B45309"),
					}
					badge = th.Fg(breathColor(s.frame, amberSeq), "⏵⏵") + th.Fg(th.Warning, " autonomous")
				}
				left = badge
				if snap.ModeHint {
					left += th.Fg(th.Muted, " (shift+tab to cycle)")
				}
				s.autonomyBadge = colSpan{start: inset, end: inset + ansi.Width(badge)}
			case "assist":
				badge := th.Fg(th.Focus, "⏵ assistant")
				if snap.DeskAutoWake {
					blueSeq := [6]theme.Color{
						adaptiveHex(th, "#2B6CB0", "#3B82F6"),
						adaptiveHex(th, "#2B6CB0", "#3B82F6"),
						adaptiveHex(th, "#60A5FA", "#2563EB"),
						adaptiveHex(th, "#93C5FD", "#1D4ED8"),
						adaptiveHex(th, "#93C5FD", "#1D4ED8"),
						adaptiveHex(th, "#60A5FA", "#2563EB"),
					}
					badge = th.Fg(breathColor(s.frame, blueSeq), "⏵") + th.Fg(th.Focus, " assistant")
				}
				left = badge
				if snap.ModeHint {
					left += th.Fg(th.Muted, " (shift+tab to cycle)")
				}
				s.autonomyBadge = colSpan{start: inset, end: inset + ansi.Width(badge)}
			default:
				if snap.ModeHint {
					left = th.Fg(th.Muted, "manual mode (shift+tab to cycle · / for commands)")
					s.autonomyBadge = colSpan{start: inset, end: inset + ansi.Width("manual mode")}
				}
			}
			if voiceLabel := formatVoiceStatus(snap, th); voiceLabel != "" {
				if left == "" {
					left = voiceLabel
				} else {
					left += th.Fg(th.Dim, "  ") + voiceLabel
				}
			}
		} else {
			modeLabel, modeHint := formatOperationMode(snap, th)
			left = modeLabel
			switch {
			case snap.ModeHint && modeLabel == "":
				left = th.Fg(th.Muted, "default mode (shift+tab to cycle · / for commands)")
			case snap.ModeHint:
				left += modeHint
			}
			if voiceLabel := formatVoiceStatus(snap, th); voiceLabel != "" {
				if left == "" {
					left = voiceLabel
				} else {
					left += th.Fg(th.Dim, "  ") + voiceLabel
				}
			}
			if deskLabel := formatDeskStatus(snap, th); deskLabel != "" {
				if left == "" {
					left = deskLabel
				} else {
					left += th.Fg(th.Dim, "  ") + deskLabel
				}
			}
		}
		if left != "" {
			left = margin + left
		}

		leftW := ansi.Width(left)
		if leftW > effectiveW {
			return []string{ansi.Truncate(left, effectiveW, "…")}
		}

		// Right side: priority-ranked cluster (model always wins).
		rightBudget := effectiveW - leftW
		if leftW > 0 {
			rightBudget -= 2 // minimum 2-column gap between left and right
		} else {
			rightBudget -= inset
		}
		right := renderStatusCluster(snap, rightBudget, th)
		if right == "" {
			if left == "" {
				return []string{" "}
			}
			return []string{left}
		}

		rightW := ansi.Width(right)
		gap := effectiveW - leftW - rightW
		if leftW > 0 {
			gap = max(2, gap)
		} else {
			gap = max(inset, gap)
		}
		return []string{left + strings.Repeat(" ", gap) + right}
	})
}

func renderStatusCluster(snap Status, maxWidth int, th *theme.Theme) string {
	if maxWidth <= 0 {
		return ""
	}
	if snap.ModelName == "" && !snap.AutoActive && snap.HookStatusMessage == "" && snap.Message == "" && !snap.HasUnreadOutput {
		return ""
	}
	sep := th.Fg(th.Dim, " · ")
	sepW := ansi.Width(sep)

	var segs []statusSegment
	appendRouteReason := func() {
		if reasonText, escalated, isFallback := FormatAutoRouteReason(snap.RouteReason); reasonText != "" {
			if snap.AutoActive && !isFallback && !strings.HasPrefix(reasonText, "cached ") {
				return
			}
			clr := th.Dim
			switch {
			case isFallback:
				clr = th.Warning
			case escalated:
				clr = th.Focus
			}
			segs = append(segs, statusSegment{text: th.Fg(clr, reasonText), priority: 7})
		}
	}

	if snap.HookStatusMessage != "" {
		segs = append(segs, statusSegment{text: th.Fg(th.Focus, snap.HookStatusMessage), priority: 1})
	} else if snap.AutoActive {
		if snap.ModelName == "" {
			modelSeg := th.Fg(th.Focus, "◈ auto") + th.Fg(th.Warning, " · unavailable")
			segs = append(segs, statusSegment{text: modelSeg, priority: 1})
		} else if snap.AutoPending {
			segs = append(segs, statusSegment{text: th.Fg(th.Focus, "◈ auto"), priority: 1})
		} else {
			modelSeg := th.Fg(th.Focus, "◈ ") + th.Fg(th.Muted, snap.ModelName)
			if snap.Thinking != "" && snap.Thinking != "off" && snap.Thinking != "none" {
				modelSeg += th.Fg(th.Dim, " ("+snap.Thinking+")")
			}
			segs = append(segs, statusSegment{text: modelSeg, priority: 1})
			appendRouteReason()
		}
	} else if snap.ModelName != "" {
		modelLabel := snap.ModelName
		if snap.Thinking != "" && snap.Thinking != "off" && snap.Thinking != "none" {
			modelLabel += " (" + snap.Thinking + ")"
		}
		segs = append(segs, statusSegment{text: th.Fg(th.Dim, modelLabel), priority: 1})
		appendRouteReason()
	}

	if snap.Message != "" {
		segs = append(segs, statusSegment{text: th.Fg(th.Focus, snap.Message), priority: 2})
	} else if snap.HasUnreadOutput {
		segs = append(segs, statusSegment{text: th.Fg(th.Focus, "↓ New output (End)"), priority: 2})
	}
	if snap.ModelName != "" && !snap.AutoPending {
		segs = append(segs, statusSegment{
			text:     th.Fg(contextRatioColor(snap, th), formatContextRatio(snap.ContextTokens, snap.ContextWindow)),
			priority: 3,
		})
		if snap.ShowBar {
			segs = append(segs, statusSegment{
				text:     renderContextBar(snap.ContextTokens, snap.ContextWindow, th),
				priority: 4,
			})
		}
		if snap.Compressions > 0 {
			clr := th.Dim
			switch {
			case snap.Compressions >= 10:
				clr = th.Error
			case snap.Compressions >= 5:
				clr = th.Warning
			}
			segs = append(segs, statusSegment{
				text:     th.Fg(clr, fmt.Sprintf("compacted ×%d", snap.Compressions)),
				priority: 5,
			})
		}
	}
	if !snap.Cost.IsZero() {
		var parts []string
		for _, m := range snap.Cost.Amounts() {
			sym := "$"
			if m.Currency == llm.CurrencyCNY {
				sym = "¥"
			}
			if m.Amount >= 0.01 {
				parts = append(parts, fmt.Sprintf("%s%.2f", sym, m.Amount))
			} else {
				parts = append(parts, fmt.Sprintf("%s%.4f", sym, m.Amount))
			}
		}
		segs = append(segs, statusSegment{
			text:     th.Fg(th.Dim, strings.Join(parts, " + ")),
			priority: 6,
		})
	}
	if snap.SubscriptionUsage != "" {
		segs = append(segs, statusSegment{
			text:     th.Fg(th.Dim, snap.SubscriptionUsage),
			priority: 8,
		})
	}

	survivors := fitStatusSegments(segs, maxWidth, sepW)
	return strings.Join(survivors, sep)
}

func fitStatusSegments(segs []statusSegment, maxWidth, sepW int) []string {
	if maxWidth <= 0 || len(segs) == 0 {
		return nil
	}
	order := make([]int, len(segs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if segs[a].priority < segs[b].priority {
			return -1
		}
		if segs[a].priority > segs[b].priority {
			return 1
		}
		return 0
	})
	keep := make([]bool, len(segs))
	remaining := maxWidth
	kept := 0
	for _, i := range order {
		need := ansi.Width(segs[i].text)
		if kept > 0 {
			need += sepW
		}
		if need > remaining {
			continue
		}
		keep[i] = true
		remaining -= need
		kept++
	}
	out := make([]string, 0, kept)
	for i, seg := range segs {
		if keep[i] {
			out = append(out, seg.text)
		}
	}
	return out
}

func formatOperationMode(snap Status, th *theme.Theme) (label, hint string) {
	hint = th.Fg(th.Muted, " (shift+tab to cycle)")
	switch snap.OperationMode {
	case setting.ModeAutoAccept:
		return th.Fg(th.Success, "⏵⏵ accept edits"), hint
	case setting.ModeAutoPilot:
		lbl := th.Fg(th.Warning, "⏵⏵ autopilot")
		var details []string
		if snap.AutopilotThinking {
			details = append(details, th.Fg(th.Focus, "thinking…"))
		}
		if snap.JudgeApprovals > 0 {
			details = append(details, th.Fg(th.Dim, fmt.Sprintf("%d approved", snap.JudgeApprovals)))
		}
		if snap.JudgeEscalations > 0 {
			details = append(details, th.Fg(th.Warning, fmt.Sprintf("%d escalated", snap.JudgeEscalations)))
		}
		if len(details) > 0 {
			lbl += th.Fg(th.Dim, " · ") + strings.Join(details, th.Fg(th.Dim, " · "))
		}
		return lbl, hint
	case setting.ModeBypassPermissions:
		return th.Fg(yoloColor(th), "⏵⏵ YOLO"), hint
	default:
		return "", ""
	}
}

func formatVoiceStatus(snap Status, th *theme.Theme) string {
	if snap.VoiceLive {
		label := th.Fg(th.Error, "● ") + th.Fg(th.Focus, "LIVE")
		if mode := sanitizeSingleLine(snap.VoiceLiveMode); mode != "" {
			label += th.Fg(th.Dim, " · ") + th.Fg(th.Muted, mode)
		}
		return label
	}
	if snap.VoiceLiveOpening {
		return th.Fg(th.Warning, "○ ") + th.Fg(th.Muted, "LIVE…")
	}
	if !snap.VoiceEnabled {
		return ""
	}
	if !snap.VoiceAvailable {
		reason := sanitizeSingleLine(snap.VoiceUnavailable)
		if reason == "" {
			reason = "unavailable"
		}
		return th.Fg(th.Warning, "○ ") + th.Fg(th.Dim, "voice ("+reason+")")
	}
	label := th.Fg(th.Focus, "◉ ") + th.Fg(th.Muted, "voice")
	if snap.VoiceSpeak {
		label += th.Fg(th.Dim, " · ") + th.Fg(th.Muted, "speak")
	}
	return label
}

func formatDeskStatus(snap Status, th *theme.Theme) string {
	deskSelf := sanitizeSingleLine(snap.DeskSelf)
	if deskSelf == "" {
		return ""
	}
	glyphColor := th.Dim
	if snap.DeskOnline {
		glyphColor = th.Focus
	}
	parts := []string{th.Fg(glyphColor, "⊞ ") + th.Fg(th.Muted, deskSelf)}
	if snap.DeskHold {
		parts = append(parts, th.Fg(th.Warning, "hold"))
	}
	if snap.DeskWaiting > 0 {
		parts = append(parts, th.Fg(th.Focus, fmt.Sprintf("%d waiting", snap.DeskWaiting)))
	}
	return strings.Join(parts, th.Fg(th.Dim, " · "))
}

func contextRatioColor(snap Status, th *theme.Theme) theme.Color {
	limit := snap.CompactionThreshold
	if limit <= 0 {
		limit = snap.ContextWindow
	}
	if limit <= 0 || snap.ContextTokens <= 0 {
		return th.Dim
	}
	pct := float64(snap.ContextTokens) / float64(limit) * 100
	switch {
	case pct >= 95 || (snap.ContextWindow > 0 && float64(snap.ContextTokens)/float64(snap.ContextWindow)*100 >= 90):
		return th.Error
	case pct >= 80:
		return th.Warning
	default:
		return th.Dim
	}
}

func formatContextRatio(used, limit int) string {
	if limit <= 0 {
		return formatTokens(used) + "/--"
	}
	return formatTokens(used) + "/" + formatTokens(limit)
}

func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func renderContextBar(used, limit int, th *theme.Theme) string {
	const cells = 10
	if limit <= 0 {
		return th.Fg(th.Muted, "["+strings.Repeat("-", cells)+"] --")
	}
	pct := float64(used) / float64(limit) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := min(cells, int(pct/100*cells+0.5))
	bar := "[" + strings.Repeat("█", filled) + strings.Repeat("░", cells-filled) + fmt.Sprintf("] %d%%", int(pct+0.5))
	switch {
	case pct >= 90:
		return th.Style().Fg(th.Error).Bold().Render(bar)
	case pct > 80:
		return th.Fg(th.Error, bar)
	case pct > 50:
		return th.Fg(th.Warning, bar)
	default:
		return th.Fg(th.Success, bar)
	}
}
