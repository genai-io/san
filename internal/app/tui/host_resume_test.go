package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestHostResumeNamedAndPermanentDeleteIncludingCurrentSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(140, 40),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()

	sUnnamed, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-unnamed", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create unnamed: %v", err)
	}
	if err := sUnnamed.Append(ctx, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("throwaway question")}}},
	}); err != nil {
		t.Fatalf("Append unnamed: %v", err)
	}
	if err := sUnnamed.Close(); err != nil {
		t.Fatalf("Close unnamed: %v", err)
	}

	activeID := h.session.ID()
	if err := h.session.Append(ctx, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u2", Role: ai.RoleUser, Content: ai.TextContent("refactor auth")}}},
	}); err != nil {
		t.Fatalf("Append active: %v", err)
	}
	if err := h.session.SetAttrs(ctx, session.AttrsPatch{Title: session.SetField("auth-refactor")}); err != nil {
		t.Fatalf("SetAttrs active: %v", err)
	}

	if !h.handleSlashCommand("/resume named") {
		t.Fatalf("/resume named not handled")
	}
	picker, ok := h.activeOverlayComp.(*overlay.SessionPicker)
	if !ok || picker == nil {
		t.Fatalf("expected *overlay.SessionPicker, got %T", h.activeOverlayComp)
	}
	rctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 140, Height: 40}}
	plain := ansi.Strip(strings.Join(picker.Render(rctx, 134), "\n"))
	if !strings.Contains(plain, "auth-refactor") || !strings.Contains(plain, "◆ named") {
		t.Fatalf("expected named view to show auth-refactor and badge:\n%s", plain)
	}
	if strings.Contains(plain, "throwaway question") {
		t.Fatalf("expected /resume named to hide unnamed sessions:\n%s", plain)
	}

	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})

	if h.session == nil || h.session.ID() == activeID {
		t.Fatalf("expected deleting current session to switch to a fresh draft, still on %q", activeID)
	}
	page, err := h.sessions.List(ctx, session.ListQuery{Visibility: session.VisibleAll})
	if err != nil {
		t.Fatalf("List VisibleAll: %v", err)
	}
	for _, it := range page.Items {
		if it.SessionID == activeID {
			t.Fatalf("expected purged active session %q to be completely removed (not even in trash)", activeID)
		}
	}

	picker.HandleKey(term.KeyEvent{Code: term.KeyTab})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})

	page, err = h.sessions.List(ctx, session.ListQuery{Visibility: session.VisibleAll})
	if err != nil {
		t.Fatalf("List VisibleAll after second delete: %v", err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("expected all sessions purged permanently, remaining: %+v", page.Items)
	}
}

func TestHostResumeDeleteCurrentSessionHonoursBusyAndPinnedGuards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(140, 40),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	activeID := h.session.ID()
	if err := h.session.Append(ctx, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("important work")}}},
	}); err != nil {
		t.Fatalf("Append active: %v", err)
	}

	if !h.handleSlashCommand("/resume") {
		t.Fatalf("/resume not handled")
	}
	picker, ok := h.activeOverlayComp.(*overlay.SessionPicker)
	if !ok || picker == nil {
		t.Fatalf("expected *overlay.SessionPicker, got %T", h.activeOverlayComp)
	}

	h.compacting = true
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if h.session == nil || h.session.ID() != activeID {
		t.Fatalf("compacting active session was reset on delete attempt")
	}
	h.compacting = false

	h.autopilotDeciding = true
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if h.session == nil || h.session.ID() != activeID {
		t.Fatalf("autopilot-deciding active session was reset on delete attempt")
	}
	h.autopilotDeciding = false

	h.updateSlashSuggestions("/resume n")
	sel, ok := h.view.Suggestions.Selected()
	if !ok || sel.Name != "/resume named" {
		t.Fatalf("expected /resume named slash suggestion, got (%+v, %v)", sel, ok)
	}

	if err := h.session.SetAttrs(ctx, session.AttrsPatch{Pinned: session.SetField(true)}); err != nil {
		t.Fatalf("SetAttrs pinned: %v", err)
	}
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	picker.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	if h.session == nil || h.session.ID() != activeID {
		t.Fatalf("pinned active session was reset on delete attempt")
	}
	page, err := h.sessions.List(ctx, session.ListQuery{Visibility: session.VisibleAll})
	if err != nil || len(page.Items) != 1 || page.Items[0].SessionID != activeID {
		t.Fatalf("pinned active session should remain intact, got %+v, %v", page.Items, err)
	}
}

func TestHostResumeUnmatchedToolCallsRenderSettled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(120, 30),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	s, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-unmatched-tools", InitialCWD: cwd})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.Append(ctx, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("check files")},
		}},
	}); err != nil {
		t.Fatalf("Append user: %v", err)
	}
	inf, err := s.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeTurn,
		TurnID:   "turn-1",
		Provider: "test",
		Model:    ai.Model{ID: "test-model"},
		Request:  &ai.Request{},
	})
	if err != nil {
		t.Fatalf("StartInference: %v", err)
	}
	if err := inf.Finish(ctx, &ai.Response{StopReason: ai.StopToolUse}, nil, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: "a1", Role: ai.RoleAssistant, Content: ai.Content{
				ai.ToolCallBlock(ai.ToolCall{ID: "sh-1", Name: tool.ToolBash, Input: `{"command":"echo hi"}`}),
				ai.ToolCallBlock(ai.ToolCall{ID: "rd-1", Name: tool.ToolRead, Input: `{"file_path":"README.md"}`}),
				ai.ToolCallBlock(ai.ToolCall{ID: "ag-1", Name: tool.ToolSubagent, Input: `{"name":"auditor","description":"Inspect logs","prompt":"check"}`}),
			}},
		}},
	}); err != nil {
		t.Fatalf("Finish inference: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := h.resumeSessionByID(ctx, "sess-unmatched-tools"); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}

	th := chat.DarkTheme()
	th.Profile = theme.ProfileTrueColor
	rctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 120, Height: 30}}
	raw := strings.Join(h.view.Document.Render(rctx, 120), "\n")
	if strings.Contains(raw, chat.LiveDot(th, 0)) {
		t.Fatalf("resumed unmatched tool calls must not freeze on LiveDot frame 0:\n%q", raw)
	}
	if !strings.Contains(raw, th.Fg(th.Dim, "● ")) || !strings.Contains(raw, th.Fg(th.Dim, "●")+" ") {
		t.Fatalf("resumed unmatched tool calls should use settled Dim dot:\n%q", raw)
	}
	if strings.Contains(ansi.Strip(raw), "Starting...") {
		t.Fatalf("resumed unmatched Agent tool call must not render 'Starting...':\n%q", ansi.Strip(raw))
	}
}
