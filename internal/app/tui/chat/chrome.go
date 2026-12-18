package chat

import (
	"fmt"
	"strings"
	"time"

	xansi "github.com/charmbracelet/x/ansi"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

// LiveDotFPS is the frame interval every live indicator advances on.
const LiveDotFPS = 360 * time.Millisecond

const (
	// MemoryMark identifies a memory being read or supplied as context.
	MemoryMark = "✢"
	// ThinkingMark leads reasoning, distinct from the reply/tool ● dot.
	ThinkingMark = "✦"
	// RecapMark marks a return recap entry.
	RecapMark = "※"

	toolIconWidth         = 2
	continuationGutter    = "  "
	nestedBodyPrefix      = "  ┊ "
	nestedBodyBlankPrefix = "  ┊"
	nestedTrailerPrefix   = "  └ "
	alignedRowMinGap      = 2
)

func isLight(th *theme.Theme) bool {
	return th != nil && th.Appearance == theme.AppearanceLight
}

func adaptiveHex(th *theme.Theme, darkHex, lightHex string) theme.Color {
	if isLight(th) {
		return theme.Hex(lightHex)
	}
	return theme.Hex(darkHex)
}

func breathColor(frame int, colors [6]theme.Color) theme.Color {
	idx := frame % len(colors)
	if idx < 0 {
		idx += len(colors)
	}
	return colors[idx]
}

// LiveDot renders San's breathing ● indicator for an in-flight action.
func LiveDot(th *theme.Theme, frame int) string {
	return liveDotMark(th, "●", frame)
}

// LiveMemory renders a breathing ✢ indicator for an in-flight memory read.
func LiveMemory(th *theme.Theme, frame int) string {
	return liveDotMark(th, MemoryMark, frame)
}

func liveDotMark(th *theme.Theme, mark string, frame int) string {
	if th == nil {
		th = DarkTheme()
	}
	faint := adaptiveHex(th, "#4B5260", "#F4F4F5")
	mid := adaptiveHex(th, "#8E96A4", "#7F7F80")
	seq := [6]theme.Color{faint, faint, mid, th.TextBright, th.TextBright, mid}
	return th.Fg(breathColor(frame, seq), mark)
}

// LiveTaskDot renders a breathing ● for a running tracker task, keeping a
// readable dark floor against light backgrounds.
func LiveTaskDot(th *theme.Theme, frame int) string {
	if th == nil {
		th = DarkTheme()
	}
	faint := adaptiveHex(th, "#4B5260", "#788391")
	mid := adaptiveHex(th, "#8E96A4", "#64748B")
	peak := th.TextBright
	if isLight(th) {
		peak = theme.Hex("#334155")
	}
	seq := [6]theme.Color{faint, faint, mid, peak, peak, mid}
	return th.Fg(breathColor(frame, seq), "●")
}

func starBreathColor(th *theme.Theme, frame int) theme.Color {
	if th == nil {
		th = DarkTheme()
	}
	faint := adaptiveHex(th, "#4B5260", "#E4E4E7")
	mid := adaptiveHex(th, "#737B8A", "#A1A1AA")
	seq := [6]theme.Color{faint, mid, th.Muted, th.Text, th.Muted, mid}
	return breathColor(frame, seq)
}

// LiveStar renders the bold breathing ✦ indicator while waiting for a reply.
func LiveStar(th *theme.Theme, frame int) string {
	if th == nil {
		th = DarkTheme()
	}
	return th.Style().Fg(starBreathColor(th, frame)).Bold().Render(ThinkingMark)
}

// LiveRecap renders the breathing ※ indicator while generating a return recap.
func LiveRecap(th *theme.Theme, frame int) string {
	if th == nil {
		th = DarkTheme()
	}
	return th.Fg(starBreathColor(th, frame), RecapMark)
}

// visibleLine strips terminal in-place carriage-return overwrites while leaving
// a trailing CRLF intact.
func visibleLine(line string) string {
	line = strings.TrimSuffix(line, "\r")
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		return line[i+1:]
	}
	return line
}

func isVisuallyBlankLine(line string) bool {
	plain := strings.TrimSpace(ansi.Strip(line))
	return plain == "" || ansi.Width(plain) == 0
}

// normalizeDisplayLines drops leading/trailing blank rows and collapses runs
// of consecutive blank rows into a single empty line.
func normalizeDisplayLines(content string) []string {
	var out []string
	pendingBlank := false
	for line := range strings.SplitSeq(content, "\n") {
		line = visibleLine(line)
		if isVisuallyBlankLine(line) {
			if len(out) > 0 {
				pendingBlank = true
			}
			continue
		}
		if pendingBlank {
			out = append(out, "")
			pendingBlank = false
		}
		out = append(out, line)
	}
	return out
}

// renderNestedBodyLines renders content under San's continuous vertical rail
// ("  ┊ "), keeping wrapped lines aligned and preserving blank rows with a
// continuous rail.
func renderNestedBodyLines(th *theme.Theme, content string, width int) []string {
	lines := normalizeDisplayLines(content)
	if len(lines) == 0 {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	var out []string
	for _, line := range lines {
		if line == "" {
			if width < ansi.Width(nestedBodyBlankPrefix) {
				out = append(out, "")
			} else {
				out = append(out, th.Fg(th.Dim, nestedBodyBlankPrefix))
			}
			continue
		}
		expanded := strings.ReplaceAll(visibleLine(line), "\t", "    ")
		wrapW := max(1, width-ansi.Width(nestedBodyPrefix))
		segments := strings.Split(xansi.Hardwrap(expanded, wrapW, true), "\n")
		for len(segments) > 1 && isVisuallyBlankLine(segments[len(segments)-1]) {
			segments = segments[:len(segments)-1]
		}
		for _, seg := range segments {
			if strings.Contains(seg, "\x1b[") {
				out = append(out, th.Fg(th.Dim, nestedBodyPrefix)+seg)
			} else {
				out = append(out, th.Fg(th.Dim, nestedBodyPrefix+seg))
			}
		}
	}
	return out
}

func renderNestedTrailerLine(th *theme.Theme, summary string, clr theme.Color) string {
	return th.Fg(clr, nestedTrailerPrefix+summary)
}

func renderGutteredProseLines(prefix, continuation string, style theme.Style, text string, width int) []string {
	if width <= 0 {
		width = 80
	}
	room := max(1, width-max(ansi.Width(prefix), ansi.Width(continuation)))
	wrapped := WrapProse(text, room)
	if len(wrapped) == 0 {
		return []string{prefix}
	}
	out := make([]string, 0, len(wrapped))
	cur := prefix
	for _, line := range wrapped {
		out = append(out, cur+style.Render(line))
		cur = continuation
	}
	return out
}

func renderGutteredLines(prefix, wrapPrefix string, style theme.Style, line string, width int) []string {
	if width <= 0 {
		width = 80
	}
	line = strings.ReplaceAll(line, "\t", "    ")
	wrapW := max(1, width-ansi.Width(prefix))
	var out []string
	cur := prefix
	for seg := range strings.SplitSeq(xansi.Hardwrap(line, wrapW, true), "\n") {
		if strings.Contains(cur, "\x1b[") {
			out = append(out, cur+style.Render(seg))
		} else {
			out = append(out, style.Render(cur+seg))
		}
		cur = wrapPrefix
	}
	return out
}

func messagePreview(text string) string {
	return strings.Join(strings.Fields(ansi.Strip(text)), " ")
}

func agentDescription(name, desc string) string {
	name, desc = strings.TrimSpace(name), strings.TrimSpace(desc)
	for name != "" && len(desc) >= len(name) && strings.EqualFold(desc[:len(name)], name) {
		rest := strings.TrimSpace(desc[len(name):])
		if rest == "" {
			return ""
		}
		found := false
		for _, sep := range []string{":", "：", "·"} {
			if after, ok := strings.CutPrefix(rest, sep); ok {
				desc, found = strings.TrimSpace(after), true
				break
			}
		}
		if !found {
			break
		}
	}
	return desc
}

func renderMemberLine(th *theme.Theme, icon, dir, name, subject string, width int, colors map[string]int, notes ...string) string {
	return renderIdentityMessageLine(th, icon, dir, "@"+name, subject, width, memberColor(th, name, colors), notes...)
}

func renderIdentityMessageLine(th *theme.Theme, icon, dir, name, subject string, width int, tone theme.Color, notes ...string) string {
	if width <= 0 {
		width = 80
	}
	leading := th.Fg(tone, icon+" ") + th.Fg(th.Text, dir+" ")
	head := leading + th.Style().Fg(tone).Bold().Render(messagePreview(name))
	subject = messagePreview(subject)
	headWidth := width
	detail := ""
	for _, note := range notes {
		if note == "" {
			continue
		}
		minHead := ansi.Width(head)
		var suffix string
		if detail == "" {
			suffix = " · " + note
			minHead = min(minHead, ansi.Width(leading)+2)
		} else {
			suffix = " (" + note + ")"
			if subject != "" {
				minHead += 2 + min(8, ansi.Width(subject))
			}
		}
		if headWidth-ansi.Width(suffix) < minHead {
			break
		}
		detail += th.Fg(th.Dim, suffix)
		headWidth -= ansi.Width(suffix)
	}
	room := headWidth - ansi.Width(head) - 2
	if subject == "" || room < 2 {
		return TruncateText(head, headWidth) + detail
	}
	return head + th.Fg(th.Text, ": "+TruncateText(subject, room)) + detail
}

func renderAgentMessageLine(th *theme.Theme, icon, dir, id, subject string, width int, identities map[string]AgentDisplay, configured map[string]string, members map[string]int, notes ...string) string {
	if identity, ok := identities[id]; ok {
		return renderIdentityMessageLine(th, icon, dir, AgentDisplayName(identity, identities), subject, width, agentIdentityColor(th, identity, configured), notes...)
	}
	if _, member := members[id]; member || id == "main" {
		return renderMemberLine(th, icon, dir, id, subject, width, members, notes...)
	}
	return renderIdentityMessageLine(th, icon, dir, shortAgentDisplayID(id), subject, width, memberColor(th, id, members), notes...)
}

func formatAlignedRow(icon, name string, colWidth int, info string) string {
	gap := max(colWidth-ansi.Width(name), alignedRowMinGap)
	return fmt.Sprintf("%s  %s%s%s", icon, name, strings.Repeat(" ", gap), info)
}
