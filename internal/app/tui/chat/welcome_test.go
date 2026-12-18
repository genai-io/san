package chat

import (
	"regexp"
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
		"  ▀▀▀▀▀▀▀▀",
		"  ▀▀▀▀▀▀▀▀   /workspace/genai-io/san",
		"  ▀▀▀▀▀▀▀▀",
		"",
	}
	for i, want := range wantPlain {
		if got := ansi.Strip(rows[i]); got != want {
			t.Errorf("row %d = %q, want %q", i, got, want)
		}
	}

	empty := NewWelcome("")
	emptyRows := empty.Render(ctx, 80)
	if got := ansi.Strip(emptyRows[2]); got != "  ▀▀▀▀▀▀▀▀" {
		t.Fatalf("empty CWD row 2 = %q, want %q", got, "  ▀▀▀▀▀▀▀▀")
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
	cufRe := regexp.MustCompile(`\x1b\[\d*C`)
	for _, tc := range []struct {
		name     string
		proto    ansi.ImageProtocol
		want     string
		wantRows int
		cwdRow   int
	}{
		{"kitty placeholder", ansi.ImageProtocolKittyPlaceholder, "\U0010EEEE", 5, 2},
		{"kitty direct", ansi.ImageProtocolKitty, "\x1b_G", 6, 4},
		{"iterm2", ansi.ImageProtocolITerm2, "\x1b]1337;File=", 6, 4},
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
			if len(rows) != tc.wantRows {
				t.Fatalf("expected %d rows, got %d", tc.wantRows, len(rows))
			}
			joined := emitted.String() + strings.Join(rows, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("expected %q in rendered output", tc.want)
			}
			cwdRow := rows[tc.cwdRow]
			if !strings.Contains(ansi.Strip(cwdRow), "/workspace/genai-io/san") {
				t.Fatalf("expected cwd on row %d, got %q", tc.cwdRow, ansi.Strip(cwdRow))
			}
			if cufRe.MatchString(cwdRow) {
				t.Fatalf("cwd row must not use CSI CUF positioning: %q", cwdRow)
			}
			if tc.proto != ansi.ImageProtocolKittyPlaceholder {
				if rows[2] != "" {
					t.Fatalf("direct protocol must leave middle image row empty to avoid overwriting image cells, got %q", rows[2])
				}
				if got := ansi.Strip(cwdRow); got != "  /workspace/genai-io/san" {
					t.Fatalf("direct protocol cwd row = %q, want %q", got, "  /workspace/genai-io/san")
				}
			}
			comp := ansi.Composite(cwdRow, "[overlay]", 10, 9, 80)
			if got := ansi.Width(comp); got != 80 {
				t.Fatalf("composited row width = %d, want 80", got)
			}

			empty := NewWelcome("")
			if emptyRows := empty.Render(ctx, 80); len(emptyRows) != 5 {
				t.Fatalf("empty cwd expected 5 rows, got %d", len(emptyRows))
			}
		})
	}
}

func TestWelcomeInvalidateReuploadsKittyAndAdaptsTheme(t *testing.T) {
	w := NewWelcome("/workspace/genai-io/san")
	var darkUpload strings.Builder
	darkCtx := tui.RenderContext{
		Theme:         DarkTheme(),
		ImageProtocol: ansi.ImageProtocolKittyPlaceholder,
		EmitRaw:       func(seq string) { darkUpload.WriteString(seq) },
	}

	w.Render(darkCtx, 80)
	if !strings.Contains(darkUpload.String(), "\x1b_G") {
		t.Fatalf("expected initial Kitty upload")
	}

	var cachedUpload strings.Builder
	darkCtx.EmitRaw = func(seq string) { cachedUpload.WriteString(seq) }
	w.Render(darkCtx, 80)
	if cachedUpload.Len() != 0 {
		t.Fatalf("expected cached render without re-upload")
	}

	w.Invalidate()
	var reupload strings.Builder
	darkCtx.EmitRaw = func(seq string) { reupload.WriteString(seq) }
	w.Render(darkCtx, 80)
	if !strings.Contains(reupload.String(), "\x1b_G") {
		t.Fatalf("expected Kitty re-upload after Invalidate")
	}

	var lightUpload strings.Builder
	lightCtx := tui.RenderContext{
		Theme:         LightTheme(),
		ImageProtocol: ansi.ImageProtocolKittyPlaceholder,
		EmitRaw:       func(seq string) { lightUpload.WriteString(seq) },
	}
	w.Render(lightCtx, 80)
	if !strings.Contains(lightUpload.String(), "\x1b_G") {
		t.Fatalf("expected light theme Kitty upload")
	}
	if lightUpload.String() == darkUpload.String() {
		t.Fatalf("expected distinct light and dark logo PNG payloads")
	}

	zeroRows := w.Render(darkCtx, 0)
	if strings.Contains(strings.Join(zeroRows, "\n"), "[image:") {
		t.Fatalf("zero width must not fall back to widget.Image text label: %q", zeroRows)
	}
}

func TestWelcomeAdaptsLogoColumnsToTerminalCellAspect(t *testing.T) {
	if _, ok := cellSizeFromWinsize(80, 24, 0, 0); ok {
		t.Fatalf("zero pixel dimensions should not report a valid cell size")
	}
	tallCell, ok := cellSizeFromWinsize(100, 40, 900, 840)
	if !ok {
		t.Fatalf("expected valid cell size from 9x21 terminal metrics")
	}

	w := NewWelcome("/workspace/genai-io/san")
	w.SetCellSize(tallCell)
	directCtx := tui.RenderContext{
		Theme:         DarkTheme(),
		ImageProtocol: ansi.ImageProtocolKitty,
	}
	rows := w.Render(directCtx, 80)
	if len(rows) != 6 {
		t.Fatalf("expected 6 rows for direct protocol, got %d", len(rows))
	}
	if !strings.Contains(rows[1], ",c=8,r=3") {
		t.Fatalf("expected tall terminal cells (9x21) to widen equilateral logo to c=8,r=3, got %q", rows[1])
	}
	if rows[2] != "" {
		t.Fatalf("expected empty middle row for direct protocol, got %q", rows[2])
	}
	if got := ansi.Strip(rows[4]); got != "  /workspace/genai-io/san" {
		t.Fatalf("direct protocol cwd row = %q, want %q", got, "  /workspace/genai-io/san")
	}

	var upload strings.Builder
	phCtx := tui.RenderContext{
		Theme:         DarkTheme(),
		ImageProtocol: ansi.ImageProtocolKittyPlaceholder,
		EmitRaw:       func(seq string) { upload.WriteString(seq) },
	}
	phRows := w.Render(phCtx, 80)
	if len(phRows) != 5 {
		t.Fatalf("expected 5 rows for placeholder protocol, got %d", len(phRows))
	}
	if !strings.Contains(upload.String(), ",c=8,r=3") {
		t.Fatalf("expected placeholder upload to widen equilateral logo to c=8,r=3, got %q", upload.String())
	}
	wantWidth := welcomeLeftInset + 8 + welcomeLogoGap + ansi.Width("/workspace/genai-io/san")
	if got := ansi.Width(phRows[2]); got != wantWidth {
		t.Fatalf("placeholder cwd row width for 8-col logo = %d, want %d (%q)", got, wantWidth, ansi.Strip(phRows[2]))
	}
}
