package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestNoticeAlignmentIconsAndInPlaceUpdate(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}

	n := NewNotice(NoticeInfo, "Fetching Copilot quota…")
	got := ansi.Strip(strings.Join(n.Render(ctx, 80), "\n"))
	if got != "○ Fetching Copilot quota…\n" {
		t.Fatalf("info notice = %q, want %q", got, "○ Fetching Copilot quota…\n")
	}

	// Updating in place swaps icon and body on the same component without extra indent.
	n.Set(NoticeSuccess, "Copilot Premium 10.4% left (17d 12h)")
	got = ansi.Strip(strings.Join(n.Render(ctx, 80), "\n"))
	if got != "✓ Copilot Premium 10.4% left (17d 12h)\n" {
		t.Fatalf("updated success notice = %q, want %q", got, "✓ Copilot Premium 10.4% left (17d 12h)\n")
	}

	// Multi-line body wraps/continues on column 2, aligned under the first line's text.
	n.Set(NoticeWarning, "line one\nline two")
	got = ansi.Strip(strings.Join(n.Render(ctx, 80), "\n"))
	if got != "⚠ line one\n  line two\n" {
		t.Fatalf("multiline warning notice = %q, want %q", got, "⚠ line one\n  line two\n")
	}
}

func TestAutoRouteNoticeAndStatusBarDisplay(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}

	// Normal pick omits noisy "standard" reason, includes effort cleanly.
	n1 := NewAutoRouteNotice(AutoRouteTransition{
		Show:   true,
		Model:  "Gemini 4 Neon",
		Effort: "low",
		Reason: "standard",
	})
	got1 := ansi.Strip(strings.Join(n1.Render(ctx, 80), "\n"))
	if got1 != "◈ Auto → Gemini 4 Neon (low)\n" {
		t.Fatalf("standard auto notice = %q", got1)
	}

	// Escalation renders crisp upward arrow and human-readable reason.
	n2 := NewAutoRouteNotice(AutoRouteTransition{
		Show:      true,
		Model:     "Gemini 4 Neon",
		Effort:    "high",
		Reason:    "escalate:complex-task",
		Escalated: true,
	})
	got2 := ansi.Strip(strings.Join(n2.Render(ctx, 80), "\n"))
	if got2 != "◈ Auto ↑ Gemini 4 Neon (high) · complex\n" {
		t.Fatalf("escalated auto notice = %q", got2)
	}

	// StatusBar displays "◈ auto → Model (effort) · cached 18k" on wide terminals and drops reason first on narrow ones.
	sb := NewStatusBar()
	sb.Update(Status{
		AutoActive:    true,
		ModelName:     "Gemini 4 Neon",
		Thinking:      "low",
		RouteReason:   "sticky 18k",
		ContextTokens: 18_000,
		ContextWindow: 1_000_000,
	})
	wide := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(wide, "◈ auto → Gemini 4 Neon (low)") || !strings.Contains(wide, "cached 18k") {
		t.Fatalf("wide auto status bar = %q", wide)
	}
	narrow := ansi.Strip(strings.Join(sb.Render(ctx, 48), "\n"))
	if !strings.Contains(narrow, "◈ auto → Gemini 4 Neon (low)") {
		t.Fatalf("narrow auto status bar should preserve auto model: %q", narrow)
	}
	if strings.Contains(narrow, "cached 18k") {
		t.Fatalf("narrow auto status bar should drop low-priority reason first: %q", narrow)
	}

	// Unavailable Auto pool renders explicit unavailable badge.
	sb.Update(Status{AutoActive: true})
	unavail := ansi.Strip(strings.Join(sb.Render(ctx, 80), "\n"))
	if !strings.Contains(unavail, "◈ auto · unavailable") {
		t.Fatalf("unavailable auto status bar = %q", unavail)
	}
}
