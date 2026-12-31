package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestVoicePanelFlatTogglesAndInlineMicrophonePicker(t *testing.T) {
	loads := 0
	var picked string
	state := VoiceState{
		Enabled:         false,
		Speak:           false,
		Ready:           true,
		FastModelLabel:  "qwen3-omni-flash",
		RecorderBackend: "ffmpeg",
		RecorderAvail:   true,
		SpeakerAvail:    true,
		SpeakerBackend:  "say",
		DevicesLoaded:   true,
		Devices: []VoiceDeviceOption{
			{ID: ":0", Label: "MacBook Pro麦克风"},
			{ID: ":1", Label: "AirPods Pro"},
		},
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
		OnLoadDevices: func() VoiceState {
			loads++
			return state
		},
		OnSelectDevice: func(id string) VoiceState {
			picked = id
			state.InputDevice = id
			return state
		},
		OnOpenModels: func() { openedModels = true },
		OnClose:      func() { closed = true },
	})
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 30}}

	initial := ansi.Strip(strings.Join(p.Render(ctx, 82), "\n"))
	for _, want := range []string{
		"Input & Output",
		"○  Voice input",
		"qwen3-omni-flash · ffmpeg",
		"○  Voice output",
		"OS voice · say",
		"Input Device",
		"●  System default",
		"○  MacBook Pro麦克风",
		"○  AirPods Pro",
	} {
		if !strings.Contains(initial, want) {
			t.Fatalf("expected %q in flat Voice card, got:\n%s", want, initial)
		}
	}
	if strings.Contains(initial, "Tap Space") {
		t.Fatalf("did not expect redundant hotkey instructions inside Voice card:\n%s", initial)
	}

	// Row 0 toggles Voice input.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	if !state.Enabled {
		t.Fatal("Space on row 0 should enable Voice input")
	}
	afterOn := ansi.Strip(strings.Join(p.Render(ctx, 82), "\n"))
	if !strings.Contains(afterOn, "◉ Voice") || !strings.Contains(afterOn, "●  Voice input") {
		t.Fatalf("expected active glyph and active Voice input dot, got:\n%s", afterOn)
	}

	// Row 1 toggles Voice output.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if !state.Speak {
		t.Fatal("Enter on row 1 should enable Voice output")
	}

	// Navigate straight into inline Microphone rows: 2=System default -> 3=MacBook -> 4=AirPods Pro.
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyDown})
	p.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if picked != ":1" {
		t.Fatalf("Enter on AirPods Pro row picked %q, want :1", picked)
	}

	// 'r' refreshes microphones in place and clamps selection if list shrinks.
	state.Devices = []VoiceDeviceOption{{ID: ":0", Label: "MacBook Pro麦克风"}}
	state.InputDevice = ""
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'r'})
	if loads != 1 || p.selected >= p.totalRows() {
		t.Fatalf("expected r to refresh and clamp selected: loads=%d selected=%d total=%d", loads, p.selected, p.totalRows())
	}

	// Modified rune keys must not trigger shortcuts.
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

func TestVoicePanelUnreadyScrollMouseAndDeviceFocus(t *testing.T) {
	state := VoiceState{
		Ready:       false,
		NeedsModels: true,
		Issue:       "Current Fast model (System 1) is text-only. Pick an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto to enable voice.",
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
	out := ansi.Strip(strings.Join(p.Render(ctx, 82), "\n"))
	if !strings.Contains(out, "○ Voice") || !strings.Contains(out, "⚠ Current Fast model") || !strings.Contains(out, "m /models") {
		t.Fatalf("unexpected unready card:\n%s", out)
	}

	row0Y := -1
	for y, idx := range p.rowY {
		if idx == 0 {
			row0Y = y
			break
		}
	}
	if row0Y < 0 {
		t.Fatal("expected row 0 Y recorded in rowY")
	}
	p.HandleMouse(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, X: 6, Y: row0Y})
	if toggles != 1 {
		t.Fatalf("clicking already-selected row 0 should toggle, toggles=%d", toggles)
	}
	afterToggle := ansi.Strip(strings.Join(p.Render(ctx, 82), "\n"))
	if got := strings.Count(afterToggle, "Current Fast model"); got != 1 {
		t.Fatalf("expected identical Status == Issue not to duplicate, count=%d in:\n%s", got, afterToggle)
	}

	// NewVoiceDevicePanel auto-focuses saved device once async load completes,
	// unless user interacts via mouse first.
	dp := NewVoiceDevicePanel(VoiceState{
		Enabled:        true,
		Ready:          true,
		InputDevice:    ":1",
		DevicesLoading: true,
	}, VoicePanelCallbacks{})
	loadingOut := ansi.Strip(strings.Join(dp.Render(ctx, 82), "\n"))
	if !strings.Contains(loadingOut, "scanning…") {
		t.Fatalf("expected scanning… indicator, got:\n%s", loadingOut)
	}
	dp.SetState(VoiceState{
		Enabled:       true,
		Ready:         true,
		InputDevice:   ":1",
		DevicesLoaded: true,
		Devices: []VoiceDeviceOption{
			{ID: ":0", Label: "Built-in Mic"},
			{ID: ":1", Label: "AirPods Pro"},
		},
	})
	if dp.selected != voiceToggleCount+2 {
		t.Fatalf("expected auto-focus on saved AirPods Pro (row %d), got %d", voiceToggleCount+2, dp.selected)
	}

	// Clicking row 0 before async load completes cancels autoFocusDevice.
	dp2 := NewVoiceDevicePanel(VoiceState{Enabled: true, Ready: true, InputDevice: ":1", DevicesLoading: true}, VoicePanelCallbacks{})
	_ = dp2.Render(ctx, 82)
	dp2.HandleMouse(term.MouseEvent{Type: term.MouseWheel, WheelDelta: -1})
	wantSel := dp2.selected
	dp2.SetState(VoiceState{
		Enabled:       true,
		Ready:         true,
		InputDevice:   ":1",
		DevicesLoaded: true,
		Devices:       []VoiceDeviceOption{{ID: ":0", Label: "Built-in Mic"}, {ID: ":1", Label: "AirPods Pro"}},
	})
	if dp2.selected != wantSel {
		t.Fatalf("async load hijacked user mouse selection: got %d want %d", dp2.selected, wantSel)
	}

	// Short viewport: advertised window must match rendered rows with zero RenderCard clipping!
	many := make([]VoiceDeviceOption, 12)
	for i := range many {
		many[i] = VoiceDeviceOption{ID: ":" + string(rune('a'+i)), Label: "Virtual Mic " + string(rune('A'+i))}
	}
	sp := NewVoicePanel(VoiceState{
		Enabled:       true,
		Ready:         true,
		DevicesLoaded: true,
		Devices:       many,
	}, VoicePanelCallbacks{})
	shortCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 90, Height: 22}}
	rendered := sp.Render(shortCtx, 82)
	scrollOut := ansi.Strip(strings.Join(rendered, "\n"))
	if !strings.Contains(scrollOut, "Voice input") || sp.visibleDevices <= 0 {
		t.Fatalf("expected pinned toggles and mic scroll window, visible=%d:\n%s", sp.visibleDevices, scrollOut)
	}
	// Every advertised visible device must actually appear in the rendered card!
	for i := 0; i < sp.visibleDevices; i++ {
		opt := sp.deviceOptions()[i]
		if !strings.Contains(scrollOut, opt.Label) {
			t.Fatalf("advertised mic row %d (%q) was clipped by RenderCard:\n%s", i, opt.Label, scrollOut)
		}
	}
	// Every recorded rowY hitbox must stay strictly within rendered body lines (never footer/hints).
	for y := range sp.rowY {
		if y < 0 || y >= len(rendered)-3 {
			t.Fatalf("rowY %d spilled into footer/border (total lines=%d)", y, len(rendered))
		}
	}
}

func TestVoicePanelFixedHeightNoJumpAndIndentedStatus(t *testing.T) {
	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 100, Height: 32}}
	state := VoiceState{
		Enabled:         false,
		Ready:           true,
		FastModelLabel:  "qwen3-omni-flash",
		RecorderBackend: "ffmpeg",
		RecorderAvail:   true,
		SpeakerAvail:    true,
		SpeakerBackend:  "say",
		DevicesLoading:  true,
	}
	p := NewVoicePanel(state, VoicePanelCallbacks{
		OnToggleVoice: func(enable bool) VoiceState {
			state.Enabled = enable
			state.Status = "Voice mode on · Tap Space (empty input) or Ctrl+Y to speak"
			return state
		},
		OnSelectDevice: func(id string) VoiceState {
			state.InputDevice = id
			state.Status = "Voice input device set to MacBook Pro麦克风"
			return state
		},
	})

	loadingFrame := p.Render(ctx, 82)
	row0Before := -1
	for y, idx := range p.rowY {
		if idx == 0 {
			row0Before = y
		}
	}

	// Async device discovery arrives: card height must not shift.
	state.DevicesLoading = false
	state.DevicesLoaded = true
	state.Devices = []VoiceDeviceOption{
		{ID: ":0", Label: "MacBook Pro麦克风"},
		{ID: ":1", Label: "AirPods Pro"},
	}
	p.SetState(state)
	loadedFrame := p.Render(ctx, 82)
	if len(loadedFrame) != len(loadingFrame) {
		t.Fatalf("card height jumped after async device load: before=%d after=%d", len(loadingFrame), len(loadedFrame))
	}

	// Toggling Voice input adds a green status message: card height and row Y must stay locked.
	p.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	toggledFrame := p.Render(ctx, 82)
	if len(toggledFrame) != len(loadingFrame) {
		t.Fatalf("card height jumped after toggle status appeared: before=%d after=%d", len(loadingFrame), len(toggledFrame))
	}
	row0After := -1
	for y, idx := range p.rowY {
		if idx == 0 {
			row0After = y
		}
	}
	if row0After != row0Before {
		t.Fatalf("row 0 shifted vertically after toggle: before=%d after=%d", row0Before, row0After)
	}

	// Status line must share the 2-space inner indent with sections above without extra checkmarks.
	foundIndentedStatus := false
	for _, line := range toggledFrame {
		plain := ansi.Strip(line)
		if strings.Contains(plain, "Voice mode on") {
			if !strings.HasPrefix(plain, "│    Voice mode on") {
				t.Fatalf("expected plain indented status line, got %q", plain)
			}
			foundIndentedStatus = true
		}
	}
	if !foundIndentedStatus {
		t.Fatalf("expected indented status message in rendered card:\n%s", ansi.Strip(strings.Join(toggledFrame, "\n")))
	}

	// Auto-clear via StatusGen removes the transient status without shifting height.
	p.SetStatus("Voice replies on", false)
	gen := p.StatusGen()
	p.ClearStatusIfGen(gen - 1)
	if p.State().Status != "Voice replies on" {
		t.Fatalf("stale generation cleared newer status: %q", p.State().Status)
	}
	p.ClearStatusIfGen(gen)
	if p.State().Status != "" {
		t.Fatalf("matching generation should clear status, got %q", p.State().Status)
	}
	clearedFrame := p.Render(ctx, 82)
	if len(clearedFrame) != len(loadingFrame) {
		t.Fatalf("card height shifted after status auto-cleared: before=%d after=%d", len(loadingFrame), len(clearedFrame))
	}

	// SetState mutating Status bumps StatusGen so an earlier timer cannot clear the newer status.
	p.SetStatus("First status", false)
	oldGen := p.StatusGen()
	nextState := p.State()
	nextState.Status = "Updated via SetState"
	p.SetState(nextState)
	p.ClearStatusIfGen(oldGen)
	if p.State().Status != "Updated via SetState" {
		t.Fatalf("SetState did not bump StatusGen: status=%q", p.State().Status)
	}

	// Tight viewport with multi-line Issue footer: rowY must never spill onto footer rows,
	// and keyboard navigation must not select hidden device rows.
	pickedHidden := false
	tight := NewVoicePanel(VoiceState{
		Ready:       false,
		NeedsModels: true,
		Issue:       "Current Fast model (System 1) is text-only. Pick an audio-capable model (e.g. Gemini or Qwen-Omni) in /models → Auto to enable voice.",
		Devices:     []VoiceDeviceOption{{ID: ":0", Label: "Built-in Mic"}},
	}, VoicePanelCallbacks{
		OnSelectDevice: func(id string) VoiceState {
			pickedHidden = true
			return VoiceState{}
		},
	})
	tightCtx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 82, Height: 15}}
	tightLines := tight.Render(tightCtx, 78)
	if !tight.devicesHidden {
		t.Fatalf("expected devices hidden on tight 15-row viewport with 2-line Issue")
	}
	cardBudget := CardBodyHeight(tightCtx.Viewport.Height, false, false)
	bodyStart := CardBodyStartY(false, false)
	for y, idx := range tight.rowY {
		if y < bodyStart || y >= bodyStart+max(1, cardBudget-3) || y >= len(tightLines)-3 {
			t.Fatalf("rowY[%d]=%d spilled past clipped body (cardBudget=%d totalLines=%d)", y, idx, cardBudget, len(tightLines))
		}
	}
	for range 5 {
		tight.HandleKey(term.KeyEvent{Code: term.KeyDown})
		if tight.selected >= voiceToggleCount {
			t.Fatalf("navigation selected hidden device row %d", tight.selected)
		}
	}
	tight.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if pickedHidden {
		t.Fatal("Enter triggered OnSelectDevice while devices were hidden")
	}
}
