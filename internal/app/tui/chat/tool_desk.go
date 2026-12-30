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

func IsDeskToolName(name string) bool {
	switch name {
	case "SessionInspect", "SessionSend", "SessionControl", "SessionHandoff":
		return true
	default:
		return false
	}
}

func deskToolActionVerb(name, rawInput string) string {
	var params map[string]any
	_ = json.Unmarshal([]byte(rawInput), &params)
	str := func(k string) string {
		if v, ok := params[k].(string); ok {
			return sanitizeSingleLine(v)
		}
		return ""
	}
	slug := func(k string) string {
		return strings.TrimSpace(strings.TrimPrefix(str(k), "@"))
	}
	switch name {
	case "SessionInspect":
		if slug("name") == "" {
			return "Sessions"
		}
		return "Inspect"
	case "SessionSend":
		return "Send"
	case "SessionControl":
		switch strings.ToLower(str("action")) {
		case "update":
			if str("model") == "?" {
				return "Models"
			}
			if slug("new_name") != "" && str("role") == "" && str("mode") == "" && str("model") == "" && str("thinking") == "" {
				return "Rename"
			}
			return "Update"
		case "group", "ungroup":
			return "Group"
		case "stop", "abort", "interrupt":
			return "Stop"
		case "remove":
			return "Drop"
		default:
			return "Control"
		}
	case "SessionHandoff":
		return "Handoff"
	default:
		return name
	}
}

func renderStyledSessionName(th *theme.Theme, name string, colors map[string]int) string {
	clean := strings.TrimSpace(strings.TrimPrefix(sanitizeSingleLine(name), "@"))
	if clean == "" {
		return ""
	}
	switch strings.ToLower(clean) {
	case "all":
		return th.Fg(th.Muted, clean)
	case "desk":
		return th.Fg(th.Focus, clean)
	}
	if strings.HasPrefix(strings.ToLower(clean), "group:") {
		return th.Fg(th.Muted, clean)
	}
	return th.Fg(memberColor(th, clean, colors), clean)
}

func renderStyledSessionList(th *theme.Theme, names []string, colors map[string]int, limit int) string {
	shown := names
	extra := 0
	if limit > 0 && len(names) > limit {
		shown = names[:limit]
		extra = len(names) - limit
	}
	parts := make([]string, 0, len(shown))
	for _, n := range shown {
		if s := renderStyledSessionName(th, n, colors); s != "" {
			parts = append(parts, s)
		}
	}
	out := strings.Join(parts, th.Fg(th.Dim, ", "))
	if extra > 0 {
		out += th.Fg(th.Dim, fmt.Sprintf(" +%d", extra))
	}
	return out
}

func extractRemovedGroupName(resultContent string) string {
	clean := strings.TrimSpace(ansi.Strip(resultContent))
	rest, ok := strings.CutPrefix(clean, "Removed from group ")
	if !ok {
		return ""
	}
	grp, _, ok := strings.Cut(rest, ":")
	if !ok {
		return ""
	}
	return sanitizeSingleLine(grp)
}

func renderDeskToolVerbAndArgs(th *theme.Theme, name, rawInput, resultContent string, colors map[string]int) (verb, args string) {
	verb = deskToolActionVerb(name, rawInput)
	var params map[string]any
	if json.Unmarshal([]byte(rawInput), &params) != nil || params == nil {
		return verb, ""
	}
	str := func(k string) string {
		if v, ok := params[k].(string); ok {
			return sanitizeSingleLine(v)
		}
		return ""
	}
	strList := func(k string) []string {
		raw, ok := params[k].([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				if clean := strings.TrimPrefix(sanitizeSingleLine(s), "@"); clean != "" {
					out = append(out, clean)
				}
			}
		}
		return out
	}
	oneLine := func(s string, maxW int) string {
		clean := sanitizeSingleLine(s)
		if ansi.Width(clean) <= maxW {
			return clean
		}
		return ansi.Truncate(clean, maxW, "…")
	}

	switch name {
	case "SessionInspect":
		if n := str("name"); n != "" {
			return verb, renderStyledSessionName(th, n, colors)
		}
		return verb, ""

	case "SessionSend":
		targets := strList("to")
		dest := renderStyledSessionList(th, targets, colors, 0)
		if dest == "" {
			dest = th.Fg(th.Muted, "all")
		}
		out := th.Fg(th.Dim, "→ ") + dest
		if report, _ := params["report"].(bool); report {
			out += " " + th.Fg(th.Dim, "[report]")
		}
		if preview := oneLine(str("message"), 34); preview != "" {
			out += th.Fg(th.Dim, " · ") + th.Fg(th.Muted, preview)
		}
		return verb, out

	case "SessionControl":
		act := strings.ToLower(str("action"))
		names := strList("names")
		memberList := renderStyledSessionList(th, names, colors, 0)
		switch act {
		case "update":
			if str("model") == "?" {
				return verb, ""
			}
			if verb == "Rename" {
				nn := renderStyledSessionName(th, str("new_name"), colors)
				if memberList != "" {
					return verb, memberList + th.Fg(th.Dim, " → ") + nn
				}
				return verb, nn
			}
			var changes []string
			if nn := str("new_name"); nn != "" {
				changes = append(changes, th.Fg(th.Dim, "→ ")+renderStyledSessionName(th, nn, colors))
			}
			if m := str("mode"); m != "" {
				changes = append(changes, th.Fg(th.Muted, "mode="+m))
			}
			if mdl := str("model"); mdl != "" {
				changes = append(changes, th.Fg(th.Muted, "model="+mdl))
			}
			if tk := str("thinking"); tk != "" {
				changes = append(changes, th.Fg(th.Muted, "think="+tk))
			}
			if r := str("role"); r != "" {
				changes = append(changes, th.Fg(th.Muted, oneLine(r, 24)))
			}
			changeStr := strings.Join(changes, th.Fg(th.Dim, ", "))
			if memberList != "" && changeStr != "" {
				return verb, memberList + th.Fg(th.Dim, " · ") + changeStr
			}
			if memberList != "" {
				return verb, memberList
			}
			return verb, changeStr
		case "group":
			g := str("group")
			if g != "" && memberList != "" {
				return verb, th.Fg(th.Text, g) + th.Fg(th.Dim, " + ") + memberList
			}
			if g != "" {
				return verb, th.Fg(th.Text, g)
			}
			return verb, memberList
		case "ungroup":
			g := extractRemovedGroupName(resultContent)
			if g != "" && memberList != "" {
				return verb, th.Fg(th.Text, g) + th.Fg(th.Dim, " - ") + memberList
			}
			if memberList != "" {
				return verb, th.Fg(th.Dim, "- ") + memberList
			}
			return verb, ""
		case "stop", "abort", "interrupt", "remove":
			return verb, memberList
		}
		return verb, th.Fg(th.Muted, act)

	case "SessionHandoff":
		act := strings.ToLower(str("action"))
		switch act {
		case "add":
			src := renderStyledSessionList(th, strList("after"), colors, 0)
			dst := renderStyledSessionName(th, str("to"), colors)
			if on := str("on"); on != "" && !strings.EqualFold(on, "ok") {
				src += " " + th.Fg(th.Dim, "["+strings.ToLower(on)+"]")
			}
			if src != "" || dst != "" {
				return verb, src + th.Fg(th.Dim, " → ") + dst
			}
		case "cancel":
			if id := str("id"); id != "" {
				return verb, th.Fg(th.Muted, "cancel "+id)
			}
		}
		return verb, th.Fg(th.Muted, act)
	}
	return verb, ""
}

type deskGroupChildHit struct {
	top, bottom int
	tc          *ToolCall
}

// DeskToolGroup batches consecutive Desk session tool calls in the same turn
// into a single compact expandable row so multi-session orchestration does not
// crowd the Desk conversation stream.
type DeskToolGroup struct {
	tui.Node
	calls     []*ToolCall
	expanded  bool
	childHits []deskGroupChildHit
}

func NewDeskToolGroup(calls ...*ToolCall) *DeskToolGroup {
	g := &DeskToolGroup{}
	for _, tc := range calls {
		g.Add(tc)
	}
	return g
}

func (g *DeskToolGroup) Calls() []*ToolCall { return g.calls }

func (g *DeskToolGroup) Add(tc *ToolCall) {
	if tc == nil {
		return
	}
	tc.SetOnChange(g.Changed)
	if len(g.calls) == 0 {
		g.expanded = tc.expanded
	} else {
		tc.SetExpanded(g.expanded)
	}
	g.calls = append(g.calls, tc)
	g.Changed()
}

func (g *DeskToolGroup) Children() []tui.Component {
	if len(g.calls) == 0 {
		return nil
	}
	out := make([]tui.Component, len(g.calls))
	for i, tc := range g.calls {
		out[i] = tc
	}
	return out
}

func (g *DeskToolGroup) Invalidate() {
	for _, tc := range g.calls {
		tc.invalidateLocal()
	}
	g.Node.Invalidate()
}

func (g *DeskToolGroup) SetExpanded(expanded bool) {
	changed := g.expanded != expanded
	g.expanded = expanded
	for _, tc := range g.calls {
		if tc.expanded != expanded {
			changed = true
			tc.SetExpanded(expanded)
		}
	}
	if changed {
		g.Changed()
	}
}

func (g *DeskToolGroup) HandleClick(e tui.MouseEvent) bool {
	if len(g.calls) == 0 || e.Y < 0 || e.Y >= e.Height-1 {
		return false
	}
	if len(g.calls) == 1 {
		handled := g.calls[0].HandleClick(e)
		g.expanded = g.calls[0].expanded
		return handled
	}
	if !g.expanded {
		if e.Y == 0 {
			g.SetExpanded(true)
			return true
		}
		return false
	}
	if e.Y == 0 {
		g.SetExpanded(false)
		return true
	}
	for _, h := range g.childHits {
		if e.Y >= h.top && e.Y <= h.bottom {
			local := e
			local.Y = e.Y - h.top
			local.Height = (h.bottom - h.top + 1) + 1
			return h.tc.HandleClick(local)
		}
	}
	return false
}

func (g *DeskToolGroup) Render(ctx tui.RenderContext, width int) []string {
	if len(g.calls) == 0 {
		return nil
	}
	if len(g.calls) == 1 {
		return g.calls[0].Render(ctx, width)
	}
	return g.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		if cols <= 0 {
			cols = 80
		}
		effW := max(1, cols-1)
		g.childHits = g.childHits[:0]

		if !g.expanded {
			return []string{g.renderGroupHeader(th, effW, false), ""}
		}

		rows := []string{g.renderGroupHeader(th, effW, true)}
		for i, tc := range g.calls {
			if i > 0 {
				rows = append(rows, "")
			}
			childLines := tc.Render(ctx, cols)
			// ToolCall.Render appends a trailing blank margin line; trim it inside the group.
			if len(childLines) > 0 && childLines[len(childLines)-1] == "" {
				childLines = childLines[:len(childLines)-1]
			}
			if len(childLines) == 0 {
				continue
			}
			startY := len(rows)
			rows = append(rows, childLines...)
			g.childHits = append(g.childHits, deskGroupChildHit{
				top:    startY,
				bottom: len(rows) - 1,
				tc:     tc,
			})
		}
		return append(rows, "")
	})
}

func (g *DeskToolGroup) renderGroupHeader(th *theme.Theme, effW int, expanded bool) string {
	var (
		runningTC   *ToolCall
		approvalTC  *ToolCall
		doneCount   int
		failedCount int
		totalDur    time.Duration
	)
	for _, tc := range g.calls {
		switch tc.status {
		case ToolRunning:
			if runningTC == nil {
				runningTC = tc
			}
		case ToolAwaitingApproval:
			if approvalTC == nil {
				approvalTC = tc
			}
		case ToolError:
			doneCount++
			failedCount++
			totalDur += tc.elapsed
		default:
			doneCount++
			totalDur += tc.elapsed
		}
	}

	if approvalTC != nil {
		verb, args := renderDeskToolVerbAndArgs(th, approvalTC.call.Name, approvalTC.call.Input, "", approvalTC.memberColors)
		left := th.Fg(th.Warning, "◉") + " " +
			th.Style().Fg(th.TextBright).Bold().Render(verb)
		if args != "" {
			left += " " + args
		}
		left += th.Fg(th.Warning, " · awaiting approval")
		return ansi.Truncate(left, effW, "…")
	}

	if runningTC != nil {
		verb, args := renderDeskToolVerbAndArgs(th, runningTC.call.Name, runningTC.call.Input, "", runningTC.memberColors)
		dot := LiveDot(th, runningTC.frame)
		if runningTC.dockedModal {
			dot = th.Fg(th.Focus, "●")
		}
		left := dot + " " +
			th.Style().Fg(th.TextBright).Bold().Render(verb)
		if args != "" {
			left += " " + args
		}
		left += th.Fg(th.Dim, fmt.Sprintf(" · %d/%d", doneCount, len(g.calls)))
		return ansi.Truncate(left, effW, "…")
	}

	icon := th.Fg(th.Success, "●")
	if failedCount > 0 {
		icon = th.Fg(th.Error, "⊘")
	}
	summary := formatDeskToolGroupSummary(th, g.calls, failedCount)
	left := icon + " " + summary
	right := ""
	if expanded {
		right = th.Fg(th.Dim, "click to collapse")
	} else if totalDur >= 100*time.Millisecond {
		right = th.Fg(th.Dim, formatToolDuration(totalDur))
	}
	if right == "" {
		return ansi.Truncate(left, effW, "…")
	}
	return composeSplitLine(left, right, effW)
}

func formatDeskToolGroupSummary(th *theme.Theme, calls []*ToolCall, failedCount int) string {
	var colors map[string]int
	for _, tc := range calls {
		if tc.memberColors != nil {
			colors = tc.memberColors
		}
	}
	type bucket struct {
		verb    string
		count   int
		targets []string
		seen    map[string]bool
	}
	var order []string
	buckets := map[string]*bucket{}
	for _, tc := range calls {
		verb := deskToolActionVerb(tc.call.Name, tc.call.Input)
		b, ok := buckets[verb]
		if !ok {
			b = &bucket{verb: verb, seen: map[string]bool{}}
			buckets[verb] = b
			order = append(order, verb)
		}
		b.count++
		for _, target := range deskToolTargets(tc.call.Name, tc.call.Input) {
			if target != "" && !b.seen[target] {
				b.seen[target] = true
				b.targets = append(b.targets, target)
			}
		}
	}

	var parts []string
	if len(order) == 1 {
		b := buckets[order[0]]
		head := th.Style().Fg(th.TextBright).Bold().Render(b.verb) +
			th.Fg(th.Dim, fmt.Sprintf(" ×%d", b.count))
		if len(b.targets) > 0 {
			head += th.Fg(th.Dim, " · ") + renderStyledSessionList(th, b.targets, colors, 4)
		}
		parts = append(parts, head)
	} else {
		for _, k := range order {
			b := buckets[k]
			seg := th.Style().Fg(th.TextBright).Bold().Render(b.verb)
			if b.count > 1 {
				seg += th.Fg(th.Dim, fmt.Sprintf(" ×%d", b.count))
			} else if len(b.targets) > 0 {
				seg += " " + renderStyledSessionList(th, b.targets, colors, 2)
			}
			parts = append(parts, seg)
		}
	}
	if failedCount > 0 {
		parts = append(parts, th.Fg(th.Error, fmt.Sprintf("%d failed", failedCount)))
	}
	return strings.Join(parts, th.Fg(th.Dim, " · "))
}

func deskToolTargets(name, rawInput string) []string {
	var params map[string]any
	if json.Unmarshal([]byte(rawInput), &params) != nil || params == nil {
		return nil
	}
	str := func(k string) string {
		if v, ok := params[k].(string); ok {
			return strings.TrimPrefix(sanitizeSingleLine(v), "@")
		}
		return ""
	}
	strList := func(k string) []string {
		raw, ok := params[k].([]any)
		if !ok {
			return nil
		}
		var out []string
		for _, item := range raw {
			if s, ok := item.(string); ok {
				if clean := strings.TrimPrefix(sanitizeSingleLine(s), "@"); clean != "" {
					out = append(out, clean)
				}
			}
		}
		return out
	}
	switch name {
	case "SessionInspect":
		if n := str("name"); n != "" {
			return []string{n}
		}
		return nil
	case "SessionSend":
		if list := strList("to"); len(list) > 0 {
			return list
		}
		return []string{"all"}
	case "SessionControl":
		return strList("names")
	case "SessionHandoff":
		if to := str("to"); to != "" {
			return []string{to}
		}
	}
	return nil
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
	var rows []string
	switch t.call.Name {
	case "SessionInspect":
		rows = t.renderSessionInspectCard(th, cols)
	default:
		rows = t.renderDeskActionCard(th, cols)
	}
	for i, row := range rows {
		if ansi.Width(row) > cols {
			rows[i] = ansi.Truncate(row, cols, "")
		}
	}
	return rows
}

func (t *ToolCall) renderSessionInspectCard(th *theme.Theme, cols int) []string {
	effW := max(1, cols-1)
	t.headerRows = 1

	if t.resultData == nil {
		return []string{t.renderDeskToolHeader(th, effW, "")}
	}
	if t.resultData.IsError {
		return t.renderDeskErrorCard(th, effW, "inspect failed")
	}

	switch det := t.resultData.Details.(type) {
	case DeskInspectListDetails:
		return t.renderSessionInspectList(th, det, cols)
	case *DeskInspectListDetails:
		if det != nil {
			return t.renderSessionInspectList(th, *det, cols)
		}
	case DeskInspectOneDetails:
		return t.renderSessionInspectOne(th, det, cols)
	case *DeskInspectOneDetails:
		if det != nil {
			return t.renderSessionInspectOne(th, *det, cols)
		}
	}

	// Replay fallback when structured Details are not present (e.g. resumed session).
	if target := parseSessionInspectTarget(t.call.Input); target != "" {
		det := parseDeskInspectOneFallback(target, t.resultData.Content)
		return t.renderSessionInspectOne(th, det, cols)
	}
	det := parseDeskInspectListFallback(t.resultData.Content)
	if len(det.Sessions) > 0 || det.OfflineCount > 0 || len(det.Overlaps) > 0 || len(det.Handoffs) > 0 {
		return t.renderSessionInspectList(th, det, cols)
	}
	return t.renderDeskActionCard(th, cols)
}

func (t *ToolCall) renderDeskErrorCard(th *theme.Theme, effW int, fallback string) []string {
	raw := strings.TrimPrefix(strings.TrimSpace(ansi.Strip(t.resultData.Content)), "Error: ")
	if raw == "" {
		raw = fallback
	}
	t.foldable = true
	if !t.expanded {
		single := sanitizeSingleLine(raw)
		summary := th.Fg(th.Error, "failed")
		if single != "" {
			summary += th.Fg(th.Dim, ": ") + th.Fg(th.Muted, single)
		}
		return []string{t.renderDeskToolHeader(th, effW, summary)}
	}
	rows := []string{t.renderDeskToolHeader(th, effW, th.Fg(th.Error, "failed"))}
	lines := cleanInspectTailLines(raw)
	if len(lines) == 0 {
		lines = []string{fallback}
	}
	outRoom := max(1, effW-5)
	for i, line := range lines {
		glyph := "│ "
		if i == len(lines)-1 {
			glyph = "└ "
		}
		rows = append(rows, "  "+th.Fg(th.Error, glyph)+th.Fg(th.Error, ansi.Truncate(line, outRoom, "…")))
	}
	return rows
}

func deskInspectListSummary(th *theme.Theme, det DeskInspectListDetails) string {
	active := len(det.Sessions)
	var approvals, errs, running int
	for _, s := range det.Sessions {
		if !s.Online {
			continue
		}
		switch {
		case s.State == desk.Approval:
			approvals++
		case s.LastOutcome == desk.OutcomeError && s.State == desk.Idle:
			errs++
		case s.State == desk.Working:
			running++
		}
	}

	var parts []string
	activeText := th.Fg(th.Dim, fmt.Sprintf("%d active", active))
	var sig []string
	if approvals > 0 {
		sig = append(sig, th.Fg(adaptiveHex(th, "#F59E0B", "#D97706"), fmt.Sprintf("%d approval", approvals)))
	}
	if errs > 0 {
		sig = append(sig, th.Fg(th.Error, fmt.Sprintf("%d error", errs)))
	}
	if running > 0 {
		sig = append(sig, th.Fg(adaptiveHex(th, "#38BDF8", "#0284C7"), fmt.Sprintf("%d running", running)))
	}
	if len(sig) > 0 {
		activeText += th.Fg(th.Dim, " (") + strings.Join(sig, th.Fg(th.Dim, ", ")) + th.Fg(th.Dim, ")")
	}
	parts = append(parts, activeText)

	if n := len(det.Overlaps); n > 0 {
		unit := "overlap"
		if n > 1 {
			unit = "overlaps"
		}
		parts = append(parts, th.Fg(th.Warning, fmt.Sprintf("%d %s", n, unit)))
	}
	if n := len(det.Handoffs); n > 0 {
		unit := "handoff"
		if n > 1 {
			unit = "handoffs"
		}
		parts = append(parts, th.Fg(th.Dim, fmt.Sprintf("%d %s", n, unit)))
	}
	if det.OfflineCount > 0 {
		parts = append(parts, th.Fg(th.Dim, fmt.Sprintf("%d offline", det.OfflineCount)))
	}
	return strings.Join(parts, th.Fg(th.Dim, " · "))
}

func deskInspectOneSummary(th *theme.Theme, det DeskInspectOneDetails, tailCount int) string {
	glyph, glyphClr := inlineSessionGlyph(th, det.Session)
	stateText := "ready"
	switch {
	case !det.Session.Online:
		stateText = "offline"
	case det.Session.State == desk.Approval:
		stateText = "approval"
	case det.Session.LastOutcome == desk.OutcomeError && det.Session.State == desk.Idle:
		stateText = "error"
	case det.Session.State == desk.Working:
		stateText = "running"
	}
	parts := []string{th.Fg(glyphClr, glyph+" "+stateText)}
	if det.Session.HasConflict {
		parts = append(parts, th.Fg(th.Error, "! conflict"))
	}
	if tailCount > 0 {
		unit := "lines"
		if tailCount == 1 {
			unit = "line"
		}
		parts = append(parts, th.Fg(th.Dim, fmt.Sprintf("%d %s", tailCount, unit)))
	}
	return strings.Join(parts, th.Fg(th.Dim, " · "))
}

func deskActionSummary(toolName, _ string, content string) string {
	clean := strings.TrimSpace(ansi.Strip(content))
	hasPartialErr := strings.Contains(clean, "Errors:") || strings.Contains(clean, "terminal errors:")
	switch toolName {
	case "SessionSend":
		if hasPartialErr {
			return "partial errors"
		}
		if strings.HasPrefix(clean, "Broadcast") {
			return "broadcast"
		}
		return ""
	case "SessionControl":
		if strings.HasPrefix(clean, "Available models:") {
			count := strings.Count(clean, "\n- ")
			if count > 0 {
				return fmt.Sprintf("%d models", count)
			}
			return "models"
		}
		if hasPartialErr {
			return "partial errors"
		}
		return ""
	case "SessionHandoff":
		if rest, ok := strings.CutPrefix(clean, "Handoff "); ok {
			if id, _, ok := strings.Cut(rest, " "); ok && id != "" {
				return sanitizeSingleLine(id)
			}
		}
		return ""
	default:
		return ""
	}
}

func (t *ToolCall) renderSessionInspectList(th *theme.Theme, det DeskInspectListDetails, cols int) []string {
	effW := max(1, cols-1)
	t.foldable = len(det.Sessions) > 0 || det.OfflineCount > 0 || len(det.Overlaps) > 0 || len(det.Handoffs) > 0
	if !t.expanded {
		return []string{t.renderDeskToolHeader(th, effW, deskInspectListSummary(th, det))}
	}

	header := t.renderDeskToolHeader(th, effW, "")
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

	rows := []string{header}
	if len(det.Sessions) == 0 {
		msg := "No active sessions attached"
		if det.OfflineCount > 0 {
			msg = fmt.Sprintf("No active sessions (%d offline)", det.OfflineCount)
		}
		rows = append(rows, "  "+th.Fg(th.Muted, ansi.Truncate("└ "+msg, max(1, cols-3), "…")))
		return rows
	}

	for i, s := range det.Sessions {
		if i > 0 {
			rows = append(rows, "")
		}
		startY := len(rows)
		for _, cl := range renderInlineSessionCard(th, s, cardW, now) {
			rows = append(rows, cardPad+cl)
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
	if det.OfflineCount > 0 {
		notes = append(notes, th.Fg(th.Dim, fmt.Sprintf("%d offline", det.OfflineCount)))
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

func (t *ToolCall) renderSessionInspectOne(th *theme.Theme, det DeskInspectOneDetails, cols int) []string {
	effW := max(1, cols-1)
	tailLines := cleanInspectTailLines(det.Tail)
	t.foldable = true
	if !t.expanded {
		return []string{t.renderDeskToolHeader(th, effW, deskInspectOneSummary(th, det, len(tailLines)))}
	}

	header := t.renderDeskToolHeader(th, effW, "")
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
	railItems := make([]string, 0, len(tailLines))
	for _, line := range tailLines {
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
	t.headerRows = 1
	if t.resultData == nil {
		return []string{t.renderDeskToolHeader(th, effW, "")}
	}
	if t.resultData.IsError {
		return t.renderDeskErrorCard(th, effW, "failed")
	}

	lines := cleanInspectTailLines(t.resultData.Content)
	t.foldable = len(lines) > 0 || strings.TrimSpace(t.call.Input) != ""
	if !t.expanded {
		summary := deskActionSummary(t.call.Name, t.call.Input, t.resultData.Content)
		if summary != "" {
			summaryClr := th.Dim
			if strings.Contains(summary, "partial errors") {
				summaryClr = th.Warning
			}
			summary = th.Fg(summaryClr, summary)
		}
		return []string{t.renderDeskToolHeader(th, effW, summary)}
	}

	rows := []string{t.renderDeskToolHeader(th, effW, "")}
	if inputRows := renderExpandedToolInputLines(th, t.call.Input, effW); len(inputRows) > 0 {
		rows = append(rows, inputRows...)
	}
	if len(lines) == 0 {
		return rows
	}

	outRoom := max(1, cols-6)
	for i, l := range lines {
		glyph := "│ "
		if i == len(lines)-1 {
			glyph = "└ "
		}
		rows = append(rows, "  "+th.Fg(th.Border, glyph)+th.Fg(th.Muted, ansi.Truncate(l, outRoom, "…")))
	}
	return rows
}

func (t *ToolCall) renderDeskToolHeader(th *theme.Theme, effW int, summary string) string {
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
	resultContent := ""
	if t.resultData != nil {
		resultContent = t.resultData.Content
	}
	verb, args := renderDeskToolVerbAndArgs(th, t.call.Name, t.call.Input, resultContent, t.memberColors)
	left := th.Fg(iconClr, icon) + " " + th.Style().Fg(th.TextBright).Bold().Render(verb)
	if args != "" {
		left += " " + args
	}
	if summary != "" {
		left += th.Fg(th.Dim, " · ") + summary
	} else if rt := t.runningDetail(th); rt != "" {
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

func cleanInspectTailLines(raw string) []string {
	raw = normalizeNewlines(raw)
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		clean := sanitizeSingleLine(line)
		if clean == "" || strings.HasPrefix(clean, "<desk-report") || clean == "</desk-report>" {
			continue
		}
		out = append(out, clean)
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
		case strings.HasPrefix(p, "[") && strings.HasSuffix(p, "]"):
			continue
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
