package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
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

func TestContextUsageViewDistinctCategoryColorsAndWidthClamp(t *testing.T) {
	u := ContextUsage{
		ModelName:           "very-long-model-identifier-for-testing-wrapping",
		ContextWindow:       200000,
		ContextBudget:       184000,
		CompactionThreshold: 150000,
		Overridden:          true,
		ContextTokens:       90000,
		SystemPrompt:        10000,
		Tools:               10000,
		MCPTools:            10000,
		Skills:              10000,
		MemoryFiles:         10000,
		Messages:            40000,
	}
	for _, th := range []*theme.Theme{DarkTheme(), LightTheme()} {
		prompt, conv := u.categories(th)
		seen := map[theme.Color]string{textDisabledColor(th): "Free space"}
		for _, c := range append(prompt, conv...) {
			if prev, dup := seen[c.color]; dup {
				t.Fatalf("%s theme: category %q duplicates color of %q (%+v)", th.Name, c.label, prev, c.color)
			}
			seen[c.color] = c.label
		}
		v := NewContextUsageView(u)
		for _, cols := range []int{30, 80} {
			rows := v.Render(tui.RenderContext{Theme: th}, cols)
			for i, row := range rows {
				if strings.Contains(row, "\n") {
					t.Fatalf("width %d row %d contains embedded newline: %q", cols, i, row)
				}
				if w := ansi.Width(row); w > cols {
					t.Fatalf("width %d row %d overflowed (%d > %d): %q", cols, i, w, cols, ansi.Strip(row))
				}
			}
		}
	}
}

func TestContextUsageViewRendersDeferredToolsSummary(t *testing.T) {
	v := NewContextUsageView(ContextUsage{
		ModelName:      "claude-sonnet-4-6",
		ContextWindow:  200000,
		ContextBudget:  184000,
		SystemPrompt:   3000,
		Tools:          4500,
		MCPTools:       340,
		DeferredTools:  53,
		DeferredTokens: 29600,
		Messages:       12000,
	})
	plain := ansi.Strip(strings.Join(v.Render(tui.RenderContext{Theme: DarkTheme()}, 80), "\n"))
	for _, want := range []string{"Deferred tools", "53 tools", "0 in prompt", "29.6k saved"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in context view:\n%s", want, plain)
		}
	}
}
