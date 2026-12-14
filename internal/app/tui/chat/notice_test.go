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
	got := ansi.Strip(strings.Join(n.Render(ctx, 80).Rows, "\n"))
	if got != "○ Fetching Copilot quota…\n" {
		t.Fatalf("info notice = %q, want %q", got, "○ Fetching Copilot quota…\n")
	}

	// Updating in place swaps icon and body on the same component without extra indent.
	n.Set(NoticeSuccess, "Copilot Premium 10.4% left (17d 12h)")
	got = ansi.Strip(strings.Join(n.Render(ctx, 80).Rows, "\n"))
	if got != "✓ Copilot Premium 10.4% left (17d 12h)\n" {
		t.Fatalf("updated success notice = %q, want %q", got, "✓ Copilot Premium 10.4% left (17d 12h)\n")
	}

	// Multi-line body wraps/continues on column 2, aligned under the first line's text.
	n.Set(NoticeWarning, "line one\nline two")
	got = ansi.Strip(strings.Join(n.Render(ctx, 80).Rows, "\n"))
	if got != "⚠ line one\n  line two\n" {
		t.Fatalf("multiline warning notice = %q, want %q", got, "⚠ line one\n  line two\n")
	}
}
