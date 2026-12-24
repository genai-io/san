package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestStatusBarSubscriptionUsagePriority(t *testing.T) {
	sb := NewStatusBar()
	sb.Update(Status{
		ModelName:         "gpt-4.1",
		ContextTokens:     1200,
		ContextWindow:     128000,
		SubscriptionUsage: "Copilot Premium 85% left (12d 4h)",
	})
	ctx := tui.RenderContext{Theme: DarkTheme()}

	wide := ansi.Strip(strings.Join(sb.Render(ctx, 140), "\n"))
	if !strings.Contains(wide, "Copilot Premium 85% left (12d 4h)") {
		t.Fatalf("wide status bar missing subscription usage: %q", wide)
	}
	if !strings.Contains(wide, "gpt-4.1") {
		t.Fatalf("wide status bar missing model name: %q", wide)
	}

	narrow := ansi.Strip(strings.Join(sb.Render(ctx, 25), "\n"))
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
		snap   Status
		prefix string
	}{
		{
			name:   "yolo mode",
			snap:   Status{OperationMode: setting.ModeBypassPermissions, ModelName: "DeepSeek V4 Pro", ContextTokens: 4700, ContextWindow: 1_000_000},
			prefix: " ⏵⏵ YOLO",
		},
		{
			name:   "auto accept mode",
			snap:   Status{OperationMode: setting.ModeAutoAccept, ModelName: "DeepSeek V4 Pro"},
			prefix: " ⏵⏵ accept edits",
		},
		{
			name:   "autopilot mode",
			snap:   Status{OperationMode: setting.ModeAutoPilot, ModelName: "DeepSeek V4 Pro"},
			prefix: " ⏵⏵ autopilot",
		},
		{
			name:   "default mode hint",
			snap:   Status{ModeHint: true, ModelName: "DeepSeek V4 Pro"},
			prefix: " default mode",
		},
		{
			name:   "group only",
			snap:   Status{Group: "core", GroupSelf: "lead", ModelName: "DeepSeek V4 Pro"},
			prefix: " ◆ core/lead",
		},
	}
	for _, tc := range cases {
		sb.Update(tc.snap)
		row := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
		if !strings.HasPrefix(row, tc.prefix) {
			t.Errorf("%s: expected 1-col inset prefix %q, got %q", tc.name, tc.prefix, row)
		}
		if w := ansi.Width(row); w != 98 {
			t.Errorf("%s: expected symmetric cols-2 width 98 inside cols-1 separator, got %d (%q)", tc.name, w, row)
		}
	}

	gb := NewGitBar()
	gb.SetSnapshot(GitSnapshot{Branch: "main", Modified: 2, Repository: "san"})
	gitRow := ansi.Strip(strings.Join(gb.Render(ctx, 100), "\n"))
	if !strings.HasPrefix(gitRow, " main · ~2 · san") {
		t.Fatalf("expected GitBar aligned on 1-col inset, got %q", gitRow)
	}
}

func TestStatusBarRightClusterUnifiedTone(t *testing.T) {
	sb := NewStatusBar()
	for _, th := range []*theme.Theme{DarkTheme(), LightTheme()} {
		th.Profile = theme.ProfileTrueColor
		ctx := tui.RenderContext{Theme: th}

		sb.Update(Status{
			ModelName:         "Gemini 4 Neon",
			Thinking:          "high",
			ContextTokens:     1200,
			ContextWindow:     128000,
			SubscriptionUsage: "Copilot 85% left",
		})
		raw := strings.Join(sb.Render(ctx, 120), "\n")
		if plain := ansi.Strip(raw); !strings.Contains(plain, "Gemini 4 Neon (high)") {
			t.Fatalf("%s: expected model + effort in %q", th.Name, plain)
		}
		for _, text := range []string{"Gemini 4 Neon (high)", "1.2k/128.0k", "Copilot 85% left"} {
			if want := th.Fg(th.Dim, text); !strings.Contains(raw, want) {
				t.Fatalf("%s: expected %q rendered in Dim: %q", th.Name, text, raw)
			}
		}

		for _, suppressed := range []string{"", "off", "none"} {
			sb.Update(Status{ModelName: "Gemini 4 Neon", Thinking: suppressed})
			plain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
			if strings.Contains(plain, "(") {
				t.Fatalf("%s: thinking=%q should not render parenthetical: %q", th.Name, suppressed, plain)
			}
		}
	}
}

func TestStatusBarDeskAutonomy(t *testing.T) {
	sb := NewStatusBar()
	th := DarkTheme()
	th.Profile = theme.ProfileTrueColor
	ctx := tui.RenderContext{Theme: th}

	// Non-Desk sessions (empty DeskAutonomy) stay silent.
	sb.Update(Status{
		OperationMode: setting.ModeBypassPermissions,
		DeskAutonomy:  "",
		AutoActive:    true,
		ModelName:     "Gemini 4 Neon",
	})
	plain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if strings.Contains(plain, "⊞") {
		t.Fatalf("empty DeskAutonomy should stay hidden: %q", plain)
	}

	// assist renders in Focus beside permission mode.
	sb.Update(Status{
		OperationMode: setting.ModeBypassPermissions,
		DeskAutonomy:  "assist",
		AutoActive:    true,
		ModelName:     "Gemini 4 Neon",
	})
	assistRaw := strings.Join(sb.Render(ctx, 100), "\n")
	assistPlain := ansi.Strip(assistRaw)
	if !strings.HasPrefix(assistPlain, " ⏵⏵ YOLO  ·  ⊞ assist") {
		t.Fatalf("assist status bar prefix mismatch: %q", assistPlain)
	}
	if !strings.Contains(assistRaw, th.Fg(th.Focus, "⊞ assist")) {
		t.Fatalf("assist badge should render in Focus: %q", assistRaw)
	}

	// auto renders in Warning (aligned with autopilot) and stays distinct from right-side ◈ auto model routing.
	sb.Update(Status{
		OperationMode: setting.ModeBypassPermissions,
		DeskAutonomy:  "auto",
		AutoActive:    true,
		AutoPending:   true,
		ModelName:     "Gemini 4 Neon",
	})
	autoRaw := strings.Join(sb.Render(ctx, 100), "\n")
	autoPlain := ansi.Strip(autoRaw)
	if !strings.HasPrefix(autoPlain, " ⏵⏵ YOLO  ·  ⊞ auto") {
		t.Fatalf("auto status bar prefix mismatch: %q", autoPlain)
	}
	if !strings.Contains(autoPlain, "◈ auto") {
		t.Fatalf("auto model routing should remain visible on the right: %q", autoPlain)
	}
	if !strings.Contains(autoRaw, th.Fg(th.Warning, "⊞ auto")) {
		t.Fatalf("auto badge should render in Warning: %q", autoRaw)
	}

	// In default permission mode, elevated Desk autonomy sits cleanly on the left inset alone.
	sb.Update(Status{
		DeskAutonomy: "auto",
		ModelName:    "Gemini 4 Neon",
	})
	soloPlain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.HasPrefix(soloPlain, " ⊞ auto") {
		t.Fatalf("default mode + auto prefix mismatch: %q", soloPlain)
	}

	// manual Desk autonomy shows clean startup hint without double parentheses and supports click-to-cycle.
	clicked := 0
	sb.SetDeskAutonomyClick(func() { clicked++ })
	sb.Update(Status{
		DeskAutonomy: "manual",
		ModeHint:     true,
		ModelName:    "Gemini 4 Neon",
	})
	manualPlain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(manualPlain, "⊞ manual  ·  click or /autonomy  ·  shift+tab mode") || strings.Contains(manualPlain, "default mode") {
		t.Fatalf("manual Desk autonomy startup status unexpected: %q", manualPlain)
	}
	if res := sb.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 3, Y: 0}); !res.Handled || clicked != 1 {
		t.Fatalf("expected click on ⊞ manual badge to cycle autonomy, res=%+v clicked=%d", res, clicked)
	}
}
