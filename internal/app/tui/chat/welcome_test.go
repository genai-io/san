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

	rows := w.Render(ctx, 80)
	if len(rows) != 5 {
		t.Fatalf("expected 5 rows, got %d: %q", len(rows), rows)
	}
	wantPlain := []string{
		"",
		"  ▀▀▀",
		"  ▀▀▀▀▀▀      /workspace/genai-io/san",
		"  ▀▀▀▀▀▀▀▀▀",
		"",
	}
	for i, want := range wantPlain {
		if got := ansi.Strip(rows[i]); got != want {
			t.Errorf("row %d = %q, want %q", i, got, want)
		}
	}

	empty := NewWelcome("")
	emptyRows := empty.Render(ctx, 80)
	if got := ansi.Strip(emptyRows[2]); got != "  ▀▀▀▀▀▀" {
		t.Fatalf("empty CWD row 2 = %q, want %q", got, "  ▀▀▀▀▀▀")
	}

	narrow := w.Render(ctx, 24)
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

	tiny := w.Render(ctx, 12)
	tinyLine := ansi.Strip(tiny[1])
	if !strings.HasPrefix(tinyLine, "San") {
		t.Fatalf("tiny row = %q, want inset dropped (prefix San)", tinyLine)
	}
	if width := ansi.Width(tinyLine); width >= 12 {
		t.Fatalf("tiny row width = %d, want < 12 (%q)", width, tinyLine)
	}
}

func TestWelcomeInlineImageProtocols(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proto ansi.ImageProtocol
		want  string
	}{
		{"kitty placeholder", ansi.ImageProtocolKittyPlaceholder, "\U0010EEEE"},
		{"kitty direct", ansi.ImageProtocolKitty, "\x1b_G"},
		{"iterm2", ansi.ImageProtocolITerm2, "\x1b]1337;File="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := NewWelcome("/workspace/genai-io/san")
			var emitted strings.Builder
			ctx := tui.RenderContext{
				Theme:         DarkTheme(),
				ImageProtocol: tc.proto,
				EmitRaw:       func(seq string) { emitted.WriteString(seq) },
			}
			rows := w.Render(ctx, 80)
			if len(rows) != 5 {
				t.Fatalf("expected 5 rows, got %d", len(rows))
			}
			joined := emitted.String() + strings.Join(rows, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("expected %q in rendered output", tc.want)
			}
			if !strings.Contains(ansi.Strip(rows[2]), "/workspace/genai-io/san") {
				t.Fatalf("expected cwd on middle row, got %q", ansi.Strip(rows[2]))
			}
		})
	}
}
