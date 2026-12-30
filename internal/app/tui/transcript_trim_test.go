package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func newTrimTestHost(t *testing.T, maxKeep, trigger, hard int) *Host {
	t.Helper()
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
	h.maxTranscriptNodes = maxKeep
	h.trimTranscriptTrigger = trigger
	h.hardTranscriptNodes = hard
	h.view.Document.Clear()
	return h
}

func TestTrimTranscriptHysteresisPrunesTrackingSlicesAndProtectsActiveNodes(t *testing.T) {
	h := newTrimTestHost(t, 4, 6, 10)

	activeTool := chat.NewToolCall("call-active", tool.ToolBash, `{"command":"sleep 10"}`, 4, 4)
	h.activeTools[activeTool.ID()] = activeTool
	h.allTools = append(h.allTools, activeTool)
	h.appendDocumentNode(activeTool)

	for i := range 6 {
		am := chat.NewAssistantMessage(chat.ThinkingHidden)
		am.SetText(fmt.Sprintf("reply %d", i))
		am.Finish(false)
		h.allAssistants = append(h.allAssistants, am)
		h.appendDocumentNode(am)

		tc := chat.NewToolCall(fmt.Sprintf("call-%d", i), tool.ToolRead, `{"file_path":"a.go"}`, 4, 4)
		tc.SetResult("ok", false, nil)
		h.allTools = append(h.allTools, tc)
		h.appendDocumentNode(tc)
	}

	children := h.view.Document.Children()
	if len(children) != 5 { // 1 notice + 4 kept nodes
		t.Fatalf("document len = %d, want 5 (1 notice + 4 kept)", len(children))
	}
	if h.trimNotice == nil || children[0] != h.trimNotice {
		t.Fatalf("expected trimNotice at index 0, got %T", children[0])
	}
	if h.trimmedNodes != 9 {
		t.Fatalf("trimmedNodes = %d, want 9", h.trimmedNodes)
	}

	// The active running tool call must never be dropped even though it was oldest.
	foundActive := false
	for _, c := range children {
		if c == activeTool {
			foundActive = true
			break
		}
	}
	if !foundActive {
		t.Fatal("active running ToolCall was unexpectedly trimmed")
	}

	// Tracking slices must drop pruned historical nodes so GC can reclaim them.
	if len(h.allTools) > 4 || len(h.allAssistants) > 4 {
		t.Fatalf("tracking slices not pruned: allTools=%d allAssistants=%d", len(h.allTools), len(h.allAssistants))
	}

	rctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 120, Height: 30}}
	noticePlain := ansi.Strip(strings.Join(h.trimNotice.Render(rctx, 120), "\n"))
	if !strings.Contains(noticePlain, "9 earlier items omitted") {
		t.Fatalf("unexpected trim notice: %q", noticePlain)
	}
}

func TestTrimTranscriptDefersWhileScrolledUpUntilHardLimitAndTrimsOnCompaction(t *testing.T) {
	h := newTrimTestHost(t, 4, 6, 9)

	for i := range 5 {
		h.appendDocumentNode(chat.NewUserMessage(fmt.Sprintf("msg %d", i)))
	}
	h.engine.RenderNow()
	h.view.Transcript.ScrollToTop()
	if h.view.Transcript.PinnedBottom() {
		t.Fatal("expected transcript to unpin after ScrollToTop")
	}

	// Crossing trigger (6) while scrolled up must defer trimming below hard limit (9).
	for i := 5; i < 8; i++ {
		h.appendDocumentNode(chat.NewUserMessage(fmt.Sprintf("msg %d", i)))
	}
	if h.trimmedNodes != 0 || h.view.Document.Len() != 8 {
		t.Fatalf("expected deferred trim while scrolled up: trimmed=%d len=%d", h.trimmedNodes, h.view.Document.Len())
	}

	// Crossing hard limit (9) enforces the ceiling even while scrolled up.
	h.appendDocumentNode(chat.NewUserMessage("msg 8"))
	h.appendDocumentNode(chat.NewUserMessage("msg 9"))
	if h.trimmedNodes != 6 || h.view.Document.Len() != 5 {
		t.Fatalf("expected hard-limit trim: trimmed=%d len=%d", h.trimmedNodes, h.view.Document.Len())
	}

	// Re-pinning and adding nodes triggers compaction cleanup cleanly.
	h.view.Transcript.ScrollToBottom()
	h.appendDocumentNode(chat.NewUserMessage("msg 10"))
	if h.view.Document.Len() != 6 { // 1 notice + 5 content nodes
		t.Fatalf("len before compaction = %d, want 6", h.view.Document.Len())
	}
	h.compactTranscript(chat.CompactBoundaryInfo{OriginalCount: 5, Trigger: "auto", Summary: "kept"})
	if h.view.Document.Len() != 6 || h.trimmedNodes != 7 { // 1 notice + 4 kept + 1 CompactBoundary
		t.Fatalf("after compaction: len=%d trimmed=%d, want 6 and 7", h.view.Document.Len(), h.trimmedNodes)
	}
}

func TestRebuildTranscriptFromSessionSlicesTailAndKeepsStoredToolPreview(t *testing.T) {
	h := newTrimTestHost(t, 5, 8, 12)
	ctx := context.Background()

	s, err := h.sessions.Create(ctx, session.CreateOptions{ID: "sess-long-resume", InitialCWD: h.cwd})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	const bigPayload = "HUGE_DISK_BLOB_CONTENT_THAT_SHOULD_NOT_LOAD"
	if err := h.sessions.PersistToolResult("sess-long-resume", "call-last", bigPayload); err != nil {
		t.Fatalf("PersistToolResult: %v", err)
	}

	for i := range 10 {
		if err := s.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: fmt.Sprintf("u-%d", i), Role: ai.RoleUser, Content: ai.TextContent(fmt.Sprintf("turn %d", i))},
		}}}); err != nil {
			t.Fatalf("Append user %d: %v", i, err)
		}
		inf, err := s.StartInference(ctx, session.InferenceOptions{
			Purpose:  session.PurposeTurn,
			TurnID:   fmt.Sprintf("turn-%d", i),
			Provider: "test",
			Model:    ai.Model{ID: "test-model"},
			Request:  &ai.Request{},
		})
		if err != nil {
			t.Fatalf("StartInference %d: %v", i, err)
		}
		if err := inf.Finish(ctx, &ai.Response{StopReason: ai.StopEndTurn}, nil, session.Event{
			Payload: session.MessageAppendPayload{Messages: []ai.Message{
				{ID: fmt.Sprintf("a-%d", i), Role: ai.RoleAssistant, Content: ai.TextContent(fmt.Sprintf("answer %d", i))},
			}},
		}); err != nil {
			t.Fatalf("Finish %d: %v", i, err)
		}
	}
	previewText := "short preview\n\n[Full output persisted to " + h.sessions.ToolResultPath("sess-long-resume", "call-last") + " — use Read to inspect]"
	infTool, err := s.StartInference(ctx, session.InferenceOptions{
		Purpose:  session.PurposeTurn,
		TurnID:   "turn-tool",
		Provider: "test",
		Model:    ai.Model{ID: "test-model"},
		Request:  &ai.Request{},
	})
	if err != nil {
		t.Fatalf("StartInference tool: %v", err)
	}
	if err := infTool.Finish(ctx, &ai.Response{StopReason: ai.StopToolUse}, nil, session.Event{
		Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: "a-tool", Role: ai.RoleAssistant, Content: ai.Content{
				ai.ToolCallBlock(ai.ToolCall{ID: "call-last", Name: tool.ToolRead, Input: `{"file_path":"big.log"}`}),
			}},
		}},
	}); err != nil {
		t.Fatalf("Finish tool: %v", err)
	}
	if err := s.Append(ctx, session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{
		{ID: "tr-last", Role: ai.RoleUser, Content: ai.Content{
			ai.ToolResultBlock(ai.ToolResult{ToolCallID: "call-last", ToolName: tool.ToolRead, Content: ai.TextContent(previewText)}),
		}},
	}}}); err != nil {
		t.Fatalf("Append tool result: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := h.resumeSessionByID(ctx, "sess-long-resume"); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}

	if h.trimmedNodes == 0 || h.trimNotice == nil {
		t.Fatalf("expected resumed long session to omit oldest nodes: trimmed=%d notice=%v", h.trimmedNodes, h.trimNotice)
	}
	if h.view.Document.Len() > 6 { // 1 notice + at most 5 kept nodes
		t.Fatalf("resumed document len = %d, want <= 6", h.view.Document.Len())
	}

	// Expand the replayed tool call and confirm it kept the bounded preview rather than hydrating the disk blob.
	h.ToggleToolsExpanded()
	rctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 120, Height: 30}}
	plain := ansi.Strip(strings.Join(h.view.Document.Render(rctx, 120), "\n"))
	if strings.Contains(plain, bigPayload) {
		t.Fatalf("resumed transcript hydrated full disk blob into TUI memory:\n%s", plain)
	}
	if !strings.Contains(plain, "short preview") || !strings.Contains(plain, "earlier items omitted") {
		t.Fatalf("expected tail preview and omitted-items notice:\n%s", plain)
	}
	if strings.Contains(plain, "turn 0") {
		t.Fatalf("expected oldest turn 0 to be omitted from TUI view:\n%s", plain)
	}
}

func TestTrimTranscriptSkipsModeInlineAndRespectsSelectionSearch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := t.TempDir()

	inlineHost, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{Version: "test"},
		Mode:     tui.ModeInline,
		Terminal: term.NewHeadless(120, 30),
	})
	if err != nil {
		t.Fatalf("NewHost inline: %v", err)
	}
	t.Cleanup(func() { _ = inlineHost.Close() })
	inlineHost.maxTranscriptNodes = 3
	inlineHost.trimTranscriptTrigger = 4
	inlineHost.hardTranscriptNodes = 6
	inlineHost.view.Document.Clear()

	for i := range 8 {
		inlineHost.appendDocumentNode(chat.NewUserMessage(fmt.Sprintf("inline %d", i)))
	}
	if inlineHost.trimmedNodes != 0 || inlineHost.view.Document.Len() != 8 {
		t.Fatalf("ModeInline must not mid-turn trim native scrollback: trimmed=%d len=%d", inlineHost.trimmedNodes, inlineHost.view.Document.Len())
	}
	// Auto-compaction in ModeInline must also append without wiping earlier scrollback rows.
	inlineHost.compactTranscript(chat.CompactBoundaryInfo{OriginalCount: 8, Trigger: "auto", Summary: "inline auto"})
	if inlineHost.trimmedNodes != 0 || inlineHost.view.Document.Len() != 9 {
		t.Fatalf("ModeInline auto-compaction must preserve prior rows: trimmed=%d len=%d", inlineHost.trimmedNodes, inlineHost.view.Document.Len())
	}

	// Fullscreen host defers mid-turn trim while search is active (below hard limit).
	h := newTrimTestHost(t, 3, 4, 8)
	for i := range 4 {
		h.appendDocumentNode(chat.NewUserMessage(fmt.Sprintf("fs %d", i)))
	}
	h.engine.RenderNow()
	h.engine.StartSearch()
	h.appendDocumentNode(chat.NewUserMessage("fs 4"))
	h.appendDocumentNode(chat.NewUserMessage("fs 5"))
	if h.trimmedNodes != 0 || h.view.Document.Len() != 6 {
		t.Fatalf("expected active search to defer trim below hard limit: trimmed=%d len=%d", h.trimmedNodes, h.view.Document.Len())
	}
	h.engine.CloseSearch()
	h.appendDocumentNode(chat.NewUserMessage("fs 6"))
	if h.trimmedNodes == 0 || h.view.Document.Len() != 4 { // 1 notice + 3 kept
		t.Fatalf("expected trim after closing search: trimmed=%d len=%d", h.trimmedNodes, h.view.Document.Len())
	}
}

func TestCompactTranscriptManualClearsAndAutoKeepsTail(t *testing.T) {
	h := newTrimTestHost(t, 40, 50, 80)

	// Settled Blink card still sitting in activeSideNotes must not block compaction cleanup.
	blinkCard := chat.NewBlinkNoteSettled("q?", "a.", "")
	h.activeSideNotes = append(h.activeSideNotes, blinkCard)
	h.appendDocumentNode(blinkCard)

	for i := range 30 {
		h.appendDocumentNode(chat.NewUserMessage(fmt.Sprintf("msg %d", i)))
	}

	// Auto-compaction keeps defaultAutoCompactKeepNodes (24) recent nodes + notice + boundary.
	h.compactTranscript(chat.CompactBoundaryInfo{
		OriginalCount: 31,
		TokensBefore:  96_000,
		Trigger:       "auto",
		Summary:       "Auto summary body",
	})
	if h.trimmedNodes != 7 {
		t.Fatalf("auto-compact trimmedNodes = %d, want 7", h.trimmedNodes)
	}
	if h.view.Document.Len() != 26 { // 1 notice + 24 kept + 1 CompactBoundary
		t.Fatalf("auto-compact doc len = %d, want 26", h.view.Document.Len())
	}

	// Manual /compact clears all settled nodes and resets to a single clean CompactBoundary at top.
	h.compactTranscript(chat.CompactBoundaryInfo{
		OriginalCount: 25,
		TokensBefore:  64_000,
		Trigger:       "manual",
		Summary:       "Manual summary body",
	})
	if h.trimmedNodes != 0 || h.trimNotice != nil {
		t.Fatalf("manual compact should reset trim notice: trimmed=%d notice=%v", h.trimmedNodes, h.trimNotice)
	}
	if h.view.Document.Len() != 1 || len(h.allCompacts) != 1 {
		t.Fatalf("manual compact doc len=%d allCompacts=%d, want 1 and 1", h.view.Document.Len(), len(h.allCompacts))
	}
	if len(h.activeSideNotes) != 0 {
		t.Fatalf("settled blink card leaked in activeSideNotes: %d", len(h.activeSideNotes))
	}
}

func TestRemoveDocumentNodePrunesAllAssistantsAndCapLiveToolDisplay(t *testing.T) {
	h := newTrimTestHost(t, 10, 15, 20)
	am := chat.NewAssistantMessage(chat.ThinkingHidden)
	h.allAssistants = append(h.allAssistants, am)
	h.appendDocumentNode(am)
	h.removeDocumentNode(am)
	if len(h.allAssistants) != 0 {
		t.Fatalf("removeDocumentNode leaked assistant in allAssistants: %d", len(h.allAssistants))
	}

	huge := strings.Repeat("x", maxLiveToolDisplayBytes+5000) + "TAIL_END"
	shellCapped := capLiveToolDisplay(tool.ToolBash, huge)
	if len(shellCapped) >= maxLiveToolDisplayBytes || !strings.HasSuffix(shellCapped, "TAIL_END") {
		t.Fatalf("shell live cap failed: len=%d", len(shellCapped))
	}
	readCapped := capLiveToolDisplay(tool.ToolRead, "HEAD_START"+huge)
	if len(readCapped) >= maxLiveToolDisplayBytes || !strings.HasPrefix(readCapped, "HEAD_START") {
		t.Fatalf("read live cap failed: len=%d", len(readCapped))
	}

	obs := stripPersistedOutputFooter("useful tail\n\n[Full output persisted to /tmp/blob — use Read to inspect]")
	if obs != "useful tail" {
		t.Fatalf("stripPersistedOutputFooter = %q, want %q", obs, "useful tail")
	}
}
