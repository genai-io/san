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

func TestVoicePanelDevicePickerNavigationSelectionAndRefresh(t *testing.T) {
	loads := 0
	var picked string
	state := VoiceState{
		Enabled:          true,
		Ready:            true,
		InputDeviceLabel: "System default",
		RecorderBackend:  "ffmpeg",
		RecorderAvail:    true,
	}
	p := NewVoicePanel(state, VoicePanelCallbacks{
		OnLoadDevices: func() VoiceState {
			loads++
			state.DevicesLoaded = true
			state.Devices = []VoiceDeviceOption{
				{ID: ":0", Label: "Built-in Mic"},
				{ID: ":1", Label: "AirPods Pro"},
			}
			return state
		},
		OnSelectDevice: func(id string) VoiceState {
			picked = id
			state.InputDevice = id
			if id == ":1" {
				state.InputDeviceLabel = "AirPods Pro"
			} else {
				state.InputDeviceLabel = "System default"
			}
			return state
		},
	})
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 30}}

	mainOut := ansi.Strip(strings.Join(p.Render(ctx, 74), "\n"))
	if !strings.Contains(mainOut, "Input device") || !strings.Contains(mainOut, "System default") {
		t.Fatalf("expected Input device row in main view, got:\n%s", mainOut)
	}
	if loads != 0 {
		t.Fatalf("opening /voice must not probe devices before selecting Input device, loads=%d", loads)
	}

	// Navigate to row 2 (Input device) and press Enter -> loads devices & enters picker.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if loads != 1 {
		t.Fatalf("expected OnLoadDevices called once, loads=%d", loads)
	}
	pickerOut := ansi.Strip(strings.Join(p.Render(ctx, 74), "\n"))
	if !strings.Contains(pickerOut, "Select microphone input") || !strings.Contains(pickerOut, "AirPods Pro") {
		t.Fatalf("expected device picker view with AirPods Pro, got:\n%s", pickerOut)
	}

	// Refresh via 'r'.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r'})
	if loads != 2 {
		t.Fatalf("expected r to refresh device list, loads=%d", loads)
	}

	// Move down twice (0=System default -> 1=Built-in -> 2=AirPods Pro) and press Enter.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if picked != ":1" {
		t.Fatalf("picked = %q, want :1", picked)
	}
	backMain := ansi.Strip(strings.Join(p.Render(ctx, 74), "\n"))
	if !strings.Contains(backMain, "AirPods Pro") {
		t.Fatalf("expected main view to show selected AirPods Pro, got:\n%s", backMain)
	}

	// Direct /voice device panel ignores Left arrow and closes on Esc, or commits on Enter.
	closed := false
	directPicked := ""
	dp := NewVoiceDevicePanel(VoiceState{
		Enabled:       true,
		Ready:         true,
		DevicesLoaded: true,
		Devices: []VoiceDeviceOption{
			{ID: ":0", Label: "Built-in Mic"},
			{ID: ":1", Label: "AirPods Pro"},
		},
	}, VoicePanelCallbacks{
		OnSelectDevice: func(id string) VoiceState {
			directPicked = id
			return state
		},
		OnClose: func() { closed = true },
	})
	dp.HandleKey(term.KeyEvent{Code: term.KeyLeft})
	if closed {
		t.Fatal("Left arrow in direct /voice device panel must not close overlay")
	}
	dp.HandleKey(term.KeyEvent{Code: term.KeyDown})
	dp.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if directPicked != ":0" || !closed {
		t.Fatalf("Enter in direct device panel should select and close: picked=%q closed=%v", directPicked, closed)
	}

	// Long device lists window cleanly with scroll indicator and mouse support.
	many := make([]VoiceDeviceOption, 14)
	for i := range many {
		many[i] = VoiceDeviceOption{ID: ":" + string(rune('a'+i)), Label: "Virtual Mic " + string(rune('A'+i))}
	}
	sp := NewVoiceDevicePanel(VoiceState{
		Enabled:        true,
		Ready:          true,
		DevicesLoaded:  true,
		DevicesLoading: true,
		Devices:        many,
	}, VoicePanelCallbacks{})
	shortCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 80, Height: 16}}
	scrollOut := ansi.Strip(strings.Join(sp.Render(shortCtx, 72), "\n"))
	if !strings.Contains(scrollOut, "Scanning microphones…") || !strings.Contains(scrollOut, "Showing 1–") {
		t.Fatalf("expected loading + scroll indicator in short viewport, got:\n%s", scrollOut)
	}
	sp.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: 1})
	if sp.deviceSelected != 1 {
		t.Fatalf("mouse wheel down should advance deviceSelected to 1, got %d", sp.deviceSelected)
	}
}
