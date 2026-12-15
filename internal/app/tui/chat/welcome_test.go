package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestWelcomeLeftInsetAndNarrowFallback(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}
	w := NewWelcome("/workspace/genai-io/san")

	rows := w.Render(ctx, 80).Rows
	if len(rows) != 5 { // leading blank + 3 emblem rows + trailing blank
		t.Fatalf("expected 5 rows, got %d: %q", len(rows), rows)
	}
	wantPlain := []string{
		"",
		"  ▀▀▀▀▀▀▀▀",
		"  ▀▀▀  ▀▀▀   /workspace/genai-io/san",
		"  ▀▀ ▀▀ ▀▀",
		"",
	}
	for i, want := range wantPlain {
		if got := ansi.Strip(rows[i]); got != want {
			t.Errorf("row %d = %q, want %q", i, got, want)
		}
	}

	// Empty CWD keeps 2-col inset without trailing spaces.
	empty := NewWelcome("")
	emptyRows := empty.Render(ctx, 80).Rows
	if got := ansi.Strip(emptyRows[2]); got != "  ▀▀▀  ▀▀▀" {
		t.Fatalf("empty CWD row 2 = %q, want %q", got, "  ▀▀▀  ▀▀▀")
	}

	// Narrow width keeps inset and never overflows width-1.
	narrow := w.Render(ctx, 24).Rows
	if len(narrow) != 3 {
		t.Fatalf("narrow expected 3 rows, got %d", len(narrow))
	}
	narrowLine := ansi.Strip(narrow[1])
	if !strings.HasPrefix(narrowLine, "  San") {
		t.Fatalf("narrow row = %q, want 2-col inset before San", narrowLine)
	}
	if width := ansi.Width(narrowLine); width >= 24 {
		t.Fatalf("narrow row width = %d, want < 24 (%q)", width, narrowLine)
	}

	// Ultra-narrow (< 16 cols) drops inset and stays bounded.
	tiny := w.Render(ctx, 12).Rows
	tinyLine := ansi.Strip(tiny[1])
	if !strings.HasPrefix(tinyLine, "San") {
		t.Fatalf("tiny row = %q, want inset dropped (prefix San)", tinyLine)
	}
	if width := ansi.Width(tinyLine); width >= 12 {
		t.Fatalf("tiny row width = %d, want < 12 (%q)", width, tinyLine)
	}
}
