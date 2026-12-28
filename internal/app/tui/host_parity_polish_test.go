package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	agentruntime "github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVisualWrapSurfaceAndOverlayPolish(t *testing.T) {
	ctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 60, Height: 18}}

	// 1. Notice continuation lines preserve foreground ANSI styling on wrap.
	n := chat.NewAnnotation(chat.AnnotationWarning, strings.Repeat("warning-word ", 12))
	nRows := n.Render(ctx, 40)
	if len(nRows) < 3 {
		t.Fatalf("expected wrapped notice rows, got %d", len(nRows))
	}
	if !strings.Contains(nRows[1], "\x1b[") {
		t.Fatalf("expected wrapped notice continuation line to retain ANSI style, got %q", nRows[1])
	}

	// 2. UserMessage renders [Image #1] badge and autopilot note.
	um := chat.NewUserMessage("Check [Image #1] carefully")
	um.SetAutopilotNote("autopilot · continued")
	uRendered := strings.Join(um.Render(ctx, 60), "\n")
	uPlain := ansi.Strip(uRendered)
	if !strings.Contains(uPlain, "[Image #1]") || !strings.Contains(uPlain, "autopilot · continued") {
		t.Fatalf("expected image badge and autopilot note, got:\n%s", uPlain)
	}

	// 3. Settings overlay scrolls cleanly on short viewports without clipping bottom rows.
	items := make([]overlay.SettingItem, 14)
	for i := range items {
		items[i] = overlay.SettingItem{
			ID:          "k" + string(rune('a'+i)),
			Label:       "Setting " + string(rune('A'+i)),
			Value:       "on",
			Description: "Long description text that should wrap across multiple lines cleanly.",
		}
	}
	sp := overlay.NewSettings("⚙", "Settings", "test", []overlay.SettingsTab{{Title: "All", Items: items}}, nil, nil)
	shortCtx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 70, Height: 16}}
	for range 13 {
		sp.HandleKey(term.KeyEvent{Code: term.KeyDown})
	}
	sPlain := ansi.Strip(strings.Join(sp.Render(shortCtx, 64), "\n"))
	if !strings.Contains(sPlain, "Setting N") {
		t.Fatalf("expected scrolled settings view to reveal bottom item 'Setting N', got:\n%s", sPlain)
	}

	// 4. Question strips duplicate model-supplied "Other" and renders @caller attribution.
	req := &tool.QuestionRequest{
		ID: "q1",
		Questions: []tool.Question{{
			Header:   "Target",
			Question: "Which branch?",
			Options: []tool.QuestionOption{
				{Label: "main"},
				{Label: "Other"},
			},
		}},
	}
	q := overlay.NewQuestion(req, func(*tool.QuestionResponse) {})
	q.SetCaller("researcher")
	qPlain := ansi.Strip(strings.Join(q.Render(ctx, 60), "\n"))
	if !strings.Contains(qPlain, "researcher") {
		t.Fatalf("expected researcher attribution in question header, got:\n%s", qPlain)
	}
	if strings.Count(qPlain, "Other") > 1 {
		t.Fatalf("expected duplicate model-supplied Other option to be stripped, got:\n%s", qPlain)
	}

	// 5. SecretPrompt emits hardware CursorMarker instead of literal block glyph.
	sec := overlay.NewSecretPrompt("Enter API key:", func(string, bool) {})
	sec.SetFocused(true)
	secRaw := strings.Join(sec.Render(ctx, 60), "\n")
	if !strings.Contains(secRaw, ansi.CursorMarker) {
		t.Fatalf("expected hardware CursorMarker in SecretPrompt")
	}

	// 6. ToolShell renders JudgeDecision footer and respects bashPreviewLines == 0.
	tc := chat.NewToolCall("b1", tool.ToolBash, `{"command":"echo hi"}`, 0, 4)
	tc.SetDecision(&core.JudgeDecision{Approved: true, Reason: "safe read-only check"})
	tc.SetResult("hi\n", false, toolresult.BashDetails{LineCount: 1})
	shellPlain := ansi.Strip(strings.Join(tc.Render(ctx, 70), "\n"))
	if strings.Contains(shellPlain, "  └ hi") || !strings.Contains(shellPlain, "1 line (ctrl+o to expand)") {
		t.Fatalf("expected bashPreviewLines=0 to show collapsed line count + expand hint instead of output, got:\n%s", shellPlain)
	}
	if !strings.Contains(shellPlain, "autopilot · approved · safe read-only check") {
		t.Fatalf("expected JudgeDecision footer on ToolShell, got:\n%s", shellPlain)
	}

	// 7. Ghost suggestion renders pure dim text without trailing "(tab)".
	comp := chat.NewComposer(chat.ComposerOptions{})
	comp.SetFocused(true)
	comp.SetGhostSuggestion("run the test suite")
	ghostPlain := ansi.Strip(strings.Join(comp.Render(ctx, 60), "\n"))
	if !strings.Contains(ghostPlain, "run the test suite") || strings.Contains(ghostPlain, "(tab)") {
		t.Fatalf("expected pure ghost suggestion without (tab), got:\n%s", ghostPlain)
	}
}

func TestStatusBarWaitComposerAndKeybindingParity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := tui.RenderContext{Theme: chat.DarkTheme(), Viewport: term.Size{Width: 120, Height: 30}}

	// 1. StatusBar keeps left operation mode when HookStatusMessage is set,
	// and renders Desk hold/waiting badges alongside it.
	sb := chat.NewStatusBar()
	sb.Update(chat.Status{
		OperationMode:     setting.ModeAutoAccept,
		ModelName:         "GPT-6.2",
		HookStatusMessage: "Running lint hook…",
		Compressions:      10,
		DeskSelf:          "api",
		DeskOnline:        true,
		DeskHold:          true,
		DeskWaiting:       2,
	})
	sbPlain := ansi.Strip(strings.Join(sb.Render(ctx, 120), "\n"))
	for _, want := range []string{"accept edits", "Running lint hook…", "⊞ api · hold · 2 waiting", "compacted ×10"} {
		if !strings.Contains(sbPlain, want) {
			t.Fatalf("StatusBar missing %q:\n%s", want, sbPlain)
		}
	}

	// 2. WaitIndicator prioritizes "Restart to update" on narrow screens.
	w := chat.NewWaitIndicator()
	w.SetHistoryHint("1 failed")
	w.SetUpdateNotice("v9.9.9 installed · Restart to update")
	wPlain := ansi.Strip(strings.Join(w.Render(ctx, 30), "\n"))
	if !strings.Contains(wPlain, "Restart to update") {
		t.Fatalf("expected Restart to update to take priority on narrow screen, got:\n%s", wPlain)
	}

	// 3. Composer atomic [Image #N] Backspace deletion & Shift+Tab ignored during suggestions.
	modeCycles := 0
	sugs := chat.NewSuggestions()
	comp := chat.NewComposer(chat.ComposerOptions{
		Suggestions: sugs,
		OnCycleMode: func() { modeCycles++ },
	})
	comp.SetFocused(true)
	sugs.SetItems([]chat.CommandSuggestion{{Name: "/models", Description: "Pick model"}})
	comp.HandleKey(term.KeyEvent{Code: term.KeyTab, Mod: term.ModShift})
	if modeCycles != 0 {
		t.Fatalf("expected Shift+Tab to be ignored while suggestions are visible, got %d cycles", modeCycles)
	}
	sugs.Clear()
	comp.SetText("check [Image #1]")
	comp.HandleKey(term.KeyEvent{Code: term.KeyBackspace})
	if got := comp.Text(); got != "check " {
		t.Fatalf("expected atomic Backspace of [Image #1], got %q", got)
	}

	// 4. Host keybindings: Ctrl+C clears non-empty composer BEFORE interrupting stream,
	// Ctrl+D quits on empty composer even while streaming, Ctrl+U clears queue with text.
	h, _ := newTestHost(t, 100, 24)
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}
	h.streaming = true
	h.view.Composer.SetText("draft prompt")
	handled := h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'c', Mod: term.ModCtrl})
	if !handled || h.view.Composer.Text() != "" || !h.streaming {
		t.Fatalf("expected Ctrl+C to clear non-empty draft without interrupting stream; text=%q streaming=%v", h.view.Composer.Text(), h.streaming)
	}

	// Ctrl+U clears queued prompts even when composer has text.
	h.enqueuePrompt("queued one")
	h.view.Composer.SetText("still typing")
	handled = h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	if !handled || h.pendingQueue.len() != 0 {
		t.Fatalf("expected Ctrl+U to clear pendingQueue even when composer has text, got %v", h.pendingQueue.texts())
	}

	// Ctrl+D quits when composer is empty even while streaming.
	h.view.Composer.SetText("")
	handled = h.handleGlobalKey(term.KeyEvent{Code: term.KeyRune, Rune: 'd', Mod: term.ModCtrl})
	select {
	case <-h.engine.Done():
	default:
		t.Fatalf("expected Ctrl+D on empty composer to quit even while streaming (handled=%v)", handled)
	}

	// 5. @file path completion works in cwd and keeps editing on Enter.
	if err := os.WriteFile(filepath.Join(h.cwd, "alpha_notes.md"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.updateSlashSuggestions("inspect @alpha")
	if !h.view.Suggestions.Visible() {
		t.Fatalf("expected @file suggestions to appear for @alpha")
	}
	sel, ok := h.view.Suggestions.Selected()
	if !ok || !strings.Contains(sel.Name, "alpha_notes.md") || !sel.KeepEditing {
		t.Fatalf("unexpected @file suggestion: %+v ok=%v", sel, ok)
	}
}

func TestMidStreamSlashQueueImagesResumeNoticesAndResize(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 24)
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}

	// 1. Mid-stream non-side slash commands queue instead of executing immediately,
	// and pasted images on queued prompts survive Ctrl+C draft clears & Up recall.
	h.streaming = true
	h.pendingImages[1] = core.Attachment{Path: "/tmp/a.png", Image: ai.Image{MediaType: "image/png", Data: "AA=="}}
	h.nextImageID = 1
	h.Submit("look at [Image #1]")
	h.Submit("/compact")
	if got := h.pendingQueue.texts(); len(got) != 2 || got[1] != "/compact" {
		t.Fatalf("expected mid-stream prompt and /compact queued, got %v", got)
	}
	h.clearPendingImages() // simulates Ctrl+C clearing composer draft
	if _, ok := h.pendingImages[1]; ok {
		t.Fatalf("expected pendingImages cleared")
	}
	// Pop /compact, then pop "look at [Image #1]" and verify image #1 is restored!
	_, _ = h.popQueuedPrompt()
	recalled, ok := h.popQueuedPrompt()
	if !ok || recalled != "look at [Image #1]" {
		t.Fatalf("expected recalled image prompt, got %q ok=%v", recalled, ok)
	}
	if _, ok := h.pendingImages[1]; !ok {
		t.Fatalf("expected queued image #1 restored on recall")
	}
	h.streaming = false

	// 2. Resume parses /recap, /memory-recalled JSON, and MissionRunning -> MissionPaused.
	ctx := context.Background()
	msg := ai.UserMessage("hello node")
	msg.ID = "node-msg-1"
	if err := h.session.AcceptInput(ctx, msg, nil); err != nil {
		t.Fatalf("AcceptInput: %v", err)
	}
	if err := h.session.Append(ctx, session.Event{Payload: session.AnnotationAddPayload{
		Text: "/recap \n\nNext: ship PR",
	}}); err != nil {
		t.Fatalf("append recap: %v", err)
	}
	if err := h.session.Append(ctx, session.Event{Payload: session.AnnotationAddPayload{
		Text: `/memory-recalled {"titles":["arch-guide"],"compact":true}`,
	}}); err != nil {
		t.Fatalf("append recall: %v", err)
	}
	running := string(setting.MissionRunning)
	if err := h.session.Append(ctx, session.Event{Payload: session.SessionUpdatePayload{
		State: &session.StatePatch{
			AutopilotProgress: session.SetField(session.AutopilotProgress{Status: running, CompletedTurns: 2}),
		},
	}}); err != nil {
		t.Fatalf("append autopilot progress: %v", err)
	}
	if err := h.session.Save(ctx); err != nil {
		t.Fatalf("save session: %v", err)
	}
	if err := h.resumeSessionByID(ctx, h.session.ID()); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}
	if h.autoPilot.MissionState != setting.MissionPaused {
		t.Fatalf("expected MissionRunning clamped to MissionPaused on resume, got %q", h.autoPilot.MissionState)
	}
	docOut := ansi.Strip(h.renderExitTranscript())
	if strings.Contains(docOut, "/memory-recalled") || strings.Contains(docOut, `{"titles"`) {
		t.Fatalf("expected formatted memory recall notice instead of raw JSON:\n%s", docOut)
	}
	if !strings.Contains(docOut, "arch-guide") || !strings.Contains(docOut, "Next: ship PR") {
		t.Fatalf("expected parsed recap and memory recall in resumed transcript:\n%s", docOut)
	}
	// Exit transcript must never include dead composer prompt/status rules.
	if strings.Contains(docOut, "default mode") {
		t.Fatalf("renderExitTranscript leaked dock chrome:\n%s", docOut)
	}

	// 3. /tree label clear actually clears label instead of setting literal "clear".
	head := h.session.Head()
	h.handleTreeCommand("label checkpoint")
	h.handleTreeCommand("label clear")
	attrs, err := h.sessions.Attrs(ctx, h.session.ID())
	if err != nil {
		t.Fatalf("Attrs: %v", err)
	}
	if got := attrs.Labels[head]; got != "" {
		t.Fatalf("expected /tree label clear to remove label, got %q", got)
	}

	// 4. Resize wrapper forwards size events and applyTerminalResize updates viewportWidth.
	var resized term.Size
	rawTerm := term.NewHeadless(80, 24)
	wrapped := newFocusInterceptTerminal(rawTerm, nil, func(sz term.Size) {
		resized = sz
	})
	_ = wrapped.Start(func([]byte) {}, func(term.Size) {})
	rawTerm.Resize(132, 40)
	if resized.Width != 132 || resized.Height != 40 {
		t.Fatalf("expected wrapped terminal to forward resize 132x40, got %+v", resized)
	}
	h.applyTerminalResize(resized)
	if h.viewportWidth() != 132 {
		t.Fatalf("expected viewportWidth=132 after resize, got %d", h.viewportWidth())
	}
}

func TestSyncMCPToolsLiveReconcileAndClose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 24)
	h.provider = &stubProvider{name: "fake"}
	h.currentModel = &llm.CurrentModelInfo{Provider: "fake", ModelID: "fake-model"}

	// Start a real in-process Streamable HTTP MCP server.
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "live-sync-test", Version: "1"}, nil)
	server.AddTool(&sdkmcp.Tool{Name: "probe", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok"}}}, nil
	})
	httpSrv := httptest.NewServer(sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil))
	defer httpSrv.Close()

	servers := mcp.NewServerSetForTest(map[string]mcp.ServerConfig{
		"live": {Type: mcp.TransportHTTP, URL: httpSrv.URL},
	})
	defer func() { _ = servers.Close() }()
	h.mcp = servers

	// Start an active runtime BEFORE connecting the MCP server.
	rt := &agentruntime.Runtime{}
	if err := rt.Start(agentruntime.BuildParams{Provider: h.provider, ModelID: "fake-model", CWD: h.cwd}, nil); err != nil {
		t.Fatalf("runtime.Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()
	h.runtime = rt

	toolNames := func() []string {
		var out []string
		for _, s := range rt.Tools().Schemas() {
			out = append(out, s.Name)
		}
		return out
	}
	if slices.Contains(toolNames(), "mcp__live__probe") {
		t.Fatalf("expected mcp__live__probe absent before connect")
	}

	// Connect MCP server while runtime is already live -> syncMCPTools hot-adds tool.
	if err := servers.Connect(context.Background(), "live"); err != nil {
		t.Fatalf("servers.Connect: %v", err)
	}
	h.syncMCPTools()
	if !slices.Contains(toolNames(), "mcp__live__probe") {
		t.Fatalf("expected mcp__live__probe hot-synced into running runtime, got %v", toolNames())
	}

	// Disconnect -> syncMCPTools removes MCP tool while keeping built-ins intact.
	servers.Disconnect("live")
	h.syncMCPTools()
	names := toolNames()
	if slices.Contains(names, "mcp__live__probe") {
		t.Fatalf("expected mcp__live__probe removed after disconnect, got %v", names)
	}
	if !slices.Contains(names, tool.ToolRead) {
		t.Fatalf("expected built-in Read tool preserved after MCP reconcile, got %v", names)
	}
}

func TestFailedOrCanceledInferenceDoesNotSpawnZombieTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, ht := newTestHost(t, 100, 24)

	// 1. Failed InferenceEnd carrying a partial Bash ToolCall with empty Input must NOT
	// install a zombie "(no command)" card in activeTools or Document.
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})
	h.applyOutboxEvent(sdkagent.InferenceEnd{
		Attempt: 1,
		Err:     errors.New("stream idle timeout"),
		Response: &ai.Response{
			Content: []ai.Block{{
				Type:     ai.BlockToolCall,
				ToolCall: &ai.ToolCall{ID: "partial-bash", Name: tool.ToolBash, Input: ""},
			}},
		},
	})
	if len(h.activeTools) != 0 || len(h.allTools) != 0 {
		t.Fatalf("failed InferenceEnd must not install partial tool calls: active=%d all=%d", len(h.activeTools), len(h.allTools))
	}
	h.Engine().RenderNow()
	if screen := strings.Join(ht.ScreenLines(), "\n"); strings.Contains(screen, "(no command)") {
		t.Fatalf("failed InferenceEnd leaked (no command) zombie card:\n%s", screen)
	}

	// 2. Late InferenceEnd after stream stopped (!h.streaming) must NOT revive tools.
	h.streaming = false
	h.applyOutboxEvent(sdkagent.InferenceEnd{
		Response: &ai.Response{
			Content: []ai.Block{{
				Type:     ai.BlockToolCall,
				ToolCall: &ai.ToolCall{ID: "late-bash", Name: tool.ToolBash, Input: `{"command":"ls"}`},
			}},
		},
	})
	if len(h.activeTools) != 0 || len(h.allTools) != 0 {
		t.Fatalf("late InferenceEnd while not streaming revived tool calls: active=%d all=%d", len(h.activeTools), len(h.allTools))
	}

	// 3. ToolStart backfills empty Input and TurnEnded settles any leftover activeTools.
	h.applyOutboxEvent(sdkagent.InferenceStart{Attempt: 1})
	h.applyOutboxEvent(sdkagent.InferenceEnd{
		Response: &ai.Response{
			Content: []ai.Block{{
				Type:     ai.BlockToolCall,
				ToolCall: &ai.ToolCall{ID: "backfill-bash", Name: tool.ToolBash, Input: ""},
			}},
		},
	})
	h.applyOutboxEvent(sdkagent.ToolStart{ID: "backfill-bash", Name: tool.ToolBash, Args: `{"command":"echo backfilled"}`})
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	if screen := strings.Join(ht.ScreenLines(), "\n"); !strings.Contains(screen, "echo backfilled") || strings.Contains(screen, "(no command)") {
		t.Fatalf("expected ToolStart to backfill shell command, got:\n%s", screen)
	}
	h.applyOutboxEvent(core.TurnEnded{Result: core.Result{StopReason: core.StopCanceled}})
	if len(h.activeTools) != 0 {
		t.Fatalf("expected TurnEnded to settle leftover activeTools, got %d", len(h.activeTools))
	}
}

func TestTreeResolveTargetContextEditAndExportCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, _ := newTestHost(t, 100, 24)
	ctx := context.Background()

	u1 := ai.UserMessage("first question")
	u1.ID = "u1"
	u2 := ai.UserMessage("second question")
	u2.ID = "u2"
	if err := h.session.Append(ctx,
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u1}}},
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{u2}}},
	); err != nil {
		t.Fatalf("append messages: %v", err)
	}
	u2Seq := h.session.Head()
	if err := h.session.EditContext(ctx, session.ContextEditPayload{
		Target:    u2Seq,
		MessageID: "u2",
		Content:   session.ClearField[ai.Content](),
		Reason:    "trim-noise",
	}); err != nil {
		t.Fatalf("EditContext: %v", err)
	}
	editSeq := h.session.Head()

	// 1. context.edit renders cleanly in tree rows and detail sections.
	tree := h.session.Tree()
	items := buildTreeOverlayItems(tree, overlay.TreeFilterDefault)
	var editItem *overlay.TreeNodeItem
	for i := range items {
		if items[i].Seq == editSeq {
			editItem = &items[i]
			break
		}
	}
	if editItem == nil || editItem.Kind != "edit" || !strings.Contains(editItem.Preview, "omitted") || !strings.Contains(editItem.Preview, "trim-noise") {
		t.Fatalf("unexpected context.edit tree item: %+v", editItem)
	}
	editNode, ok := tree.Node(editSeq)
	if !ok {
		t.Fatalf("missing edit node #%d", editSeq)
	}
	detail := formatTreeNodeDetail(tree, editNode, true, true, "", nil)
	var metaBody, summaryBody string
	for _, sec := range detail {
		if sec.Kind == overlay.TreeDetailMeta {
			metaBody = sec.Body
		}
		if sec.Kind == overlay.TreeDetailSummary {
			summaryBody = sec.Body
		}
	}
	if !strings.Contains(metaBody, "context: 1 active / 2 total msgs") {
		t.Fatalf("expected context summary in node detail meta, got:\n%s", metaBody)
	}
	if !strings.Contains(summaryBody, "omitted from model context") || !strings.Contains(summaryBody, "trim-noise") {
		t.Fatalf("expected formatted context.edit detail, got:\n%s", summaryBody)
	}

	// 2. /export defaults to the current branch path HTML (with sidebar filters), supports --full-tree, and infers .jsonl.
	pathOut := filepath.Join(t.TempDir(), "branch.html")
	h.handleSlashCommand("/export " + pathOut)
	pathData, err := os.ReadFile(pathOut)
	if err != nil {
		t.Fatalf("read exported branch HTML: %v", err)
	}
	if !strings.Contains(string(pathData), "trim-noise") || !strings.Contains(string(pathData), `data-filter="no-tools"`) {
		t.Fatalf("unexpected default /export HTML output:\n%s", string(pathData))
	}
	// The transcript annotation must render a clickable OSC 8 file:// hyperlink to the exported file.
	docRows := h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 200)
	wantFileURL := launcher.FileURL(pathOut)
	var sawClickableExport bool
	for _, row := range docRows {
		plain := ansi.Strip(row)
		if idx := strings.Index(plain, "branch.html"); idx >= 0 && ansi.LinkAt(row, ansi.Width(plain[:idx])) == wantFileURL {
			sawClickableExport = true
			break
		}
	}
	if !sawClickableExport {
		t.Fatalf("expected clickable OSC 8 hyperlink %q for /export annotation in rows:\n%s", wantFileURL, strings.Join(docRows, "\n"))
	}

	htmlOut := filepath.Join(t.TempDir(), "session-tree.html")
	h.handleSlashCommand("/export --full-tree " + htmlOut)
	htmlData, err := os.ReadFile(htmlOut)
	if err != nil {
		t.Fatalf("read exported HTML: %v", err)
	}
	if !strings.Contains(string(htmlData), "Session Tree") || !strings.Contains(string(htmlData), "trim-noise") {
		t.Fatalf("unexpected /export --full-tree HTML output:\n%s", string(htmlData))
	}

	jsonlOut := filepath.Join(t.TempDir(), "session.jsonl")
	h.handleSlashCommand("/export " + jsonlOut)
	jsonlData, err := os.ReadFile(jsonlOut)
	if err != nil {
		t.Fatalf("read exported JSONL: %v", err)
	}
	if !strings.Contains(string(jsonlData), `"type":"context.edit"`) {
		t.Fatalf("unexpected /export inferred JSONL output:\n%s", string(jsonlData))
	}

	// Labeled filter mode shows root, HEAD, and labeled nodes.
	if err := h.session.SetAttrs(ctx, session.AttrsPatch{
		Labels: map[uint64]session.PatchField[string]{u2Seq: session.SetField("checkpoint")},
	}); err != nil {
		t.Fatalf("SetAttrs: %v", err)
	}
	labeledItems := buildTreeOverlayItems(h.session.Tree(), overlay.TreeFilterLabeled)
	var sawCheckpoint bool
	for _, it := range labeledItems {
		if it.Seq == u2Seq && it.Label == "checkpoint" {
			sawCheckpoint = true
		}
	}
	if !sawCheckpoint {
		t.Fatalf("TreeFilterLabeled missing labeled node #%d: %+v", u2Seq, labeledItems)
	}

	// 3. Selecting a user node in /tree resolves to its parent and pre-fills the composer.
	h.openTreePanel()
	panel, ok := h.activeOverlayComp.(*overlay.TreePanel)
	if !ok {
		t.Fatalf("expected TreePanel overlay, got %T", h.activeOverlayComp)
	}
	// Move from HEAD (editSeq) up to u2Seq and press Enter.
	panel.HandleKey(term.KeyEvent{Code: term.KeyUp})
	panel.HandleKey(term.KeyEvent{Code: term.KeyEnter})
	if h.session.Head() != u2Seq-1 {
		t.Fatalf("Head after Enter on user node #%d = %d, want parent %d", u2Seq, h.session.Head(), u2Seq-1)
	}
	if got := h.view.Composer.Text(); got != "second question" {
		t.Fatalf("Composer.Text() = %q, want %q", got, "second question")
	}

	// 4. /tree subcommands: label #<seq> (including #wip labels and rolled-up bookkeeping labels),
	// switch by label/#seq, invalid summarize rejection, and fork from a specific node.
	h.handleSlashCommand(fmt.Sprintf("/tree label #%d start-node", u2Seq-1))
	if got := h.session.Tree().Label(u2Seq - 1); got != "start-node" {
		t.Fatalf("expected label start-node on #%d, got %q", u2Seq-1, got)
	}
	h.handleSlashCommand(fmt.Sprintf("/tree switch #%d", editSeq))
	if h.session.Head() != editSeq {
		t.Fatalf("Head after /tree switch #%d = %d, want %d", editSeq, h.session.Head(), editSeq)
	}
	h.handleSlashCommand("/tree switch start-node")
	if h.session.Head() != u2Seq-1 {
		t.Fatalf("Head after /tree switch start-node = %d, want %d", h.session.Head(), u2Seq-1)
	}
	// Hash-prefixed non-numeric label on HEAD works for both label and switch.
	h.handleSlashCommand("/tree label #wip")
	if got := h.session.Tree().Label(u2Seq - 1); got != "#wip" {
		t.Fatalf("expected #wip label on #%d, got %q", u2Seq-1, got)
	}
	h.handleSlashCommand(fmt.Sprintf("/tree switch #%d", editSeq))
	h.handleSlashCommand("/tree switch #wip")
	if h.session.Head() != u2Seq-1 {
		t.Fatalf("Head after /tree switch #wip = %d, want %d", h.session.Head(), u2Seq-1)
	}
	h.handleSlashCommand(fmt.Sprintf("/tree label #%d clear", u2Seq-1))
	if got := h.session.Tree().Label(u2Seq - 1); got != "" {
		t.Fatalf("expected cleared label on #%d, got %q", u2Seq-1, got)
	}

	// Invalid /tree summarize target rejects immediately without running summarization.
	h.handleSlashCommand("/tree summarize 99999 keep focus")
	if h.branchSummarizing {
		t.Fatal("invalid /tree summarize target unexpectedly started branch summarization")
	}

	// Rolled-up bookkeeping labels (inference.finish) are cleared by /tree label #<visible> clear,
	// and Ctrl+F on the visible HEAD row keeps inference.finish (no UnfinishedInferences).
	h.handleSlashCommand(fmt.Sprintf("/tree switch #%d", editSeq))
	curSnap := h.session.Snapshot()
	instrDigest, toolDigest := curSnap.CatalogueDigests()
	prov, mdl := "test", "test"
	startEv := session.Event{
		Type: session.EventInferenceStart,
		Payload: session.InferenceStartPayload{
			Purpose:            session.PurposeTurn,
			TurnID:             "t1",
			Request:            session.EventConfig{Provider: &prov, Model: &mdl},
			Input:              session.InferenceInput{Conversation: &session.ConversationInput{}},
			InstructionsDigest: instrDigest,
			ToolsetDigest:      toolDigest,
		},
	}
	if err := h.session.Append(ctx, startEv); err != nil {
		t.Fatalf("append inference.start: %v", err)
	}
	infStartSeq := h.session.Head()
	a1 := ai.Message{ID: "a1", Role: ai.RoleAssistant, Content: ai.TextContent("assistant reply")}
	if err := h.session.Append(ctx,
		session.Event{Source: &session.EventRef{Seq: infStartSeq}, Payload: session.MessageAppendPayload{Messages: []ai.Message{a1}}},
		session.Event{Type: session.EventInferenceFinish, Source: &session.EventRef{Seq: infStartSeq}, Payload: session.InferenceFinishPayload{Outcome: session.OutcomeSuccess}},
	); err != nil {
		t.Fatalf("append assistant + finish: %v", err)
	}
	aiSeq := h.session.Head() - 1
	finSeq := h.session.Head()
	h.handleSlashCommand("/tree label rolled-tag")
	if got := h.session.Tree().Label(finSeq); got != "rolled-tag" {
		t.Fatalf("expected rolled-tag on finish node #%d, got %q", finSeq, got)
	}
	h.handleSlashCommand(fmt.Sprintf("/tree label #%d clear", aiSeq))
	if got := h.session.Tree().Label(finSeq); got != "" {
		t.Fatalf("expected /tree label #%d clear to clear rolled-up finish label on #%d, got %q", aiSeq, finSeq, got)
	}

	// Ctrl+S on visible HEAD row (trailing inference.finish) must NOT open the summarize prompt,
	// and Ctrl+F on that visible HEAD row forks with full HEAD (preserving inference.finish).
	beforeHeadForkID := h.session.ID()
	h.openTreePanel()
	panel, ok = h.activeOverlayComp.(*overlay.TreePanel)
	if !ok {
		t.Fatalf("expected TreePanel overlay, got %T", h.activeOverlayComp)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 's', Mod: term.ModCtrl})
	afterCtrlS := ansi.Strip(strings.Join(panel.Render(tui.RenderContext{Viewport: tui.Size{Width: 100, Height: 30}}, 90), "\n"))
	if strings.Contains(afterCtrlS, "Optional focus") || !strings.Contains(afterCtrlS, "Already at HEAD") {
		t.Fatalf("Ctrl+S on visible HEAD with trailing inference.finish should not open focus prompt:\n%s", afterCtrlS)
	}
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'f', Mod: term.ModCtrl})
	if h.session.ID() == beforeHeadForkID {
		t.Fatalf("expected Ctrl+F on HEAD to fork into new session")
	}
	headForkSnap := h.session.Snapshot()
	if unfinished := headForkSnap.Unfinished().Inferences; len(unfinished) != 0 {
		t.Fatalf("forking visible HEAD row dropped inference.finish: %+v", unfinished)
	}

	// In Labeled tab, an earlier labeled checkpoint gets IsHead rolled up onto it visually,
	// but Ctrl+F must fork at that labeled node (not full HEAD).
	firstUserSeq := u2Seq - 1
	h.handleSlashCommand(fmt.Sprintf("/tree label #%d early-ckpt", firstUserSeq))
	beforeLabeledForkID := h.session.ID()
	h.openTreePanel()
	panel, ok = h.activeOverlayComp.(*overlay.TreePanel)
	if !ok {
		t.Fatalf("expected TreePanel overlay, got %T", h.activeOverlayComp)
	}
	// Default -> User -> Labeled (2 Tabs), then Down from #1 root to #2 [early-ckpt].
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	panel.HandleKey(term.KeyEvent{Code: term.KeyTab})
	panel.HandleKey(term.KeyEvent{Code: term.KeyDown})
	panel.HandleKey(term.KeyEvent{Code: term.KeyRune, Rune: 'f', Mod: term.ModCtrl})
	if h.session.ID() == beforeLabeledForkID {
		t.Fatal("expected Ctrl+F in Labeled tab to fork into a new session")
	}
	labeledForkSnap := h.session.Snapshot()
	if msgs := labeledForkSnap.Messages(); len(msgs) != 1 {
		t.Fatalf("Ctrl+F on early labeled node in Labeled tab forked %d active msgs (must not promote to full HEAD), want 1", len(msgs))
	}
	// Resume back to the pre-fork session to test /tree fork #<seq> directly.
	if err := h.resumeSessionByID(ctx, beforeLabeledForkID); err != nil {
		t.Fatalf("resumeSessionByID: %v", err)
	}

	// /tree fork #<seq> forks at an earlier node, rebuilds transcript (dropping later assistant reply),
	// and rebinds task tracker storage dir.
	h.streaming = true
	busyID := h.session.ID()
	h.handleSlashCommand(fmt.Sprintf("/tree fork #%d", u2Seq))
	if h.session.ID() != busyID {
		t.Fatal("expected /tree fork to be refused while streaming")
	}
	h.streaming = false

	origID := h.session.ID()
	origTaskDir := h.tracker.StorageDir()
	h.handleSlashCommand(fmt.Sprintf("/tree fork #%d", u2Seq))
	if h.session.ID() == origID {
		t.Fatalf("expected /tree fork #%d to switch into forked session, still on %s", u2Seq, origID)
	}
	snap := h.session.Snapshot()
	if msgs := snap.Messages(); len(msgs) != 2 {
		t.Fatalf("forked session from u2Seq has %d active msgs (post-fork events should be excluded), want 2", len(msgs))
	}
	forkDoc := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if strings.Contains(forkDoc, "assistant reply") {
		t.Fatalf("forked transcript still displayed post-fork assistant reply:\n%s", forkDoc)
	}
	if newDir := h.tracker.StorageDir(); origTaskDir != "" && newDir == origTaskDir {
		t.Fatalf("forked session reused original task storage dir %q", newDir)
	}
}
