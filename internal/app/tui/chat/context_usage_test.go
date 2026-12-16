package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestContextUsageViewRendersBarLegendAndFooter(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	v := NewContextUsageView(ContextUsage{
		ModelName:           "claude-sonnet",
		ContextWindow:       200000,
		ContextBudget:       184000,
		CompactionThreshold: 150000,
		ContextTokens:       50000,
		SystemPrompt:        5000,
		Tools:               10000,
		Messages:            35000,
	})
	plain := ansi.Strip(strings.Join(v.Render(ctx, 100), "\n"))
	for _, want := range []string{
		"Context · claude-sonnet · 50.0k / 200.0k (25%)",
		"auto-compacts at 150.0k · 16.0k kept for the reply",
		"█", "░",
		"System prompt", "Tools", "Messages", "Free space",
		"total measured last turn · split estimated",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in context usage view:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "MCP tools") {
		t.Fatalf("zero-token category should be omitted:\n%s", plain)
	}
}

func TestContextUsageViewUnknownWindowOmitsBar(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}
	v := NewContextUsageView(ContextUsage{
		ModelName:    "custom",
		SystemPrompt: 1200,
	})
	plain := ansi.Strip(strings.Join(v.Render(ctx, 100), "\n"))
	if !strings.Contains(plain, "1.2k / --") || !strings.Contains(plain, "window unknown") {
		t.Fatalf("unexpected unknown-window view:\n%s", plain)
	}
	if strings.Contains(plain, "░") || strings.Contains(plain, "Free space") {
		t.Fatalf("unknown window should omit bar and free space:\n%s", plain)
	}
}
