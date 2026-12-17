package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestQueuePreviewUsesDistinctPendingStyleAndStacksUpToThreeRows(t *testing.T) {
	q := NewQueuePreview()
	q.SetItems([]string{"run make test"})

	for _, th := range []*tui.RenderContext{
		{Theme: DarkTheme(), Viewport: term.Size{Width: 80, Height: 24}},
		{Theme: LightTheme(), Viewport: term.Size{Width: 80, Height: 24}},
	} {
		lines := q.Render(*th, 80)
		if len(lines) != 1 {
			t.Fatalf("expected 1 row, got %d", len(lines))
		}
		raw := lines[0]
		plain := ansi.Strip(raw)

		if !strings.HasPrefix(plain, userPromptGlyph+"run make test") {
			t.Fatalf("expected row to start with prompt glyph %q, got %q", userPromptGlyph, plain)
		}
		if strings.Contains(plain, "Queued") {
			t.Fatalf("expected row to omit 'Queued' label, got %q", plain)
		}
		if !strings.Contains(plain, "↑ edit · Ctrl+U clear") {
			t.Fatalf("expected right-aligned hint, got %q", plain)
		}
		if strings.Contains(raw, "\x1b[48;") {
			t.Fatalf("expected no background fill ANSI sequence, got %q", raw)
		}
		wantPrefix := th.Theme.Style().Fg(th.Theme.Warning).Bold().Render(userPromptGlyph)
		if !strings.HasPrefix(raw, wantPrefix) {
			t.Fatalf("expected pending prompt glyph styled with Warning to distinguish from sent Focus glyph, got %q", raw)
		}
		wantBody := th.Theme.Fg(th.Theme.Muted, "run make test")
		if !strings.Contains(raw, wantBody) {
			t.Fatalf("expected pending body styled with Muted to distinguish from sent Text, got %q", raw)
		}
	}

	// Up to 3 queued prompts render directly as separate rows, with hints on the last row.
	q.SetItems([]string{"first task", "second task", "third task"})
	normalCtx := tui.RenderContext{Theme: LightTheme(), Viewport: term.Size{Width: 90, Height: 26}}
	stacked := q.Render(normalCtx, 90)
	if len(stacked) != 3 {
		t.Fatalf("expected 3 stacked rows, got %d: %v", len(stacked), stacked)
	}
	if strings.Contains(ansi.Strip(stacked[0]), "↑ edit") || strings.Contains(ansi.Strip(stacked[1]), "↑ edit") {
		t.Fatalf("expected hints only on the last queued row, got %q / %q", ansi.Strip(stacked[0]), ansi.Strip(stacked[1]))
	}
	if !strings.Contains(ansi.Strip(stacked[2]), "third task") || !strings.Contains(ansi.Strip(stacked[2]), "↑ edit · Ctrl+U clear") {
		t.Fatalf("expected last row to show third task and hint, got %q", ansi.Strip(stacked[2]))
	}

	// More than 3 items show the first 3 and "+N more queued" on the 3rd row.
	q.SetItems([]string{"first task", "second task", "third task", "fourth task"})
	overflow := q.Render(normalCtx, 90)
	if len(overflow) != 3 {
		t.Fatalf("expected 3 rows on overflow, got %d", len(overflow))
	}
	if !strings.Contains(ansi.Strip(overflow[2]), "+1 more queued") {
		t.Fatalf("expected +1 more queued on 3rd row, got %q", ansi.Strip(overflow[2]))
	}

	// Short viewport (<= 18 rows) collapses to 1 compact row.
	shortCtx := tui.RenderContext{Theme: DarkTheme(), Viewport: term.Size{Width: 90, Height: 18}}
	short := q.Render(shortCtx, 90)
	if len(short) != 1 || !strings.Contains(ansi.Strip(short[0]), "+3 more queued") {
		t.Fatalf("expected 1 compact row with +3 more queued on short viewport, got %v", short)
	}

	// Expanded selection view still omits 'Queued' and background fill.
	q.SetSelectIdx(0)
	expanded := q.Render(normalCtx, 80)
	if len(expanded) != 5 {
		t.Fatalf("expected 5 expanded rows (header + 4 items), got %d", len(expanded))
	}
	if strings.Contains(ansi.Strip(expanded[0]), "Queued") {
		t.Fatalf("expected expanded header to omit 'Queued' label, got %q", ansi.Strip(expanded[0]))
	}
	for i, row := range expanded {
		if strings.Contains(row, "\x1b[48;") {
			t.Fatalf("expected no background fill on expanded row %d, got %q", i, row)
		}
	}
}
