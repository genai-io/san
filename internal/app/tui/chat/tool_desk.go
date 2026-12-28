package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type DeskInspectSession struct {
	Name        string
	Role        string
	Group       string
	Branch      string
	Cwd         string
	Mode        string
	Model       string
	State       desk.State
	LastOutcome desk.Outcome
	StatusText  string
	LiveTool    string
	LiveDetail  string
	Recap       string
	LastPrompt  string
	EditedFiles int
	HasConflict bool
	Online      bool
	StateSince  time.Time
}

type DeskInspectListDetails struct {
	Sessions     []DeskInspectSession
	OfflineCount int
	Overlaps     []desk.FileOverlap
	Handoffs     []string
}

type DeskInspectOneDetails struct {
	Session DeskInspectSession
	Tail    string
}

type deskToolHit struct {
	top, bottom int
	member      string
}

func isDeskToolName(name string) bool {
	switch name {
	case "SessionInspect", "SessionSend", "SessionControl", "SessionHandoff":
		return true
	default:
		return false
	}
}

func (t *ToolCall) handleDeskCardClick(e tui.MouseEvent) bool {
	if e.Y < 0 || e.Y >= e.Height-1 {
		return false
	}
	if e.Y < max(1, t.headerRows) {
		if t.foldable {
			t.SetExpanded(!t.expanded)
			return true
		}
		return false
	}
	for _, h := range t.deskHits {
		if e.Y >= h.top && e.Y <= h.bottom && h.member != "" {
			if t.onDeskOpen != nil {
				t.onDeskOpen(h.member)
				return true
			}
			if t.foldable {
				t.SetExpanded(!t.expanded)
				return true
			}
			return false
		}
	}
	if t.foldable && !t.expanded {
		t.SetExpanded(true)
		return true
	}
	return false
}

func (t *ToolCall) renderDeskToolCard(th *theme.Theme, cols int) []string {
	t.deskHits = t.deskHits[:0]
	if cols <= 0 {
		cols = 80
	}
	switch t.call.Name {
	case "SessionInspect":
		return t.renderSessionInspectCard(th, cols)
	default:
		return t.renderDeskActionCard(th, cols)
	}
}

func (t *ToolCall) renderSessionInspectCard(th *theme.Theme, cols int) []string {
	effW := max(1, cols-1)
	header := t.renderDeskToolHeader(th, effW)
	t.headerRows = 1

	if t.resultData == nil {
		return []string{header}
	}
	if t.resultData.IsError {
		errText := sanitizeSingleLine(t.resultData.Content)
		if errText == "" {
			errText = "inspect failed"
		}
		return []string{header, "  " + th.Fg(th.Error, "└ "+ansi.Truncate(errText, max(1, effW-4), "…"))}
	}

	switch det := t.resultData.Details.(type) {
	case DeskInspectListDetails:
		return t.renderSessionInspectList(th, header, det, cols)
	case *DeskInspectListDetails:
		if det != nil {
			return t.renderSessionInspectList(th, header, *det, cols)
		}
	case DeskInspectOneDetails:
		return t.renderSessionInspectOne(th, header, det, cols)
	case *DeskInspectOneDetails:
		if det != nil {
			return t.renderSessionInspectOne(th, header, *det, cols)
		}
	}

	// Replay fallback when structured Details are not present (e.g. resumed session).
	if target := parseSessionInspectTarget(t.call.Input); target != "" {
		det := parseDeskInspectOneFallback(target, t.resultData.Content)
		return t.renderSessionInspectOne(th, header, det, cols)
	}
	det := parseDeskInspectListFallback(t.resultData.Content)
	if len(det.Sessions) > 0 || det.OfflineCount > 0 || len(det.Overlaps) > 0 || len(det.Handoffs) > 0 {
		return t.renderSessionInspectList(th, header, det, cols)
	}
	return t.renderDeskActionCard(th, cols)
}

func (t *ToolCall) renderSessionInspectList(th *theme.Theme, header string, det DeskInspectListDetails, cols int) []string {
	cardInset := 2
	if cols < 48 {
		cardInset = 1
	}
	if cols < 24 {
		cardInset = 0
	}
	cardW := max(1, cols-cardInset*2)
	cardPad := strings.Repeat(" ", cardInset)
	now := t.currentTime()

	hasCollapsed := false
	for _, s := range det.Sessions {
		if !deskSessionIsHighSignal(s) {
			hasCollapsed = true
			break
		}
	}
	t.foldable = hasCollapsed

	rows := []string{header}
	if len(det.Sessions) == 0 {
		msg := "No active sessions attached"
		if det.OfflineCount > 0 {
			msg = fmt.Sprintf("No active sessions (%d offline)", det.OfflineCount)
		}
		rows = append(rows, "  "+th.Fg(th.Muted, ansi.Truncate("└ "+msg, max(1, cols-3), "…")))
		return rows
	}

	foldedCount := 0
	prevExpanded := false
	for i, s := range det.Sessions {
		highSignal := t.expanded || deskSessionIsHighSignal(s)
		startY := len(rows)
		if highSignal {
			if i > 0 {
				rows = append(rows, "")
				startY = len(rows)
			}
			cardLines := renderInlineSessionCard(th, s, cardW, now)
			for _, cl := range cardLines {
				rows = append(rows, cardPad+cl)
			}
			prevExpanded = true
		} else {
			if prevExpanded {
				rows = append(rows, "")
				startY = len(rows)
			}
			foldedCount++
			rows = append(rows, cardPad+renderFoldedSessionLine(th, s, cardW, now))
			prevExpanded = false
		}
		t.deskHits = append(t.deskHits, deskToolHit{
			top:    startY,
			bottom: len(rows) - 1,
			member: s.Name,
		})
	}

	var notes []string
	for _, ov := range det.Overlaps {
		notes = append(notes, th.Fg(th.Warning, "! overlap: ")+th.Fg(th.Text, compactBoardPath(ov.Path))+th.Fg(th.Dim, " ("+sanitizeSingleLine(strings.Join(ov.Members, ", "))+")"))
	}
	for _, h := range det.Handoffs {
		notes = append(notes, th.Fg(th.Dim, "→ "+sanitizeSingleLine(h)))
	}
	var metaParts []string
	if foldedCount > 0 && !t.expanded {
		metaParts = append(metaParts, fmt.Sprintf("%d folded · ctrl+e to expand", foldedCount))
	}
	if det.OfflineCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d offline", det.OfflineCount))
	}
	if len(metaParts) > 0 {
		notes = append(notes, th.Fg(th.Dim, strings.Join(metaParts, " · ")))
	}
	for i, note := range notes {
		glyph := "│ "
		if i == len(notes)-1 {
			glyph = "└ "
		}
		rows = append(rows, "  "+th.Fg(th.Border, glyph)+ansi.Truncate(note, max(1, cols-5), "…"))
	}
	return rows
}

func (t *ToolCall) renderSessionInspectOne(th *theme.Theme, header string, det DeskInspectOneDetails, cols int) []string {
	cardInset := 2
	if cols < 48 {
		cardInset = 1
	}
	if cols < 24 {
		cardInset = 0
	}
	cardW := max(1, cols-cardInset*2)
	cardPad := strings.Repeat(" ", cardInset)
	now := t.currentTime()

	tailLines := cleanInspectTailLines(det.Tail)
	const collapsedTailMax = 3
	omitted := 0
	shownTail := tailLines
	if !t.expanded && len(tailLines) > collapsedTailMax {
		omitted = len(tailLines) - collapsedTailMax
		shownTail = tailLines[len(tailLines)-collapsedTailMax:]
	}
	t.foldable = len(tailLines) > collapsedTailMax

	rows := []string{header}
	startY := len(rows)
	for _, cl := range renderInlineSessionCard(th, det.Session, cardW, now) {
		rows = append(rows, cardPad+cl)
	}
	t.deskHits = append(t.deskHits, deskToolHit{
		top:    startY,
		bottom: len(rows) - 1,
		member: det.Session.Name,
	})

	outRoom := max(1, cols-6)
	railItems := make([]string, 0, len(shownTail)+1)
	if omitted > 0 {
		unit := "lines"
		if omitted == 1 {
			unit = "line"
		}
		railItems = append(railItems, th.Fg(th.Dim, fmt.Sprintf("▸ %d earlier %s · click header or ctrl+e to expand", omitted, unit)))
	}
	for _, line := range shownTail {
		styled := th.Fg(th.Muted, ansi.Truncate(line, outRoom, "…"))
		switch {
		case strings.HasPrefix(line, "Tool error:"):
			styled = th.Fg(th.Error, ansi.Truncate(line, outRoom, "…"))
		case strings.HasPrefix(line, "User:"):
			styled = th.Fg(th.Text, ansi.Truncate(line, outRoom, "…"))
		case strings.HasPrefix(line, "Assistant:"):
			styled = th.Fg(th.Muted, ansi.Truncate(line, outRoom, "…"))
		}
		railItems = append(railItems, styled)
	}
	for i, item := range railItems {
		glyph := "│ "
		if i == len(railItems)-1 {
			glyph = "└ "
		}
		rows = append(rows, "  "+th.Fg(th.Border, glyph)+item)
	}
	return rows
}

func (t *ToolCall) renderDeskActionCard(th *theme.Theme, cols int) []string {
	effW := max(1, cols-1)
	header := t.renderDeskToolHeader(th, effW)
	t.headerRows = 1
	if t.resultData == nil {
		return []string{header}
	}
	lines := cleanInspectTailLines(t.resultData.Content)
	if len(lines) == 0 {
		return []string{header}
	}
	const maxCollapsed = 3
	shown := lines
	omitted := 0
	if !t.expanded && len(lines) > maxCollapsed {
		shown = lines[:maxCollapsed]
		omitted = len(lines) - maxCollapsed
	}
	t.foldable = len(lines) > maxCollapsed

	outRoom := max(1, cols-6)
	clr := th.Muted
	railClr := th.Border
	if t.resultData.IsError {
		clr = th.Error
		railClr = th.Error
	}
	rows := []string{header}
	items := make([]string, 0, len(shown)+1)
	for _, l := range shown {
		items = append(items, th.Fg(clr, ansi.Truncate(l, outRoom, "…")))
	}
	if omitted > 0 {
		items = append(items, th.Fg(th.Dim, fmt.Sprintf("… +%d more · ctrl+e to expand", omitted)))
	}
	for i, item := range items {
		glyph := "│ "
		if i == len(items)-1 {
			glyph = "└ "
		}
		rows = append(rows, "  "+th.Fg(railClr, glyph)+item)
	}
	return rows
}

func (t *ToolCall) renderDeskToolHeader(th *theme.Theme, effW int) string {
	icon := t.callIcon(th)
	iconClr := th.Success
	switch t.status {
	case ToolRunning:
		iconClr = th.Focus
	case ToolAwaitingApproval:
		iconClr = th.Warning
	case ToolError:
		iconClr = th.Error
	}
	label := compactToolLabel(t.call)
	namePart, argPart, hasArg := strings.Cut(label, " ")
	left := th.Fg(iconClr, icon) + " " + th.Style().Fg(th.TextBright).Bold().Render(namePart)
	if hasArg && strings.TrimSpace(argPart) != "" {
		left += "  " + th.Fg(th.Muted, argPart)
	}
	if rt := t.runningDetail(th); rt != "" {
		left += rt
	}
	right := ""
	if t.resultData != nil && t.elapsed >= 100*time.Millisecond {
		right = th.Fg(th.Dim, formatToolDuration(t.elapsed))
	}
	if right == "" {
		return ansi.Truncate(left, effW, "…")
	}
	return composeSplitLine(left, right, effW)
}

func deskSessionIsHighSignal(s DeskInspectSession) bool {
	if !s.Online {
		return false
	}
	return s.State == desk.Approval ||
		s.State == desk.Working ||
		s.LastOutcome == desk.OutcomeError ||
		s.HasConflict
}

func deskInspectCardPalette(th *theme.Theme, s DeskInspectSession) boardCardPalette {
	footerFg := boardFooterFg(th)
	switch {
	case !s.Online:
		return boardCardPalette{
			stripe:   adaptiveHex(th, "#4B5563", "#94A3B8"),
			bg:       adaptiveHex(th, "#1A1E26", "#F1F5F9"),
			pillBg:   adaptiveHex(th, "#232833", "#E2E8F0"),
			pillFg:   adaptiveHex(th, "#9BA3B0", "#475569"),
			titleFg:  th.Muted,
			bodyFg:   th.Muted,
			metaFg:   th.Dim,
			footerFg: footerFg,
			barChar:  "▎",
		}
	case s.State == desk.Approval:
		return boardCardPalette{
			stripe:   adaptiveHex(th, "#F59E0B", "#D97706"),
			bg:       adaptiveHex(th, "#2B2112", "#FEF7E0"),
			pillBg:   adaptiveHex(th, "#78350F", "#FDE68A"),
			pillFg:   adaptiveHex(th, "#FDE68A", "#92400E"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#B5A17E", "#6E5A38"),
			barChar:  "▌",
		}
	case s.LastOutcome == desk.OutcomeError && s.State == desk.Idle:
		return boardCardPalette{
			stripe:   adaptiveHex(th, "#F87171", "#DC2626"),
			bg:       errorSurfaceBg(th),
			pillBg:   adaptiveHex(th, "#7F1D1D", "#FECACA"),
			pillFg:   adaptiveHex(th, "#FECACA", "#991B1B"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#BC9197", "#7A4C52"),
			barChar:  "▌",
		}
	case s.State == desk.Working:
		return boardCardPalette{
			stripe:   adaptiveHex(th, "#38BDF8", "#0284C7"),
			bg:       adaptiveHex(th, "#152434", "#EFF6FF"),
			pillBg:   adaptiveHex(th, "#0C4A6E", "#BAE6FD"),
			pillFg:   adaptiveHex(th, "#7DD3FC", "#075985"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Muted,
			footerFg: adaptiveHex(th, "#89A4C2", "#47607A"),
			barChar:  "▌",
		}
	default:
		return boardCardPalette{
			stripe:   adaptiveHex(th, "#34D399", "#10B981"),
			bg:       th.SurfaceBg,
			pillBg:   adaptiveHex(th, "#1D332B", "#DCFCE7"),
			pillFg:   adaptiveHex(th, "#6EE7B7", "#15803D"),
			titleFg:  th.TextBright,
			bodyFg:   th.Text,
			metaFg:   th.Dim,
			footerFg: footerFg,
			barChar:  "▎",
		}
	}
}

func inlineSessionGlyph(th *theme.Theme, s DeskInspectSession) (string, theme.Color) {
	switch {
	case !s.Online:
		return "◌", th.Dim
	case s.State == desk.Approval:
		return "◉", adaptiveHex(th, "#F59E0B", "#D97706")
	case s.State == desk.Working:
		return "●", adaptiveHex(th, "#38BDF8", "#0284C7")
	case s.LastOutcome == desk.OutcomeError:
		return "⊘", th.Error
	default:
		return "●", deskOnlineColor(th)
	}
}

func inlineSessionBadge(th *theme.Theme, pal boardCardPalette, s DeskInspectSession) string {
	switch {
	case !s.Online:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Render(" OFFLINE ")
	case s.State == desk.Approval:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" APPROVAL ")
	case s.LastOutcome == desk.OutcomeError && s.State == desk.Idle:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" ERROR ")
	case s.State == desk.Working:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Bold().Render(" RUNNING ")
	default:
		return th.Style().Fg(pal.pillFg).Bg(pal.pillBg).Render(" READY ")
	}
}

func inlineSessionHeadline(s DeskInspectSession) string {
	if s.Online && s.State == desk.Working {
		if s.LiveTool != "" {
			if tool.IsShellTool(s.LiveTool) && s.LiveDetail != "" {
				return "$ " + s.LiveDetail
			}
			if s.LiveDetail != "" {
				return s.LiveTool + "(" + s.LiveDetail + ")"
			}
			return s.LiveTool
		}
		if s.StatusText != "" {
			return s.StatusText
		}
		return "thinking…"
	}
	if s.Online && s.State == desk.Approval && s.StatusText != "" {
		return s.StatusText
	}
	if strings.TrimSpace(s.Recap) != "" {
		return s.Recap
	}
	if strings.TrimSpace(s.LastPrompt) != "" {
		return s.LastPrompt
	}
	if r := strings.TrimSpace(s.Role); r != "" && !strings.EqualFold(r, "Untitled Session") {
		return r
	}
	if s.Online && s.LastOutcome == desk.OutcomeError {
		return "last turn failed"
	}
	if !s.Online {
		return "offline session"
	}
	return "ready for input"
}

func renderInlineSessionCard(th *theme.Theme, s DeskInspectSession, width int, now time.Time) []string {
	pal := deskInspectCardPalette(th, s)
	bg := pal.bg
	innerW := max(1, width-4)

	glyph, glyphClr := inlineSessionGlyph(th, s)
	left1 := th.Style().Fg(glyphClr).Bg(bg).Render(glyph) +
		th.Style().Bg(bg).Render(" ") +
		th.Style().Fg(pal.titleFg).Bg(bg).Bold().Render(sanitizeSingleLine(s.Name))
	if s.Group != "" {
		grpBg := adaptiveHex(th, "#2E3A4E", "#D8E3F0")
		left1 += th.Style().Bg(bg).Render(" ") +
			th.Style().Fg(th.Text).Bg(grpBg).Render(" "+sanitizeSingleLine(s.Group)+" ")
	}
	var rightParts []string
	if badge := inlineSessionBadge(th, pal, s); badge != "" {
		rightParts = append(rightParts, badge)
	}
	if elapsed := formatBoardElapsed(s.StateSince, nil, now); elapsed != "" {
		rightParts = append(rightParts, th.Style().Fg(pal.footerFg).Bg(bg).Render(elapsed))
	}
	row1 := composeSplitLineBg(th, bg, left1, strings.Join(rightParts, th.Style().Bg(bg).Render("  ")), innerW)

	headline := sanitizeSingleLine(inlineSessionHeadline(s))
	headStyle := th.Style().Fg(pal.bodyFg).Bg(bg)
	if s.Recap != "" && s.State == desk.Idle {
		headStyle = headStyle.Italic()
	}
	row2 := headStyle.Render(ansi.Truncate(headline, innerW, "…"))

	sep := th.Style().Fg(pal.footerFg).Bg(bg).Render(" · ")
	var leftMeta []string
	if s.Cwd != "" {
		leftMeta = append(leftMeta, th.Style().Fg(pal.footerFg).Bg(bg).Render(compactBoardPath(s.Cwd)))
	}
	if br := sanitizeSingleLine(s.Branch); br != "" {
		brClr := adaptiveHex(th, "#7DD3FC", "#3B628A")
		leftMeta = append(leftMeta, th.Style().Fg(brClr).Bg(bg).Render(ansi.Truncate(br, 20, "…")))
	}
	if s.HasConflict {
		leftMeta = append(leftMeta, th.Style().Fg(th.Error).Bg(bg).Bold().Render("! conflict"))
	} else if s.EditedFiles > 0 {
		unit := "files"
		if s.EditedFiles == 1 {
			unit = "file"
		}
		leftMeta = append(leftMeta, th.Style().Fg(pal.footerFg).Bg(bg).Render(fmt.Sprintf("%d %s", s.EditedFiles, unit)))
	}
	var rightMeta []string
	if m := CompactBoardModel(s.Model); m != "" {
		rightMeta = append(rightMeta, th.Style().Fg(pal.footerFg).Bg(bg).Render(m))
	}
	if mode := compactBoardMode(s.Mode); mode != "" && mode != "normal" {
		clr := pal.footerFg
		if mode == "yolo" {
			clr = yoloColor(th)
		} else if mode == "accept" {
			clr = adaptiveHex(th, "#60A5FA", "#3B628A")
		}
		rightMeta = append(rightMeta, th.Style().Fg(clr).Bg(bg).Render(mode))
	}
	row3 := composeSplitLineBg(th, bg, strings.Join(leftMeta, sep), strings.Join(rightMeta, sep), innerW)

	clamp := func(row string) string {
		if width > 0 && ansi.Width(row) > width {
			return ansi.Truncate(row, width, "")
		}
		return row
	}
	return []string{
		clamp(renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row1)),
		clamp(renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row2)),
		clamp(renderCardSurfaceRow(th, pal.stripe, bg, pal.barChar, innerW, row3)),
	}
}

func renderFoldedSessionLine(th *theme.Theme, s DeskInspectSession, width int, now time.Time) string {
	glyph, glyphClr := inlineSessionGlyph(th, s)
	left := th.Fg(th.Dim, "▸ ") +
		th.Fg(glyphClr, glyph) + " " +
		th.Style().Fg(th.Text).Bold().Render(sanitizeSingleLine(s.Name))
	if s.Group != "" {
		left += " " + th.Fg(th.Dim, "["+sanitizeSingleLine(s.Group)+"]")
	}
	var sub []string
	if s.Branch != "" {
		sub = append(sub, sanitizeSingleLine(s.Branch))
	}
	if h := sanitizeSingleLine(inlineSessionHeadline(s)); h != "" && h != "ready for input" {
		sub = append(sub, h)
	}
	if len(sub) > 0 {
		left += th.Fg(th.Muted, "  ·  "+strings.Join(sub, " · "))
	}
	right := ""
	if elapsed := formatBoardElapsed(s.StateSince, nil, now); elapsed != "" {
		right = th.Fg(th.Dim, elapsed)
	}
	if right == "" {
		return ansi.Truncate(left, width, "…")
	}
	return composeSplitLine(left, right, width)
}

func cleanInspectTailLines(raw string) []string {
	raw = normalizeNewlines(raw)
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "<desk-report") || trimmed == "</desk-report>" {
			continue
		}
		out = append(out, sanitizeSingleLine(trimmed))
	}
	return out
}

func parseSessionInspectTarget(rawInput string) string {
	var params struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(rawInput), &params) != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(params.Name), "@")
}

func parseDeskInspectOneFallback(target, content string) DeskInspectOneDetails {
	det := DeskInspectOneDetails{
		Session: DeskInspectSession{
			Name:   target,
			Online: true,
			State:  desk.Idle,
		},
	}
	var tail []string
	inReport := false
	for _, line := range strings.Split(normalizeNewlines(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Session: ") {
			det.Session = parseSummaryLineFallback(strings.TrimPrefix(trimmed, "Session: "))
			if det.Session.Name == "" {
				det.Session.Name = target
			}
			continue
		}
		if strings.HasPrefix(trimmed, "CWD: ") {
			det.Session.Cwd = strings.TrimSpace(strings.TrimPrefix(trimmed, "CWD: "))
			continue
		}
		if strings.HasPrefix(trimmed, "<desk-report") {
			inReport = true
			continue
		}
		if trimmed == "</desk-report>" {
			inReport = false
			continue
		}
		if inReport && trimmed != "" {
			tail = append(tail, trimmed)
		}
	}
	det.Tail = strings.Join(tail, "\n")
	return det
}

func parseDeskInspectListFallback(content string) DeskInspectListDetails {
	var det DeskInspectListDetails
	section := ""
	for _, line := range strings.Split(normalizeNewlines(content), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			continue
		case trimmed == "Live Desk sessions:":
			section = "sessions"
		case trimmed == "Active file overlaps:":
			section = "overlaps"
		case trimmed == "Active handoffs:":
			section = "handoffs"
		case strings.HasPrefix(trimmed, "Offline sessions:"):
			_, _ = fmt.Sscanf(strings.TrimPrefix(trimmed, "Offline sessions:"), "%d", &det.OfflineCount)
			section = ""
		case strings.HasPrefix(trimmed, "Recent worker reports:"):
			section = ""
		case strings.HasPrefix(trimmed, "- "):
			body := strings.TrimPrefix(trimmed, "- ")
			switch section {
			case "sessions":
				det.Sessions = append(det.Sessions, parseSummaryLineFallback(body))
			case "handoffs":
				det.Handoffs = append(det.Handoffs, body)
			case "overlaps":
				if p, members, ok := strings.Cut(body, ":"); ok {
					var list []string
					for _, m := range strings.Split(members, ",") {
						if n := strings.TrimSpace(m); n != "" {
							list = append(list, n)
						}
					}
					det.Overlaps = append(det.Overlaps, desk.FileOverlap{Path: strings.TrimSpace(p), Members: list})
				}
			}
		}
	}
	return det
}

func parseSummaryLineFallback(line string) DeskInspectSession {
	s := DeskInspectSession{Online: true, State: desk.Idle}
	if idx := strings.Index(line, " [live: "); idx >= 0 && strings.HasSuffix(line, "]") {
		live := line[idx+len(" [live: ") : len(line)-1]
		line = line[:idx]
		if open := strings.IndexByte(live, '('); open > 0 && strings.HasSuffix(live, ")") {
			s.LiveTool = live[:open]
			s.LiveDetail = live[open+1 : len(live)-1]
		} else {
			s.LiveTool = live
		}
	}
	if main, rec, ok := strings.Cut(line, " — recap: "); ok {
		line = main
		s.Recap = strings.TrimSpace(rec)
	}
	parts := strings.Split(line, " · ")
	if len(parts) >= 1 {
		s.Name = strings.TrimSpace(parts[0])
	}
	if len(parts) >= 2 {
		switch strings.TrimSpace(parts[1]) {
		case "working":
			s.State = desk.Working
		case "approval":
			s.State = desk.Approval
		case "idle(error)":
			s.State = desk.Idle
			s.LastOutcome = desk.OutcomeError
		case "offline":
			s.Online = false
		default:
			s.State = desk.Idle
		}
	}
	for _, p := range parts[2:] {
		p = strings.TrimSpace(p)
		low := strings.ToLower(p)
		switch {
		case strings.HasPrefix(p, "group:"):
			s.Group = strings.TrimPrefix(p, "group:")
		case low == "normal" || low == "accept-edits" || low == "accept edits" || low == "autopilot" || low == "yolo" || low == "bypass permissions":
			s.Mode = p
		case s.Model == "" && (strings.HasPrefix(low, "auto") || strings.Contains(low, "gemini") || strings.Contains(low, "claude") || strings.Contains(low, "gpt")):
			s.Model = p
		case s.StatusText == "":
			s.StatusText = p
		}
	}
	return s
}

func formatToolDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}
