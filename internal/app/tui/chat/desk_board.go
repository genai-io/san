package chat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

type boardCardPalette struct {
	stripe   theme.Color
	bg       theme.Color
	pillBg   theme.Color
	pillFg   theme.Color
	titleFg  theme.Color
	bodyFg   theme.Color
	metaFg   theme.Color
	footerFg theme.Color
	barChar  string
}

func boardFooterFg(th *theme.Theme) theme.Color {
	return adaptiveHex(th, "#8690A0", "#5E6B7C")
}

func CompactBoardModel(raw string) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, " (off)")
	if strings.HasPrefix(s, "auto (") && strings.HasSuffix(s, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "auto ("), ")"))
		if inner != "" {
			s = "auto · " + shortenModelInner(inner)
		}
	}
	return ansi.Truncate(s, 20, "…")
}

func shortenModelInner(s string) string {
	fields := strings.Fields(s)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "claude") {
		return strings.Join(fields[1:], " ")
	}
	if len(fields) >= 3 && strings.EqualFold(fields[0], "gemini") {
		return strings.Join(fields[2:], " ")
	}
	if len(fields) >= 2 && strings.EqualFold(fields[0], "gemini") {
		return strings.Join(fields[1:], " ")
	}
	return s
}

func compactBoardPath(raw string) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "~/") && len(s) <= 18 {
		return s
	}
	clean := filepath.Clean(s)
	sep := string(filepath.Separator)
	parts := strings.Split(strings.Trim(clean, sep), sep)
	if len(parts) <= 2 {
		return s
	}
	return "…/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func compactBoardMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "accept edits", "accept-edits":
		return "accept"
	case "bypass permissions", "yolo":
		return "yolo"
	case "autopilot":
		return "pilot"
	default:
		return sanitizeSingleLine(mode)
	}
}

func formatBoardElapsed(since time.Time, live *desk.Live, now time.Time) string {
	ref := since
	if live != nil && !live.StartedAt.IsZero() {
		ref = live.StartedAt
	}
	if ref.IsZero() {
		return ""
	}
	d := now.Sub(ref)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func renderCardSurfaceRow(th *theme.Theme, stripe, bg theme.Color, barChar string, innerW int, content string) string {
	ellipsis := th.Style().Fg(th.Muted).Bg(bg).Render("…")
	content = ansi.Truncate(content, innerW, ellipsis)
	padR := max(0, innerW-ansi.Width(content))
	lead := th.Style().Fg(stripe).Bg(bg).Render(barChar) + th.Style().Bg(bg).Render("  ")
	tail := th.Style().Bg(bg).Render(strings.Repeat(" ", padR+1))
	return lead + content + tail
}

func composeSplitLineBg(th *theme.Theme, bg theme.Color, left, right string, width int) string {
	if width <= 0 {
		return ""
	}
	ellipsis := th.Style().Fg(th.Muted).Bg(bg).Render("…")
	rw := ansi.Width(right)
	if rw == 0 || rw+4 >= width {
		return ansi.Truncate(left, width, ellipsis)
	}
	maxLeft := width - rw - 2
	left = ansi.Truncate(left, max(1, maxLeft), ellipsis)
	lw := ansi.Width(left)
	gap := max(1, width-lw-rw)
	return left + th.Style().Bg(bg).Render(strings.Repeat(" ", gap)) + right
}

func composeSplitLine(left, right string, width int) string {
	if width <= 0 {
		return ""
	}
	rw := ansi.Width(right)
	if rw == 0 || rw+4 >= width {
		return ansi.Truncate(left, width, "…")
	}
	maxLeft := width - rw - 2
	left = ansi.Truncate(left, max(1, maxLeft), "…")
	lw := ansi.Width(left)
	gap := max(1, width-lw-rw)
	return left + strings.Repeat(" ", gap) + right
}

// DeskLiveFooter renders a live streaming tail at the bottom of a read-only
// Desk Member page while the remote worker is actively running.
type DeskLiveFooter struct {
	tui.Node
	member string
	live   *desk.Live
	frame  int
	now    time.Time
}

func NewDeskLiveFooter(member string, live *desk.Live, now time.Time) *DeskLiveFooter {
	return &DeskLiveFooter{member: member, live: live, now: now}
}

func (f *DeskLiveFooter) Update(live *desk.Live, now time.Time) {
	f.live = live
	f.now = now
	f.Changed()
}

func (f *DeskLiveFooter) AdvanceFrame() {
	f.frame++
	f.Changed()
}

func (f *DeskLiveFooter) Render(ctx tui.RenderContext, width int) []string {
	if f.live == nil || width <= 0 {
		return nil
	}
	return f.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		if f.live.Tool != "" {
			rawInput := f.live.ToolArgs
			if rawInput == "" && f.live.Detail != "" {
				key := "path"
				if tool.IsShellTool(f.live.Tool) {
					key = "command"
				}
				if b, err := json.Marshal(map[string]string{key: f.live.Detail}); err == nil {
					rawInput = string(b)
				}
			}
			tc := NewToolCall("", f.live.Tool, rawInput, 4, 4)
			if !f.live.StartedAt.IsZero() {
				tc.startedAt = f.live.StartedAt
			}
			if !f.now.IsZero() {
				now := f.now
				tc.now = func() time.Time { return now }
			}
			tc.frame = f.frame
			if snip := strings.TrimSpace(f.live.Snippet); snip != "" {
				tc.progress = &ToolProgress{Tail: snip}
			}
			return tc.Render(ctx, cols)
		}
		label := "Thinking"
		if f.live.Phase == "text" {
			label = "Responding"
		}
		elapsed := formatBoardElapsed(time.Time{}, f.live, f.now)
		head := LiveStar(th, f.frame) + " " + th.Fg(th.Muted, label)
		if elapsed != "" {
			head += th.Fg(th.Dim, " · "+elapsed)
		}
		out := []string{ansi.Truncate(head, max(1, cols-1), "…")}
		if f.live.Phase == "text" {
			if snip := sanitizeSingleLine(f.live.Snippet); snip != "" {
				out = append(out, continuationGutter+th.Fg(th.Text, ansi.Truncate(snip, max(1, cols-5), "…")))
			}
		}
		return append(out, "")
	})
}

// NewDeskTerminalSnapshot renders a captured external terminal screen inside a
// subtle verbatim surface block so ANSI/markdown artifacts never break layout.
func NewDeskTerminalSnapshot(backend, screen string) *Annotation {
	return newCustomAnnotation(func(ctx tui.RenderContext, cols int) []string {
		if cols <= 0 {
			return nil
		}
		th := ctx.ThemeOrDefault()
		inset := 2
		if cols < 40 {
			inset = 1
		}
		cardW := max(16, cols-inset*2)
		pad := strings.Repeat(" ", inset)
		innerW := max(10, cardW-4)
		bg := th.SurfaceBg
		stripe := th.Muted

		label := "terminal screen"
		if backend != "" {
			label = backend + " · live screen"
		}
		title := th.Style().Fg(th.Muted).Bg(bg).Bold().Render(label)
		lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
		out := make([]string, 0, len(lines)+4)
		out = append(out, pad+renderCardSurfaceRow(th, stripe, bg, "▎", innerW, title))
		for _, raw := range lines {
			clean := sanitizeTerminalDisplayLine(ansi.Strip(raw))
			styled := th.Style().Fg(th.Text).Bg(bg).Render(clean)
			out = append(out, pad+renderCardSurfaceRow(th, stripe, bg, "▎", innerW, styled))
		}
		out = append(out, "")
		return out
	})
}

func sanitizeTerminalDisplayLine(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
