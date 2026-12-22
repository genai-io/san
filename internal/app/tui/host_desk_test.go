package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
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
