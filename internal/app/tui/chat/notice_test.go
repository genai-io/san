package chat

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/genai-io/sdk-go/pkg/ai"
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

	// Normal pick renders compactly as a hanging child line matching autopilot style.
	n1 := NewAutoRouteNotice(AutoRouteTransition{
		Show:   true,
		Model:  "Gemini 4 Neon",
		Effort: "low",
		Reason: "standard",
	})
	got1 := ansi.Strip(strings.Join(n1.Render(ctx, 80), "\n"))
	if got1 != "  ↳  Gemini 4 Neon (low)" {
		t.Fatalf("standard auto notice = %q", got1)
	}

	// Attached directly beneath UserMessage with no blank line between prompt and route line,
	// including when updated asynchronously inside a tui.List under Kitty image protocol.
	kittyCtx := tui.RenderContext{Theme: LightTheme(), ImageProtocol: ansi.ImageProtocolKitty}
	doc := tui.NewList(NewWelcome("/tmp"))
	_ = doc.Render(kittyCtx, 80)
	um := NewUserMessage("hi")
	doc.Append(um)
	_ = doc.Render(kittyCtx, 80)
	um.SetAutoRoute(AutoRouteTransition{
		Show:   true,
		Model:  "Gemini 4 Helium",
		Reason: "simple greeting",
	})
	docRendered := ansi.Strip(strings.Join(doc.Render(kittyCtx, 80), "\n"))
	if !strings.Contains(docRendered, "❭ hi\n  ↳  Gemini 4 Helium · simple greeting\n") {
		t.Fatalf("tui.List with async SetAutoRoute under Kitty protocol = %q", docRendered)
	}

	// UserMessage with images transitioning ImageProtocolNone -> Kitty -> Kitty must not fall back to stale no-image rows on Frame 3.
	umImg := NewUserMessage("look")
	umImg.SetImages([]ai.Image{{Data: base64.StdEncoding.EncodeToString(sanLogoLightPNG), MediaType: "image/png"}})
	noneRows := umImg.Render(tui.RenderContext{Theme: LightTheme(), ImageProtocol: ansi.ImageProtocolNone}, 80)
	kittyRows1 := umImg.Render(kittyCtx, 80)
	kittyRows2 := umImg.Render(kittyCtx, 80)
	if len(kittyRows1) <= len(noneRows) || len(kittyRows2) != len(kittyRows1) {
		t.Fatalf("image rows regressed across protocol switch: none=%d kitty1=%d kitty2=%d", len(noneRows), len(kittyRows1), len(kittyRows2))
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
	if got2 != "  ↳  ↑ Gemini 4 Neon (high) · complex" {
		t.Fatalf("escalated auto notice = %q", got2)
	}

	// StatusBar displays "◈ Model (effort) · cached 18k" on wide terminals, drops reason on narrow ones,
	// and omits redundant per-turn router labels already shown in the transcript.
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
	if !strings.Contains(wide, "◈ Gemini 4 Neon (low)") || !strings.Contains(wide, "cached 18k") {
		t.Fatalf("wide auto status bar = %q", wide)
	}
	narrow := ansi.Strip(strings.Join(sb.Render(ctx, 44), "\n"))
	if !strings.Contains(narrow, "◈ Gemini 4 Neon (low)") {
		t.Fatalf("narrow auto status bar should preserve auto model: %q", narrow)
	}
	if strings.Contains(narrow, "cached 18k") {
		t.Fatalf("narrow auto status bar should drop low-priority reason first: %q", narrow)
	}

	sb.Update(Status{
		AutoActive:    true,
		ModelName:     "Gemini 4 Helium",
		RouteReason:   "trivial greeting",
		ContextTokens: 4_800,
		ContextWindow: 1_000_000,
	})
	compact := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(compact, "◈ Gemini 4 Helium") || strings.Contains(compact, "trivial greeting") || strings.Contains(compact, "auto →") {
		t.Fatalf("status bar should omit redundant router label and auto arrow: %q", compact)
	}

	// Escalation from simple to standard must say "standard", not "complex".
	nStdEsc := NewAutoRouteNotice(AutoRouteTransition{
		Show:      true,
		Model:     "GPT-5.4",
		Effort:    "medium",
		Reason:    "escalate:standard",
		Escalated: true,
	})
	if got := ansi.Strip(strings.Join(nStdEsc.Render(ctx, 80), "\n")); got != "  ↳  ↑ GPT-5.4 (medium) · standard" {
		t.Fatalf("standard escalation notice = %q", got)
	}

	// Narrow wrapping keeps every continuation line strictly within cols-1.
	for _, row := range n2.Render(ctx, 24) {
		if w := ansi.Width(row); w > 23 {
			t.Fatalf("wrapped auto notice row overflowed cols-1 (23): width=%d row=%q", w, ansi.Strip(row))
		}
	}

	// Pending Auto (before the first turn routes) displays clean "◈ auto" without a premature physical model or 0/1M window.
	sb.Update(Status{
		AutoActive:    true,
		AutoPending:   true,
		ModelName:     "Gemini 4 Carbon",
		ContextWindow: 1_000_000,
	})
	pending := ansi.Strip(strings.Join(sb.Render(ctx, 80), "\n"))
	if !strings.Contains(pending, "◈ auto") || strings.Contains(pending, "Gemini 4 Carbon") || strings.Contains(pending, "unavailable") || strings.Contains(pending, "0/1.0M") {
		t.Fatalf("pending auto status bar = %q", pending)
	}

	// Unavailable Auto pool renders explicit unavailable badge without stale RouteReason.
	sb.Update(Status{AutoActive: true, RouteReason: "sticky 18k"})
	unavail := ansi.Strip(strings.Join(sb.Render(ctx, 80), "\n"))
	if !strings.Contains(unavail, "◈ auto · unavailable") || strings.Contains(unavail, "cached 18k") {
		t.Fatalf("unavailable auto status bar = %q", unavail)
	}
}
