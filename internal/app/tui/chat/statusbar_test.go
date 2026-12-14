package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestStatusBarSubscriptionUsagePriority(t *testing.T) {
	sb := NewStatusBar()
	sb.Update(StatusSnapshot{
		ModelName:         "gpt-4.1",
		ContextTokens:     1200,
		ContextWindow:     128000,
		SubscriptionUsage: "Copilot Premium 85% left (12d 4h)",
	})
	ctx := tui.RenderContext{Theme: DarkTheme()}

	wide := ansi.Strip(strings.Join(sb.Render(ctx, 140).Rows, "\n"))
	if !strings.Contains(wide, "Copilot Premium 85% left (12d 4h)") {
		t.Fatalf("wide status bar missing subscription usage: %q", wide)
	}
	if !strings.Contains(wide, "gpt-4.1") {
		t.Fatalf("wide status bar missing model name: %q", wide)
	}

	narrow := ansi.Strip(strings.Join(sb.Render(ctx, 25).Rows, "\n"))
	if !strings.Contains(narrow, "gpt-4.1") {
		t.Fatalf("narrow status bar dropped model name: %q", narrow)
	}
	if strings.Contains(narrow, "Copilot") {
		t.Fatalf("narrow status bar should drop subscription usage as a whole: %q", narrow)
	}
}
