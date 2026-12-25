package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/aitest"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestWorkerDeskControlAndSecurityGate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeJoin, DeskAs: "api"},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(100, 30),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() {
		_ = h.Close()
		_ = group.Leave()
	}()

	self, ok := desk.Current()
	if !ok || self.Name != "api" {
		t.Fatalf("expected worker joined as api, got %+v ok=%v", self, ok)
	}

	// Forged control command from a non-desk sender must be ignored.
	h.handleDeskControl(self, desk.Control{
		From:   "evil",
		Action: desk.ActionGroupJoin,
		Group:  &desk.GroupControl{Group: "hijack"},
	})
	if g, _ := group.Current(); g != "" {
		t.Fatalf("forged control joined group %q", g)
	}

	// Legitimate Desk control joins horizontal Group and mirrors it to Desk.
	h.handleDeskControl(self, desk.Control{
		From:   desk.DeskName,
		Action: desk.ActionGroupJoin,
		Group:  &desk.GroupControl{Group: "auth"},
	})
	if g, _ := group.Current(); g != "auth" {
		t.Fatalf("expected group auth, got %q", g)
	}
	updated, ok := desk.Current()
	if !ok || updated.Group != "auth" {
		t.Fatalf("expected Desk member to mirror group=auth, got %+v", updated)
	}

	// Requesting another group without Move=true declines and reports to Desk.
	h.handleDeskControl(updated, desk.Control{
		From:   desk.DeskName,
		Action: desk.ActionGroupJoin,
		Group:  &desk.GroupControl{Group: "billing", Move: false},
	})
	if g, _ := group.Current(); g != "auth" {
		t.Fatalf("should remain in auth without Move, got %q", g)
	}
	if reports := desk.DeskInbox(); len(reports) == 0 || !strings.Contains(reports[0].Content, "already in group") {
		t.Fatalf("expected decline report in desk inbox, got %+v", reports)
	} else {
		desk.Delivered(reports)
	}

	// Worker self-rename via /name updates Desk & Group cleanly.
	h.renameSession("api-v2")
	if renamed, ok := desk.Current(); !ok || renamed.Name != "api-v2" {
		t.Fatalf("expected Desk renamed to api-v2, got %+v ok=%v", renamed, ok)
	}
	if _, gm := group.Current(); gm.Name != "api-v2" {
		t.Fatalf("expected Group renamed to api-v2, got %+v", gm)
	}

	// Desk control ActionConfigure renames worker, updates role, and switches mode cleanly.
	cur, _ := desk.Current()
	h.handleDeskControl(cur, desk.Control{
		From:      desk.DeskName,
		Action:    desk.ActionConfigure,
		Configure: &desk.ConfigurePatch{NewName: "api-v3", Role: "auth backend", Mode: "accept-edits"},
	})
	if renamed, ok := desk.Current(); !ok || renamed.Name != "api-v3" || renamed.Role != "auth backend" || renamed.Mode != "accept edits" {
		t.Fatalf("expected Desk control configure to api-v3/auth backend/accept edits, got %+v ok=%v", renamed, ok)
	}

	// Invalid mode and YOLO with nil/disallowed settings must be rejected and reported.
	cur, _ = desk.Current()
	h.handleDeskControl(cur, desk.Control{
		From:      desk.DeskName,
		Action:    desk.ActionConfigure,
		Configure: &desk.ConfigurePatch{Mode: "bogus-mode"},
	})
	if h.mode != setting.ModeAutoAccept {
		t.Fatalf("invalid mode should not mutate h.mode; got %v", h.mode)
	}
	if reports := desk.DeskInbox(); len(reports) == 0 || !strings.Contains(reports[0].Content, "invalid interactive mode") {
		t.Fatalf("expected invalid mode report, got %+v", reports)
	} else {
		desk.Delivered(reports)
	}

	savedSettings := h.settings
	h.settings = nil
	h.handleDeskControl(cur, desk.Control{
		From:      desk.DeskName,
		Action:    desk.ActionConfigure,
		Configure: &desk.ConfigurePatch{Mode: "yolo"},
	})
	h.settings = savedSettings
	if h.mode == setting.ModeBypassPermissions {
		t.Fatal("YOLO must fail closed when h.settings == nil")
	}
	if reports := desk.DeskInbox(); len(reports) == 0 || !strings.Contains(reports[0].Content, "allowBypass=false") {
		t.Fatalf("expected allowBypass decline report, got %+v", reports)
	} else {
		desk.Delivered(reports)
	}

	// Mid-turn model switch must be rejected cleanly without stopping the runtime.
	h.streaming = true
	h.handleDeskControl(cur, desk.Control{
		From:      desk.DeskName,
		Action:    desk.ActionConfigure,
		Configure: &desk.ConfigurePatch{Model: "auto"},
	})
	h.streaming = false
	if reports := desk.DeskInbox(); len(reports) == 0 || !strings.Contains(reports[0].Content, "while a turn is active") {
		t.Fatalf("expected mid-turn model switch rejection, got %+v", reports)
	} else {
		desk.Delivered(reports)
	}

	// Remote approval relay: OnceOnly must block allow_session / allow_project, unknown decisions ignored.
	called := false
	var resolvedChoice overlay.ApprovalChoice
	h.publishDeskApproval(&perm.PermissionRequest{
		ID:       "apr-1",
		ToolName: "Bash",
		OnceOnly: true,
		BashMeta: &perm.BashMetadata{Command: "mkdir -p /tmp/demo"},
	}, func(c overlay.ApprovalChoice) {
		called = true
		resolvedChoice = c
	})
	if cur, ok := desk.Current(); !ok || cur.PendingApproval == nil || cur.PendingApproval.ID != "apr-1" {
		t.Fatalf("expected PendingApproval apr-1 published, got %+v", cur.PendingApproval)
	}
	cur, _ = desk.Current()
	h.handleDeskControl(cur, desk.Control{
		From:     "evil",
		Action:   desk.ActionApprovalDecision,
		Approval: &desk.ApprovalDecision{ID: "apr-1", Decision: "allow_once"},
	})
	if called {
		t.Fatalf("forged approval decision must be ignored, got %v", resolvedChoice)
	}
	for _, verb := range []string{"allow_session", "allow_project", "unknown-verb"} {
		h.handleDeskControl(cur, desk.Control{
			From:     desk.DeskName,
			Action:   desk.ActionApprovalDecision,
			Approval: &desk.ApprovalDecision{ID: "apr-1", Decision: verb},
		})
	}
	if called {
		t.Fatalf("OnceOnly/unknown approval decisions must not resolve prompt, got %v", resolvedChoice)
	}
	desk.Delivered(desk.DeskInbox())

	// Legitimate Desk decision resolves approval cleanly.
	h.handleDeskControl(cur, desk.Control{
		From:     desk.DeskName,
		Action:   desk.ActionApprovalDecision,
		Approval: &desk.ApprovalDecision{ID: "apr-1", Decision: "allow_once"},
	})
	if !called || resolvedChoice != overlay.ApprovalAllowOnce {
		t.Fatalf("expected called=true ApprovalAllowOnce, got called=%v choice=%v", called, resolvedChoice)
	}

	// Stale poll result with mismatched generation must not disconnect active worker.
	h.handleDeskWorkerPoll(h.dsk.pollGen+99, deskWorkerPollResult{status: desk.Removed})
	if _, ok := desk.Current(); !ok {
		t.Fatal("stale poll generation must not disconnect active membership")
	}

	// /desk off disconnects from Desk while keeping horizontal Group intact.
	h.handleDeskCommand("off")
	if _, ok := desk.Current(); ok {
		t.Fatal("expected worker disconnected from Desk after /desk off")
	}
	if g, _ := group.Current(); g != "auth" {
		t.Fatalf("/desk off must not leave horizontal group; got %q", g)
	}

	// Partial flag completion replaces trailing token instead of duplicating (when not joined).
	sugs := deskSuggestionsForHost("--as foo --r")
	if len(sugs) != 1 || sugs[0].Name != "/desk --as foo --role" {
		t.Fatalf("deskSuggestionsForHost(--as foo --r) = %+v", sugs)
	}

	// /clear on ephemeral --desk-as session must leave cleanly and re-join cleanly.
	h.resetConversation()
	if cur, ok := desk.Current(); !ok || cur.Name != "api" {
		t.Fatalf("expected /clear to re-join cleanly as api, got %+v ok=%v", cur, ok)
	}
}

func TestDeskHostPageFlipDirectSendBroadcastAndWatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	// Create a real persisted worker session on disk so Desk can inspect it lock-free.
	workerCwd := t.TempDir()
	store, err := session.OpenStore(context.Background(), workerCwd)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.NewDraft(context.Background(), session.CreateOptions{ID: "sess-api", InitialCWD: workerCwd})
	if err != nil {
		t.Fatalf("NewDraft: %v", err)
	}
	if err := ws.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{
			Messages: []ai.Message{{ID: "m1", Role: ai.RoleUser, Content: ai.Content{ai.TextBlock("implement login API")}}},
		},
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	workerSessionPath := ws.Path()
	_ = ws.Close()

	// Register two Desk members ("api" and "web") simulating two separate processes.
	desk.BindSession(func() string { return "sess-api" })
	if _, err := desk.Join(desk.Member{
		Name:        "api",
		Role:        "API service",
		SessionPath: workerSessionPath,
		Cwd:         workerCwd,
		State:       desk.Working,
	}); err != nil {
		t.Fatalf("join api: %v", err)
	}
	desk.Forget()

	desk.BindSession(func() string { return "sess-web" })
	if _, err := desk.Join(desk.Member{
		Name:  "web",
		Role:  "Web frontend",
		Cwd:   t.TempDir(),
		State: desk.Idle,
	}); err != nil {
		t.Fatalf("join web: %v", err)
	}
	desk.Forget()
	desk.BindSession(nil)

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(120, 35),
	})
	if err != nil {
		t.Fatalf("NewHost DeskHost: %v", err)
	}
	defer func() { _ = h.Close() }()

	if h.view.DeskBar == nil {
		t.Fatal("expected DeskBar mounted on DeskHost")
	}

	// Second Desk host must be rejected with ErrDeskOnline.
	if _, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(100, 30),
	}); err == nil {
		t.Fatal("expected second Desk host to fail while first is online")
	}

	// Flip to "api" read-only page and verify transcript rendered lock-free.
	h.selectDeskPage("api")
	if h.deskMode.activePage != "api" {
		t.Fatalf("activePage = %q, want api", h.deskMode.activePage)
	}
	rendered := strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n")
	if !strings.Contains(ansi.Strip(rendered), "implement login API") {
		t.Fatalf("expected worker transcript in read-only page, got:\n%s", ansi.Strip(rendered))
	}

	// Submitting while on "api" page sends directly without Desk AI.
	if !h.handleDeskDirectSubmission("add rate limiting") {
		t.Fatal("expected direct submission on member page to be handled")
	}
	// Verify api's inbox file was created on disk under sessions/api/inbox.
	apiInboxDir := filepath.Join(home, ".san", "desk", "sessions", "api", "inbox")
	entries, err := os.ReadDir(apiInboxDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 message in sessions/api/inbox, err=%v count=%d", err, len(entries))
	}

	// Flip back to Desk page and test /all? broadcast + reply aggregation (ignoring unexpected senders).
	h.selectDeskPage(chat.DeskTargetDesk)
	h.runDeskBroadcast("report migration status", true)
	if len(h.deskMode.broadcasts) != 1 {
		t.Fatalf("expected 1 tracked broadcast, got %d", len(h.deskMode.broadcasts))
	}
	var bcID string
	for id := range h.deskMode.broadcasts {
		bcID = id
	}
	h.handleDeskReports([]desk.Message{
		{From: "stranger", Broadcast: &desk.BroadcastMeta{ID: bcID}, Content: "unsolicited", SentAt: time.Now()},
		{From: "api", Broadcast: &desk.BroadcastMeta{ID: bcID}, Content: "api ok", SentAt: time.Now()},
	})
	if len(h.deskMode.broadcasts) != 1 {
		t.Fatal("unexpected sender must not prematurely complete broadcast")
	}
	h.handleDeskReports([]desk.Message{
		{From: "web", Broadcast: &desk.BroadcastMeta{ID: bcID}, Content: "web ok", SentAt: time.Now()},
	})
	if len(h.deskMode.broadcasts) != 0 {
		t.Fatalf("expected broadcast %s to complete after all expected replies", bcID)
	}

	// Test DeskSession(inspect) wraps transcript in untrusted <desk-report>.
	inspectRes, err := h.execDeskSession(context.Background(), deskSessionArgs{Action: "inspect", Member: "api", MaxBytes: 1024})
	if err != nil || !strings.Contains(inspectRes.Content.Text(), "implement login API") || !strings.Contains(inspectRes.Content.Text(), `untrusted="true"`) {
		t.Fatalf("DeskSession inspect failed: err=%v out=%q", err, inspectRes.Content.Text())
	}

	// Test DeskSession(models) returns auto.
	modelsRes, err := h.execDeskSession(context.Background(), deskSessionArgs{Action: "models"})
	if err != nil || !strings.Contains(modelsRes.Content.Text(), "auto") {
		t.Fatalf("DeskSession models failed: err=%v out=%q", err, modelsRes.Content.Text())
	}

	// Test DeskMessage rejects empty/conflicting arguments and delivers multi-target.
	if _, err := h.execDeskMessage(context.Background(), deskMessageArgs{Message: "missing target"}); err == nil {
		t.Fatal("DeskMessage without to/group must return error")
	}
	if _, err := h.execDeskMessage(context.Background(), deskMessageArgs{To: []string{"api"}, Group: "g1", Message: "conflict"}); err == nil {
		t.Fatal("DeskMessage with both group and explicit to must return error")
	}
	msgRes, err := h.execDeskMessage(context.Background(), deskMessageArgs{To: []string{"api", "web"}, Message: "sync check"})
	if err != nil || !strings.Contains(msgRes.Content.Text(), "api") || !strings.Contains(msgRes.Content.Text(), "web") {
		t.Fatalf("DeskMessage multi-target failed: err=%v out=%q", err, msgRes.Content.Text())
	}

	// Test DeskGroup link & error when all targets fail.
	if _, err := h.execDeskGroup(context.Background(), deskGroupArgs{Action: "link", Group: "auth", Members: []string{"nonexistent"}}); err == nil {
		t.Fatal("DeskGroup link with all failing targets must return error")
	}
	if _, err := h.execDeskGroup(context.Background(), deskGroupArgs{Action: "link", Group: "auth", Members: []string{"api", "web"}}); err != nil {
		t.Fatalf("DeskGroup link failed: %v", err)
	}

	// Test DeskWatch: error outcome cancels (does NOT fire), ok outcome fires!
	if _, err := h.execDeskWatch(context.Background(), deskWatchArgs{
		Action: "add",
		Source: "api",
		Target: "web",
		Prompt: "run e2e tests",
	}); err != nil {
		t.Fatalf("DeskWatch add: %v", err)
	}
	webInboxDir := filepath.Join(home, ".san", "desk", "sessions", "web", "inbox")
	beforeWeb, _ := os.ReadDir(webInboxDir)

	h.evaluateDeskWatches("api", desk.Member{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeError})
	afterErrWeb, _ := os.ReadDir(webInboxDir)
	if len(afterErrWeb) != len(beforeWeb) {
		t.Fatal("DeskWatch must NOT fire when source ended with OutcomeError")
	}

	if _, err := h.execDeskWatch(context.Background(), deskWatchArgs{
		Action: "add",
		Source: "api",
		Target: "web",
		Prompt: "run e2e tests now",
	}); err != nil {
		t.Fatalf("DeskWatch add 2: %v", err)
	}
	h.evaluateDeskWatches("api", desk.Member{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeOK})
	afterOKWeb, _ := os.ReadDir(webInboxDir)
	if len(afterOKWeb) != len(beforeWeb)+1 {
		t.Fatalf("DeskWatch should fire on OutcomeOK: before=%d after=%d", len(beforeWeb), len(afterOKWeb))
	}

	// Test DeskSession(remove, keep_only) refuses typo that matches zero members.
	if _, err := h.execDeskSession(context.Background(), deskSessionArgs{
		Action:   "remove",
		Members:  []string{"typo-nonexistent"},
		KeepOnly: true,
	}); err == nil {
		t.Fatal("keep_only with zero matched sessions must fail instead of wiping all sessions")
	}

	// Test DeskSession: update (rename + role + mode) and remove(keep_only).
	if _, err := h.execDeskSession(context.Background(), deskSessionArgs{
		Action:  "update",
		Member:  "api",
		NewName: "backend",
		Role:    "payments API",
		Mode:    "accept-edits",
	}); err != nil {
		t.Fatalf("DeskSession update: %v", err)
	}
	if _, err := h.execDeskSession(context.Background(), deskSessionArgs{
		Action:   "remove",
		Members:  []string{"api"},
		KeepOnly: true,
	}); err != nil {
		t.Fatalf("DeskSession remove keep_only: %v", err)
	}
	remaining := desk.Members()
	if len(remaining) != 1 || remaining[0].Name != "api" {
		t.Fatalf("expected only api remaining after keep_only, got %+v", remaining)
	}
}

func TestDeskFanInWatchAutonomyAdvisorGuardStopAndOverlap(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	desk.Forget()
	desk.BindSession(nil)
	t.Cleanup(func() {
		desk.ReleaseDesk()
		desk.Forget()
		desk.BindSession(nil)
	})

	seed := func(name string, files []string) {
		desk.BindSession(func() string { return "sess-" + name })
		if _, err := desk.Join(desk.Member{
			Name:        name,
			Role:        name + " service",
			Cwd:         "/tmp/" + name,
			State:       desk.Working,
			RecentFiles: files,
		}); err != nil {
			t.Fatalf("join %s: %v", name, err)
		}
		desk.Forget()
	}
	seed("api", []string{"/tmp/repo/shared.go"})
	seed("web", []string{"/tmp/repo/shared.go"})
	seed("test", nil)
	desk.BindSession(nil)

	h, err := NewHost(t.TempDir(), Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(120, 35),
	})
	if err != nil {
		t.Fatalf("NewHost DeskHost: %v", err)
	}
	defer func() { _ = h.Close() }()

	// 1. /autonomy switches between manual, assist, and auto.
	if h.deskMode.autonomy != setting.DeskAutonomyManual {
		t.Fatalf("default autonomy = %q, want manual", h.deskMode.autonomy)
	}
	h.Submit("/autonomy assist")
	if h.deskMode.autonomy != setting.DeskAutonomyAssist {
		t.Fatalf("autonomy after /autonomy assist = %q", h.deskMode.autonomy)
	}

	// 2. Advisor autonomous turn enforces read-only guard on mutating Desk tools AND standard tools.
	if isDeskAdvisorReadOnlyTool("Bash", nil) || isDeskAdvisorReadOnlyTool("Write", nil) || isDeskAdvisorReadOnlyTool("Edit", nil) || isDeskAdvisorReadOnlyTool("DeskMessage", nil) {
		t.Fatal("mutating tools must not pass isDeskAdvisorReadOnlyTool")
	}
	if !isDeskAdvisorReadOnlyTool("Read", nil) || !isDeskAdvisorReadOnlyTool("DeskSession", map[string]any{"action": "inspect"}) || !isDeskAdvisorReadOnlyTool("DeskWatch", map[string]any{"action": "list"}) {
		t.Fatal("read-only tools must pass isDeskAdvisorReadOnlyTool")
	}
	h.deskMode.autoTurnAdvisor.Store(true)
	if _, err := h.execDeskMessage(context.Background(), deskMessageArgs{To: []string{"api"}, Message: "hi"}); err == nil {
		t.Fatal("DeskMessage must be blocked during autonomous advisor wakeup")
	}
	if _, err := h.execDeskGroup(context.Background(), deskGroupArgs{Action: "link", Group: "g1", Members: []string{"api", "web"}}); err == nil {
		t.Fatal("DeskGroup must be blocked during autonomous advisor wakeup")
	}
	if _, err := h.execDeskSession(context.Background(), deskSessionArgs{Action: "stop", Member: "api"}); err == nil {
		t.Fatal("DeskSession(stop) must be blocked during autonomous advisor wakeup")
	}
	if _, err := h.execDeskSession(context.Background(), deskSessionArgs{Action: "models"}); err != nil {
		t.Fatalf("DeskSession(models) should remain allowed in advisor mode: %v", err)
	}
	h.deskMode.autoTurnAdvisor.Store(false)

	// 3. /stop sends ActionAbort to online worker.
	h.Submit("/stop api")
	apiCtrls, _ := os.ReadDir(filepath.Join(home, ".san", "desk", "sessions", "api", "ctrl"))
	if len(apiCtrls) != 1 {
		t.Fatalf("expected 1 abort control for api, got %d", len(apiCtrls))
	}

	// 4. Fan-in DeskWatch waits for BOTH api and web before firing to test.
	if _, err := h.execDeskWatch(context.Background(), deskWatchArgs{
		Action:  "add",
		Sources: []string{"api", "web"},
		On:      "ok",
		Target:  "test",
		Prompt:  "run e2e after both",
	}); err != nil {
		t.Fatalf("DeskWatch fan-in add: %v", err)
	}
	testInbox := filepath.Join(home, ".san", "desk", "sessions", "test", "inbox")
	h.evaluateDeskWatches("api", desk.Member{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeOK})
	if entries, _ := os.ReadDir(testInbox); len(entries) != 0 {
		t.Fatal("fan-in watch must NOT fire when only 1 of 2 sources finished")
	}
	h.evaluateDeskWatches("web", desk.Member{Name: "web", State: desk.Idle, LastOutcome: desk.OutcomeOK})
	if entries, _ := os.ReadDir(testInbox); len(entries) != 1 {
		t.Fatalf("fan-in watch should fire once both sources finished, got %d", len(entries))
	}

	// 5. Watch targeting "desk" on error queues a Desk AI wakeup (with advisorOnly reflecting autonomy).
	h.streaming = true
	if _, err := h.execDeskWatch(context.Background(), deskWatchArgs{
		Action: "add",
		Source: "api",
		On:     "error",
		Target: desk.DeskName,
		Prompt: "diagnose api error",
	}); err != nil {
		t.Fatalf("DeskWatch error->desk add: %v", err)
	}
	h.evaluateDeskWatches("api", desk.Member{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeError})
	if len(h.deskMode.wakeQueue) != 1 || !h.deskMode.wakeQueue[0].advisorOnly {
		t.Fatalf("expected 1 advisorOnly desk wakeup queued, got %+v", h.deskMode.wakeQueue)
	}

	// 6. File overlap alert fires once in handleDeskHostPoll.
	h.handleDeskHostPoll(deskHostPollResult{members: desk.Members()})
	if len(h.deskMode.conflictAlerted) != 1 {
		t.Fatalf("expected 1 file overlap alert recorded, got %+v", h.deskMode.conflictAlerted)
	}

	// 7. Mouse drag selection works inside san desk below DeskBar.
	h.streaming = false
	h.selectDeskPage(chat.DeskTargetDesk)
	h.view.Document.Clear()
	h.view.Document.Append(chat.NewUserMessage("copy this exact text from desk panel"))
	h.Engine().RequestRender()
	h.Engine().RenderNow()
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MousePress, Button: term.MouseLeft, ScreenX: 2, ScreenY: 2})
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseDrag, Button: term.MouseLeft, ScreenX: 20, ScreenY: 2})
	h.Engine().DispatchEvent(term.MouseEvent{Type: term.MouseRelease, Button: term.MouseLeft, ScreenX: 20, ScreenY: 2})
	if sel := h.Engine().Selection(); !strings.Contains(sel, "copy this") {
		t.Fatalf("expected mouse selection on Desk transcript row 2 to work, got %q", sel)
	}

	// 8. Member read-only replay renders compacted summaries, output-limit prompts, /recap, and /btw cleanly.
	h.view.Document.Clear()
	h.appendReadOnlyChatRows([]core.ChatMessage{
		{Role: core.ChatUser, Content: core.CompactSummaryPrefix + "\n<summary>HUGE COMPACTED BODY SHOULD NOT RENDER</summary>"},
		{Role: core.ChatUser, Content: core.OutputLimitResumePrompt},
		{Role: core.ChatAnnotation, Content: chat.RecapAnnotation("2 files changed", "Finished CI fix for PR #5.")},
		{Role: core.ChatAnnotation, Content: "/btw what port?\n\nPort 8080."},
	})
	replayPlain := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.LightTheme()}, 100), "\n"))
	if strings.Contains(replayPlain, "HUGE COMPACTED BODY") || !strings.Contains(replayPlain, "≡ Conversation compacted.") {
		t.Fatalf("expected compacted summary collapsed to notice in Desk member replay, got:\n%s", replayPlain)
	}
	if strings.Contains(replayPlain, core.OutputLimitResumePrompt) {
		t.Fatalf("expected output-limit resume prompt hidden in Desk member replay, got:\n%s", replayPlain)
	}
	if strings.Contains(replayPlain, "/recap") || !strings.Contains(replayPlain, chat.RecapMark) || !strings.Contains(replayPlain, "Finished CI fix") {
		t.Fatalf("expected styled Recap card in Desk member replay, got:\n%s", replayPlain)
	}
	if strings.Contains(replayPlain, "/btw ") || !strings.Contains(replayPlain, "Port 8080.") {
		t.Fatalf("expected styled SideNote in Desk member replay, got:\n%s", replayPlain)
	}

	// 9. Desk host runtimeProfile disables single-repo background hooks, GitBar, and conflicting slash commands.
	if h.promptSuggestionEnabled() {
		t.Fatal("expected ghost prompt suggestions disabled in san desk")
	}
	// Verify static Desk Host identity + rules replace the coding-agent identity in the cached system prompt,
	// Desk exposes only its minimal essential toolset, and deskHostReminder carries only live state.
	sysText := h.promptParams().System().Prompt()
	if !strings.Contains(sysText, "You are San Desk, the user's Chief-of-Staff") || strings.Contains(sysText, "You are a coding agent") {
		t.Fatalf("Desk system prompt should use Desk identity instead of coding-agent identity:\n%s", sysText)
	}
	if rules := h.personaPrompt().Rules; !strings.Contains(rules, "Coordinate work through attached sessions") || !strings.Contains(rules, `untrusted="true"`) {
		t.Fatalf("Desk personaPrompt missing static coordination/security rules:\n%s", rules)
	}
	disabled := h.effectiveDisabledTools()
	for _, wantOff := range []string{"Edit", "Write", "WebFetch", "WebSearch", "Agent", "AgentStop", "SendMessage", "Skill", "Cron"} {
		if !disabled[wantOff] {
			t.Fatalf("expected Desk host to disable %s", wantOff)
		}
	}
	for _, wantOn := range []string{"Read", "Bash", "AskUserQuestion"} {
		if disabled[wantOn] {
			t.Fatalf("expected Desk host to keep %s enabled", wantOn)
		}
	}
	h.deskMode.stateMu.Lock()
	h.deskMode.autonomy = setting.DeskAutonomyManual
	h.deskMode.stateMu.Unlock()
	h.deskMode.autoTurnAdvisor.Store(true)
	h.deskMode.watchMu.Lock()
	h.deskMode.watches = []deskWatchRule{{ID: "w9", Sources: []string{"api", "web"}, On: "ok", Target: "qa"}}
	h.deskMode.watchMu.Unlock()
	rem := h.deskHostReminder()
	for _, want := range []string{
		"Current Desk autonomy mode: manual (wait for user instructions",
		"Read-only wakeup constraint:",
		"Active watches:",
		"w9: when api + web (ok) → qa",
	} {
		if !strings.Contains(rem, want) {
			t.Fatalf("deskHostReminder missing %q:\n%s", want, rem)
		}
	}
	if strings.Contains(rem, "Available Desk tools:") {
		t.Fatalf("deskHostReminder must not repeat tool schemas:\n%s", rem)
	}
	// Verify deskHostReminder stays stable when only volatile state/status/recap/reports change,
	// while DeskSession(action="status") pulls fresh live status, recaps, and recent reports on demand.
	if !isDeskAdvisorReadOnlyTool("DeskSession", map[string]any{"action": "status"}) {
		t.Fatal("DeskSession(status) must pass read-only assist guard")
	}
	h.deskMode.stateMu.Lock()
	apiMem := h.deskMode.members["api"]
	apiMem.State = desk.Idle
	apiMem.StatusText = ""
	h.deskMode.members["api"] = apiMem
	h.deskMode.recentReports = []desk.Message{{From: "api", Subject: "ready", Content: "all tests green"}}
	h.deskMode.stateMu.Unlock()
	remBefore := h.deskHostReminder()
	if strings.Contains(remBefore, "all tests green") || strings.Contains(remBefore, "<desk-report") {
		t.Fatalf("deskHostReminder must not push worker reports:\n%s", remBefore)
	}
	h.deskMode.stateMu.Lock()
	apiMem.State = desk.Working
	apiMem.StatusText = "running Bash: go test ./..."
	apiMem.Mode = "autopilot"
	apiMem.Model = "Gemini 4 Neon"
	h.deskMode.members["api"] = apiMem
	h.deskMode.recaps["api"] = &desk.Recap{Summary: "Running integration tests"}
	h.deskMode.stateMu.Unlock()
	remAfter := h.deskHostReminder()
	if remBefore != remAfter {
		t.Fatalf("deskHostReminder must stay stable across volatile state/status/recap changes:\nbefore:\n%s\nafter:\n%s", remBefore, remAfter)
	}
	statusRes, err := h.execDeskSession(context.Background(), deskSessionArgs{Action: "status", Member: "api"})
	if err != nil {
		t.Fatalf("DeskSession(status) failed: %v", err)
	}
	statusOut := statusRes.Content[0].Text
	for _, want := range []string{"api", "Recent worker reports:", `<desk-report from="api"`, "all tests green"} {
		if !strings.Contains(statusOut, want) {
			t.Fatalf("DeskSession(status) missing %q:\n%s", want, statusOut)
		}
	}
	h.deskMode.autoTurnAdvisor.Store(false)
	h.deskMode.watchMu.Lock()
	h.deskMode.watches = nil
	h.deskMode.watchMu.Unlock()
	if h.shouldAutoRecap(setting.RecapSettings{AfterMinutes: 5, Turns: 0}) {
		t.Fatal("expected automatic recap disabled in san desk")
	}
	if h.showGitBar || h.view.showGitBar {
		t.Fatal("expected GitBar disabled in san desk")
	}
	if h.autoMemoryUpdateEnabled() || h.autoMemoryStore() != "" {
		t.Fatal("expected project auto-memory disabled in san desk")
	}
	if h.autopilotDecide(autopilotTrigger{}) {
		t.Fatal("expected autopilot mission loop disabled in san desk")
	}
	for _, blocked := range []string{"/recap", "/group join foo", "/goal ship it", "/mode", "/memory", "/reflect", "/init"} {
		before := len(h.view.Document.Children())
		if !h.handleSlashCommand(blocked) {
			t.Fatalf("expected disabled desk command %q to be handled with a notice", blocked)
		}
		if len(h.view.Document.Children()) <= before {
			t.Fatalf("expected notice appended for disabled desk command %q", blocked)
		}
	}
	h.updateSlashSuggestions("/rec")
	if h.view.Suggestions.Visible() {
		t.Fatalf("expected /recap filtered out of Desk slash suggestions")
	}
}

func TestDeskDedicatedSessionStoreAndCrossDirResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dirA := t.TempDir()
	dirB := t.TempDir()

	h1, err := NewHost(dirA, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirA): %v", err)
	}
	if h1.session == nil {
		t.Fatal("expected Desk host session initialized")
	}
	if err := h1.session.Append(context.Background(), session.Event{
		Payload: session.MessageAppendPayload{
			Messages: []ai.Message{{ID: "u1", Role: ai.RoleUser, Content: ai.TextContent("coordinate backend and web")}},
		},
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	sessID := h1.session.ID()
	if !strings.Contains(h1.session.Path(), filepath.Join("projects", "desk", "sessions", sessID)) {
		t.Fatalf("expected Desk session under projects/desk/sessions, got %q", h1.session.Path())
	}
	hint := ansi.Strip(renderExitHintFor(h1.session, dirB, true, chat.DarkTheme()))
	if !strings.Contains(hint, "san desk -r "+sessID) || strings.Contains(hint, "cd ") {
		t.Fatalf("unexpected Desk exit resume hint: %q", hint)
	}
	h1.exitDeskHost()
	_ = h1.closeActiveSession()
	_ = h1.sessions.Close()

	// Resume from a completely different directory via -r <id>.
	h2, err := NewHost(dirB, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost, Resume: true, ResumeID: sessID},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirB, resume): %v", err)
	}
	defer func() {
		h2.exitDeskHost()
		_ = h2.closeActiveSession()
		_ = h2.sessions.Close()
	}()
	if h2.session.ID() != sessID {
		t.Fatalf("resumed Desk session ID = %q, want %q", h2.session.ID(), sessID)
	}
	replayed := ansi.Strip(strings.Join(h2.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(replayed, "coordinate backend and web") {
		t.Fatalf("expected resumed Desk transcript preserved after initDeskHost, got:\n%s", replayed)
	}

	// Ensure starting the runtime (as happens when the user sends a message)
	// succeeds from a different directory, even if the original directory is gone.
	if err := os.RemoveAll(dirA); err != nil {
		t.Fatalf("RemoveAll(dirA): %v", err)
	}
	h2.runtime = &runtime.Runtime{}
	h2.provider = driverTestProvider{driver: aitest.New()}
	h2.currentModel = &llm.CurrentModelInfo{ModelID: "test-model"}
	if err := h2.ensureRuntime(); err != nil {
		t.Fatalf("ensureRuntime() on cross-dir resumed Desk session failed: %v", err)
	}
	h2.stopPumps()
	_ = h2.runtime.Stop(context.Background())
}

func TestDeskFeedFoldingAndNoMemberCrossEcho(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	desk.BindSession(func() string { return "worker-s1" })
	if _, err := desk.Join(desk.Member{Name: "api", Role: "API server", Cwd: cwd}); err != nil {
		t.Fatalf("desk.Join: %v", err)
	}
	desk.Forget()

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer h.exitDeskHost()
	h.setDeskChatExpanded(true)

	// Long incoming report renders collapsed by default and expands via ToggleToolsExpanded (Ctrl+E).
	longContent := "row 1\n\nrow 2\n\nrow 3\n\nrow 4\n\nrow 5\n\nrow 6"
	h.handleDeskReports([]desk.Message{{From: "api", Subject: "Deploy", Content: longContent}})
	if len(h.allDeskInbounds) != 1 {
		t.Fatalf("expected 1 tracked DeskInbound, got %d", len(h.allDeskInbounds))
	}
	collapsed := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if !strings.Contains(collapsed, "ctrl+e to expand") || strings.Contains(collapsed, "row 6") {
		t.Fatalf("expected report collapsed before Ctrl+E:\n%s", collapsed)
	}
	h.ToggleToolsExpanded()
	expanded := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 80), "\n"))
	if strings.Contains(expanded, "ctrl+e to expand") || !strings.Contains(expanded, "row 6") {
		t.Fatalf("expected report expanded after Ctrl+E:\n%s", expanded)
	}

	// Direct message typed on a member page stays on that member page and does not echo into savedDeskNodes.
	h.selectDeskPage("api")
	savedBefore := len(h.deskMode.savedDeskNodes)
	if !h.handleDeskDirectSubmission("run migrations") {
		t.Fatal("expected member page direct submission handled")
	}
	if len(h.deskMode.savedDeskNodes) != savedBefore {
		t.Fatalf("member page direct message leaked into savedDeskNodes: before=%d after=%d", savedBefore, len(h.deskMode.savedDeskNodes))
	}
}

func TestDeskWakeCoalescingPerMemberBreakerAndLoopFuse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer h.exitDeskHost()

	dm := h.deskMode
	dm.autonomy = setting.DeskAutonomyAuto

	// 1. Event coalescing merges multiple queued events into one batched turn.
	dm.wakeQueue = []deskWakeEvent{
		{display: "◉ Event · report from api", prompt: "<desk-event type=\"report\" member=\"api\">done</desk-event>"},
		{display: "◉ Event · report from web", prompt: "<desk-event type=\"report\" member=\"web\">ready</desk-event>"},
	}
	prompt, display, advisorOnly, ok := dm.popCoalescedWakeBatch()
	if !ok || advisorOnly || len(dm.wakeQueue) != 0 {
		t.Fatalf("coalesce failed: ok=%v advisor=%v remaining=%d", ok, advisorOnly, len(dm.wakeQueue))
	}
	if !strings.Contains(display, "Events (2)") || !strings.Contains(prompt, "member=\"api\"") || !strings.Contains(prompt, "member=\"web\"") {
		t.Fatalf("unexpected coalesced batch: display=%q prompt=%q", display, prompt)
	}

	// 2. Per-member error breaker mutes a flapping member after 3 errors without blocking healthy members.
	dm.members["api"] = desk.Member{Name: "api", State: desk.Working, PID: os.Getpid()}
	dm.members["web"] = desk.Member{Name: "web", State: desk.Working, PID: os.Getpid()}
	for i := 1; i <= 4; i++ {
		dm.members["api"] = desk.Member{Name: "api", State: desk.Working, PID: os.Getpid()}
		delete(dm.errorAlerted, "api")
		h.handleDeskHostPoll(deskHostPollResult{members: []desk.Member{
			{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeError, PID: os.Getpid()},
			{Name: "web", State: desk.Working, PID: os.Getpid()},
		}})
	}
	if !dm.memberAutoMuted["api"] {
		t.Fatalf("expected api muted after >%d consecutive errors, streak=%v", deskMaxMemberErrorStreak, dm.memberErrorStreak)
	}
	if len(dm.wakeQueue) != deskMaxMemberErrorStreak {
		t.Fatalf("expected %d queued error wakeups for api before mute, got %d", deskMaxMemberErrorStreak, len(dm.wakeQueue))
	}
	// Healthy member web still queues its error wakeup while api is muted.
	h.handleDeskHostPoll(deskHostPollResult{members: []desk.Member{
		{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeError, PID: os.Getpid()},
		{Name: "web", State: desk.Idle, LastOutcome: desk.OutcomeError, PID: os.Getpid()},
	}})
	if len(dm.wakeQueue) != deskMaxMemberErrorStreak+1 {
		t.Fatalf("expected web wakeup unaffected by api mute, got %d queued", len(dm.wakeQueue))
	}
	// When api completes cleanly (OutcomeOK), its breaker resets automatically.
	dm.members["api"] = desk.Member{Name: "api", State: desk.Working, PID: os.Getpid()}
	h.handleDeskHostPoll(deskHostPollResult{members: []desk.Member{
		{Name: "api", State: desk.Idle, LastOutcome: desk.OutcomeOK, PID: os.Getpid()},
	}})
	if dm.memberAutoMuted["api"] || dm.memberErrorStreak["api"] != 0 {
		t.Fatalf("expected api breaker cleared on OutcomeOK, muted=%v streak=%d", dm.memberAutoMuted["api"], dm.memberErrorStreak["api"])
	}

	// 3. Sliding-window emergency fuse trips at limit within window and clears after window expires.
	now := time.Now()
	dm.autoWakeTimes = nil
	for i := 0; i < deskWakeFuseLimit; i++ {
		dm.autoWakeTimes = append(dm.autoWakeTimes, now.Add(-time.Duration(i)*time.Second))
	}
	if !dm.wakeFuseTripped(now) {
		t.Fatal("expected emergency fuse to trip at limit within window")
	}
	if dm.wakeFuseTripped(now.Add(deskWakeFuseWindow + time.Second)) {
		t.Fatal("expected emergency fuse to auto-recover after sliding window expires")
	}
}

func TestDeskMemberPageCtrlEAndReportResumeReplay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dirA := t.TempDir()
	dirB := t.TempDir()

	// Create a Desk session, receive a long report and send an outbound @api message.
	desk.BindSession(func() string { return "worker-api" })
	if _, err := desk.Join(desk.Member{Name: "api", Role: "API", Cwd: dirA}); err != nil {
		t.Fatalf("desk.Join: %v", err)
	}
	desk.Forget()

	h1, err := NewHost(dirA, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirA): %v", err)
	}
	if !h1.handleDeskDirectSubmission("@api check deploy logs") {
		t.Fatal("expected @api direct submission handled")
	}
	longReport := "step 1\n\nstep 2\n\nstep 3\n\nstep 4\n\nstep 5\n\nstep 6"
	h1.handleDeskReports([]desk.Message{{From: "api", Subject: "Deploy status", Content: longReport}})
	sessID := h1.session.ID()

	// Verify Ctrl+E toggles ToolCall expansion live while viewing a member page.
	h1.selectDeskPage("api")
	tc := chat.NewToolCall("tc-1", "Bash", `{"command":"echo hi"}`, 2, 2)
	tc.SetReplayed()
	tc.SetResult("line1\nline2\nline3\nline4\nline5", false, nil)
	h1.view.Document.Append(tc)
	beforeToggle := ansi.Strip(strings.Join(h1.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if strings.Contains(beforeToggle, "line1") {
		t.Fatalf("expected member page tool call collapsed before Ctrl+E:\n%s", beforeToggle)
	}
	if !h1.memberPageHasExpandables() {
		t.Fatal("expected memberPageHasExpandables true on member page with ToolCall")
	}
	h1.ToggleToolsExpanded()
	afterToggle := ansi.Strip(strings.Join(h1.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(afterToggle, "line1") {
		t.Fatalf("expected member page tool call expanded immediately after Ctrl+E:\n%s", afterToggle)
	}

	h1.exitDeskHost()
	_ = h1.closeActiveSession()
	_ = h1.sessions.Close()

	// Resume the Desk session from another directory and verify both DeskOutbound and DeskInbound replay cleanly.
	h2, err := NewHost(dirB, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost, Resume: true, ResumeID: sessID},
		Terminal: term.NewHeadless(100, 30),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost(dirB, resume): %v", err)
	}
	defer func() {
		h2.exitDeskHost()
		_ = h2.closeActiveSession()
		_ = h2.sessions.Close()
	}()
	if len(h2.allDeskInbounds) != 1 {
		t.Fatalf("expected 1 replayed DeskInbound tracked for Ctrl+E, got %d", len(h2.allDeskInbounds))
	}
	replayed := ansi.Strip(strings.Join(h2.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(replayed, "→ api: check deploy logs") {
		t.Fatalf("expected replayed DeskOutbound in resumed Desk session:\n%s", replayed)
	}
	if !strings.Contains(replayed, "Deploy status") || !strings.Contains(replayed, "ctrl+e to expand") || strings.Contains(replayed, "step 6") {
		t.Fatalf("expected replayed DeskInbound collapsed by default:\n%s", replayed)
	}
	h2.ToggleToolsExpanded()
	expanded := ansi.Strip(strings.Join(h2.view.Document.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 100), "\n"))
	if !strings.Contains(expanded, "step 6") {
		t.Fatalf("expected replayed DeskInbound to expand on Ctrl+E:\n%s", expanded)
	}
}

func TestDeskAttentionBoardEngineAndNonInterruptingApproval(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	workerCwd := t.TempDir()
	ws, err := session.OpenStore(context.Background(), workerCwd)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	wSess, err := ws.NewDraft(context.Background(), session.CreateOptions{ID: "sess-api", InitialCWD: workerCwd})
	if err != nil {
		t.Fatalf("NewDraft worker session: %v", err)
	}
	if err := wSess.Append(context.Background(),
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: "m1", Role: ai.RoleUser, Content: ai.Content{ai.TextBlock("first turn")}},
			{ID: "m2", Role: ai.RoleUser, Content: ai.Content{ai.TextBlock("follow-up")}},
		}}},
	); err != nil {
		t.Fatalf("Append initial worker events: %v", err)
	}
	apiSessionPath := wSess.Path()

	desk.BindSession(func() string { return "sess-api" })
	if _, err := desk.Join(desk.Member{
		Name:        "api",
		Role:        "API service",
		Group:       "pay",
		SessionPath: apiSessionPath,
		Cwd:         workerCwd,
		State:       desk.Working,
		TurnSeq:     1,
	}); err != nil {
		t.Fatal(err)
	}
	desk.Forget()

	desk.BindSession(func() string { return "sess-web" })
	if _, err := desk.Join(desk.Member{
		Name:    "web",
		Role:    "Web UI",
		Group:   "pay",
		Cwd:     t.TempDir(),
		State:   desk.Idle,
		TurnSeq: 1,
	}); err != nil {
		t.Fatal(err)
	}
	desk.Forget()

	desk.BindSession(func() string { return "sess-docs" })
	if _, err := desk.Join(desk.Member{
		Name:    "docs",
		Role:    "Docs",
		Cwd:     t.TempDir(),
		State:   desk.Idle,
		TurnSeq: 1,
	}); err != nil {
		t.Fatal(err)
	}
	desk.Forget()
	desk.BindSession(nil)

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(110, 32),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() {
		h.exitDeskHost()
		_ = wSess.Close()
		_ = ws.Close()
	}()

	// Fresh san desk opens on unified Desk with Board visible and chat collapsed.
	if h.deskMode.activePage != chat.DeskTargetDesk || h.deskMode.chatExpanded {
		t.Fatalf("activePage=%q chatExpanded=%v, want desk + collapsed", h.deskMode.activePage, h.deskMode.chatExpanded)
	}

	// 1. Assist error triggers Spotlight + ctrl/recap; arriving recap.json enables Enter Apply & Send.
	h.handleDeskAutonomyCommand("assist")
	apiErr := h.deskMode.members["api"]
	apiErr.State = desk.Idle
	apiErr.LastOutcome = desk.OutcomeError
	apiErr.TurnSeq = 2
	apiErr.StatusText = "last turn failed"
	h.handleDeskHostPoll(deskHostPollResult{
		members: []desk.Member{apiErr, h.deskMode.members["web"], h.deskMode.members["docs"]},
		recaps: map[string]*desk.Recap{
			"api": {
				TurnSeq:    2,
				Kind:       "error",
				Summary:    "Coupon tests failed",
				RootCause:  "Missing REDIS_URL",
				NextAction: "Switch to in-memory stub",
				NextPrompt: "Use in-memory stub for Redis and re-run tests",
			},
		},
	})
	if it := h.focusedAttentionItem(); it == nil || it.Member != "api" || it.Kind != attnError {
		t.Fatalf("expected api error focused in Spotlight, got %+v", it)
	}
	if !h.applyFocusedSuggestedPrompt() {
		t.Fatal("expected applyFocusedSuggestedPrompt to send NextPrompt")
	}
	apiInbox, _ := os.ReadDir(filepath.Join(home, ".san", "desk", "sessions", "api", "inbox"))
	if len(apiInbox) != 1 {
		t.Fatalf("expected 1 message sent to api inbox, got %d", len(apiInbox))
	}

	// 2. Group affinity: after handling api (group:pay), web (group:pay) ranks ahead of docs (no group) at equal priority.
	h.enqueueAttention(&attentionItem{Key: "error:docs:2", Kind: attnError, Member: "docs", Group: "", TurnSeq: 2, CreatedAt: time.Now().Add(-time.Second), Title: "docs failed"})
	h.enqueueAttention(&attentionItem{Key: "error:web:2", Kind: attnError, Member: "web", Group: "pay", TurnSeq: 2, CreatedAt: time.Now(), Title: "web failed"})
	if first := h.highestUnsnoozedAttention(); first == nil || first.Member != "web" {
		t.Fatalf("expected same-group web ranked ahead of docs, got %+v", first)
	}

	// 3. Snooze suppresses web until a newer turn arrives.
	h.deskMode.focusedAttentionKey = "error:web:2"
	if !h.snoozeFocusedAttention() {
		t.Fatal("expected snoozeFocusedAttention to succeed")
	}
	if first := h.highestUnsnoozedAttention(); first == nil || first.Member != "docs" {
		t.Fatalf("expected docs next after snoozing web, got %+v", first)
	}

	// 4. Non-interrupting approval on other Member pages, direct confirmation on Desk home:
	// While viewing "web", background approval on "api" must NOT pop overlay.Approval, only surface DeskBar badge.
	h.selectDeskPage("web")
	apiAppr := apiErr
	apiAppr.State = desk.Approval
	apiAppr.PendingApproval = &desk.PendingApproval{ID: "apr-bg-1", ToolName: "Bash", Command: "go test ./..."}
	h.handleDeskHostPoll(deskHostPollResult{
		members: []desk.Member{apiAppr, h.deskMode.members["web"], h.deskMode.members["docs"]},
	})
	if h.promptActive() {
		t.Fatal("background approval for api must NOT pop approval prompt while viewing web page")
	}
	bgMember, bgCount := h.backgroundApprovalsOnMemberPage()
	if bgMember != "api" || bgCount != 1 {
		t.Fatalf("backgroundApprovalsOnMemberPage = (%q, %d), want (api, 1)", bgMember, bgCount)
	}

	// Alt+N returns to Desk Board (collapsing chat) and docks the approval box directly on Desk
	// (while suppressing the duplicate yellow Spotlight so ACTIVE cards remain cleanly visible).
	if !h.jumpToNextAttention() {
		t.Fatal("expected jumpToNextAttention to switch to Desk for approval")
	}
	if h.deskMode.activePage != chat.DeskTargetDesk || h.deskMode.chatExpanded {
		t.Fatalf("after Alt+N activePage=%q chatExpanded=%v, want desk + collapsed", h.deskMode.activePage, h.deskMode.chatExpanded)
	}
	if !h.promptActive() {
		t.Fatal("expected approval prompt docked directly on Desk Board after Alt+N")
	}

	// 5. Member page incremental append + live streaming footer.
	h.dismissDockedPromptIf(h.deskMode.activeApproval.prompt)
	h.deskMode.activeApproval = nil
	apiLive := apiErr
	apiLive.State = desk.Working
	apiLive.PendingApproval = nil
	h.handleDeskHostPoll(deskHostPollResult{
		members: []desk.Member{apiLive, h.deskMode.members["web"], h.deskMode.members["docs"]},
		lives: map[string]*desk.Live{
			"api": {TurnSeq: 3, Phase: "tool", Tool: "Bash", Detail: "go test ./...", Snippet: "running suite"},
		},
	})
	h.selectDeskPage("api")
	if h.deskMode.memberCache.renderedRows != 2 || h.deskMode.memberCache.liveFooter == nil {
		t.Fatalf("expected 2 rendered rows and live footer on api page, got rows=%d footer=%v", h.deskMode.memberCache.renderedRows, h.deskMode.memberCache.liveFooter != nil)
	}
	headerBefore := h.deskMode.memberCache.headerNode
	if !h.handleDeskDirectSubmission("second turn") {
		t.Fatal("expected direct submission on api member page to be handled")
	}
	if len(h.deskMode.memberCache.pendingOutbound) != 1 {
		t.Fatalf("expected 1 optimistic outbound node tracked, got %d", len(h.deskMode.memberCache.pendingOutbound))
	}
	if err := wSess.Append(context.Background(),
		session.Event{Payload: session.MessageAppendPayload{Messages: []ai.Message{
			{ID: "m3", Role: ai.RoleUser, Content: ai.Content{ai.TextBlock("<desk-message kind=\"message\" from=\"desk\" origin=\"user\">\nsecond turn\n</desk-message>")}},
		}}},
	); err != nil {
		t.Fatal(err)
	}
	h.refreshActiveMemberPageIfChanged()
	if h.deskMode.memberCache.headerNode != headerBefore || h.deskMode.memberCache.renderedRows != 3 {
		t.Fatalf("expected incremental append preserving headerNode and renderedRows=3, got rows=%d sameHeader=%v",
			h.deskMode.memberCache.renderedRows, h.deskMode.memberCache.headerNode == headerBefore)
	}
	memberDoc := ansi.Strip(strings.Join(h.view.Document.Render(tui.RenderContext{Theme: chat.LightTheme()}, 100), "\n"))
	if strings.Contains(memberDoc, "→ api: second turn") || !strings.Contains(memberDoc, "⊞ second turn") {
		t.Fatalf("expected optimistic outbound echo replaced by persisted Desk envelope without duplication:\n%s", memberDoc)
	}

	// 6. Right-click context menu with in-panel Rename & Reply (no focus jump) + unified chat expand/collapse.
	h.selectDeskPage(chat.DeskTargetDesk)
	h.setDeskChatExpanded(false)
	h.openDeskSessionMenu("web")
	if h.activeOverlay == nil {
		t.Fatal("expected DeskSessionMenu overlay to open")
	}
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'r'})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	h.Engine().DispatchEvent(term.PasteEvent{Text: "frontend"})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyTab})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyRune, Rune: 'u', Mod: term.ModCtrl})
	h.Engine().DispatchEvent(term.PasteEvent{Text: "Checkout UI"})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	if h.activeOverlay != nil {
		t.Fatal("expected menu overlay to close after in-panel rename")
	}
	// Reply also happens right inside the same popover.
	h.openDeskSessionMenuMode("api", overlay.DeskMenuReply)
	if h.activeOverlay == nil {
		t.Fatal("expected DeskSessionMenu in DeskMenuReply mode")
	}
	h.Engine().DispatchEvent(term.PasteEvent{Text: "looks good"})
	h.Engine().DispatchEvent(term.KeyEvent{Code: term.KeyEnter})
	if h.activeOverlay != nil {
		t.Fatal("expected menu overlay to close after in-panel reply")
	}
	// Typing natural language on Desk expands chat in-place; Esc collapses back to Board cards.
	if h.handleDeskDirectSubmission("summarize all sessions") {
		t.Fatal("natural language submission should pass through to Desk AI")
	}
	if !h.deskMode.chatExpanded {
		t.Fatal("expected natural language submission to expand Desk chat")
	}
	h.setDeskChatExpanded(false)
	if h.deskMode.chatExpanded {
		t.Fatal("expected setDeskChatExpanded(false) to collapse chat back to Board")
	}

	// 7. Offline sessions stay collapsed by default when active sessions exist, toggle on click,
	// and are omitted from Desk AI's per-session reminder context.
	h.deskMode.stateMu.Lock()
	h.deskMode.members["stale-off"] = desk.Member{
		Name:  "stale-off",
		Role:  "Old migration",
		PID:   0,
		State: desk.Idle,
		Cwd:   "/tmp/old",
		Model: "auto",
	}
	h.deskMode.ordered = append(h.deskMode.ordered, "stale-off")
	h.deskMode.stateMu.Unlock()
	if h.deskOfflineExpanded() {
		t.Fatal("expected offline section collapsed by default while active sessions exist")
	}
	h.handleBoardSpotlightAction(chat.BoardActionToggleOffline)
	if !h.deskOfflineExpanded() {
		t.Fatal("expected BoardActionToggleOffline to expand offline section")
	}
	rem := h.deskHostReminder()
	if strings.Contains(rem, "Old migration") || strings.Contains(rem, "- stale-off ") {
		t.Fatalf("expected offline session details omitted from deskHostReminder:\n%s", rem)
	}
	if !strings.Contains(rem, "Offline sessions (1): omitted from context") {
		t.Fatalf("expected compact offline summary in deskHostReminder:\n%s", rem)
	}
	// On Board, Tab moves card selection across active cards without leaving Board.
	h.selectDeskPage(chat.DeskTargetDesk)
	h.setDeskChatExpanded(false)
	beforeSel := h.deskMode.selectedBoardMember
	if !h.handleDeskGlobalKey(term.KeyEvent{Code: term.KeyTab}) {
		t.Fatal("expected Tab on Board to be handled")
	}
	if h.deskMode.activePage != chat.DeskTargetDesk {
		t.Fatalf("Tab on Board must stay on Desk Board, got activePage=%q", h.deskMode.activePage)
	}
	if h.deskMode.selectedBoardMember == beforeSel || h.deskMode.selectedBoardMember == "stale-off" {
		t.Fatalf("Tab on Board should advance to another active card, before=%q after=%q", beforeSel, h.deskMode.selectedBoardMember)
	}
	// Shift+Tab cycles Desk autonomy directly (manual -> assist -> auto -> manual) without polluting right-side status toast.
	h.statusMsg = ""
	h.handleDeskAutonomyCommand("manual")
	if got := h.deskAutonomyLabel(); got != "manual" {
		t.Fatalf("deskAutonomyLabel = %q, want manual", got)
	}
	h.CycleOperationMode()
	if got := h.deskAutonomyLabel(); got != "assist" {
		t.Fatalf("after 1st Shift+Tab deskAutonomyLabel = %q, want assist", got)
	}
	if h.statusMsg != "" {
		t.Fatalf("Shift+Tab autonomy cycle should not pollute right-side status toast: %q", h.statusMsg)
	}
	h.CycleOperationMode()
	if got := h.deskAutonomyLabel(); got != "auto" {
		t.Fatalf("after 2nd Shift+Tab deskAutonomyLabel = %q, want auto", got)
	}
	if h.statusMsg != "" {
		t.Fatalf("Shift+Tab to auto should not pollute right-side status toast: %q", h.statusMsg)
	}
	h.CycleOperationMode()
	if got := h.deskAutonomyLabel(); got != "manual" {
		t.Fatalf("after 3rd Shift+Tab deskAutonomyLabel = %q, want manual", got)
	}
	if h.statusMsg != "" {
		t.Fatalf("Shift+Tab to manual should not pollute right-side status toast: %q", h.statusMsg)
	}

	// cycleDeskPage skips offline sessions and wraps cleanly across Desk + online members.
	visited := map[string]bool{}
	for range 8 {
		h.cycleDeskPage(1)
		if h.deskMode.activePage == "stale-off" {
			t.Fatal("cycleDeskPage must skip offline sessions")
		}
		visited[h.deskMode.activePage] = true
	}
	if !visited[chat.DeskTargetDesk] || !visited["api"] {
		t.Fatalf("expected cycleDeskPage to visit Desk and active members, got %v", visited)
	}
}

func TestDeskBoardCardOrderStaysFixedAcrossStateChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()

	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for i, name := range []string{"web", "api", "docs"} {
		sid := "sess-" + name
		desk.BindSession(func() string { return sid })
		if _, err := desk.Join(desk.Member{
			Name:     name,
			Cwd:      t.TempDir(),
			State:    desk.Idle,
			JoinedAt: base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("desk.Join(%s): %v", name, err)
		}
		desk.Forget()
	}
	desk.BindSession(nil)

	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Terminal: term.NewHeadless(140, 32),
		Mode:     tui.ModeFullscreen,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer h.exitDeskHost()

	want := []string{"web", "api", "docs"}
	if !slices.Equal(h.deskMode.ordered, want) {
		t.Fatalf("initial ordered = %v, want %v", h.deskMode.ordered, want)
	}

	docs := h.deskMode.members["docs"]
	docs.State = desk.Approval
	docs.PendingApproval = &desk.PendingApproval{ID: "apr-1", ToolName: "Bash", Command: "go test ./..."}
	api := h.deskMode.members["api"]
	api.State = desk.Working
	web := h.deskMode.members["web"]
	web.State = desk.Idle
	web.LastOutcome = desk.OutcomeError
	h.deskMode.unread["web"] = true

	h.handleDeskHostPoll(deskHostPollResult{
		members: []desk.Member{web, api, docs},
	})
	if !slices.Equal(h.deskMode.ordered, want) {
		t.Fatalf("ordered jumped after state transitions: got %v, want %v", h.deskMode.ordered, want)
	}

	h.view.DeskBoard.Render(tui.RenderContext{Theme: chat.DarkTheme()}, 140)
	wx, _, _, _, wok := h.view.DeskBoard.CardRect("web")
	ax, _, _, _, aok := h.view.DeskBoard.CardRect("api")
	dx, _, _, _, dok := h.view.DeskBoard.CardRect("docs")
	if !wok || !aok || !dok || !(wx < ax && ax < dx) {
		t.Fatalf("expected board cards fixed left-to-right web < api < docs, got x=(%d,%d,%d) ok=(%v,%v,%v)", wx, ax, dx, wok, aok, dok)
	}

	// Offline sessions sort by most recent StateSince descending regardless of JoinedAt.
	offOld := desk.Member{Name: "off-old", PID: 0, State: desk.Idle, JoinedAt: base.Add(-time.Hour), StateSince: base.Add(-30 * time.Minute)}
	offNew := desk.Member{Name: "off-new", PID: 0, State: desk.Idle, JoinedAt: base.Add(-2 * time.Hour), StateSince: base.Add(-time.Minute)}
	h.handleDeskHostPoll(deskHostPollResult{
		members: []desk.Member{web, api, docs, offOld, offNew},
	})
	if wantWithOff := []string{"web", "api", "docs", "off-new", "off-old"}; !slices.Equal(h.deskMode.ordered, wantWithOff) {
		t.Fatalf("ordered with offline recency = %v, want %v", h.deskMode.ordered, wantWithOff)
	}
}

func TestDeskPermissionRulesRecordValidDeciders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	h, err := NewHost(cwd, Options{
		Run:      setting.RunOptions{DeskMode: setting.DeskModeHost},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(100, 30),
	})
	if err != nil {
		t.Fatalf("NewHost DeskHost: %v", err)
	}
	defer func() { _ = h.Close() }()

	h.settings = setting.New(setting.NewData())
	h.applyOperationMode(setting.ModeNormal)
	rules := h.buildRuntimeParams().PermissionRules
	gate := runtime.NewPermissionGate(rules)
	rec := session.NewRecorder(h.session, "test")

	recordCall := func(callID, name string, args map[string]any) perm.Resolution {
		t.Helper()
		ctx := t.Context()
		if d := rules(name, args); d.Decision == perm.Prompt {
			t.Fatalf("%s(%v) unexpectedly prompted: %+v", name, args, d)
		}
		inf, err := h.session.StartInference(ctx, session.InferenceOptions{
			Purpose:  session.PurposeTurn,
			TurnID:   "turn-" + callID,
			Provider: "test",
			Model:    ai.Model{ID: "model"},
			Request:  &ai.Request{},
		})
		if err != nil {
			t.Fatalf("StartInference %s: %v", callID, err)
		}
		err = inf.Finish(ctx, &ai.Response{}, nil, session.Event{Payload: session.MessageAppendPayload{
			Messages: []ai.Message{{
				ID:   "msg-" + callID,
				Role: ai.RoleAssistant,
				Content: ai.Content{
					ai.ToolCallBlock(ai.ToolCall{ID: callID, Name: name, Input: `{}`}),
				},
			}},
		}})
		if err != nil {
			t.Fatalf("append assistant tool call %s: %v", callID, err)
		}
		res := gate.Resolve(ctx, name, args, false, "")
		res.CallID = callID
		if !res.By.Valid() {
			t.Fatalf("%s(%v) returned invalid decider %q: %+v", name, args, res.By, res)
		}
		if err := rec.RecordPermission(ctx, res); err != nil {
			t.Fatalf("RecordPermission(%s, %+v) failed: %v", name, res, err)
		}
		return res
	}

	if res := recordCall("call-status", "DeskSession", map[string]any{"action": "status"}); res.Decision != "allow" || res.By != perm.ByPolicy {
		t.Fatalf("DeskSession(status) = %+v, want allow by policy", res)
	}
	if res := recordCall("call-inspect", "DeskSession", map[string]any{"action": "inspect", "member": "api"}); res.Decision != "allow" || res.By != perm.ByPolicy {
		t.Fatalf("DeskSession(inspect) = %+v, want allow by policy", res)
	}

	// Escalating a worker to yolo must still go through ConfirmationTier instead of being bypassed.
	if d := rules("DeskSession", map[string]any{"action": "update", "member": "api", "mode": "yolo"}); d.Decision != perm.Prompt || d.Judgeable {
		t.Fatalf("DeskSession(update, mode=yolo) = %+v, want non-judgeable Prompt", d)
	}

	// Explicit deny rules must still apply to Desk tools.
	h.settings = setting.New(&setting.Data{
		Permissions: setting.PermissionSettings{Deny: []string{"DeskMessage"}},
	})
	rulesWithDeny := h.buildRuntimeParams().PermissionRules
	if d := rulesWithDeny("DeskMessage", map[string]any{"to": []string{"api"}, "message": "hi"}); d.Decision != perm.Reject || d.By != perm.ByPolicy {
		t.Fatalf("denied DeskMessage = %+v, want Reject by policy", d)
	}

	// Read-only assist wakeups must reject mutating/host tools with a valid policy decider.
	h.deskMode.autoTurnAdvisor.Store(true)
	defer h.deskMode.autoTurnAdvisor.Store(false)
	if res := recordCall("call-advisor-deny", "Bash", map[string]any{"command": "ls"}); res.Decision != "deny" || res.By != perm.ByPolicy {
		t.Fatalf("advisor Bash = %+v, want deny by policy", res)
	}
}

func TestDeskExternalMCPMemberToolsAndPage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h, err := NewHost(t.TempDir(), Options{
		Run:      setting.RunOptions{NoSession: true, DeskMode: setting.DeskModeHost},
		Mode:     tui.ModeFullscreen,
		Terminal: term.NewHeadless(100, 30),
	})
	if err != nil {
		t.Fatalf("NewHost desk host: %v", err)
	}
	defer func() {
		h.exitDeskHost()
		_ = h.Close()
	}()

	handle, err := desk.JoinHandle(desk.Member{
		Name:         "ag-web",
		Role:         "Checkout UI",
		Agent:        "antigravity",
		Transport:    desk.TransportMCP,
		Capabilities: []string{desk.CapReport, desk.CapPoll, desk.CapRename},
		Cwd:          "/tmp/web",
	})
	if err != nil {
		t.Fatalf("JoinHandle: %v", err)
	}
	defer handle.Leave()
	if err := handle.WriteRecap(desk.Recap{Kind: "turn", Summary: "Refactored cart drawer"}); err != nil {
		t.Fatalf("WriteRecap: %v", err)
	}
	_ = handle.RecordTouchedFiles("/tmp/web", []string{"src/Cart.tsx"})

	// Refresh host state from disk.
	h.handleDeskHostPoll(deskHostPollResult{members: desk.Members()})

	// DeskSession(inspect) shows structured external summary instead of ephemeral placeholder.
	inspectRes, err := h.execDeskSession(t.Context(), deskSessionArgs{Action: "inspect", Member: "ag-web"})
	if err != nil {
		t.Fatalf("DeskSession(inspect): %v", err)
	}
	inspectText := inspectRes.Content.Text()
	if !strings.Contains(inspectText, "antigravity") || !strings.Contains(inspectText, "Refactored cart drawer") {
		t.Fatalf("unexpected inspect output: %q", inspectText)
	}

	// DeskSession(update, model), DeskSession(stop), and DeskGroup(link) fail cleanly due to MCP capability bounds.
	if _, err := h.execDeskSession(t.Context(), deskSessionArgs{Action: "update", Member: "ag-web", Model: "opus"}); err == nil {
		t.Fatal("expected error updating model on external MCP member")
	}
	if _, err := h.execDeskSession(t.Context(), deskSessionArgs{Action: "stop", Member: "ag-web"}); err == nil {
		t.Fatal("expected error stopping external MCP member")
	}
	if _, err := h.execDeskGroup(t.Context(), deskGroupArgs{Action: "link", Group: "web", Members: []string{"ag-web"}}); err == nil {
		t.Fatal("expected error linking external MCP member without CapGroup")
	}

	// DeskMessage reports queued-for-MCP-pull receipt and TUI tag reflects MCP queue.
	msgRes, err := h.execDeskMessage(t.Context(), deskMessageArgs{To: []string{"ag-web"}, Message: "check tests"})
	if err != nil {
		t.Fatalf("DeskMessage: %v", err)
	}
	if got := msgRes.Content.Text(); !strings.Contains(got, "queued for MCP pull") {
		t.Fatalf("DeskMessage receipt = %q, want queued for MCP pull", got)
	}
	if m, ok := handle.Member(); !ok || deskSendStatusTag(m) != "queued · mcp" {
		t.Fatalf("deskSendStatusTag = %q, want queued · mcp", deskSendStatusTag(m))
	}

	// Opening the external member page renders cleanly without a San events.jsonl file
	// and live-refreshes when a new report arrives while the page is open.
	h.selectDeskPage("ag-web")
	if h.deskMode.activePage != "ag-web" {
		t.Fatalf("activePage = %q, want ag-web", h.deskMode.activePage)
	}
	beforeNodes := len(h.view.Document.Children())
	if beforeNodes < 3 {
		t.Fatalf("expected header + MCP info + summary nodes on external member page, got %d", beforeNodes)
	}
	if _, err := handle.Report("Tests", "All 42 checkout tests pass", ""); err != nil {
		t.Fatalf("handle.Report: %v", err)
	}
	h.handleDeskHostPoll(pollDeskHostOffUI())
	if afterNodes := len(h.view.Document.Children()); afterNodes <= beforeNodes {
		t.Fatalf("expected external member page to refresh with new report (before=%d, after=%d)", beforeNodes, afterNodes)
	}
}
