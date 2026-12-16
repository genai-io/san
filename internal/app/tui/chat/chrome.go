package chat

import (
	"time"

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

func breathColor(th *theme.Theme, frame int, colors [6]theme.Color) theme.Color {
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
	faint := adaptiveHex(th, "#232327", "#F4F4F5")
	mid := adaptiveHex(th, "#8F8F90", "#7F7F80")
	seq := [6]theme.Color{faint, faint, mid, th.TextBright, th.TextBright, mid}
	return th.Fg(breathColor(th, frame, seq), mark)
}

// LiveTaskDot renders a breathing ● for a running tracker task, keeping a
// readable dark floor against light backgrounds.
func LiveTaskDot(th *theme.Theme, frame int) string {
	if th == nil {
		th = DarkTheme()
	}
	faint := adaptiveHex(th, "#232327", "#788391")
	mid := adaptiveHex(th, "#8F8F90", "#64748B")
	peak := th.TextBright
	if isLight(th) {
		peak = th.Focus
	}
	seq := [6]theme.Color{faint, faint, mid, peak, peak, mid}
	return th.Fg(breathColor(th, frame, seq), "●")
}

func starBreathColor(th *theme.Theme, frame int) theme.Color {
	if th == nil {
		th = DarkTheme()
	}
	faint := adaptiveHex(th, "#3F3F46", "#E4E4E7")
	mid := adaptiveHex(th, "#6E7480", "#A1A1AA")
	seq := [6]theme.Color{faint, mid, th.Dim, th.Text, th.Dim, mid}
	return breathColor(th, frame, seq)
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
