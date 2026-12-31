package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestVoicePanelReadyTogglesAndKeyboardFlow(t *testing.T) {
	state := VoiceState{
		Enabled:         false,
		Speak:           false,
		Ready:           true,
		FastModelLabel:  "gemini-2.5-flash",
		RecorderBackend: "ffmpeg",
		RecorderAvail:   true,
		SpeakerAvail:    true,
	}
	var closed bool
	var openedModels bool
	p := NewVoicePanel(state, VoicePanelCallbacks{
		OnToggleVoice: func(enable bool) VoiceState {
			state.Enabled = enable
			return state
		},
		OnToggleSpeak: func(enable bool) VoiceState {
			state.Speak = enable
			return state
		},
		OnOpenModels: func() { openedModels = true },
		OnClose:      func() { closed = true },
	})
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 30}}

	initial := ansi.Strip(strings.Join(p.Render(ctx, 72), "\n"))
	if !strings.Contains(initial, "Voice mode") || !strings.Contains(initial, "Spoken replies") {
		t.Fatalf("expected both voice rows, got:\n%s", initial)
	}
	if !strings.Contains(initial, "Ready · Fast: gemini-2.5-flash (audio) · Mic: ffmpeg") {
		t.Fatalf("expected readiness summary in footer, got:\n%s", initial)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if !state.Enabled {
		t.Fatal("Space on row 0 should enable Voice mode")
	}
	afterOn := ansi.Strip(strings.Join(p.Render(ctx, 72), "\n"))
	if !strings.Contains(afterOn, "◉ Voice") || !strings.Contains(afterOn, "[✓] Voice mode") {
		t.Fatalf("expected active glyph and checked Voice mode, got:\n%s", afterOn)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !state.Speak {
		t.Fatal("Enter on row 1 should enable Spoken replies")
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'q', Mod: term.ModCtrl})
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'm', Mod: term.ModAlt})
	if closed || openedModels {
		t.Fatalf("modified rune keys should not trigger panel actions: closed=%v openedModels=%v", closed, openedModels)
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'm'})
	if !openedModels {
		t.Fatal("m key should trigger OnOpenModels")
	}

	p.HandleKey(term.KeyEvent{Code: term.KeyEscape})
	if !closed {
		t.Fatal("Esc should trigger OnClose")
	}
}

func TestVoicePanelUnreadyIssueAndMouseSelection(t *testing.T) {
	state := VoiceState{
		Ready:       false,
		NeedsModels: true,
		Issue:       "Current Fast model (System 1) is text-only. Pick an audio-capable Gemini model in /models → Auto to enable voice.",
	}
	toggles := 0
	p := NewVoicePanel(state, VoicePanelCallbacks{
		OnToggleVoice: func(enable bool) VoiceState {
			toggles++
			state.Status = state.Issue
			state.StatusErr = true
			return state
		},
		OnOpenModels: func() {},
	})
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 30}}
	out := ansi.Strip(strings.Join(p.Render(ctx, 72), "\n"))
	if !strings.Contains(out, "○ Voice") {
		t.Fatalf("expected inactive glyph when not ready, got:\n%s", out)
	}
	if !strings.Contains(out, "⚠ Current Fast model") {
		t.Fatalf("expected warning issue in footer, got:\n%s", out)
	}
	if !strings.Contains(out, "m open /models") {
		t.Fatalf("expected /models shortcut hint when NeedsModels is true, got:\n%s", out)
	}

	p.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 6, Y: p.firstRowY})
	if toggles != 1 {
		t.Fatalf("clicking already-selected row 0 should toggle, toggles=%d", toggles)
	}
	afterToggle := ansi.Strip(strings.Join(p.Render(ctx, 74), "\n"))
	if got := strings.Count(afterToggle, "Current Fast model"); got != 1 {
		t.Fatalf("expected identical Status == Issue not to duplicate, count=%d in:\n%s", got, afterToggle)
	}

	state.Ready = true
	state.Issue = ""
	state.Status = "Saved voice mode to user settings, but project settings currently override it."
	state.StatusErr = true
	p.SetState(state)
	wrapped := ansi.Strip(strings.Join(p.Render(ctx, 74), "\n"))
	if !strings.Contains(wrapped, "override it.") {
		t.Fatalf("expected long status message to wrap without clipping at width 74, got:\n%s", wrapped)
	}
}
