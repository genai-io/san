package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestSideNotePendingAndSettledRendering(t *testing.T) {
	ctx := tui.RenderContext{
		Theme:    DarkTheme(),
		Viewport: term.Size{Width: 120, Height: 30},
	}

	sn := NewSideNote("What does StateActive do?")
	sn.started = time.Now().Add(-1500 * time.Millisecond)

	pendingRows := sn.Render(ctx, 120).Rows
	pendingPlain := ansi.Strip(strings.Join(pendingRows, "\n"))
	if !strings.HasPrefix(pendingPlain, "● ") {
		t.Fatalf("expected col-0 LiveDot in pending SideNote:\n%s", pendingPlain)
	}
	for _, want := range []string{"btw", "What does StateActive do?", "· 1.5s"} {
		if !strings.Contains(pendingPlain, want) {
			t.Fatalf("pending SideNote missing %q:\n%s", want, pendingPlain)
		}
	}
	for i, row := range pendingRows {
		if w := ansi.Width(row); w > 120 {
			t.Fatalf("pending row %d exceeded width 120: got %d", i, w)
		}
	}

	// Settle with multi-line Markdown answer; should use ◇ col-0 marker and │ / └ rail.
	sn.SetAnswer("`StateActive` injects metadata into the system prompt.\n\n- Available to model\n- Available as slash command", false)
	if sn.Active() {
		t.Fatalf("settled SideNote should not be Active()")
	}
	settledRows := sn.Render(ctx, 120).Rows
	settledPlain := ansi.Strip(strings.Join(settledRows, "\n"))
	if !strings.HasPrefix(settledPlain, "◇ ") {
		t.Fatalf("expected col-0 ◇ marker on settled SideNote:\n%s", settledPlain)
	}
	for _, want := range []string{"btw", "What does StateActive do?", "StateActive", "Available to model", "1.5s", "  │ ", "  └ "} {
		if !strings.Contains(settledPlain, want) {
			t.Errorf("settled SideNote missing %q:\n%s", want, settledPlain)
		}
	}
	for i, row := range settledRows {
		if w := ansi.Width(row); w > 120 {
			t.Errorf("settled row %d exceeded width 120: got %d", i, w)
		}
	}
}

func TestSideNoteSettledReplayAndErrorStyle(t *testing.T) {
	ctx := tui.RenderContext{
		Theme:    LightTheme(),
		Viewport: term.Size{Width: 100, Height: 24},
	}

	okNote := NewSideNoteSettled("quick check", "All good.")
	okPlain := ansi.Strip(strings.Join(okNote.Render(ctx, 100).Rows, "\n"))
	if !strings.Contains(okPlain, "· aside") || !strings.Contains(okPlain, "  └ ") || !strings.Contains(okPlain, "All good.") {
		t.Fatalf("replayed SideNote missing aside badge, closed rail, or answer:\n%s", okPlain)
	}

	errNote := NewSideNoteSettled("quick check", "Error: context deadline exceeded")
	errPlain := ansi.Strip(strings.Join(errNote.Render(ctx, 100).Rows, "\n"))
	if !strings.Contains(errPlain, "· error") || !strings.Contains(errPlain, "  └ ") || !strings.Contains(errPlain, "context deadline exceeded") {
		t.Fatalf("error SideNote missing error badge, closed rail, or message:\n%s", errPlain)
	}

	// Sanitize ANSI/CRLF inputs and never overflow very narrow widths (including blank lines in markdown body).
	dirty := NewSideNoteSettled("check \x1b[31mred\x1b[0m\r\nquestion", "Error: line1\r\n\x1b[31mline2\x1b[0m")
	dirtyPlain := ansi.Strip(strings.Join(dirty.Render(ctx, 80).Rows, "\n"))
	if strings.Contains(dirtyPlain, "\r") || !strings.Contains(dirtyPlain, "check red question") || !strings.Contains(dirtyPlain, "line2") {
		t.Fatalf("dirty SideNote was not sanitized cleanly:\n%s", dirtyPlain)
	}
	multi := NewSideNoteSettled("narrow", "para one\n\npara two")
	for cols := 1; cols <= 6; cols++ {
		for i, r := range multi.Render(ctx, cols).Rows {
			if w := ansi.Width(ansi.Strip(r)); w > cols {
				t.Fatalf("cols=%d row %d width=%d exceeds cols (%q)", cols, i, w, ansi.Strip(r))
			}
		}
	}
}
