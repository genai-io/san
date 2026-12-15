package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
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

func TestStatusBarAndGitBarSymmetricInsetAlignment(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	sb := NewStatusBar()

	cases := []struct {
		name   string
		snap   StatusSnapshot
		prefix string
	}{
		{
			name:   "yolo mode",
			snap:   StatusSnapshot{OperationMode: setting.ModeBypassPermissions, ModelName: "DeepSeek V4 Pro", ContextTokens: 4700, ContextWindow: 1_000_000},
			prefix: " ⏵⏵ YOLO",
		},
		{
			name:   "auto accept mode",
			snap:   StatusSnapshot{OperationMode: setting.ModeAutoAccept, ModelName: "DeepSeek V4 Pro"},
			prefix: " ⏵⏵ accept edits",
		},
		{
			name:   "autopilot mode",
			snap:   StatusSnapshot{OperationMode: setting.ModeAutoPilot, ModelName: "DeepSeek V4 Pro"},
			prefix: " ⏵⏵ autopilot",
		},
		{
			name:   "default mode hint",
			snap:   StatusSnapshot{ModeHint: true, ModelName: "DeepSeek V4 Pro"},
			prefix: " default mode",
		},
		{
			name:   "group only",
			snap:   StatusSnapshot{Group: "core", GroupSelf: "lead", ModelName: "DeepSeek V4 Pro"},
			prefix: " ◆ core/lead",
		},
	}
	for _, tc := range cases {
		sb.Update(tc.snap)
		row := ansi.Strip(strings.Join(sb.Render(ctx, 100).Rows, "\n"))
		if !strings.HasPrefix(row, tc.prefix) {
			t.Errorf("%s: expected 1-col inset prefix %q, got %q", tc.name, tc.prefix, row)
		}
		if w := ansi.Width(row); w != 98 {
			t.Errorf("%s: expected symmetric cols-2 width 98 inside cols-1 separator, got %d (%q)", tc.name, w, row)
		}
	}

	gb := NewGitBar()
	gb.SetSnapshot(GitSnapshot{Branch: "main", Modified: 2, Repository: "san"})
	gitRow := ansi.Strip(strings.Join(gb.Render(ctx, 100).Rows, "\n"))
	if !strings.HasPrefix(gitRow, " main · ~2 · san") {
		t.Fatalf("expected GitBar aligned on 1-col inset, got %q", gitRow)
	}
}
