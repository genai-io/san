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
			name:   "desk hold with waiting",
			snap:   Status{DeskSelf: "api", DeskOnline: true, DeskHold: true, DeskWaiting: 2, ModelName: "DeepSeek V4 Pro"},
			prefix: " ⊞ api · hold · 2 waiting",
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

	// assist renders as single-chevron "assistant" in Focus (distinct from workspace ⊞ and no YOLO prefix).
	sb.Update(Status{
		OperationMode: setting.ModeBypassPermissions,
		DeskAutonomy:  "assist",
		AutoActive:    true,
		ModelName:     "Gemini 4 Neon",
	})
	assistRaw := strings.Join(sb.Render(ctx, 100), "\n")
	assistPlain := ansi.Strip(assistRaw)
	if !strings.HasPrefix(assistPlain, " ⏵ assistant") || strings.Contains(assistPlain, "YOLO") || strings.Contains(assistPlain, "⊞") {
		t.Fatalf("assist status bar prefix mismatch: %q", assistPlain)
	}
	if !strings.Contains(assistRaw, th.Fg(th.Focus, "⏵ assistant")) {
		t.Fatalf("assist badge should render in Focus: %q", assistRaw)
	}

	// auto renders as double-chevron "autonomous" in Warning, paired with "assistant" and distinct from right-side ◈ auto.
	sb.Update(Status{
		OperationMode: setting.ModeBypassPermissions,
		DeskAutonomy:  "auto",
		AutoActive:    true,
		AutoPending:   true,
		ModelName:     "Gemini 4 Neon",
	})
	autoRaw := strings.Join(sb.Render(ctx, 100), "\n")
	autoPlain := ansi.Strip(autoRaw)
	if !strings.HasPrefix(autoPlain, " ⏵⏵ autonomous") {
		t.Fatalf("auto status bar prefix mismatch: %q", autoPlain)
	}
	if !strings.Contains(autoPlain, "◈ auto") {
		t.Fatalf("auto model routing should remain visible on the right: %q", autoPlain)
	}
	if !strings.Contains(autoRaw, th.Fg(th.Warning, "⏵⏵ autonomous")) {
		t.Fatalf("auto badge should render in Warning: %q", autoRaw)
	}

	// manual Desk mode stays silent after ModeHint clears (mirroring default mode in normal san).
	sb.Update(Status{
		DeskAutonomy: "manual",
		ModeHint:     false,
		ModelName:    "Gemini 4 Neon",
	})
	quietManual := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if strings.Contains(quietManual, "manual") || strings.Contains(quietManual, "⏵") || strings.Contains(quietManual, "⊞") {
		t.Fatalf("manual Desk mode should stay silent once ModeHint clears: %q", quietManual)
	}

	// On startup (ModeHint=true), manual shows the unified shift+tab hint and supports click-to-cycle.
	clicked := 0
	sb.SetDeskAutonomyClick(func() { clicked++ })
	sb.Update(Status{
		DeskAutonomy: "manual",
		ModeHint:     true,
		ModelName:    "Gemini 4 Neon",
	})
	manualPlain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.HasPrefix(manualPlain, " manual mode (shift+tab to cycle · / for commands)") {
		t.Fatalf("manual Desk startup hint unexpected: %q", manualPlain)
	}
	if res := sb.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 3, Y: 0}); !res.Handled || clicked != 1 {
		t.Fatalf("expected click on manual hint to cycle autonomy, res=%+v clicked=%d", res, clicked)
	}

	// DeskAutoWake pulses the mode chevron across frames while leaving idle state completely static.
	sb.Update(Status{DeskAutonomy: "auto", DeskAutoWake: false, ModelName: "Gemini 4 Neon"})
	steady0 := sb.Render(ctx, 100)[0]
	for range 3 {
		sb.AdvanceFrame()
	}
	steady3 := sb.Render(ctx, 100)[0]
	if steady0 != steady3 {
		t.Fatalf("idle Desk autonomy badge should stay completely static across frames")
	}
	sb.Update(Status{DeskAutonomy: "auto", DeskAutoWake: true, ModelName: "Gemini 4 Neon"})
	wake0 := sb.Render(ctx, 100)[0]
	for range 3 {
		sb.AdvanceFrame()
	}
	wake3 := sb.Render(ctx, 100)[0]
	if wake0 == wake3 {
		t.Fatalf("active DeskAutoWake should pulse the ⏵⏵ chevron across frames")
	}
}

func TestStatusBarVoiceIndicators(t *testing.T) {
	sb := NewStatusBar()
	th := DarkTheme()
	th.Profile = theme.ProfileTrueColor
	ctx := tui.RenderContext{Theme: th}

	sb.Update(Status{
		VoiceEnabled:   false,
		VoiceAvailable: true,
		ModelName:      "gemini-2.5-flash",
	})
	if plain := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n")); strings.Contains(plain, "voice") {
		t.Fatalf("disabled voice should not render in status bar: %q", plain)
	}

	sb.Update(Status{
		VoiceEnabled:   true,
		VoiceAvailable: true,
		VoiceSpeak:     false,
		ModelName:      "gemini-2.5-flash",
	})
	ready := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.HasPrefix(ready, " ◉ voice") || strings.Contains(ready, "speak") {
		t.Fatalf("expected ◉ voice badge without speak: %q", ready)
	}

	sb.Update(Status{
		OperationMode:  setting.ModeAutoAccept,
		VoiceEnabled:   true,
		VoiceAvailable: true,
		VoiceSpeak:     true,
		ModelName:      "gemini-2.5-flash",
	})
	withSpeak := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(withSpeak, "⏵⏵ accept edits  ◉ voice · speak") {
		t.Fatalf("expected operation mode + voice · speak badge: %q", withSpeak)
	}

	sb.Update(Status{
		VoiceEnabled:     true,
		VoiceAvailable:   false,
		VoiceUnavailable: "needs audio Fast model",
		ModelName:        "claude-sonnet-4",
	})
	degraded := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(degraded, "○ voice (needs audio Fast model)") {
		t.Fatalf("expected degraded voice status badge: %q", degraded)
	}

	sb.Update(Status{
		DeskAutonomy:   "assist",
		VoiceEnabled:   true,
		VoiceAvailable: true,
		ModelName:      "gemini-2.5-flash",
	})
	deskVoice := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(deskVoice, "⏵ assistant  ◉ voice") {
		t.Fatalf("expected Desk host status bar to display voice badge alongside autonomy: %q", deskVoice)
	}

	sb.Update(Status{
		VoiceLiveOpening: true,
		ModelName:        "gemini-2.5-flash",
	})
	opening := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(opening, "○ LIVE…") {
		t.Fatalf("expected connecting LIVE badge: %q", opening)
	}

	sb.Update(Status{
		VoiceLive:     true,
		VoiceLiveMode: "headphones",
		ModelName:     "gemini-2.5-flash",
	})
	live := ansi.Strip(strings.Join(sb.Render(ctx, 100), "\n"))
	if !strings.Contains(live, "● LIVE · headphones") {
		t.Fatalf("expected active LIVE badge: %q", live)
	}
}
