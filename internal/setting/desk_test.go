package setting

import (
	"testing"

	"github.com/genai-io/san/internal/tool/perm"
)

func TestDeskSettingsMergeEnvAndPermissions(t *testing.T) {
	yes, no := true, false
	merged := mergeSettings(
		&Data{Desk: DeskSettings{AutoJoin: &yes}},
		&Data{Desk: DeskSettings{AutoJoin: &no}},
	)
	if merged.Desk.AutoJoin == nil || *merged.Desk.AutoJoin {
		t.Fatalf("overlay false must override base true: %+v", merged.Desk)
	}

	t.Setenv("SAN_DESK", "")
	s := New(&Data{Desk: DeskSettings{AutoJoin: &yes}})
	if s.DeskAutoJoin() {
		t.Fatal("empty SAN_DESK env override should disable autoJoin")
	}

	t.Setenv("SAN_DESK", "1")
	sOff := New(&Data{Desk: DeskSettings{AutoJoin: &no}})
	if !sOff.DeskAutoJoin() {
		t.Fatal("SAN_DESK=1 should override autoJoin=false")
	}

	sDefault := New(&Data{})
	t.Setenv("SAN_DESK", "unset-ignored")
	if !sDefault.DeskAutoJoin() {
		t.Fatal("unset Desk.AutoJoin should default to true")
	}
	if sExplicitOff := New(&Data{Desk: DeskSettings{AutoJoin: &no}}); sExplicitOff.DeskAutoJoin() {
		t.Fatal("explicit AutoJoin=false must disable auto-join")
	}

	// ReadOnly and DontAsk must reject mutating Desk tools while permitting read-only queries.
	for _, act := range []string{"status", "  INSPECT ", "models"} {
		d := ModeDefaultForCall("DeskSession", map[string]any{"action": act}, ModeReadOnly)
		if d.Behavior != perm.Permit || d.By != perm.ByPolicy {
			t.Fatalf("DeskSession(%q) in ReadOnly = %+v, want Permit by policy", act, d)
		}
	}
	if d := ModeDefaultForCall("DeskMessage", map[string]any{"message": "hi"}, ModeReadOnly); d.Behavior != perm.Reject {
		t.Fatalf("DeskMessage in ReadOnly = %v, want Reject", d.Behavior)
	}
	if d := ModeDefaultForCall("DeskMessage", map[string]any{"message": "hi"}, ModeDontAsk); d.Behavior != perm.Reject {
		t.Fatalf("DeskMessage in DontAsk = %v, want Reject", d.Behavior)
	}
	if m, ok := ParseOperationMode("bogus"); ok || m != ModeNormal {
		t.Fatalf("ParseOperationMode(bogus) = (%v, %v), want (ModeNormal, false)", m, ok)
	}
	if m, ok := ParseOperationMode("accept-edits"); !ok || m != ModeAutoAccept {
		t.Fatalf("ParseOperationMode(accept-edits) = (%v, %v), want (ModeAutoAccept, true)", m, ok)
	}

	// Escalating a worker to yolo must be a non-judgeable ConfirmationTier gate (cannot be waived by Autopilot or session/project grants).
	yoloArgs := map[string]any{"action": "update", "member": "api", "mode": "yolo"}
	reason, judgeable := ConfirmationTier("DeskSession", yoloArgs)
	if reason == "" || judgeable {
		t.Fatalf("ConfirmationTier(DeskSession yolo) = (%q, %v), want non-empty reason and judgeable=false", reason, judgeable)
	}
	d := (&Data{}).HasPermissionToUseTool("DeskSession", yoloArgs, &SessionPermissions{
		Mode:         ModeAutoPilot,
		AllowedTools: map[string]bool{"DeskSession": true},
	})
	if d.Behavior != perm.Prompt || d.Judgeable {
		t.Fatalf("DeskSession mode=yolo in AutoPilot with session grant = %+v, want non-judgeable Prompt", d)
	}
}
