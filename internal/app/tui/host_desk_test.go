package tui

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/tui-go"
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
