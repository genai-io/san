package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func newTestHost(t *testing.T, width, height int) (*Host, *term.Headless) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ht := term.NewHeadless(width, height)
	tmp := t.TempDir()
	h, err := NewHost(tmp, Options{
		Run:      setting.RunOptions{Version: "test", DeskMode: setting.DeskModeOff},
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
	if !strings.Contains(screen, "plan") || !strings.Contains(screen, "●  go test ./...") {
		t.Fatalf("expected streamed markdown and shell command row on screen:\n%s", screen)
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
	if h.statusMsg != "" || strings.Contains(expandedScreen, "Tools expanded") {
		t.Fatalf("expected no redundant toast on Ctrl+E, got toast=%q:\n%s", h.statusMsg, expandedScreen)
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
	if h.Engine().Focused() != h.View().Composer {
		t.Fatalf("expected Composer focus restored after palette Esc")
	}
}

func TestHostApprovalOverlayResolvesPermissionGate(t *testing.T) {
	h, ht := newTestHost(t, 80, 20)
	// Add a preceding assistant message to confirm rationale stays visible above BottomCenter modal.
	am := chat.NewAssistantMessage(chat.ThinkingCollapsed)
	am.SetText("Running tests to verify changes.")
	am.Finish(false)
	h.View().Document.Append(am)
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
	if h.statusMsg != "" {
		t.Fatalf("expected no redundant toast after /mode, got %q", h.statusMsg)
	}

	// Switch theme via /theme.
	before := h.Engine().Theme().Name
	h.Submit("/theme")
	h.Engine().RenderNow()
	if h.Engine().Theme().Name == before {
		t.Fatalf("expected theme to toggle from %q", before)
	}
	if h.statusMsg != "" {
		t.Fatalf("expected no redundant toast after /theme, got %q", h.statusMsg)
	}

	// /settings opens bordered 3-tab Settings card cleanly without clipping bottom border:
	// Appearance (6 items), General (permissions + screen mode + auto update), Compaction (4 items).
	h.Submit("/settings")
	h.Engine().RenderNow()
	settingsScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(settingsScreen, "Settings") || !strings.Contains(settingsScreen, "APPEARANCE") || !strings.Contains(settingsScreen, "GENERAL") || !strings.Contains(settingsScreen, "COMPACTION") || !strings.Contains(settingsScreen, "╰") {
		t.Fatalf("expected bordered 3-tab Settings card:\n%s", settingsScreen)
	}
	if strings.Contains(settingsScreen, "PERMISSIONS") {
		t.Fatalf("expected Permissions merged into General tab:\n%s", settingsScreen)
	}
	// Tab once -> General tab has Allow YOLO, Screen mode, and Auto update (not Operation mode or Auto memory).
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().RenderNow()
	generalScreen := strings.Join(ht.ScreenLines(), "\n")
	for _, want := range []string{"Allow YOLO", "Screen mode", "Auto update"} {
		if !strings.Contains(generalScreen, want) {
			t.Fatalf("expected General tab to show %q:\n%s", want, generalScreen)
		}
	}
	if strings.Contains(generalScreen, "Operation mode") || strings.Contains(generalScreen, "Auto memory") {
		t.Fatalf("unexpected redundant setting in General tab:\n%s", generalScreen)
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

	// Down to "+ Connect provider", Enter expands, Down to OpenAI, Enter opens inline masked credential form.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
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
	// directly by the tui Host (never falling through to "Unknown command").
	for name := range h.commands.BuiltinNames() {
		if name == "quit" || name == "exit" {
			continue
		}
		h.dismissOverlay()
		h.View().Document.Clear()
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
		{"/mcp", "MCP"},
		{"/plugin", "Plugins"},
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
		if h.Engine().Focused() != h.View().Composer {
			t.Fatalf("panel %s did not restore Composer focus on Esc", tc.cmd)
		}
	}

	// Slash subcommand suggestions appear for both static (/memory ) and desk (/desk ).
	h.updateSlashSuggestions("/memory ")
	if !h.View().Suggestions.Visible() {
		t.Fatalf("expected subcommand suggestions for '/memory '")
	}
	h.updateSlashSuggestions("/desk ")
	if !h.View().Suggestions.Visible() {
		t.Fatalf("expected subcommand suggestions for '/desk '")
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

			// Clearing conversation frees Kitty image buffers and re-uploads the Welcome logo.
			if tc.proto == ansi.ImageProtocolKittyPlaceholder || tc.proto == ansi.ImageProtocolKitty {
				h.applyOutboxEvent(core.TurnEnded{})
				h.Submit("/clear")
				h.Engine().RenderNow()
				out := ht.RawOutput()
				delIdx := strings.LastIndex(out, ansi.DeleteAllKittyImages())
				if delIdx < 0 {
					t.Fatalf("expected /clear to emit DeleteAllKittyImages for %s", tc.proto)
				}
				if tc.proto == ansi.ImageProtocolKittyPlaceholder && !strings.Contains(out[delIdx:], "\x1b_Ga=T,f=100,t=d,U=1") {
					t.Fatalf("expected /clear to re-upload Welcome Kitty placeholder image after DeleteAllKittyImages")
				}
			}
		})
	}
}

func TestOverlaySafetyConfirmationsAndInteractions(t *testing.T) {
	// 1. Ultrawide terminal: /settings card clamps width (no sprawling 125-col empty box) and dims backdrop.
	h, ht := newTestHost(t, 160, 32)
	h.Submit("/settings")
	h.Engine().RenderNow()
	if bounds, ok := h.activeOverlay.Bounds(); !ok || bounds.Width > cardStandardMax {
		t.Fatalf("expected /settings card clamped to <=%d cols on 160-col screen, got %+v", cardStandardMax, bounds)
	}
	if !strings.Contains(ht.RawOutput(), "\x1b[2m") {
		t.Fatalf("expected BackdropDim on underlying rows when /settings modal is open")
	}
	// Clicking outside the centered card dismisses it cleanly.
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, ScreenX: 1, ScreenY: 1})
	h.Engine().RenderNow()
	if h.activeOverlay != nil {
		t.Fatalf("expected clicking outside card to dismiss overlay")
	}

	// 2. Searchable ListPanel safety: typing 'd' filters instead of deleting; Ctrl+D requires 2-step confirmation.
	deleted := ""
	listPanel := overlay.NewListPanel([]overlay.ListRow{
		{ID: "s1", Name: "deploy fix"},
		{ID: "s2", Name: "audit"},
	}, overlay.ListPanelOptions{
		Title:          "Sessions",
		Searchable:     true,
		Shortcuts:      map[rune]string{'d': "delete"},
		ConfirmActions: map[string]string{"delete": "delete"},
		OnAction: func(r overlay.ListRow, key string) {
			if key == "delete" {
				deleted = r.ID
			}
		},
	})
	h.showCardOverlay(listPanel, 84, 100)
	h.Engine().RenderNow()

	// Plain 'd' must type into search filter, never trigger delete.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'd'})
	h.Engine().RenderNow()
	if deleted != "" {
		t.Fatalf("plain 'd' in searchable ListPanel must not trigger delete")
	}
	// First Ctrl+D arms confirmation; second Ctrl+D executes delete.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	h.Engine().RenderNow()
	if deleted != "" {
		t.Fatalf("first Ctrl+D should only arm confirmation, not delete yet")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if deleted != "s1" {
		t.Fatalf("second Ctrl+D should execute delete, got %q", deleted)
	}
	h.dismissOverlay()

	// 3. Docked Approval long-command expansion with 'v'.
	longCmd := strings.Join([]string{"cmd1", "cmd2", "cmd3", "cmd4", "cmd5", "cmd6", "cmd7-tail"}, "\n")
	approval := overlay.NewApproval(&perm.PermissionRequest{
		ToolName: "Bash",
		BashMeta: &perm.BashMetadata{Command: longCmd},
	}, nil)
	h.showDockedPrompt(approval)
	h.Engine().RenderNow()
	if strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "cmd7-tail") {
		t.Fatalf("expected long command collapsed before pressing v")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'v'})
	h.Engine().RenderNow()
	if !strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "cmd7-tail") {
		t.Fatalf("expected pressing v to expand full command preview")
	}
	h.clearDockedPrompt()

	// 4. Docked Question: MultiSelect + direct-type custom response (no Enter needed before typing).
	var response *tool.QuestionResponse
	question := overlay.NewQuestion(&tool.QuestionRequest{
		ID: "q-1",
		Questions: []tool.Question{
			{
				Question:    "Pick targets",
				MultiSelect: true,
				Options: []tool.QuestionOption{
					{Label: "Linux"},
					{Label: "macOS"},
				},
			},
			{
				Question: "Custom note",
				Options:  []tool.QuestionOption{{Label: "Skip"}},
			},
		},
	}, func(r *tool.QuestionResponse) { response = r })
	h.showDockedPrompt(question)
	h.Engine().RenderNow()
	// Space checks Linux, Down + Space checks macOS, Enter advances to Q2.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: ' '})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	// On Q2, Down moves to custom row; type "hi" directly WITHOUT pressing Enter first, then Enter submits.
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyDown})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'h'})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'i'})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	if response == nil || len(response.Answers[0]) != 2 || len(response.Answers[1]) != 1 || response.Answers[1][0] != "hi" {
		t.Fatalf("unexpected QuestionResponse: %+v", response)
	}
	h.clearDockedPrompt()

	// 5. Smart slash completion: "/btw" completes to "/btw " without firing empty command.
	h.View().Composer.SetText("/bt")
	h.updateSlashSuggestions("/bt")
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	if got := h.View().Composer.Text(); got != "/btw " {
		t.Fatalf("expected smart slash completion to '/btw ', got %q", got)
	}

	// 6. Streaming queue recall on Up arrow when composer is empty.
	h.View().Composer.SetText("")
	h.pendingQueue.push("follow-up task", nil)
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyUp})
	if got := h.View().Composer.Text(); got != "follow-up task" || h.pendingQueue.len() != 0 {
		t.Fatalf("expected Up on empty composer to recall queued prompt, got text=%q queue=%v", got, h.pendingQueue.texts())
	}
}

type stubProvider struct {
	name string
}

func (s stubProvider) Client(string, map[string]string) (*ai.Client, error) {
	return nil, errors.New("not implemented in stub")
}

func (s stubProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }
func (s stubProvider) Name() string                                        { return s.name }

func TestModelPickerDataSwitchModelAndCompositeRepair(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()

	const (
		provDeepSeek llm.ProviderID = "testdeepseek"
		provOther    llm.ProviderID = "testother"
		provBroken   llm.ProviderID = "testbroken"
	)

	llm.RegisterProviderDisplay(provDeepSeek, llm.ProviderDisplay{Name: "DeepSeek Test", Order: 1})
	llm.Register(llm.Meta{Provider: provDeepSeek, AuthMethod: llm.AuthAPIKey, DisplayName: "API Key"}, func(context.Context) (llm.Provider, error) {
		return stubProvider{name: string(provDeepSeek) + ":" + string(llm.AuthAPIKey)}, nil
	})
	llm.RegisterProviderDisplay(provOther, llm.ProviderDisplay{Name: "Other Test", Order: 2})
	llm.Register(llm.Meta{Provider: provOther, AuthMethod: llm.AuthAPIKey, DisplayName: "API Key"}, func(context.Context) (llm.Provider, error) {
		return stubProvider{name: string(provOther) + ":" + string(llm.AuthAPIKey)}, nil
	})
	llm.RegisterProviderDisplay(provBroken, llm.ProviderDisplay{Name: "Broken Test", Order: 3})
	llm.Register(llm.Meta{Provider: provBroken, AuthMethod: llm.AuthAPIKey, DisplayName: "API Key"}, func(context.Context) (llm.Provider, error) {
		return nil, errors.New("missing api key")
	})
	t.Cleanup(func() {
		llm.Unregister(provDeepSeek, llm.AuthAPIKey)
		llm.Unregister(provOther, llm.AuthAPIKey)
		llm.Unregister(provBroken, llm.AuthAPIKey)
	})

	store, err := llm.NewStoreForCwd(cwd)
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	if err := store.Connect(provDeepSeek, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect deepseek: %v", err)
	}
	if err := store.Connect(provOther, llm.AuthAPIKey); err != nil {
		t.Fatalf("Connect other: %v", err)
	}
	if err := store.CacheModels(provDeepSeek, llm.AuthAPIKey, []llm.ModelInfo{
		{
			ID:            "deepseek-v4-pro",
			DisplayName:   "DeepSeek V4 Pro",
			ContextWindow: 1_000_000,
			Reasoning:     &llm.ReasoningCapability{SupportedEfforts: []string{"low", "high"}, DefaultEffort: "high"},
			TextOnly:      true,
		},
	}); err != nil {
		t.Fatalf("CacheModels deepseek: %v", err)
	}
	if err := store.CacheModels(provOther, llm.AuthAPIKey, []llm.ModelInfo{
		{ID: "other-model", DisplayName: "Other Model", ContextWindow: 200_000},
	}); err != nil {
		t.Fatalf("CacheModels other: %v", err)
	}
	// Stale cached model for a disconnected provider should not appear in /models.
	if err := store.CacheModels("staleprovider", llm.AuthSubscription, []llm.ModelInfo{
		{ID: "stale-model", DisplayName: "Stale Model"},
	}); err != nil {
		t.Fatalf("CacheModels stale: %v", err)
	}

	// Seed a corrupted legacy selection ("testdeepseek:api_key" + empty authMethod)
	// like earlier --tui-v2 builds persisted, and verify resolveInitialModel heals it.
	if err := store.SetUserDefaultModel("deepseek-v4-pro", llm.ProviderID(string(provDeepSeek)+":"+string(llm.AuthAPIKey)), ""); err != nil {
		t.Fatalf("SetUserDefaultModel: %v", err)
	}

	h, ht := newTestHost(t, 90, 24)
	h.store = store
	h.resolveInitialModel(store)

	if h.provider == nil || h.provider.Name() != string(provDeepSeek)+":"+string(llm.AuthAPIKey) {
		t.Fatalf("expected repaired DeepSeek provider, got %v", h.provider)
	}
	if h.currentModel == nil || h.currentModel.Provider != provDeepSeek || h.currentModel.AuthMethod != llm.AuthAPIKey || h.currentModel.ModelID != "deepseek-v4-pro" {
		t.Fatalf("unexpected repaired currentModel: %+v", h.currentModel)
	}
	if persisted := store.UserDefaultModel(); persisted == nil || persisted.Provider != provDeepSeek || persisted.AuthMethod != llm.AuthAPIKey {
		t.Fatalf("expected repaired selection persisted on disk, got %+v", persisted)
	}

	// buildModelPickerData must parse composite cache keys cleanly and skip disconnected stale caches.
	choices, _ := h.buildModelPickerData()
	var deepSeekChoice *overlay.ModelChoice
	for i := range choices {
		if choices[i].ModelID == "stale-model" {
			t.Fatalf("disconnected provider's stale model leaked into picker: %+v", choices[i])
		}
		if choices[i].ModelID == "deepseek-v4-pro" {
			deepSeekChoice = &choices[i]
		}
	}
	if deepSeekChoice == nil {
		t.Fatalf("expected deepseek-v4-pro in picker choices, got %+v", choices)
	}
	if deepSeekChoice.ProviderID != string(provDeepSeek) {
		t.Fatalf("expected bare ProviderID %q, got %q", provDeepSeek, deepSeekChoice.ProviderID)
	}
	if deepSeekChoice.AuthMethod != string(llm.AuthAPIKey) {
		t.Fatalf("expected AuthMethod %q, got %q", llm.AuthAPIKey, deepSeekChoice.AuthMethod)
	}
	if deepSeekChoice.ProviderName != "DeepSeek Test" {
		t.Fatalf("expected ProviderName %q, got %q", "DeepSeek Test", deepSeekChoice.ProviderName)
	}
	if !deepSeekChoice.Current || deepSeekChoice.ContextWindow != 1_000_000 || len(deepSeekChoice.Efforts) != 2 || !deepSeekChoice.TextOnly {
		t.Fatalf("expected full metadata on deepseek choice, got %+v", *deepSeekChoice)
	}

	// Switching to a broken provider must report an error and NEVER silently fall back to provOther.
	h.switchModel(overlay.ModelChoice{
		ProviderID: string(provBroken),
		AuthMethod: string(llm.AuthAPIKey),
		ModelID:    "broken-model",
	})
	h.Engine().RenderNow()
	if h.provider.Name() != string(provDeepSeek)+":"+string(llm.AuthAPIKey) || h.currentModel.ModelID != "deepseek-v4-pro" {
		t.Fatalf("failed switch mutated active provider/model: provider=%v model=%+v", h.provider, h.currentModel)
	}
	if !strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "Failed to switch") {
		t.Fatalf("expected error notice on failed switch:\n%s", strings.Join(ht.ScreenLines(), "\n"))
	}

	// Switching to provOther persists bare provider + authMethod and updates h.provider cleanly.
	h.switchModel(overlay.ModelChoice{
		ProviderID: string(provOther),
		AuthMethod: string(llm.AuthAPIKey),
		ModelID:    "other-model",
	})
	h.Engine().RenderNow()
	if h.provider.Name() != string(provOther)+":"+string(llm.AuthAPIKey) {
		t.Fatalf("expected provider %s:api_key, got %s", provOther, h.provider.Name())
	}
	if cur := store.CurrentModel(); cur == nil || cur.Provider != provOther || cur.AuthMethod != llm.AuthAPIKey || cur.ModelID != "other-model" {
		t.Fatalf("unexpected persisted model after switch: %+v", cur)
	}
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "Other Model") {
		t.Fatalf("expected status bar to show switched model:\n%s", screen)
	}
	if strings.Contains(screen, "Switched model") {
		t.Fatalf("expected no redundant notice after switching model:\n%s", screen)
	}

	// If the saved provider is later disconnected, resolveInitialModel must NOT pair
	// a fallback provider with the incompatible saved model ID.
	if err := store.Disconnect(provOther, ""); err != nil {
		t.Fatalf("Disconnect other: %v", err)
	}
	if err := store.SetCurrentModel("broken-model", provBroken, llm.AuthAPIKey); err != nil {
		t.Fatalf("SetCurrentModel broken: %v", err)
	}
	h.provider = nil
	h.currentModel = nil
	h.resolveInitialModel(store)
	if h.provider == nil || h.provider.Name() != string(provDeepSeek)+":"+string(llm.AuthAPIKey) {
		t.Fatalf("expected fallback to connected DeepSeek provider, got %v", h.provider)
	}
	if h.currentModel == nil || h.currentModel.Provider != provDeepSeek || h.currentModel.ModelID != "deepseek-v4-pro" {
		t.Fatalf("expected fallback provider to pair with its own model, got %+v", h.currentModel)
	}
}

func TestComposerAndUserMessageNormalizeCRPaste(t *testing.T) {
	h, ht := newTestHost(t, 140, 24)

	// Simulate a macOS terminal bracketed paste containing standalone CR (\r) + CJK.
	h.Engine().DispatchEvent(term.PasteEvent{
		Text: "请调用 AskUserQuestion 工具向我提 2 个问题：第 2 \r  题为多选（multiSelect: true），问我想重点测试哪些交互",
	})
	h.Engine().RenderNow()

	if got := h.View().Composer.Text(); strings.ContainsRune(got, '\r') {
		t.Fatalf("composer retained literal CR: %q", got)
	}
	composerScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(composerScreen, "请调用 AskUserQuestion") || !strings.Contains(composerScreen, "题为多选（multiSelect: true）") {
		t.Fatalf("CR paste corrupted composer rendering:\n%s", composerScreen)
	}

	// Even if a UserMessage receives raw CR content directly (e.g. from CLI args or history),
	// it must render cleanly on separate lines without overwriting column 0.
	h.View().Document.Append(chat.NewUserMessage("请调用 AskUserQuestion 工具向我提 2 个问题：第 2 \r  题为多选（multiSelect: true）"))
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	docScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(docScreen, "请调用 AskUserQuestion") || !strings.Contains(docScreen, "题为多选（multiSelect: true）") {
		t.Fatalf("CR content corrupted UserMessage rendering:\n%s", docScreen)
	}
}

func TestFormatExitHintAndSilentResume(t *testing.T) {
	h, ht := newTestHost(t, 100, 24)
	ctx := context.Background()

	if got := formatExitHint(h.session, h.cwd); got != "" {
		t.Fatalf("empty session exit hint = %q, want empty", got)
	}

	msg := ai.UserMessage("hello resumed world")
	msg.ID = "msg-1"
	if err := h.session.AcceptInput(ctx, msg, nil); err != nil {
		t.Fatalf("AcceptInput: %v", err)
	}
	if err := h.session.Save(ctx); err != nil {
		t.Fatalf("Save: %v", err)
	}
	id := h.session.ID()

	wantHint := "san -r " + id
	if got := formatExitHint(h.session, h.cwd); got != wantHint {
		t.Fatalf("formatExitHint = %q, want %q", got, wantHint)
	}
	if got := formatExitHint(h.session, "/different/dir"); !strings.Contains(got, "cd '") || !strings.Contains(got, "san -r "+id) {
		t.Fatalf("formatExitHint across cwd = %q, want cd prefix", got)
	}

	rendered := renderExitHint(h.session, h.cwd, chat.DarkTheme())
	lines := strings.Split(rendered, "\n")
	if len(lines) != 2 {
		t.Fatalf("renderExitHint line count = %d, want 2:\n%s", len(lines), rendered)
	}
	if got := ansi.Strip(lines[0]); got != "Resume:" {
		t.Fatalf("renderExitHint label = %q, want %q", got, "Resume:")
	}
	if got := ansi.Strip(lines[1]); got != wantHint {
		t.Fatalf("renderExitHint command line = %q, want %q", got, wantHint)
	}

	crossRendered := renderExitHint(h.session, "/different/dir", chat.LightTheme())
	crossLines := strings.Split(crossRendered, "\n")
	if len(crossLines) != 2 {
		t.Fatalf("cross-cwd renderExitHint line count = %d, want 2", len(crossLines))
	}
	if got := ansi.Strip(crossLines[1]); got != formatExitHint(h.session, "/different/dir") {
		t.Fatalf("cross-cwd renderExitHint command line = %q, want %q", got, formatExitHint(h.session, "/different/dir"))
	}

	if err := h.resumeSessionByID(ctx, id); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "hello resumed world") {
		t.Fatalf("resumed transcript missing user message:\n%s", screen)
	}
	if strings.Contains(screen, "Resumed session") {
		t.Fatalf("resumed transcript should not show Resumed session notice:\n%s", screen)
	}
}

func TestAutopilotSkillsAndBtwHostIntegration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	// Seed a project skill so /skills exercises Project/User tabs and 3-state cycling.
	skillDir := filepath.Join(cwd, ".san", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	skillMD := "---\nname: demo-skill\ndescription: Demo skill for 3-state test\n---\nInstructions.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	skill.Initialize(skill.Options{CWD: cwd})

	h, ht := newTestHost(t, 140, 34)
	h.cwd = cwd
	h.skills = skill.Default()

	// 1. /autopilot opens canonical single-page card harmonized to cardWideMax and stays tracked in h.activeAutopilot.
	h.Submit("/autopilot")
	h.Engine().RenderNow()
	if h.activeAutopilot == nil {
		t.Fatalf("expected h.activeAutopilot to remain set while /autopilot overlay is open")
	}
	if bounds, ok := h.activeOverlay.Bounds(); !ok || bounds.Width > cardWideMax || bounds.Width < 90 {
		t.Fatalf("expected /autopilot card harmonized around %d cols, got %+v", cardWideMax, bounds)
	}
	apScreen := strings.Join(ht.ScreenLines(), "\n")
	for _, want := range []string{"ALWAYS", "WHILE IT DRIVES", "Mission", "System", "Model", "Save preset…", "Load preset…"} {
		if !strings.Contains(apScreen, want) {
			t.Fatalf("/autopilot screen missing %q:\n%s", want, apScreen)
		}
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEscape})
	h.Engine().RenderNow()
	if h.activeAutopilot != nil {
		t.Fatalf("expected h.activeAutopilot to clear on Esc close")
	}

	// 2. /skills opens tabbed card and cycles demo-skill across active -> disable -> enable -> active.
	h.Submit("/skills")
	h.Engine().RenderNow()
	if bounds, ok := h.activeOverlay.Bounds(); !ok || bounds.Width > cardWideMax {
		t.Fatalf("expected /skills card clamped to <=%d cols, got %+v", cardWideMax, bounds)
	}
	skScreen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(skScreen, "PROJECT") || !strings.Contains(skScreen, "USER") || !strings.Contains(skScreen, "demo-skill") {
		t.Fatalf("/skills screen missing tabs or demo-skill:\n%s", skScreen)
	}
	// Skill rows communicate state via the leading circle (●/◐/○) without repeating redundant state text on the right.
	for _, ln := range ht.ScreenLines() {
		if strings.Contains(ln, "demo-skill") && (strings.Contains(ln, "active") || strings.Contains(ln, "enabled") || strings.Contains(ln, "disabled")) {
			t.Fatalf("skill row should not duplicate state word alongside status circle: %q", ln)
		}
	}
	initial := h.skills.List()[0].State
	seen := map[skill.SkillState]bool{initial: true}
	for range 3 {
		h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
		h.Engine().RenderNow()
		for _, sk := range h.skills.List() {
			if sk.FullName() == "demo-skill" {
				seen[sk.State] = true
			}
		}
	}
	for _, st := range []skill.SkillState{skill.StateDisable, skill.StateEnable, skill.StateActive} {
		if !seen[st] {
			t.Fatalf("expected /skills Enter cycling to visit state %q, saw %v", st, seen)
		}
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEscape})
	h.Engine().RenderNow()

	// 3. Bare /btw pre-fills composer with "/btw " instead of adding noisy usage text to transcript.
	h.Submit("/btw")
	h.Engine().RenderNow()
	if got := h.View().Composer.Text(); got != "/btw " {
		t.Fatalf("bare /btw composer text = %q, want %q", got, "/btw ")
	}
}

func TestBuildModelPickerDataDetectsVertexADC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{
		"GOOGLE_CLOUD_PROJECT",
		"ANTHROPIC_VERTEX_PROJECT_ID",
		"GCLOUD_PROJECT",
		"CLOUDSDK_CORE_PROJECT",
		"CLOUDSDK_CONFIG",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GCE_METADATA_HOST",
	} {
		t.Setenv(key, "")
	}
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)

	adcPath := filepath.Join(home, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","quota_project_id":"demo-vertex-proj"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	store, err := llm.NewStoreForCwd(t.TempDir())
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	h := &Host{store: store}
	_, providers := h.buildModelPickerData()

	var googleVertex *overlay.AuthMethodEntry
	for i := range providers {
		if providers[i].ID != string(llm.Google) {
			continue
		}
		for j := range providers[i].AuthMethods {
			if providers[i].AuthMethods[j].AuthMethod == llm.AuthVertex {
				googleVertex = &providers[i].AuthMethods[j]
			}
		}
	}
	if googleVertex == nil {
		t.Fatal("Google Vertex auth method missing from buildModelPickerData")
	}
	if googleVertex.Status != llm.StatusAvailable {
		t.Fatalf("Status = %q, want %q", googleVertex.Status, llm.StatusAvailable)
	}
	if googleVertex.StatusDetail != "demo-vertex-proj" {
		t.Fatalf("StatusDetail = %q, want demo-vertex-proj", googleVertex.StatusDetail)
	}
	if googleVertex.EnvDefaults["GOOGLE_CLOUD_PROJECT"] != "demo-vertex-proj" {
		t.Fatalf("EnvDefaults = %+v, want GOOGLE_CLOUD_PROJECT=demo-vertex-proj", googleVertex.EnvDefaults)
	}
	if len(googleVertex.OptionalEnvVars) != 0 {
		t.Fatalf("OptionalEnvVars = %v, want empty (region defaults to global)", googleVertex.OptionalEnvVars)
	}
}

func TestBuildModelPickerDataCustomProviderAndConnectLifecycle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret.ResetDefault()
	t.Cleanup(secret.ResetDefault)
	t.Setenv(llm.CustomBaseURLEnvVar, "")
	t.Setenv(llm.CustomAPIKeyEnvVar, "")

	var lastAuth string
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"local-model"}]}`))
	}))
	defer okSrv.Close()

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	store, err := llm.NewStoreForCwd(t.TempDir())
	if err != nil {
		t.Fatalf("NewStoreForCwd: %v", err)
	}
	h := &Host{store: store}

	// 1. Connect with base URL and API key: URL goes to providers.json, key to secrets.json.
	_, models, err := h.connectProvider(context.Background(), llm.CustomProvider, llm.AuthAPIKey, map[string]string{
		llm.CustomBaseURLEnvVar: okSrv.URL + "/",
		llm.CustomAPIKeyEnvVar:  "sk-custom-1",
	})
	if err != nil || len(models) != 1 || models[0].ID != "local-model" {
		t.Fatalf("connectProvider(auth) = (%v, %v), want 1 model", models, err)
	}
	if lastAuth != "Bearer sk-custom-1" {
		t.Fatalf("Authorization = %q, want Bearer sk-custom-1", lastAuth)
	}
	if cp := store.CustomProvider(); cp == nil || cp.BaseURL != okSrv.URL {
		t.Fatalf("store.CustomProvider() = %+v, want %q", cp, okSrv.URL)
	}
	if got := secret.Default().Get(llm.CustomBaseURLEnvVar); got != "" {
		t.Fatalf("base URL leaked into secrets.json: %q", got)
	}

	// buildModelPickerData prefills full URL and compacts StatusDetail.
	_, providers := h.buildModelPickerData()
	var customAM *overlay.AuthMethodEntry
	for i := range providers {
		if providers[i].ID == string(llm.CustomProvider) && len(providers[i].AuthMethods) > 0 {
			customAM = &providers[i].AuthMethods[0]
		}
	}
	if customAM == nil {
		t.Fatal("Custom provider missing from buildModelPickerData")
	}
	if customAM.Status != llm.StatusAvailable || customAM.EnvDefaults[llm.CustomBaseURLEnvVar] != okSrv.URL {
		t.Fatalf("customAM = %+v, want StatusAvailable and EnvDefaults=%q", customAM, okSrv.URL)
	}
	if customAM.StatusDetail != compactBaseURL(okSrv.URL) {
		t.Fatalf("StatusDetail = %q, want %q", customAM.StatusDetail, compactBaseURL(okSrv.URL))
	}

	// 2. Failed edit rolls back providers.json and preserves previous API key.
	if _, _, err := h.connectProvider(context.Background(), llm.CustomProvider, llm.AuthAPIKey, map[string]string{
		llm.CustomBaseURLEnvVar: failSrv.URL,
	}); err == nil {
		t.Fatal("expected error connecting to failing endpoint")
	}
	if cp := store.CustomProvider(); cp == nil || cp.BaseURL != okSrv.URL {
		t.Fatalf("failed edit clobbered CustomProvider: %+v, want %q", cp, okSrv.URL)
	}
	if got := secret.Default().Get(llm.CustomAPIKeyEnvVar); got != "sk-custom-1" {
		t.Fatalf("failed edit lost previous API key: %q", got)
	}

	// 3. Reconnecting with blank optional API key clears old key instead of leaking it.
	if _, _, err := h.connectProvider(context.Background(), llm.CustomProvider, llm.AuthAPIKey, map[string]string{
		llm.CustomBaseURLEnvVar: okSrv.URL,
	}); err != nil {
		t.Fatalf("connectProvider(no key): %v", err)
	}
	if lastAuth != "" {
		t.Fatalf("old API key leaked on unauthenticated reconnect: Authorization=%q", lastAuth)
	}
	if got := secret.Default().Get(llm.CustomAPIKeyEnvVar); got != "" {
		t.Fatalf("old API key was not cleared from secrets.json: %q", got)
	}
}

func TestResumeIgnoresStaleAndBackgroundUnfinishedNotices(t *testing.T) {
	h, ht := newTestHost(t, 120, 30)
	ctx := context.Background()

	// Historical interrupted tool call in Turn 1.
	u1 := ai.UserMessage("first question")
	u1.ID = "u1"
	if err := h.session.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u1}}}); err != nil {
		t.Fatalf("append u1: %v", err)
	}
	inf1, err := h.session.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeTurn,
		TurnID:   "turn-1",
		Provider: "test",
		Model:    ai.Model{ID: "m"},
		Request:  &ai.Request{Messages: []ai.Message{u1}},
	})
	if err != nil {
		t.Fatalf("StartInference turn-1: %v", err)
	}
	ref1 := inf1.Ref()
	a1 := ai.Message{ID: "a1", Role: ai.RoleAssistant, Content: ai.Content{
		ai.ToolCallBlock(ai.ToolCall{ID: "stale-call", Name: "Bash", Input: `{}`}),
	}}
	if err := h.session.Append(ctx,
		session.Event{Source: &ref1, Payload: session.MessageAppendPayload{Messages: []ai.Message{a1}}},
		session.Event{Payload: session.PermissionDecidePayload{CallID: "stale-call", Decision: "allow", By: session.ByPolicy}},
	); err != nil {
		t.Fatalf("append stale tool call: %v", err)
	}

	// Turn 2 completes cleanly, followed by an unclosed background suggestion call.
	u2 := ai.UserMessage("second question")
	u2.ID = "u2"
	if err := h.session.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u2}}}); err != nil {
		t.Fatalf("append u2: %v", err)
	}
	inf2, err := h.session.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeTurn,
		TurnID:   "turn-2",
		Provider: "test",
		Model:    ai.Model{ID: "m"},
		Request:  &ai.Request{Messages: []ai.Message{u2}},
	})
	if err != nil {
		t.Fatalf("StartInference turn-2: %v", err)
	}
	a2 := ai.Message{ID: "a2", Role: ai.RoleAssistant, Content: ai.TextContent("final answer completed")}
	if err := inf2.Finish(ctx, &ai.Response{StopReason: ai.StopEndTurn}, nil, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{a2}},
	}); err != nil {
		t.Fatalf("finish turn-2: %v", err)
	}
	if _, err := h.session.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeSuggest,
		Provider: "test",
		Model:    ai.Model{ID: "m"},
		Request:  &ai.Request{},
	}); err != nil {
		t.Fatalf("StartInference suggest: %v", err)
	}
	if err := h.session.Save(ctx); err != nil {
		t.Fatalf("Save: %v", err)
	}

	id := h.session.ID()
	if err := h.resumeSessionByID(ctx, id); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}
	h.Engine().RenderNow()
	screen := strings.Join(ht.ScreenLines(), "\n")
	if !strings.Contains(screen, "final answer completed") {
		t.Fatalf("resumed transcript missing final answer:\n%s", screen)
	}
	if strings.Contains(screen, "unfinished model call") || strings.Contains(screen, "stale-call") {
		t.Fatalf("resumed completed turn emitted stale/background unfinished warning:\n%s", screen)
	}
}

func TestResetConversationCancelsAndDrainsSessionBackgroundCompletions(t *testing.T) {
	h, _ := newTestHost(t, 120, 30)
	prev := h.session
	if prev == nil {
		t.Fatal("expected active session")
	}

	bgCtx := h.sessionBackgroundContext()
	bgComp := prev.Completion(session.PurposeBtw)
	bgFinish, err := bgComp.Admission()(bgCtx, "test", ai.Model{ID: "m"}, &ai.Request{})
	if err != nil {
		t.Fatalf("admit background completion: %v", err)
	}
	go func() {
		<-bgCtx.Done()
		_ = bgFinish(context.Background(), nil, bgCtx.Err())
	}()

	start := time.Now()
	h.resetConversation()
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("resetConversation took %v; expected immediate cancel+drain without hitting timeout", elapsed)
	}
	snap := prev.Snapshot()
	if u := snap.Unfinished(); len(u.Inferences) != 0 {
		t.Fatalf("previous session left unfinished inferences after resetConversation: %+v", u)
	}
}

func TestHostTerminalSGRClickExpandsSingleToolAndDeskCard(t *testing.T) {
	sendSGRClick := func(h *Host, col0, row0 int) {
		var dec term.InputDecoder
		// SGR 1006 coordinates are 1-based.
		raw := fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", col0+1, row0+1, col0+1, row0+1)
		for _, ev := range dec.Feed([]byte(raw)) {
			h.Engine().DispatchEvent(ev)
		}
		h.Engine().RenderNow()
	}
	findRow := func(ht *term.Headless, needle string) int {
		for i, line := range ht.ScreenLines() {
			if strings.Contains(line, needle) {
				return i
			}
		}
		return -1
	}

	h, ht := newTestHost(t, 100, 32)
	sh1 := chat.NewToolCall("c1", tool.ToolBash, `{"command":"echo one"}`, 2, 4)
	sh1.SetResult("t1-1\nt1-2\nt1-3\nt1-4\nt1-5\nt1-6\n", false, toolresult.BashDetails{LineCount: 6, Tail: "t1-5\nt1-6\n"})
	sh2 := chat.NewToolCall("c2", tool.ToolBash, `{"command":"echo two"}`, 2, 4)
	sh2.SetResult("t2-1\nt2-2\nt2-3\nt2-4\nt2-5\nt2-6\n", false, toolresult.BashDetails{LineCount: 6, Tail: "t2-5\nt2-6\n"})
	h.view.Document.Append(sh1, sh2)
	h.Engine().RenderNow()

	row := findRow(ht, "t2-5")
	if row < 0 {
		t.Fatalf("missing sh2 preview row:\n%s", strings.Join(ht.ScreenLines(), "\n"))
	}
	sendSGRClick(h, 6, row)
	screen := strings.Join(ht.ScreenLines(), "\n")
	if strings.Contains(screen, "t1-1") || !strings.Contains(screen, "t2-1") {
		t.Fatalf("expected SGR click to expand only sh2:\n%s", screen)
	}
	cmdRow := findRow(ht, "echo two")
	sendSGRClick(h, 6, cmdRow)
	if strings.Contains(strings.Join(ht.ScreenLines(), "\n"), "t2-1") {
		t.Fatalf("expected SGR click on sh2 header to collapse:\n%s", strings.Join(ht.ScreenLines(), "\n"))
	}

	// Verify SGR click inside san desk (below DeskBar row 0) expands a single DeskInbound card.
	t.Setenv("HOME", t.TempDir())
	dhTerm := term.NewHeadless(100, 30)
	dh, err := NewHost(t.TempDir(), Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Terminal: dhTerm,
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost desk: %v", err)
	}
	defer dh.exitDeskHost()
	card := chat.NewDeskInbound("api", "Deploy", "", "- step 1\n- step 2\n- step 3\n- step 4\n- step 5\n- step 6")
	dh.appendDocumentNode(card)
	dh.Engine().RenderNow()

	stepRow := findRow(dhTerm, "step 1")
	if stepRow < 0 {
		t.Fatalf("missing DeskInbound preview row:\n%s", strings.Join(dhTerm.ScreenLines(), "\n"))
	}
	sendSGRClick(dh, 4, stepRow)
	if !strings.Contains(strings.Join(dhTerm.ScreenLines(), "\n"), "step 6") {
		t.Fatalf("expected SGR click in san desk to expand DeskInbound:\n%s", strings.Join(dhTerm.ScreenLines(), "\n"))
	}
	hdrRow := findRow(dhTerm, "api · Deploy")
	sendSGRClick(dh, 4, hdrRow)
	if strings.Contains(strings.Join(dhTerm.ScreenLines(), "\n"), "step 6") {
		t.Fatalf("expected SGR click on DeskInbound header to collapse:\n%s", strings.Join(dhTerm.ScreenLines(), "\n"))
	}
}
