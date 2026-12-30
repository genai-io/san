package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestCompactBoundaryCollapsedExpandedAndCleanup(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme(), Viewport: term.Size{Width: 100, Height: 30}}

	cb := NewCompactBoundary(CompactBoundaryInfo{
		OriginalCount: 42,
		TokensBefore:  128_000,
		Trigger:       "manual",
		Summary:       core.CompactSummaryPrefix + "<summary>\n**Goal:** Keep memory bounded\n\n- Prune old nodes\n</summary>\n\n<system-reminder>internal</system-reminder>",
	})

	collapsed := ansi.Strip(strings.Join(cb.Render(ctx, 100), "\n"))
	if !strings.Contains(collapsed, "── ≡ Compacted 42 messages · 128.0k tokens") {
		t.Fatalf("unexpected collapsed compact divider:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "ctrl+o to inspect") {
		t.Fatalf("expected inspect hint when summary present:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "Keep memory bounded") || strings.Contains(collapsed, "internal") {
		t.Fatalf("collapsed compact divider leaked summary body:\n%s", collapsed)
	}

	if !cb.HandleClick(tui.MouseEvent{Y: 0}) {
		t.Fatal("expected click on row 0 to expand compact boundary")
	}
	expanded := ansi.Strip(strings.Join(cb.Render(ctx, 100), "\n"))
	if !strings.Contains(expanded, "Keep memory bounded") || !strings.Contains(expanded, "Prune old nodes") {
		t.Fatalf("expanded compact boundary missing cleaned summary:\n%s", expanded)
	}
	if strings.Contains(expanded, "<summary>") || strings.Contains(expanded, "<system-reminder>") || strings.Contains(expanded, core.CompactSummaryPrefix) {
		t.Fatalf("expanded compact boundary leaked raw wrapper tags:\n%s", expanded)
	}
	if !strings.Contains(expanded, "│ ") || !strings.Contains(expanded, "└ ") {
		t.Fatalf("expected San │ / └ rail in expanded summary:\n%s", expanded)
	}

	// Replayed legacy summary without count renders "≡ Conversation compacted."
	legacy := NewCompactBoundary(CompactBoundaryInfo{Summary: "older summary"})
	legacyPlain := ansi.Strip(strings.Join(legacy.Render(ctx, 80), "\n"))
	if !strings.Contains(legacyPlain, "≡ Conversation compacted.") {
		t.Fatalf("unexpected legacy compact divider:\n%s", legacyPlain)
	}

	// Narrow width never overflows.
	for _, w := range []int{12, 24, 40} {
		for _, line := range cb.Render(ctx, w) {
			if got := ansi.Width(line); got > w {
				t.Fatalf("width=%d: line overflowed (%d > %d): %q", w, got, w, ansi.Strip(line))
			}
		}
	}

	// Prefix-only empty summary must not be foldable or render raw prefix.
	empty := NewCompactBoundary(CompactBoundaryInfo{Summary: core.CompactSummaryPrefix + "   \n"})
	if empty.Foldable() || empty.HandleClick(tui.MouseEvent{Y: 0}) {
		t.Fatal("prefix-only summary must not be foldable")
	}
	if plain := ansi.Strip(strings.Join(empty.Render(ctx, 80), "\n")); strings.Contains(plain, "Previous context") || strings.Contains(plain, "ctrl+o") {
		t.Fatalf("prefix-only compact boundary leaked prefix or hint:\n%s", plain)
	}

	// Click before first Render still expands when summary is non-empty.
	clickFirst := NewCompactBoundary(CompactBoundaryInfo{Summary: "ready before render"})
	if !clickFirst.HandleClick(tui.MouseEvent{Y: 0}) {
		t.Fatal("expected HandleClick to work before first Render")
	}
	if plain := ansi.Strip(strings.Join(clickFirst.Render(ctx, 80), "\n")); !strings.Contains(plain, "ready before render") {
		t.Fatalf("expected expanded summary after pre-render click:\n%s", plain)
	}
}
