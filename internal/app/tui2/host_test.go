package tui2

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui2/chat"
	"github.com/genai-io/san/internal/app/tui2/overlay"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/setting"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func newTestHost(t *testing.T, width, height int) (*Host, *term.Headless) {
	t.Helper()
	ht := term.NewHeadless(width, height)
	tmp := t.TempDir()
	h, err := NewHost(tmp, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: ht,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.Engine().RenderNow()
	return h, ht
}

func TestHostStreamingToolExpandThinkingAndPalette(t *testing.T) {
	h, ht := newTestHost(t, 80, 34)

	// 1. Simulate a full streaming assistant turn with thinking + Markdown table + tool call.
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})
	h.applyOutboxEvent(sdkagent.InferenceUpdate{Delta: ai.Event{
		Type:  ai.EventBlockDelta,
		Block: ai.Block{Type: ai.BlockThinking, Text: "analyzing repository structure"},
	}})
	h.applyOutboxEvent(sdkagent.InferenceUpdate{Delta: ai.Event{
		Type:  ai.EventBlockDelta,
		Block: ai.Block{Type: ai.BlockText, Text: "Here is the **plan**:\n\n| Step | Status |\n| --- | --- |\n| Core | Done |"},
	}})
	resp := &ai.Response{
		Content: ai.Content{
			ai.ToolCallBlock(ai.ToolCall{
				ID:    "call-1",
				Name:  "Bash",
				Input: `{"command":"go test ./..."}`,
			}),
		},
	}
	h.applyOutboxEvent(sdkagent.InferenceEnd{Response: resp})
	h.applyOutboxEvent(sdkagent.ToolEnd{
		ID:   "call-1",
		Name: "Bash",
		Result: sdkagent.Result{Content: ai.TextContent(strings.Join([]string{
			"line 1 hidden-head",
			"line 2 hidden-head",
			"line 3 hidden-head",
			"line 4 hidden-head",
			"line 5 hidden-head",
			"line 6 hidden-head",
			"line 7 tail",
			"line 8 tail",
			"line 9 tail",
			"line 10 done",
		}, "\n"))},
	})
	h.Engine().RequestRender()
	h.Engine().RenderNow()

	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "plan") || !strings.Contains(screen, "Bash(go test ./...)") {
		t.Fatalf("expected streamed markdown and canonical Bash heading on screen:\n%s", screen)
	}
	if strings.Contains(screen, "line 1 hidden-head") {
		t.Fatalf("expected collapsed bash head before Ctrl+O:\n%s", screen)
	}

	// 2. Ctrl+E (San's canonical expand-tools shortcut) expands historical tool calls in place!
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'e', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	expandedScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(expandedScreen, "line 1 hidden-head") {
		t.Fatalf("expected Ctrl+E to expand full tool output in place:\n%s", expandedScreen)
	}

	// 3. Thinking follows San's default ThinkingDisplayFull (expanded); CycleThinkingDisplay cycles Expanded -> Hidden -> Collapsed -> Expanded.
	if !strings.Contains(expandedScreen, "analyzing repository structure") {
		t.Fatalf("expected thinking body visible by default under ThinkingDisplayFull:\n%s", expandedScreen)
	}
	h.CycleThinkingDisplay()
	h.Engine().RenderNow()
	if strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "analyzing repository structure") {
		t.Fatalf("expected CycleThinkingDisplay to hide thinking body")
	}
	h.CycleThinkingDisplay()
	h.CycleThinkingDisplay()
	h.Engine().RenderNow()
	if !strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "analyzing repository structure") {
		t.Fatalf("expected cycling back to ThinkingExpanded to show thinking body")
	}

	// 4. Ctrl+P opens Command Palette overlay, Esc dismisses and restores Composer focus.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'p', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	if !strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "Command Palette") {
		t.Fatalf("expected Command Palette overlay")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEscape})
	h.Engine().RenderNow()
	if h.Engine().Focused() != h.Layout().Composer {
		t.Fatalf("expected Composer focus restored after palette Esc")
	}
}

func TestHostApprovalOverlayResolvesPermissionGate(t *testing.T) {
	h, ht := newTestHost(t, 80, 20)
	// Add a preceding assistant message to confirm rationale stays visible above BottomCenter modal.
	am := chat.NewAssistantMessage(chat.ThinkingCollapsed)
	am.SetText("Running tests to verify changes.")
	am.Finish(false)
	h.Layout().Document.Add(am)
	h.Engine().RequestRender()
	h.Engine().RenderNow()

	replyCh := make(chan runtime.PermGateResponse, 1)
	req := &runtime.PermGateRequest{
		Context:     context.Background(),
		RequestID:   "req-1",
		ToolCallID:  "call-bash",
		ToolName:    "Bash",
		Description: "Run go test",
		Input:       map[string]any{"command": "go test ./..."},
		Response:    replyCh,
	}
	h.presentApproval(req)
	h.Engine().RenderNow()

	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "Allow Bash?") || !strings.Contains(screen, "go test ./...") {
		t.Fatalf("expected approval overlay on screen:\n%s", screen)
	}
	if !strings.Contains(screen, "Running tests to verify changes.") {
		t.Fatalf("expected assistant rationale visible above docked approval overlay:\n%s", screen)
	}

	// Press 'y' -> approves once and sends response.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'y'})
	h.Engine().RenderNow()

	select {
	case resp := <-replyCh:
		if !resp.Allow || resp.Scope != "once" {
			t.Fatalf("unexpected approval response: %+v", resp)
		}
	default:
		t.Fatalf("expected permission response on replyCh")
	}
}

func TestHostSlashCommandsModeAndThemeSwitch(t *testing.T) {
	h, ht := newTestHost(t, 80, 20)
	h.Submit("/help")
	h.Engine().RenderNow()
	helpScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(helpScreen, "/settings") && !strings.Contains(helpScreen, "/theme") {
		t.Fatalf("expected /help notice:\n%s", helpScreen)
	}

	// Switch to Inline mode via /mode.
	h.Submit("/mode")
	h.Engine().RenderNow()
	if h.Engine().Mode() != tui.ModeInline {
		t.Fatalf("expected ModeInline after /mode")
	}

	// Switch theme via /theme.
	before := h.Engine().Theme().Name
	h.Submit("/theme")
	h.Engine().RenderNow()
	if h.Engine().Theme().Name == before {
		t.Fatalf("expected theme to toggle from %q", before)
	}

	// /settings opens bordered multi-tab Settings card cleanly without clipping bottom border,
	// matching upstream's 4 tabs (Appearance, Permissions, General [Auto update only], Compaction).
	h.Submit("/settings")
	h.Engine().RenderNow()
	settingsScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(settingsScreen, "Settings") || !strings.Contains(settingsScreen, "APPEARANCE") || !strings.Contains(settingsScreen, "COMPACTION") || !strings.Contains(settingsScreen, "╰") {
		t.Fatalf("expected bordered 4-tab Settings card:\n%s", settingsScreen)
	}
	// Tab twice -> General tab has Auto update and must NOT duplicate Auto memory (which lives in /reflect).
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().RenderNow()
	generalScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(generalScreen, "Auto update") || strings.Contains(generalScreen, "Auto memory") {
		t.Fatalf("expected General tab to show only Auto update (Auto memory belongs in /reflect):\n%s", generalScreen)
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEscape})

	// Plain "exit" (without leading slash) triggers clean stop rather than sending to LLM.
	h.Submit("exit")
}

func TestModelPickerBorderEffortAndCredForm(t *testing.T) {
	h, ht := newTestHost(t, 90, 26)

	var savedEffort string
	var connectedSecrets map[string]string
	picker := overlay.NewModelPicker(
		[]overlay.ModelChoice{
			{
				ProviderID:    "anthropic",
				ProviderName:  "Anthropic",
				ModelID:       "claude-sonnet",
				Display:       "Claude Sonnet",
				Description:   "Balanced reasoning model.",
				ContextWindow: 200000,
				Efforts:       []string{"low", "medium", "high"},
				Effort:        "medium",
				Current:       true,
			},
		},
		[]overlay.ProviderEntry{
			{
				ID:   "openai",
				Name: "OpenAI",
				AuthMethods: []overlay.AuthMethodEntry{
					{
						ProviderID:  "openai",
						AuthMethod:  llm.AuthAPIKey,
						DisplayName: "API Key",
						Status:      llm.StatusNotConfigured,
						EnvVars:     []string{"OPENAI_API_KEY"},
					},
				},
			},
		},
		overlay.ModelPickerCallbacks{
			OnChangeEffort: func(_, ef string) { savedEffort = ef },
			OnConnect: func(_ string, _ llm.AuthMethod, secrets map[string]string) {
				connectedSecrets = secrets
			},
		},
	)

	h.showOverlay(picker, tui.OverlayOptions{
		Anchor:    tui.AnchorCenter,
		Width:     tui.Percent(90),
		MinWidth:  48,
		MaxHeight: tui.Percent(85),
		Margin:    tui.UniformMargin(1),
	})
	h.Engine().RenderNow()

	screen := strings.Join(ht.ScreenLines(), "\n")
	if strings.Contains(screen, "tui:sc") || strings.Contains(screen, "tui:c") {
		t.Fatalf("internal cursor marker leaked in ModelPicker:\n%s", screen)
	}
	if !strings.Contains(screen, "╭") || !strings.Contains(screen, "╰") {
		t.Fatalf("expected rounded card border around ModelPicker overlay:\n%s", screen)
	}
	if !strings.Contains(screen, "Claude Sonnet") || !strings.Contains(screen, "200k") || !strings.Contains(screen, "Balanced reasoning model.") {
		t.Fatalf("expected model grid + window + description:\n%s", screen)
	}

	// Right arrow steps effort from medium -> high.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRight})
	h.Engine().RenderNow()
	if savedEffort != "high" {
		t.Fatalf("savedEffort = %q, want high", savedEffort)
	}

	// Tab switches to Providers tab, Enter opens inline masked credential form.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	h.Engine().RenderNow()
	if !strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "OPENAI_API_KEY:") {
		t.Fatalf("expected inline credential form for OPENAI_API_KEY")
	}

	// Paste key and press Enter -> invokes OnConnect with the secret.
	h.Engine().DispatchEvent(term.PasteEvent{Text: "sk-test-123"})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	if connectedSecrets["OPENAI_API_KEY"] != "sk-test-123" {
		t.Fatalf("connectedSecrets = %+v, want OPENAI_API_KEY=sk-test-123", connectedSecrets)
	}
}

func TestAllBuiltinSlashCommandsHandledAndBorderedPanels(t *testing.T) {
	h, ht := newTestHost(t, 92, 28)

	// Every built-in command registered in command.Registry must be handled
	// directly by tui2 (never falling through to "Unknown command").
	for name := range h.commands.BuiltinNames() {
		if name == "quit" || name == "exit" {
			continue
		}
		h.dismissOverlay()
		h.Layout().Document.Clear()
		h.Submit("/" + name)
		h.Engine().RenderNow()
		screen := strings.Join(ht.ScreenLines(), "\n")
		if strings.Contains(screen, "Unknown command") {
			t.Fatalf("built-in command /%s fell through to Unknown command:\n%s", name, screen)
		}
		if strings.Contains(screen, "tui:sc") || strings.Contains(screen, "tui:c") {
			t.Fatalf("cursor marker leaked after /%s:\n%s", name, screen)
		}
	}

	// Verify bordered rounded card chrome across all interactive panels.
	borderedPanels := []struct {
		cmd   string
		title string
	}{
		{"/settings", "Settings"},
		{"/reflect", "Reflection"},
		{"/autopilot", "Autopilot"},
		{"/memory", "Memory"},
		{"/tools", "Tools"},
		{"/skills", "Skills"},
		{"/agents", "Agents"},
		{"/persona", "Persona"},
		{"/mcp", "MCP Servers"},
		{"/plugin", "Plugins"},
		{"/group", "Session Group"},
		{"/flow", "Flows"},
		{"/search", "Search Engine"},
	}
	for _, tc := range borderedPanels {
		h.dismissOverlay()
		h.Submit(tc.cmd)
		h.Engine().RenderNow()
		screen := strings.Join(ht.ScreenLines(), "\n")
		if !strings.Contains(screen, "╭") || !strings.Contains(screen, "╰") || !strings.Contains(screen, tc.title) {
			t.Fatalf("panel %s missing rounded border or title %q:\n%s", tc.cmd, tc.title, screen)
		}
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEscape})
		h.Engine().RenderNow()
		if h.Engine().Focused() != h.Layout().Composer {
			t.Fatalf("panel %s did not restore Composer focus on Esc", tc.cmd)
		}
	}

	// Slash subcommand suggestions appear for both static (/memory ) and group (/group ).
	h.updateSlashSuggestions("/memory ")
	if !h.Layout().Suggestions.Visible() {
		t.Fatalf("expected subcommand suggestions for '/memory '")
	}
	h.updateSlashSuggestions("/group ")
	if !h.Layout().Suggestions.Visible() {
		t.Fatalf("expected subcommand suggestions for '/group '")
	}

	// Plain "quit" and "/exit" are recognized as exit requests.
	if !isExitRequest("exit") || !isExitRequest("quit") {
		t.Fatalf("expected isExitRequest to match exit and quit")
	}
}

func TestHostInlineImageRenderingAcrossProtocols(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 240, 120))
	im.Set(0, 0, color.RGBA{R: 40, G: 160, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	tests := []struct {
		name      string
		proto     ansi.ImageProtocol
		wantSeq   string
		forbidSeq string
	}{
		{
			name:    "kitty-placeholder",
			proto:   ansi.ImageProtocolKittyPlaceholder,
			wantSeq: "\x1b_Ga=T,f=100,t=d,U=1,q=2",
		},
		{
			name:    "kitty-direct",
			proto:   ansi.ImageProtocolKitty,
			wantSeq: "\x1b_Ga=T,f=100,q=2,C=1",
		},
		{
			name:    "iterm2",
			proto:   ansi.ImageProtocolITerm2,
			wantSeq: "\x1b]1337;File=inline=1",
		},
		{
			name:      "none-fallback",
			proto:     ansi.ImageProtocolNone,
			forbidSeq: "\x1b_G",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ht := term.NewHeadless(80, 28)
			p := tc.proto
			h, err := NewHost(t.TempDir(), Options{
				Run:           setting.RunOptions{Version: "test"},
				Mode:          tui.ModeFullscreen,
				Terminal:      ht,
				ImageProtocol: &p,
			})
			if err != nil {
				t.Fatalf("NewHost: %v", err)
			}
			t.Cleanup(func() { _ = h.Close() })

			resp := &ai.Response{
				Content: ai.Content{
					ai.ToolCallBlock(ai.ToolCall{
						ID:    "call-img",
						Name:  "Read",
						Input: `{"file_path":"/tmp/diagram.png"}`,
					}),
				},
			}
			h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})
			h.applyOutboxEvent(sdkagent.InferenceEnd{Response: resp})
			h.applyOutboxEvent(sdkagent.ToolEnd{
				ID:   "call-img",
				Name: "Read",
				Result: sdkagent.Result{
					Content: ai.Content{
						ai.TextBlock("Read image /tmp/diagram.png"),
						ai.ImageBlock(ai.Image{
							MediaType: "image/png",
							Data:      b64,
							FileName:  "/tmp/diagram.png",
						}),
					},
				},
			})
			h.Engine().RequestRender()
			h.Engine().RenderNow()

			raw := ht.RawOutput()
			if tc.wantSeq != "" && !strings.Contains(raw, tc.wantSeq) {
				t.Fatalf("expected %q in terminal output for protocol %s", tc.wantSeq, tc.proto)
			}
			if tc.proto == ansi.ImageProtocolKittyPlaceholder && !strings.Contains(raw, "\U0010EEEE") {
				t.Fatalf("expected Kitty Unicode placeholder cells in terminal output")
			}
			if tc.forbidSeq != "" && strings.Contains(raw, tc.forbidSeq) {
				t.Fatalf("unexpected graphics sequence %q when protocol is none", tc.forbidSeq)
			}

			// Clearing conversation frees Kitty image buffers cleanly.
			if tc.proto == ansi.ImageProtocolKittyPlaceholder || tc.proto == ansi.ImageProtocolKitty {
				h.Submit("/clear")
				h.Engine().RenderNow()
				if !strings.Contains(ht.RawOutput(), ansi.DeleteAllKittyImages()) {
					t.Fatalf("expected /clear to emit DeleteAllKittyImages for %s", tc.proto)
				}
			}
		})
	}
}
